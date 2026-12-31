package webhook

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/database/dbtest"
)

var secret = secretPrefix + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *buffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

type fixture struct {
	*testing.T
	db  *pgxpool.Pool
	log *buffer
}

func setup(t *testing.T) fixture {
	t.Parallel()
	db, err := database.Open(context.Background(), dbtest.URL(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return fixture{t, db, &buffer{}}
}

func (f fixture) record(data any) {
	f.Helper()
	if err := Record(context.Background(), f.db, "test.event", data); err != nil {
		f.Fatal(err)
	}
}

// sender is fast, and reaches the handler under the name example.com.
func (f fixture) sender(h http.HandlerFunc) *Sender {
	f.Helper()
	website := httptest.NewTLSServer(h)
	f.Cleanup(website.Close)
	s, err := NewSender(f.db, slog.New(slog.NewTextHandler(f.log, nil)), "https://example.com/hook?token=hunter2", secret)
	if err != nil {
		f.Fatal(err)
	}
	tr := s.client.Transport.(*http.Transport)
	tr.TLSClientConfig = website.Client().Transport.(*http.Transport).TLSClientConfig
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, website.Listener.Addr().String())
	}
	s.poll, s.backoff = 5*time.Millisecond, time.Millisecond
	return s
}

func (f fixture) run(s *Sender) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	stop = func() { cancel(); <-done }
	f.Cleanup(stop)
	return stop
}

func (f fixture) left() (n int) {
	f.Helper()
	if err := f.db.QueryRow(context.Background(), "SELECT count(*) FROM webhooks").Scan(&n); err != nil {
		f.Fatal(err)
	}
	return n
}

func (f fixture) eventually(what string, ok func() bool) {
	f.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			f.Fatalf("timeout: %s\n%s", what, f.log)
		}
	}
}

// The example of the specification at standardwebhooks.com, so that its
// libraries accept what is sent.
func TestSignature(t *testing.T) {
	key, err := parseSecret("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	if got := sign(key, "msg_p5jXN8AQM9LWM0D4loKWxJek", "1614265330", `{"test": 2432232314}`); got != "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=" {
		t.Errorf("got %s", got)
	}
}

func TestSendsUntilItIsAccepted(t *testing.T) {
	f := setup(t)
	type request struct{ id, body string }
	var mu sync.Mutex
	var got []request
	key, _ := parseSecret(secret)
	s := f.sender(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		id := r.Header.Get("webhook-id")
		if r.Method != "POST" || r.URL.Path != "/hook" || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("webhook-signature") != sign(key, id, r.Header.Get("webhook-timestamp"), string(b)) {
			t.Errorf("got %s %s %v", r.Method, r.URL, r.Header)
		}
		mu.Lock()
		defer mu.Unlock()
		got = append(got, request{id, string(b)})
		switch len(got) {
		case 1:
			w.WriteHeader(500)
		case 2:
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect) // is not followed
		default:
			w.WriteHeader(204)
		}
	})
	f.record(map[string]string{"z": "1", "a": "2"})
	f.run(s)
	f.eventually("it is sent", func() bool { return f.left() == 0 })
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 || got[0] != got[1] || got[1] != got[2] || !strings.HasPrefix(got[0].id, "evt_") ||
		!strings.HasPrefix(got[0].body, `{"type":"test.event","timestamp":"`) || !strings.HasSuffix(got[0].body, `,"data":{"a":"2","z":"1"}}`) {
		t.Errorf("got %+v", got)
	}
}

func TestSeveralSendersSendOnce(t *testing.T) {
	f := setup(t)
	var mu sync.Mutex
	got := map[string]int{}
	h := func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got[r.Header.Get("webhook-id")]++
	}
	for range 30 {
		f.record(nil)
	}
	f.run(f.sender(h))
	f.run(f.sender(h))
	f.eventually("all are sent", func() bool { return f.left() == 0 })
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 30 {
		t.Errorf("%d events", len(got))
	}
	for id, n := range got {
		if n != 1 {
			t.Errorf("%s was sent %d times", id, n)
		}
	}
}

func TestWaitsLongerAfterEachFailureAndGivesUp(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	s := f.sender(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	s.backoff = 10 * time.Second
	f.record(nil)
	for _, want := range []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second} {
		if ok, err := s.next(ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if ok, _ := s.next(ctx); ok {
			t.Fatal("no pause")
		}
		var wait float64
		if err := f.db.QueryRow(ctx, "SELECT extract(epoch FROM due_at - now())::float8 FROM webhooks").Scan(&wait); err != nil {
			t.Fatal(err)
		}
		if wait > want.Seconds() || wait < want.Seconds()-5 {
			t.Errorf("waits %.1f seconds, want %s", wait, want)
		}
		if _, err := f.db.Exec(ctx, "UPDATE webhooks SET due_at = now()"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.Exec(ctx, "UPDATE webhooks SET created_at = now() - interval '73 hours', attempts = 1000"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.next(ctx); err != nil {
		t.Fatal(err)
	}
	if f.left() != 0 || !strings.Contains(f.log.String(), "given up") || strings.Contains(f.log.String(), "hunter2") {
		t.Errorf("%d left, log:\n%s", f.left(), f.log)
	}
}

// The lease is a minute, so this passes only if a stop gives the event back.
func TestStopGivesTheEventBack(t *testing.T) {
	f := setup(t)
	started, release := make(chan struct{}), make(chan struct{})
	f.record(nil)
	stop := f.run(f.sender(func(http.ResponseWriter, *http.Request) { close(started); <-release }))
	<-started
	stop()
	close(release)
	n := -1
	if err := f.db.QueryRow(context.Background(), "SELECT attempts FROM webhooks WHERE lease IS NULL").Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d attempts, %v", n, err)
	}
	f.run(f.sender(func(http.ResponseWriter, *http.Request) {}))
	f.eventually("it is sent", func() bool { return f.left() == 0 })
}

// The name is fine, but leads to this machine.
func TestRefusesAPrivateAddressWhenItConnects(t *testing.T) {
	reached := false
	website := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer website.Close()
	_, port, _ := net.SplitHostPort(website.Listener.Addr().String())
	s, err := NewSender(nil, nil, "https://localhost.:"+port+"/?token=hunter2", secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.send(context.Background(), event{}); !errors.Is(err, errPrivate) || strings.Contains(err.Error(), "hunter2") || reached {
		t.Errorf("got %v, reached: %v", err, reached)
	}
}

func TestPublic(t *testing.T) {
	for _, s := range []string{"1.1.1.1", "172.32.0.1", "100.128.0.1", "2606:4700:4700::1111", "2001:4860:4860::8888", "::ffff:1.1.1.1"} {
		if !public(netip.MustParseAddr(s)) {
			t.Errorf("%s is refused", s)
		}
	}
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "0.1.2.3",
		"198.18.0.1", "224.0.0.1", "255.255.255.255", "::1", "::", "fe80::1", "fc00::1", "fd00:ec2::254", "ff02::1", "::ffff:10.0.0.1",
		"64:ff9b::a00:1", "2002:a00:1::", "2001:0:1::", "2001:db8::1"} {
		if public(netip.MustParseAddr(s)) {
			t.Errorf("%s is allowed", s)
		}
	}
}

func TestCheckURLAndSecret(t *testing.T) {
	if err := CheckURL("https://example.com:8443/hook?x=1"); err != nil {
		t.Error(err)
	}
	for _, s := range []string{"", "example.com", "http://example.com", "https://", "https://:443", "https://hunter2@example.com", "https://example.com/#hunter2",
		"https://10.0.0.1", "https://[::1]/hunter2", "https://localhost", ":hunter2"} {
		if err := CheckURL(s); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", s, err)
		}
	}
	if err := CheckSecret(secret); err != nil {
		t.Error(err)
	}
	for _, s := range []string{"", "hunter2", secretPrefix, secretPrefix + "aHVudGVyMg==", strings.TrimPrefix(secret, secretPrefix), secret + "!"} {
		if err := CheckSecret(s); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", s, err)
		}
	}
}

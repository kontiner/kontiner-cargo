package server

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/logs"
)

// slowly sends the head of a request, and only a part of its body.
func slowly(t *testing.T, address, key, path string, header ...string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(address, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n%s\r\n{", path, key, strings.Join(header, "")); err != nil {
		t.Fatal(err)
	}
	return c
}

// A body that does not arrive must not hold a connection to the database:
// there are few, for all tenants.
func TestSlowBodiesStopNobody(t *testing.T) {
	a := newAPI(t)
	server := httptest.NewServer(a.s)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	for i := range a.db.Config().MaxConns + 2 {
		slowly(t, server.URL, a.keys["owner"], "/v1/tenants/acme/projects", fmt.Sprintf("Idempotency-Key: %d\r\n", i))
	}
	time.Sleep(300 * time.Millisecond)
	for name, key := range map[string]string{"other": "other-owner", "acme": "owner"} {
		r, err := http.NewRequest("POST", server.URL+"/v1/tenants/"+name+"/projects", strings.NewReader(`{"name":"shop"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+a.keys[key])
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(r)
		if err != nil {
			t.Fatalf("%s gets no answer: %v", name, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 201 {
			t.Errorf("%s got %s", name, res.Status)
		}
	}
}

// Older logs can need very much memory, so few are read at a time.
func TestFewReadOlderLogsAtOnce(t *testing.T) {
	a := newAppAPI(t)
	var now, most atomic.Int32
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, `{"data":{"resultType":"streams","result":[]}}`)
	}))
	defer loki.Close()
	a.s.history = logs.NewHistory(loki.URL)
	done := make(chan int)
	for range 6 {
		go func() { done <- a.call("viewer", "GET", logsPath+"/history", "").Code }()
	}
	for range 6 {
		if code := <-done; code != 200 {
			t.Errorf("got %d", code)
		}
	}
	if most.Load() != 1 {
		t.Errorf("one tenant read %d at once", most.Load())
	}
}

func TestLimitsOfRequests(t *testing.T) {
	now := time.Unix(1800000000, 0)
	l := limits{of: map[string]*usage{}, now: func() time.Time { return now }}
	enter := func(name string) func() {
		t.Helper()
		_, leave, err := l.enter(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return leave
	}
	refused := func(when string) {
		t.Helper()
		var many errTooMany
		if _, _, err := l.enter("acme"); !errors.As(err, &many) || many.seconds() != 1 {
			t.Fatalf("%s: got %v", when, err)
		}
	}
	for range requestBurst {
		enter("acme")()
	}
	refused("after the burst")
	enter("other")()
	now = now.Add(time.Second)
	for range requestRate {
		enter("acme")()
	}
	refused("a second later")

	now = now.Add(time.Hour)
	var open []func()
	for range maxRequests {
		open = append(open, enter("acme"))
	}
	refused("while too many run")
	open[0]()
	enter("acme")()

	now = now.Add(time.Hour)
	enter("third")() // forgets who did nothing, but not who still runs
	if l.of["other"] != nil || l.of["acme"] == nil {
		t.Errorf("remembers %v", l.of)
	}
}

func TestTooManyRequests(t *testing.T) {
	a := newAPI(t)
	a.call("viewer", "GET", "/v1/tenants/acme", "")
	a.s.limits.of["acme"].left = -1000
	for _, key := range []string{"viewer", "platform"} { // the platform acts for the same tenant
		w := a.call(key, "GET", "/v1/tenants/acme", "")
		wantError(t, w, http.StatusTooManyRequests, CodeTooManyRequests)
		if w.Header().Get("Retry-After") != "1" {
			t.Errorf("Retry-After %q", w.Header().Get("Retry-After"))
		}
	}
	// A key without access must not use up what the tenant may do.
	wantError(t, a.call("other-owner", "GET", "/v1/tenants/acme", ""), http.StatusNotFound, CodeNotFound)
	for _, path := range []string{"/v1/tenants/other", "/v1/tenants"} {
		if w := a.call("platform", "GET", path, ""); w.Code != 200 {
			t.Errorf("%s: got %d", path, w.Code)
		}
	}
}

func fill(s slots) {
	for range cap(s) {
		s <- struct{}{}
	}
}

func TestFewChangesAtOnce(t *testing.T) {
	a := newAPI(t)
	a.s.patience = 50 * time.Millisecond
	a.call("viewer", "GET", "/v1/tenants/acme", "")
	changes := a.s.limits.of["acme"].changes
	fill(changes)
	wantError(t, a.call("owner", "POST", "/v1/tenants/acme/projects", `{"name":"shop"}`), http.StatusTooManyRequests, CodeTooManyRequests)
	if w := a.call("owner", "GET", "/v1/tenants/acme", ""); w.Code != 200 {
		t.Errorf("to read: got %d", w.Code)
	}
	if w := a.call("other-owner", "POST", "/v1/tenants/other/projects", `{"name":"shop"}`); w.Code != 201 {
		t.Errorf("another tenant: got %d", w.Code)
	}
	a.s.patience = 10 * time.Second
	time.AfterFunc(50*time.Millisecond, changes.give)
	if w := a.call("owner", "POST", "/v1/tenants/acme/projects", `{"name":"shop"}`); w.Code != 201 {
		t.Errorf("after one ended: got %d %s", w.Code, w.Body)
	}
	if n := len(changes); n != cap(changes)-1 {
		t.Errorf("%d run after the end", n)
	}
	if n := a.db.Config().MaxConns; n < 5*maxChanges {
		t.Errorf("%d connections are too few", n)
	}
}

func TestFewBuildsAtOnce(t *testing.T) {
	a := newRegistryAPI(t)
	a.s.patience = 50 * time.Millisecond
	if w := a.post("variables", a.token(nil), ""); w.Code != 200 {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	u := a.s.limits.of["github.com/siti"]
	if len(u.changes) != 0 || u.requests != 0 {
		t.Errorf("after the end: %+v", u)
	}
	fill(u.changes)
	other := a.gh.Token(t, cargoURL, "Siti/blog", 72, nil) // the same owner
	for _, path := range []string{"variables", "login", "logout", ""} {
		wantError(t, a.post(path, other, `{}`), http.StatusTooManyRequests, CodeTooManyRequests)
	}
	wantError(t, a.post("login", a.gh.Token(t, cargoURL, "eve/x", 999, nil), ""), http.StatusForbidden, CodeForbidden)
}

func TestFewWebhooksAtOnce(t *testing.T) {
	a := newGitHubAPI(t)
	a.s.patience = 20 * time.Millisecond
	fill(a.s.hooks)
	r := httptest.NewRequest("POST", "/github/webhook", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	a.s.ServeHTTP(w, r)
	wantError(t, w, http.StatusTooManyRequests, CodeTooManyRequests)
}

// The memory is for all tenants, so together they are limited too.
func TestFewTenantsReadOlderLogsAtOnce(t *testing.T) {
	a := newAppAPI(t)
	a.s.patience = 20 * time.Millisecond
	a.s.history = logs.NewHistory("http://127.0.0.1:1")
	fill(a.s.reading)
	wantError(t, a.call("viewer", "GET", logsPath+"/history", ""), http.StatusTooManyRequests, CodeTooManyRequests)
	a.s.reading.give()
	for range 3 { // gives the slots back, also after an error
		wantError(t, a.call("viewer", "GET", logsPath+"/history", ""), 503, CodeLogHistoryUnavailable)
	}
}

// A body must arrive in time, and the request may take longer than that.
func TestBodiesMustArriveInTime(t *testing.T) {
	s, _ := newTest()
	s.mux.HandleFunc("POST /test", func(w http.ResponseWriter, r *http.Request) {
		if err := readBody(w, r, 10, 200*time.Millisecond); err != nil {
			s.fail(w, err)
			return
		}
		select {
		case <-r.Context().Done():
			writeError(w, 500, CodeInternal, "the request ended")
		case <-time.After(500 * time.Millisecond):
			b, _ := io.ReadAll(r.Body)
			_, _ = w.Write(b)
		}
	})
	server := httptest.NewServer(s)
	defer server.Close()
	for body, want := range map[string]string{"hello": "hello", "": "", strings.Repeat("x", 11): "too large"} {
		res, err := http.Post(server.URL+"/test", "", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if !strings.Contains(string(b), want) || body == "" && res.StatusCode != 200 {
			t.Errorf("got %s, want %s", b, want)
		}
	}
	c := slowly(t, server.URL, "x", "/test")
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c) // until the server closes it
	if err != nil || !strings.HasPrefix(string(b), "HTTP/1.1 400") || !strings.Contains(string(b), "did not arrive within 200ms") {
		t.Errorf("got %q, %v", b, err)
	}
}

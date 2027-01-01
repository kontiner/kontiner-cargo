package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/logs"
)

const logsPath = appsPath + "/web/logs"

func (a *api) box() (box string) {
	a.Helper()
	if err := a.db.QueryRow(a.Context(), "SELECT box FROM applications WHERE name = 'web'").Scan(&box); err != nil {
		a.Fatal(err)
	}
	return box
}

func TestRecentLogs(t *testing.T) {
	a := newAppAPI(t)
	if b := a.want(200, "viewer", "GET", logsPath, ""); !strings.Contains(b, `"lines":[]`) {
		t.Errorf("not deployed: %s", b)
	}
	now := time.Now()
	a.cluster.Log(a.box(), "i1", now.Add(-time.Hour), "stdout", "old")
	a.cluster.Log(a.box(), "i1", now, "stderr", "<b>new</b>")
	a.cluster.LogError(a.box(), "i2", true)
	b := a.want(200, "viewer", "GET", logsPath, "")
	if !strings.Contains(b, "old") || !strings.Contains(b, `"unreadable":["i2"]`) || strings.Contains(b, "node-of") {
		t.Errorf("got %s", b)
	}
	if b := a.want(200, "viewer", "GET", logsPath+"?since=10m&limit=5", ""); strings.Contains(b, "old") || !strings.Contains(b, "new") {
		t.Errorf("since: %s", b)
	}
	for _, q := range []string{"limit=0", "limit=1001", "since=x", "since=0s", "since=721h", "since=-1h"} {
		a.want(400, "viewer", "GET", logsPath+"?"+q, "")
	}
	a.cluster.Fail(&sdk.TransportError{Err: errors.New("no route")})
	wantError(t, a.call("viewer", "GET", logsPath, ""), 503, CodeKontinerUnavailable)
	wantError(t, a.call("viewer", "GET", logsPath+"/stream", ""), 503, CodeKontinerUnavailable)
}

func TestLogHistory(t *testing.T) {
	a := newAppAPI(t)
	path := logsPath + "/history"
	wantError(t, a.call("viewer", "GET", path, ""), http.StatusNotImplemented, CodeNoLogHistory)
	answer := `{"data":{"resultType":"streams","result":[{"stream":{"instance":"ktn-acme--i1"},"values":[["1800000000000000000","2027-01-15T08:00:00.000Z stdout: hello"]]}]}}`
	var query string
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query().Get("query")
		if answer == "" {
			http.Error(w, "10.0.0.1 is down", 500)
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer loki.Close()
	a.s.history = logs.NewHistory(loki.URL)
	b := a.want(200, "viewer", "GET", path+"?start=2027-01-15T00:00:00Z&end=2027-01-16T00:00:00%2B07:00&limit=10", "")
	if !strings.Contains(b, `{"time":"2027-01-15T08:00:00Z","instance":"i1","stream":"stdout","text":"hello"}`) || query != `{box="ktn-acme--`+a.box()+`"} | keep instance` {
		t.Errorf("got %s for %s", b, query)
	}
	for _, q := range []string{"start=x", "end=yesterday", "limit=0", "start=2027-01-02T00:00:00Z&end=2027-01-01T00:00:00Z",
		"start=2026-01-01T00:00:00Z&end=2027-01-01T00:00:00Z", "end=0001-01-01T00:00:00Z", "end=9999-01-01T00:00:00Z"} {
		a.want(400, "viewer", "GET", path+"?"+q, "")
	}
	answer = ""
	w := a.call("viewer", "GET", path, "")
	wantError(t, w, 503, CodeLogHistoryUnavailable)
	if strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("shows an address: %s", w.Body)
	}
}

// stream reads events over a real connection.
type stream struct {
	*testing.T
	events chan string
	close  func()
}

func (a *api) stream(address, key, query string) *stream {
	a.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r, err := http.NewRequestWithContext(ctx, "GET", address+logsPath+"/stream"+query, nil)
	if err != nil {
		a.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+a.keys[key])
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		a.Fatal(err)
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		a.Fatalf("got %s, %v", res.Status, res.Header)
	}
	s := &stream{a.T, make(chan string, 1000), cancel}
	go func() {
		defer close(s.events)
		defer func() { _ = res.Body.Close() }()
		kind := ""
		for lines := bufio.NewScanner(res.Body); lines.Scan(); {
			if k, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				kind = k
			} else if d, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				s.events <- kind + " " + d
			}
		}
	}()
	a.Cleanup(cancel)
	return s
}

// next waits for an event that has the text, and fails on another.
func (s *stream) next(kind, text string) {
	s.Helper()
	select {
	case e := <-s.events:
		if !strings.HasPrefix(e, kind+" {") || !strings.Contains(e, text) {
			s.Fatalf("got %q, want %s with %s", e, kind, text)
		}
	case <-time.After(10 * time.Second):
		s.Fatalf("no %s with %s", kind, text)
	}
}

func (s *stream) ended() {
	s.Helper()
	select {
	case e, more := <-s.events:
		if more {
			s.Fatalf("got %q, want the end", e)
		}
	case <-time.After(10 * time.Second):
		s.Fatal("does not end")
	}
}

func newStreamAPI(t *testing.T) (*api, string) {
	a := newAppAPI(t)
	a.s.logPoll = 10 * time.Millisecond
	s := httptest.NewServer(a.s)
	t.Cleanup(func() { s.CloseClientConnections(); s.Close() })
	return a, s.URL
}

func TestLogStream(t *testing.T) {
	a, address := newStreamAPI(t)
	box := a.box()
	a.cluster.Log(box, "i1", time.Now(), "stdout", "one\ndata: x")
	a.cluster.Log(box, "i1", time.Now(), "stdout", "two")
	s := a.stream(address, "viewer", "?tail=2")
	s.next("line", `"text":"one\ndata: x"`)
	s.next("line", "two")
	a.cluster.Log(box, "i2", time.Now(), "event", "started")
	s.next("line", `"stream":"event","text":"started"`)
	a.cluster.LogError(box, "i1", true)
	s.next("notice", `"instances":["i1"]`)
	a.cluster.Fail(&sdk.TransportError{Err: errors.New("no route to 10.0.0.1")})
	s.next("notice", `"message":"The logs cannot be read now`)
	a.cluster.Fail(nil)
	a.cluster.Log(box, "i2", time.Now(), "stdout", "three")
	s.next("line", "three")

	a.stream(address, "viewer", "?tail=0").close()
	a.want(400, "viewer", "GET", logsPath+"/stream?tail=x", "")
}

func TestLogStreamEnds(t *testing.T) {
	a, address := newStreamAPI(t)
	var made struct{ ID, Secret string }
	if err := json.Unmarshal([]byte(a.want(201, "owner", "POST", "/v1/tenants/acme/keys", `{"name":"x","role":"viewer"}`)), &made); err != nil {
		t.Fatal(err)
	}
	a.keys["made"] = made.Secret
	revoked, deleted := a.stream(address, "made", ""), a.stream(address, "viewer", "")
	a.want(204, "owner", "DELETE", "/v1/tenants/acme/keys/"+made.ID, "")
	revoked.next("end", "key")
	revoked.ended()
	if _, err := a.db.Exec(t.Context(), "DELETE FROM applications"); err != nil {
		t.Fatal(err)
	}
	deleted.next("end", "deleted")
	deleted.ended()
}

func TestLogStreamsPerTenant(t *testing.T) {
	a, address := newStreamAPI(t)
	var open []*stream
	for range maxStreams {
		open = append(open, a.stream(address, "viewer", ""))
	}
	wantError(t, a.call("viewer", "GET", logsPath+"/stream", ""), http.StatusTooManyRequests, CodeTooManyStreams)
	open[0].close()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		a.s.streams.mu.Lock()
		n := a.s.streams.open["acme"]
		a.s.streams.mu.Unlock()
		if n == maxStreams-1 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d streams", n)
		}
	}
	a.stream(address, "viewer", "")
}

// A stream must not hold up the stop until the timeout.
func TestStopEndsStreams(t *testing.T) {
	a := newAppAPI(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- a.s.Serve(ctx, l, time.Minute) }()
	s := a.stream("http://"+l.Addr().String(), "viewer", "")
	stop()
	s.next("end", "Connect again")
	s.ended()
	select {
	case err := <-served:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("does not stop")
	}
}

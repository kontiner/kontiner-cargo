package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTest() (*Server, *bytes.Buffer) {
	var logs bytes.Buffer
	return New(slog.New(slog.NewJSONHandler(&logs, nil)), func(context.Context) error { return nil }, nil), &logs
}

func do(s *Server, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("not JSON: %v: %q", err, w.Body)
	}
	if w.Code != status || body.Error.Code != code || body.Error.Message == "" {
		t.Errorf("got %d %+v, want %d %s with a message", w.Code, body.Error, status, code)
	}
	if id := w.Header().Get(requestIDHeader); id == "" || body.Error.RequestID != id {
		t.Errorf("request ID: body %q, header %q", body.Error.RequestID, id)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
}

func TestHealth(t *testing.T) {
	s, _ := newTest()
	for _, path := range []string{"/healthz", "/readyz"} {
		if w := do(s, "GET", path); w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	s.stopping.Store(true)
	if w := do(s, "GET", "/healthz"); w.Code != http.StatusOK {
		t.Errorf("/healthz while stopping: %d", w.Code)
	}
	if w := do(s, "GET", "/readyz"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz while stopping: %d", w.Code)
	}
}

func TestNotReady(t *testing.T) {
	s := New(slog.New(slog.DiscardHandler), func(context.Context) error { return errors.New("db at 10.0.0.1 is down") }, nil)
	w := do(s, "GET", "/readyz")
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
	if w := do(s, "GET", "/healthz"); w.Code != http.StatusOK {
		t.Errorf("/healthz: %d", w.Code)
	}
}

func TestUnknownPathAndMethod(t *testing.T) {
	s, _ := newTest()
	wantError(t, do(s, "GET", "/v1/nothing"), http.StatusNotFound, CodeNotFound)
	w := do(s, "POST", "/healthz")
	wantError(t, w, http.StatusMethodNotAllowed, CodeMethodNotAllowed)
	if allow := w.Header().Get("Allow"); !strings.Contains(allow, "GET") {
		t.Errorf("Allow %q", allow)
	}
}

func TestPanic(t *testing.T) {
	s, logs := newTest()
	s.mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic("secret detail") })
	w := do(s, "GET", "/panic")
	wantError(t, w, http.StatusInternalServerError, CodeInternal)
	if strings.Contains(w.Body.String(), "secret detail") {
		t.Error("the answer shows the panic")
	}
	if !strings.Contains(logs.String(), "secret detail") {
		t.Error("the log does not show the panic")
	}
}

// A client must not take half an answer for a whole one.
func TestPanicAfterPartOfTheAnswer(t *testing.T) {
	s, _ := newTest()
	s.mux.HandleFunc("GET /half", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half")
		_ = http.NewResponseController(w).Flush()
		panic("late")
	})
	ts := httptest.NewServer(s)
	defer ts.Close()
	res, err := http.Get(ts.URL + "/half")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("the answer looks complete")
	}
}

func TestQueryIsNotLogged(t *testing.T) {
	s, logs := newTest()
	do(s, "GET", "/healthz?code=hunter2")
	if !strings.Contains(logs.String(), "/healthz") || strings.Contains(logs.String(), "hunter2") {
		t.Errorf("log: %s", logs)
	}
}

func serve(t *testing.T, s *Server, stopTimeout time.Duration) (url string, stop func(), done chan error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done = make(chan error, 1)
	go func() { done <- s.Serve(ctx, l, stopTimeout) }()
	return "http://" + l.Addr().String(), cancel, done
}

func TestStopLetsRequestsFinish(t *testing.T) {
	s, _ := newTest()
	started, finish := make(chan struct{}), make(chan struct{})
	s.mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-finish
		_, _ = io.WriteString(w, "done")
	})
	url, stop, done := serve(t, s, 10*time.Second)
	got := make(chan string, 1)
	go func() {
		res, err := http.Get(url + "/slow")
		if err != nil {
			got <- err.Error()
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		got <- string(b)
	}()
	<-started
	stop()
	for !s.stopping.Load() {
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("stopped before the request ended: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)
	if b := <-got; b != "done" {
		t.Errorf("got %q", b)
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestStopDoesNotWaitForever(t *testing.T) {
	s, _ := newTest()
	started := make(chan struct{})
	s.mux.HandleFunc("GET /stuck", func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	url, stop, done := serve(t, s, 50*time.Millisecond)
	go func() {
		if res, err := http.Get(url + "/stuck"); err == nil {
			res.Body.Close()
		}
	}()
	<-started
	stop()
	select {
	case err := <-done:
		if err == nil {
			t.Error("no error, but a request was cut off")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
}

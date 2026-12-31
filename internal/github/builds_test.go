package github

import (
	"context"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Anybody can send a token that names an unknown key. While GitHub is asked
// for it, builds with a known key must go on.
func TestUnknownKeysStopNobody(t *testing.T) {
	asked, goOn := make(chan struct{}, 10), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked <- struct{}{}
		<-goOn
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer server.Close()
	a := &App{Actions: server.URL, client: server.Client()}
	a.keys.list = map[string]*rsa.PublicKey{"known": {}}
	unknown := make(chan error)
	go func() { _, err := a.actionsKey(t.Context(), "unknown"); unknown <- err }()
	<-asked
	known := make(chan error, 1)
	go func() { _, err := a.actionsKey(t.Context(), "known"); known <- err }()
	select {
	case err := <-known:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(3 * time.Second):
		t.Error("a build with a known key waits")
	}
	close(goOn)
	if err := <-unknown; !errors.Is(err, ErrInvalidToken) {
		t.Errorf("got %v", err)
	}
}

// Neither a client that goes away nor a GitHub that is down may cause a
// request to GitHub each time.
func TestUnknownKeysAreAskedForSeldom(t *testing.T) {
	for name, status := range map[string]int{"answers": 200, "down": 500} {
		var asked atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			time.Sleep(50 * time.Millisecond)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"keys":[]}`))
		}))
		a := &App{Actions: server.URL, client: server.Client()}
		for range 5 {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
			_, err := a.actionsKey(ctx, "unknown")
			cancel()
			if want := map[int]error{200: ErrInvalidToken, 500: ErrUnavailable}[status]; !errors.Is(err, want) {
				t.Errorf("%s: got %v", name, err)
			}
		}
		if n := asked.Load(); n != 1 {
			t.Errorf("%s: GitHub was asked %d times", name, n)
		}
		server.Close()
	}
}

func TestUnknownKeysAreAskedForTogether(t *testing.T) {
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer server.Close()
	a := &App{Actions: server.URL, client: server.Client()}
	done := make(chan error)
	for range 5 {
		go func() { _, err := a.actionsKey(t.Context(), "unknown"); done <- err }()
	}
	for range 5 {
		if err := <-done; !errors.Is(err, ErrInvalidToken) {
			t.Errorf("got %v", err)
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("GitHub was asked %d times", n)
	}
}

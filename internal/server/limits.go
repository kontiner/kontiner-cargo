package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/input"
)

// One tenant must not slow down the others, so each may do only so much. The
// numbers are for each replica.
const (
	// requestRate is how many requests a second a tenant may send for long, and
	// requestBurst how many at once after a pause.
	requestRate  = 20
	requestBurst = 200
	// maxRequests run at once, with the log streams.
	maxRequests = maxStreams + 20
	// maxChanges run at once, and others wait. Each holds one of the
	// connections to the database, also while it waits for GitHub.
	maxChanges = 3
	// maxHistory is how many requests of all tenants read older logs at once.
	// One can need 250 MiB of memory for a moment. A tenant gets only one.
	maxHistory = 2
	// maxWebhooks are read at once. Anybody can send one, of up to maxWebhook.
	maxWebhooks = 10
)

// errTooMany says after how long to try again.
type errTooMany time.Duration

func (errTooMany) Error() string { return "too many requests" }

// slots are for what only a few may do at once.
type slots chan struct{}

// take waits for a slot until patience ends. The caller must give it back.
func (s slots) take(ctx context.Context, patience time.Duration) error {
	t := time.NewTimer(patience)
	defer t.Stop()
	select {
	case s <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return errTooMany(time.Second)
	}
}

func (s slots) give() { <-s }

// usage is what a tenant does now.
type usage struct {
	left     float64 // requests that it may send at once
	at       time.Time
	requests int
	changes  slots
	history  slots
}

type limits struct {
	mu  sync.Mutex
	of  map[string]*usage
	now func() time.Time
}

// enter counts a request of a tenant. If there is no error, leave must be
// called at its end.
func (l *limits) enter(name string) (u *usage, leave func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	u = l.of[name]
	if u == nil {
		// Those that did nothing for a while are as good as new.
		for n, old := range l.of {
			if old.requests == 0 && now.Sub(old.at) > requestBurst/requestRate*time.Second {
				delete(l.of, n)
			}
		}
		u = &usage{left: requestBurst, at: now, changes: make(slots, maxChanges), history: make(slots, 1)}
		l.of[name] = u
	}
	u.left = min(requestBurst, u.left+now.Sub(u.at).Seconds()*requestRate)
	u.at = now
	if u.left < 1 || u.requests >= maxRequests {
		return nil, nil, errTooMany(time.Second)
	}
	u.left--
	u.requests++
	return u, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		u.requests--
	}, nil
}

type usageKey struct{}

// usageOf returns what the tenant of a request does, or nil if the request is
// for no tenant. Only the platform can send such a request.
func usageOf(r *http.Request) *usage {
	u, _ := r.Context().Value(usageKey{}).(*usage)
	return u
}

func (e errTooMany) seconds() int { return int(math.Ceil(time.Duration(e).Seconds())) }

// readBody reads the whole body into memory, before anything is held that
// others need: a client can send it as slowly as it likes.
func readBody(w http.ResponseWriter, r *http.Request, most int64, patience time.Duration) error {
	c := http.NewResponseController(w)
	_ = c.SetReadDeadline(time.Now().Add(patience)) // tests without a connection have none
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, most))
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return input.Error("the body did not arrive within " + patience.String())
	}
	if err != nil {
		return input.Error("the body is not valid: " + err.Error())
	}
	// Else the request would end then, as if the client had gone away.
	_ = c.SetReadDeadline(time.Time{})
	r.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

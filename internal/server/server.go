// Package server serves the HTTP API.
package server

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kontiner/kontiner-cargo/internal/auth"
	"github.com/kontiner/kontiner-cargo/internal/github"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/logs"
	"github.com/kontiner/kontiner-cargo/internal/registry"
	"github.com/kontiner/kontiner-cargo/internal/seal"
)

const requestIDHeader = "X-Request-Id"

// Server is the HTTP API.
type Server struct {
	seal     *seal.Key // nil if there is none
	log      *slog.Logger
	mux      *http.ServeMux
	db       *pgxpool.Pool
	cluster  *link.Cluster
	github   *github.App
	registry *registry.Registry
	keys     *auth.Keys
	routes   map[string]auth.Action // the patterns that need a key
	stopping atomic.Bool
	stop     chan struct{} // closed with stopping, to end streams

	history *logs.History
	streams streams
	limits  limits
	reading slots         // of older logs
	hooks   slots         // webhooks of GitHub
	logPoll time.Duration // between two looks for new lines

	patience time.Duration // with a request that waits for a slot
	bodyTime time.Duration // for a body to arrive
}

// New returns a server with all routes. It takes requests while the
// database answers. Without a cluster it is nil, and nothing can be deployed.
// Without a Loki, history is nil, and without a GitHub App or a registry,
// app or images is.
func New(log *slog.Logger, db *pgxpool.Pool, cluster *link.Cluster, history *logs.History, app *github.App, images *registry.Registry) *Server {
	s := &Server{log: log, db: db, cluster: cluster, github: app, registry: images, keys: auth.NewKeys(db), mux: http.NewServeMux(), routes: map[string]auth.Action{},
		stop: make(chan struct{}), history: history, logPoll: 2 * time.Second,
		limits: limits{of: map[string]*usage{}, now: time.Now}, reading: make(slots, maxHistory), hooks: make(slots, maxWebhooks),
		patience: 10 * time.Second, bodyTime: 30 * time.Second}
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if s.stopping.Load() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "stopping"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.db.Ping(ctx); err != nil {
			s.log.Warn("not ready", "error", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("GET /openapi.yaml", serveOpenAPI)
	s.tenantRoutes()
	s.applicationRoutes()
	s.logRoutes()
	s.databaseRoutes()
	s.githubRoutes()
	s.registryRoutes()
	s.sourceRoutes()
	s.keyRoutes()
	s.activityRoutes()
	s.operationRoutes()
	return s
}

// UseKey keeps the passwords of new databases, encrypted with this key, so that
// they can be shown again. Call it before Serve.
func (s *Server) UseKey(k *seal.Key) { s.seal = k }

// Serve answers requests on l until ctx ends. Requests that run then get
// stopTimeout to finish.
func (s *Server) Serve(ctx context.Context, l net.Listener, stopTimeout time.Duration) error {
	// No WriteTimeout: it would cut off logs that are streamed.
	hs := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	failed := make(chan error, 1)
	go func() { failed <- hs.Serve(l) }()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	s.stopping.Store(true)
	close(s.stop)
	s.log.Info("stopping", "timeout", stopTimeout)
	stop, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	if err := hs.Shutdown(stop); err != nil {
		return errors.Join(err, hs.Close())
	}
	return nil
}

// ServeHTTP gives each request an ID, logs it, and turns a panic into an
// error.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := rand.Text()
	rec := &recorder{ResponseWriter: w}
	rec.Header().Set(requestIDHeader, id)

	defer func() {
		p := recover()
		if p != nil && p != http.ErrAbortHandler {
			s.log.Error("panic", "requestId", id, "panic", p, "stack", string(debug.Stack()))
			if rec.status == 0 {
				writeError(rec, http.StatusInternalServerError, CodeInternal, "Something went wrong on the server.")
				p = nil
			}
		}
		// Without the query: it can hold values that must not be logged.
		s.log.Info("request", "requestId", id, "method", r.Method, "path", r.URL.Path,
			"status", rec.status, "duration", time.Since(start))
		if p != nil {
			// Part of the answer is sent. Closing the connection is the only
			// way to tell the client that the rest is missing.
			panic(http.ErrAbortHandler)
		}
	}()
	s.route(rec, r)
}

// route calls the handler of the request. ServeMux answers a path or method
// that it does not know in plain text, so that is replaced here.
func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	h, pattern := s.mux.Handler(r)
	if pattern != "" {
		s.mux.ServeHTTP(w, r)
		return
	}
	probe := &probe{header: http.Header{}}
	h.ServeHTTP(probe, r)
	if probe.status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", probe.header.Get("Allow"))
		writeError(w, http.StatusMethodNotAllowed, CodeMethodNotAllowed, "This path does not support the method "+r.Method+".")
		return
	}
	writeError(w, http.StatusNotFound, CodeNotFound, "There is nothing at this path.")
}

// recorder remembers the status of an answer.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	// 1xx answers come before the real one.
	if r.status == 0 && status >= 200 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController flush, for streams.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// probe takes an answer without sending it.
type probe struct {
	header http.Header
	status int
}

func (p *probe) Header() http.Header         { return p.header }
func (p *probe) WriteHeader(status int)      { p.status = status }
func (p *probe) Write(b []byte) (int, error) { return len(b), nil }

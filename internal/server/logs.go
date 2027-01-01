package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/logs"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

func (s *Server) logRoutes() {
	const path = "/v1/tenants/{tenant}/projects/{project}/environments/{environment}/applications/{application}/logs"
	s.handle("GET "+path, auth.ReadLogs, s.recentLogs)
	s.handle("GET "+path+"/stream", auth.ReadLogs, s.streamLogs)
	s.handle("GET "+path+"/history", auth.ReadLogs, s.logHistory)
}

var (
	errNoHistory      = errors.New("no Loki is set")
	errTooManyStreams = errors.New("too many streams")
)

func (s *Server) boxOf(r *http.Request) (string, error) {
	return application.Box(r.Context(), s.db, environmentOf(r), r.PathValue("application"))
}

func (s *Server) recentLogs(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 100, logs.MaxLines)
	if err != nil {
		return err
	}
	var since time.Duration
	if v := r.URL.Query().Get("since"); v != "" {
		if since, err = time.ParseDuration(v); err != nil || since < time.Second || since > 720*time.Hour {
			return input.Error("since must be a time from 1s to 720h, such as 10m")
		}
	}
	box, err := s.boxOf(r)
	if err != nil {
		return err
	}
	if s.cluster == nil {
		return errNoCluster
	}
	tenant, err := s.cluster.Tenant(r.Context(), s.db, r.PathValue("tenant"))
	if err != nil {
		return err
	}
	recent, err := logs.GetRecent(r.Context(), tenant, box, int(limit), since)
	return answer(w, recent, err)
}

func (s *Server) logHistory(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 100, logs.MaxLines)
	if err != nil {
		return err
	}
	at := func(name string, otherwise time.Time) (time.Time, error) {
		v := r.URL.Query().Get(name)
		if v == "" {
			return otherwise, nil
		}
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil || t.Year() < 2000 || t.Year() > 2200 { // others do not fit in nanoseconds
			return t, input.Error(name + " must be a time such as 2027-01-31T09:30:00Z")
		}
		return t, nil
	}
	end, err := at("end", time.Now())
	if err != nil {
		return err
	}
	start, err := at("start", end.Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if !start.Before(end) || end.Sub(start) > 30*24*time.Hour {
		return input.Error("start must be before end, by at most 30 days")
	}
	box, err := s.boxOf(r)
	if err != nil {
		return err
	}
	if s.history == nil {
		return errNoHistory
	}
	u := usageOf(r)
	if err := u.history.take(r.Context(), s.patience); err != nil {
		return err
	}
	defer u.history.give() // when the answer is sent, because it can be large
	page, err := s.readHistory(r, box, start, end, int(limit))
	if err != nil {
		return err
	}
	c := http.NewResponseController(w)
	_ = c.SetWriteDeadline(time.Now().Add(time.Minute))
	writeJSON(w, http.StatusOK, page)
	_ = c.Flush()
	_ = c.SetWriteDeadline(time.Time{})
	return nil
}

func (s *Server) readHistory(r *http.Request, box string, start, end time.Time, limit int) (logs.Page, error) {
	if err := s.reading.take(r.Context(), s.patience); err != nil {
		return logs.Page{}, err
	}
	defer s.reading.give() // not later: a client that reads slowly must not stop others
	return s.history.Get(r.Context(), r.PathValue("tenant"), box, start, end, limit)
}

// notice tells the reader of a stream about lines that are not in it.
type notice struct {
	Message   string   `json:"message"`
	Instances []string `json:"instances,omitempty"`
}

// streamLogs sends lines as server-sent events until the client goes away.
func (s *Server) streamLogs(w http.ResponseWriter, r *http.Request, key auth.Key) error {
	tail := int64(0)
	if r.URL.Query().Get("tail") != "0" {
		var err error
		if tail, err = queryInt(r, "tail", 100, logs.MaxLines); err != nil {
			return err
		}
	}
	box, err := s.boxOf(r)
	if err != nil {
		return err
	}
	if s.cluster == nil {
		return errNoCluster
	}
	tenant := r.PathValue("tenant")
	if !s.streams.add(tenant) {
		return errTooManyStreams
	}
	defer s.streams.remove(tenant)

	inKontiner, err := s.cluster.Tenant(r.Context(), s.db, tenant)
	if err != nil {
		return err
	}
	f := logs.NewFollower(inKontiner, box)
	news, err := f.Next(r.Context(), int(tail))
	if err != nil {
		return err
	}

	// From here on the answer is 200, and problems are events.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // for nginx before the website
	w.WriteHeader(http.StatusOK)
	c := http.NewResponseController(w)
	defer func() { _ = c.SetWriteDeadline(time.Time{}) }()
	sent := time.Now()
	send := func(events string) error {
		// A client that does not read must not keep the stream open.
		_ = c.SetWriteDeadline(time.Now().Add(30 * time.Second))
		sent = time.Now()
		if _, err := w.Write([]byte(events)); err != nil {
			return err
		}
		return c.Flush()
	}
	event := func(b *strings.Builder, kind string, data any) {
		j, _ := json.Marshal(data) // has no line breaks
		_, _ = fmt.Fprintf(b, "event: %s\ndata: %s\n\n", kind, j)
	}
	end := func(why string) error {
		var b strings.Builder
		event(&b, "end", notice{Message: why})
		_ = send(b.String())
		return nil
	}

	var unreadable []string
	away := false
	tick := time.NewTicker(s.logPoll)
	defer tick.Stop()
	for first := true; ; first = false {
		var b strings.Builder
		for _, l := range news.Lines {
			event(&b, "line", l)
		}
		if len(news.Missed) > 0 {
			event(&b, "notice", notice{"Lines of these instances can be missing here.", news.Missed})
		}
		if !slices.Equal(news.Unreadable, unreadable) && !away {
			if unreadable = news.Unreadable; len(unreadable) > 0 {
				event(&b, "notice", notice{"The logs of these instances cannot be read now.", unreadable})
			}
		}
		if b.Len() == 0 && (first || time.Since(sent) > 15*time.Second) {
			b.WriteString(":\n\n") // keeps the connection open
		}
		if b.Len() > 0 {
			if err := send(b.String()); err != nil {
				return nil // the client is gone
			}
		}

		select {
		case <-r.Context().Done():
			return nil
		case <-s.stop:
			return end("The server stops. Connect again.")
		case <-tick.C:
		}

		// The key can be revoked, and the application deleted.
		_, err := s.authorize(r, auth.ReadLogs)
		if errors.Is(err, auth.ErrInvalidKey) || errors.Is(err, store.ErrNotFound) {
			return end("The API key is not valid any more.")
		}
		if err == nil {
			var now string
			if now, err = s.boxOf(r); errors.Is(err, store.ErrNotFound) || err == nil && now != box {
				return end("The application was deleted.")
			}
		}
		news = logs.News{}
		if err == nil {
			news, err = f.Next(r.Context(), 0)
		}
		if r.Context().Err() != nil {
			return nil
		}
		if err != nil && !away {
			s.log.Warn("cannot go on with a log stream now", "requestId", w.Header().Get(requestIDHeader), "key", key.ID, "error", err)
			var b strings.Builder
			event(&b, "notice", notice{Message: "The logs cannot be read now. The stream goes on when they can."})
			if send(b.String()) != nil {
				return nil
			}
		}
		away = err != nil
	}
}

// maxStreams is for each tenant: every stream asks the cluster again and again.
const maxStreams = 20

// streams counts the log streams of each tenant.
type streams struct {
	mu   sync.Mutex
	open map[string]int
}

func (s *streams) add(tenant string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[tenant] >= maxStreams {
		return false
	}
	if s.open == nil {
		s.open = map[string]int{}
	}
	s.open[tenant]++
	return true
}

func (s *streams) remove(tenant string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[tenant]--; s.open[tenant] == 0 {
		delete(s.open, tenant)
	}
}

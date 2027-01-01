package logs

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// entry is a line as Kontiner sends it to Loki.
type entry struct {
	box, instance string
	at            time.Time
	text          string
}

func (e entry) record() string { return e.at.Format("2006-01-02T15:04:05.000Z") + " stdout: " + e.text }

// loki returns the address of a Loki with these lines: a real one if
// KONTINER_CARGO_TEST_LOKI_URL is set, as in scripts/contract.sh.
func loki(t *testing.T, entries []entry) string {
	if address := os.Getenv("KONTINER_CARGO_TEST_LOKI_URL"); address != "" {
		var streams []any
		for _, e := range entries {
			streams = append(streams, map[string]any{
				"stream": map[string]string{"box": "ktn-acme--" + e.box, "workload": "web", "worker": "w1"},
				"values": []any{[]any{fmt.Sprint(e.at.UnixNano()), e.record(), map[string]string{"instance": "ktn-acme--" + e.instance, "revision": "1"}}},
			})
		}
		body, err := json.Marshal(map[string]any{"streams": streams})
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.Post(address+"/loki/api/v1/push", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			t.Fatalf("push: %s", res.Status)
		}
		return address
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		number := func(name string) int64 {
			n, err := strconv.ParseInt(q.Get(name), 10, 64)
			if err != nil {
				t.Error(err)
			}
			return n
		}
		start, end, limit := number("start"), number("end"), int(number("limit"))
		if r.URL.Path != "/loki/api/v1/query_range" || q.Get("direction") != "backward" || limit > lokiMax {
			t.Errorf("request: %s", r.URL)
		}
		var found []entry
		for _, e := range slices.Backward(entries) {
			if at := e.at.UnixNano(); q.Get("query") == `{box="ktn-acme--`+e.box+`"} | keep instance` && at >= start && at < end {
				found = append(found, e)
			}
		}
		slices.SortStableFunc(found, func(a, b entry) int { return cmp.Compare(b.at.UnixNano(), a.at.UnixNano()) })
		found = found[:min(limit, len(found))]
		byInstance := map[string][][2]string{}
		for _, e := range found {
			byInstance[e.instance] = append(byInstance[e.instance], [2]string{fmt.Sprint(e.at.UnixNano()), e.record()})
		}
		result := []any{}
		for instance, values := range byInstance {
			result = append(result, map[string]any{"stream": map[string]string{"box": "x", "instance": "ktn-acme--" + instance}, "values": values})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "streams", "result": result}})
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestHistoryPages(t *testing.T) {
	box := "cargo-" + strings.ToLower(rand.Text())
	base := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	var entries []entry
	var want []string
	for i := range 40 {
		// Times with one line, with seven, and with two instances.
		at := base.Add(time.Duration(i/7*7+i%7/6) * time.Millisecond)
		e := entry{box, "i" + fmt.Sprint(i%2), at, fmt.Sprintf("%02d %s", i, []string{"error: x", "  at y", "warn: z"}[i%3])}
		entries = append(entries, e)
		want = append(want, e.text)
	}
	entries = append(entries, entry{box + "x", "i0", base, "of another Box"})
	h := NewHistory(loki(t, entries) + "/")
	ctx := context.Background()
	start, end := base.Add(-time.Hour), base.Add(time.Hour)

	// A real Loki can take a moment.
	for range 50 {
		if p, err := h.Get(ctx, "acme", box, start, end, 1000); err == nil && len(p.Lines) == len(want) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, limit := range []int{1, 2, 5, 6, 7, 39, 40, 1000} {
		var got []string
		pages := 0
		for next := &end; next != nil; pages++ {
			if pages > 100 {
				t.Fatalf("limit %d: does not end", limit)
			}
			p, err := h.Get(ctx, "acme", box, start, *next, limit)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.IsSortedFunc(p.Lines, func(a, b Line) int { return a.Time.Compare(b.Time) }) {
				t.Errorf("limit %d: not in order", limit)
			}
			for _, l := range p.Lines {
				if l.Stream != "stdout" || l.Instance != "i"+fmt.Sprint(int(l.Text[1]-'0')%2) {
					t.Errorf("got %+v", l)
				}
			}
			last := map[string]Line{}
			for _, l := range p.Lines {
				// Loki sorts more than 12 lines without regard to the order
				// of lines with the same time.
				if before := last[l.Instance]; limit < 12 && before.Text > l.Text {
					t.Errorf("limit %d: %q is after %q", limit, l.Text, before.Text)
				}
				last[l.Instance] = l
			}
			got = append(got, texts(p.Lines)...)
			next = p.Next
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("limit %d: got %d lines, want %d: %v", limit, len(got), len(want), got)
		}
	}
}

func TestLokiFails(t *testing.T) {
	for what, h := range map[string]http.HandlerFunc{
		"error":    func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "too many", http.StatusTooManyRequests) },
		"nonsense": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"matrix": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"data":{"resultType":"matrix"}}`))
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusFound) },
		"closed":   func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		s := httptest.NewServer(h)
		_, err := NewHistory(s.URL).Get(context.Background(), "acme", "x", time.Now().Add(-time.Hour), time.Now(), 10)
		if !errors.Is(err, ErrHistory) {
			t.Errorf("%s: got %v", what, err)
		}
		s.Close()
	}
}

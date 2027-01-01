package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/kontiner"
)

// History reads the logs that Kontiner sends to Loki, also those of instances
// that are gone.
type History struct {
	url    string
	client *http.Client
}

// ErrHistory means that Loki did not answer as expected.
var ErrHistory = errors.New("loki did not answer as expected")

// lokiMax is how many lines Loki returns at most, unless it is set otherwise.
const lokiMax = 5000

// NewHistory reads from the Loki at address, such as http://10.0.0.5:30310.
func NewHistory(address string) *History {
	return &History{strings.TrimRight(address, "/"), &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Page is a part of the history, oldest line first.
type Page struct {
	Lines []Line `json:"lines"`
	// Next is the end of the page before this one, if there can be one.
	Next *time.Time `json:"next,omitempty"`
}

// Get returns the newest lines of a Box of a tenant from start until just before end,
// about limit of them. Lines with the same time are never split between two
// pages, so a page can be a bit shorter, or longer if very many have one time.
func (h *History) Get(ctx context.Context, tenant, box string, start, end time.Time, limit int) (Page, error) {
	prefix := kontiner.StoredPrefix(tenant)
	lines, err := h.query(ctx, prefix, box, start, end, limit+1)
	if err != nil {
		return Page{}, err
	}
	if len(lines) <= limit {
		return Page{Lines: lines}, nil
	}
	// The oldest time can have more lines than are here.
	oldest := lines[0].Time
	if newer := slices.IndexFunc(lines, func(l Line) bool { return l.Time.After(oldest) }); newer > 0 {
		next := oldest.Add(1) // the end is not part of a page
		return Page{lines[newer:], &next}, nil
	}
	if lines, err = h.query(ctx, prefix, box, oldest, oldest.Add(1), lokiMax); err != nil {
		return Page{}, err
	}
	return Page{lines, &oldest}, nil
}

func (h *History) query(ctx context.Context, prefix, box string, start, end time.Time, limit int) ([]Line, error) {
	lines := []Line{}
	if !start.Before(end) {
		return lines, nil
	}
	q := url.Values{
		// Loki adds labels such as the level of a line, and returns lines with
		// other labels apart. Then the order of lines with the same time is
		// lost, such as in a stack trace. So only the instance is kept. Loki
		// 3.7 still mixes them up if it returns more than 12 lines: K-12.
		"query":     {"{box=" + strconv.Quote(prefix+box) + "} | keep instance"},
		"start":     {strconv.FormatInt(start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(end.UnixNano(), 10)},
		"limit":     {strconv.Itoa(limit)},
		"direction": {"backward"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.url+"/loki/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHistory, err)
	}
	defer func() { _ = res.Body.Close() }()
	const most = 128 << 20 // lokiMax lines of 16 KiB, and some more
	body, err := io.ReadAll(io.LimitReader(res.Body, most))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHistory, err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s: %.200s", ErrHistory, res.Status, body)
	}
	var answer struct {
		Data struct {
			ResultType string
			Result     []struct {
				Stream struct{ Instance string }
				Values [][2]string // later ones are ignored
			}
		}
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHistory, err)
	}
	if answer.Data.ResultType != "streams" {
		return nil, fmt.Errorf("%w: the result is %q", ErrHistory, answer.Data.ResultType)
	}
	for _, s := range answer.Data.Result {
		for _, v := range slices.Backward(s.Values) {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrHistory, err)
			}
			stream, text := parse(v[1])
			lines = append(lines, Line{time.Unix(0, ns).UTC(), strings.TrimPrefix(s.Stream.Instance, prefix), stream, text})
		}
	}
	slices.SortStableFunc(lines, func(a, b Line) int { return a.Time.Compare(b.Time) })
	return lines, nil
}

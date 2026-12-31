package server

import (
	"net/http"
	"strconv"

	"github.com/savana-id/kontiner-cargo/internal/activity"
	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/input"
)

func (s *Server) activityRoutes() {
	s.handle("GET /v1/activity", auth.ManageTenants, s.listActivity)
	s.handle("GET /v1/tenants/{tenant}/activity", auth.ReadActivity, s.listActivity)
}

// listActivity answers for the tenant in the path, or for all without one.
func (s *Server) listActivity(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	before, err := queryInt(r, "before", 0, 1<<62)
	if err != nil {
		return err
	}
	// One more than asked for shows whether there is a next page.
	entries, err := activity.List(r.Context(), s.db, r.PathValue("tenant"), before, int(limit)+1)
	if err != nil {
		return err
	}
	out := struct {
		Activity []activity.Entry `json:"activity"`
		// Next is the value of before for the next page.
		Next int64 `json:"next,omitempty"`
	}{Activity: entries}
	if len(entries) > int(limit) {
		out.Activity = entries[:limit]
		out.Next = out.Activity[limit-1].ID
	}
	if out.Activity == nil {
		out.Activity = []activity.Entry{}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// queryInt reads a number from 1 to most from the query.
func queryInt(r *http.Request, name string, without, most int64) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return without, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 || n > most {
		return 0, input.Error(name + " must be a number from 1 to " + strconv.FormatInt(most, 10))
	}
	return n, nil
}

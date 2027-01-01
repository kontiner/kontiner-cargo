package server

import (
	"net/http"

	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/operation"
)

func (s *Server) operationRoutes() {
	s.handle("GET /v1/tenants/{tenant}/operations", auth.ReadStatus, s.listOperations)
	s.handle("GET /v1/tenants/{tenant}/operations/{operation}", auth.ReadStatus, s.getOperation)
}

func (s *Server) listOperations(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	before := r.URL.Query().Get("before")
	if before != "" && !operation.ValidID(before) {
		return input.Error("before must be the ID of an operation")
	}
	list, err := operation.List(r.Context(), s.db, r.PathValue("tenant"), before, int(limit)+1)
	if err != nil {
		return err
	}
	out := struct {
		Operations []operation.Operation `json:"operations"`
		// Next is the value of before for the next page.
		Next string `json:"next,omitempty"`
	}{Operations: list}
	if len(list) > int(limit) {
		out.Operations = list[:limit]
		out.Next = out.Operations[limit-1].ID
	}
	if out.Operations == nil {
		out.Operations = []operation.Operation{}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) getOperation(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	op, err := operation.Get(r.Context(), s.db, r.PathValue("tenant"), r.PathValue("operation"))
	return answer(w, op, err)
}

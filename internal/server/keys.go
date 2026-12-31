package server

import (
	"net/http"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/auth"
)

func (s *Server) keyRoutes() {
	s.handle("GET /v1/tenants/{tenant}/keys", auth.ManageKeys, s.listKeys)
	s.handle("POST /v1/tenants/{tenant}/keys", auth.ManageKeys, s.createKey)
	s.handle("DELETE /v1/tenants/{tenant}/keys/{key}", auth.ManageKeys, s.revokeKey)
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	keys, err := s.keys.List(r.Context(), r.PathValue("tenant"))
	if err != nil {
		return err
	}
	if keys == nil {
		keys = []auth.Key{}
	}
	writeJSON(w, http.StatusOK, map[string][]auth.Key{"keys": keys})
	return nil
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	var in struct {
		Name      string     `json:"name"`
		Role      auth.Role  `json:"role"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	if err := readJSON(w, r, &in); err != nil {
		return err
	}
	key, secret, err := s.keys.Create(r.Context(), r.PathValue("tenant"), in.Role, in.Name, in.ExpiresAt)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, struct {
		auth.Key
		Secret string `json:"secret"`
	}{key, secret})
	return nil
}

func (s *Server) revokeKey(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	if err := s.keys.Revoke(r.Context(), r.PathValue("tenant"), r.PathValue("key")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

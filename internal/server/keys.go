package server

import (
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/auth"
)

func (s *Server) keyRoutes() {
	s.handle("GET /v1/tenants/{tenant}/keys", auth.ManageKeys, s.listKeys)
	s.change("POST /v1/tenants/{tenant}/keys", auth.ManageKeys, "key.create", createKey)
	s.change("DELETE /v1/tenants/{tenant}/keys/{key}", auth.ManageKeys, "key.revoke", revokeKey)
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

func createKey(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in struct {
		Name      string     `json:"name"`
		Role      auth.Role  `json:"role"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	key, secret, err := auth.NewKeys(tx).Create(r.Context(), r.PathValue("tenant"), in.Role, in.Name, in.ExpiresAt)
	if err != nil {
		return result{}, err
	}
	return result{http.StatusCreated, struct {
		auth.Key
		Secret string `json:"secret"`
	}{key, secret}, key.ID}, nil
}

func revokeKey(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	id := r.PathValue("key")
	return result{http.StatusNoContent, nil, id}, auth.NewKeys(tx).Revoke(r.Context(), r.PathValue("tenant"), id)
}

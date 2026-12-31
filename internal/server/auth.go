package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/savana-id/kontiner-cargo/internal/auth"
)

// handler answers a request that key may make.
type handler func(w http.ResponseWriter, r *http.Request, key auth.Key) error

// handle adds a route that needs a key whose role allows the action. All
// routes under /v1 are added with it. In a path with {tenant}, the tenant
// exists and the key may act for it when h is called.
func (s *Server) handle(pattern string, action auth.Action, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		key, err := s.authorize(r, action)
		if err == nil {
			err = h(w, r, key)
		}
		if err != nil {
			s.fail(w, err)
		}
	})
}

var errForbidden = errors.New("the role of the key does not allow this")

func (s *Server) authorize(r *http.Request, action auth.Action) (auth.Key, error) {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return auth.Key{}, auth.ErrInvalidKey
	}
	key, err := s.keys.Find(r.Context(), secret)
	if err != nil {
		return auth.Key{}, err
	}
	// Before the tenant, so that a role that may not do this learns nothing
	// about which tenants exist.
	if !key.Role.May(action) {
		return auth.Key{}, errForbidden
	}
	if tenant := r.PathValue("tenant"); tenant != "" && tenant != key.Tenant {
		if key.Role != auth.Platform {
			return auth.Key{}, auth.ErrNotFound
		}
		ok, err := s.keys.TenantExists(r.Context(), tenant)
		if err != nil {
			return auth.Key{}, err
		}
		if !ok {
			return auth.Key{}, auth.ErrNotFound
		}
	}
	return key, nil
}

// fail answers with the error. What it does not know is logged, and the
// client only learns that something went wrong.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var input auth.InputError
	switch {
	case errors.Is(err, auth.ErrInvalidKey):
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, CodeUnauthorized,
			"Send a valid API key as \"Authorization: Bearer KEY\". This one is missing, unknown, expired, or revoked.")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, CodeForbidden, "The role of this API key does not allow this.")
	case errors.Is(err, auth.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, "This does not exist, or the API key has no access to it.")
	case errors.As(err, &input):
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, input.Error())
	default:
		s.log.Error("request failed", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusInternalServerError, CodeInternal, "Something went wrong on the server.")
	}
}

// readJSON reads the body into v. It refuses fields that v does not have, so
// that a typo is not ignored.
func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return auth.InputError("the body is not valid: " + err.Error())
	}
	if _, err := d.Token(); err != io.EOF {
		return auth.InputError("the body must hold one JSON object")
	}
	return nil
}

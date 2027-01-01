package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/savana-id/kontiner-cargo/internal/build"
	"github.com/savana-id/kontiner-cargo/internal/github"
	"github.com/savana-id/kontiner-cargo/internal/input"
)

var errNoRegistry = errors.New("no registry is set")

// registryRoutes are not under /v1: they are only for the workflow of a build,
// which has a token of GitHub Actions instead of a key.
func (s *Server) registryRoutes() {
	s.mux.HandleFunc("POST /github/build-variables", s.build(func(ctx context.Context, w http.ResponseWriter, _ *http.Request, b github.Build) error {
		list, err := build.Variables(ctx, s.db, s.github, b)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
		}
		return answerList(w, "variables", list, err)
	}))
	s.mux.HandleFunc("POST /github/registry-login", s.build(func(ctx context.Context, w http.ResponseWriter, _ *http.Request, b github.Build) error {
		l, err := s.registry.Login(ctx, b)
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
		}
		return answer(w, l, err)
	}))
	s.mux.HandleFunc("POST /github/registry-logout", s.build(func(ctx context.Context, w http.ResponseWriter, r *http.Request, b github.Build) error {
		var in struct {
			Username string `json:"username"`
		}
		if err := readJSON(r, &in); err != nil {
			return err
		}
		if in.Username == "" || len(in.Username) > 255 {
			return input.Error("username must be the one of the login")
		}
		if err := s.registry.Logout(ctx, b, in.Username); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
	s.mux.HandleFunc("POST /github/deploy", s.build(func(ctx context.Context, w http.ResponseWriter, r *http.Request, b github.Build) error {
		if s.cluster == nil {
			return errNoCluster
		}
		var in struct {
			Digest string `json:"digest"`
		}
		if err := readJSON(r, &in); err != nil {
			return err
		}
		out, err := build.Finish(ctx, s.db, s.github, s.registry, b, in.Digest)
		return answer(w, out, err)
	}))
}

func (s *Server) build(h func(ctx context.Context, w http.ResponseWriter, r *http.Request, b github.Build) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.registry == nil {
			s.fail(w, errNoRegistry)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
		defer cancel()
		err := s.buildOf(ctx, w, r, h)
		switch {
		case err == nil:
		case errors.Is(err, github.ErrInvalidToken):
			writeError(w, http.StatusUnauthorized, CodeUnauthorized, "Send a new token of GitHub Actions as \"Authorization: Bearer TOKEN\": "+err.Error()+".")
		case errors.Is(err, github.ErrNotLinked):
			writeError(w, http.StatusForbidden, CodeForbidden, "No application is built from this branch of the repository. Pick it in the GitHub App, link that, and connect the repository to an application.")
		default:
			s.fail(w, err)
		}
	}
}

// buildOf checks who asks. All builds of one owner on GitHub count together,
// and one that only waits must not hold what other tenants need.
func (s *Server) buildOf(ctx context.Context, w http.ResponseWriter, r *http.Request, h func(ctx context.Context, w http.ResponseWriter, r *http.Request, b github.Build) error) error {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return github.ErrInvalidToken
	}
	b, err := s.github.Verify(ctx, token, s.registry.Audience())
	if err != nil {
		return err
	}
	owner, _, _ := strings.Cut(strings.ToLower(b.Repository), "/")
	return s.limited("github.com/"+owner, r.WithContext(ctx), func(r *http.Request) error { // no tenant has such a name
		if err := readBody(w, r, maxBody, s.bodyTime); err != nil {
			return err
		}
		done, err := s.changing(r)
		if err != nil {
			return err
		}
		defer done()
		return h(ctx, w, r, b)
	})
}

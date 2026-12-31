package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/build"
	"github.com/savana-id/kontiner-cargo/internal/github"
	"github.com/savana-id/kontiner-cargo/internal/store"
)

var errNoGitHub = errors.New("no GitHub App is set")

func (s *Server) githubRoutes() {
	const (
		links         = "/v1/tenants/{tenant}/github/links"
		installations = "/v1/tenants/{tenant}/github/installations"
	)
	s.change("POST "+links, auth.ManageProjects, "github.begin", s.beginGitHub)
	s.handle("GET "+installations, auth.ReadStatus, s.listInstallations)
	s.change("POST "+installations, auth.ManageProjects, "github.link", s.linkInstallation)
	s.change("DELETE "+installations+"/{installation}", auth.ManageProjects, "github.unlink", unlinkInstallation)
	// Not under /v1: it is only for GitHub, which signs instead of having a key.
	s.mux.HandleFunc("POST /github/webhook", s.receiveGitHub)
}

func (s *Server) beginGitHub(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if s.github == nil {
		return result{}, errNoGitHub
	}
	tenant := r.PathValue("tenant")
	l, err := s.github.Begin(r.Context(), tx, tenant)
	return result{status: http.StatusCreated, body: l, target: tenant}, err
}

func (s *Server) listInstallations(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := github.List(r.Context(), s.db, r.PathValue("tenant"))
	return answerList(w, "installations", list, err)
}

func (s *Server) linkInstallation(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if s.github == nil {
		return result{}, errNoGitHub
	}
	var in struct {
		State          string `json:"state"`
		Code           string `json:"code"`
		InstallationID int64  `json:"installationId"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	i, err := s.github.Finish(ctx, tx, r.PathValue("tenant"), in.State, in.Code, in.InstallationID)
	return result{status: http.StatusCreated, body: i, target: strconv.FormatInt(i.ID, 10)}, err
}

func unlinkInstallation(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	id, err := strconv.ParseInt(r.PathValue("installation"), 10, 64)
	if err != nil {
		return result{}, store.ErrNotFound
	}
	return result{status: http.StatusNoContent, target: strconv.FormatInt(id, 10)}, github.Unlink(r.Context(), tx, r.PathValue("tenant"), id)
}

// maxWebhook is enough for an installation with thousands of repositories.
const maxWebhook = 5 << 20

func (s *Server) readWebhook(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	if err := s.hooks.take(r.Context(), s.patience); err != nil {
		return nil, err
	}
	defer s.hooks.give()
	if err := readBody(w, r, maxWebhook, min(s.bodyTime, 10*time.Second)); err != nil {
		return nil, err
	}
	return io.ReadAll(r.Body)
}

func (s *Server) receiveGitHub(w http.ResponseWriter, r *http.Request) {
	if s.github == nil {
		s.fail(w, errNoGitHub)
		return
	}
	body, err := s.readWebhook(w, r)
	if err != nil {
		s.fail(w, err)
		return
	}
	// Before anything in it is read.
	if !s.github.Signed(body, r.Header.Get("X-Hub-Signature-256")) {
		writeError(w, http.StatusUnauthorized, CodeUnauthorized, "The signature is missing or wrong.")
		return
	}
	if err := pgx.BeginFunc(r.Context(), s.db, func(tx pgx.Tx) error {
		if r.Header.Get("X-GitHub-Event") == "workflow_run" {
			return build.Receive(r.Context(), tx, body)
		}
		return github.Receive(r.Context(), tx, r.Header.Get("X-GitHub-Event"), body)
	}); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

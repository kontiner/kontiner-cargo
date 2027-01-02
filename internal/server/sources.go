package server

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/application"
	"github.com/kontiner/kontiner-cargo/internal/auth"
	"github.com/kontiner/kontiner-cargo/internal/build"
	"github.com/kontiner/kontiner-cargo/internal/github"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

func (s *Server) sourceRoutes() {
	const (
		application = "/v1/tenants/{tenant}/projects/{project}/environments/{environment}/applications/{application}"
		one         = application + "/repository"
		builds      = application + "/builds"
	)
	// The names of private repositories are for those who can connect them.
	s.handle("GET /v1/tenants/{tenant}/github/installations/{installation}/repositories", auth.ManageProjects, s.listRepositories)
	s.handle("GET "+one, auth.ReadStatus, s.getSource)
	s.handle("GET "+builds, auth.ReadStatus, s.listBuilds)
	s.change("PUT "+one, auth.ManageProjects, "application.connect", s.connectSource)
	s.change("DELETE "+one, auth.ManageProjects, "application.disconnect", s.disconnectSource)
}

func (s *Server) listRepositories(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	if s.github == nil {
		return errNoGitHub
	}
	id, err := strconv.ParseInt(r.PathValue("installation"), 10, 64)
	if err != nil {
		return store.ErrNotFound
	}
	size, err := queryInt(r, "limit", 50, 100)
	if err != nil {
		return err
	}
	page, err := queryInt(r, "page", 1, 1000)
	if err != nil {
		return err
	}
	list, more, err := s.github.Repositories(r.Context(), s.db, r.PathValue("tenant"), id, int(page), int(size))
	out := struct {
		Repositories []github.Repository `json:"repositories"`
		// Next is the value of page for the next page.
		Next int64 `json:"next,omitempty"`
	}{Repositories: list}
	if more {
		out.Next = page + 1
	}
	return answer(w, out, err)
}

func (s *Server) listBuilds(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	before, err := queryInt(r, "before", 0, 1<<62)
	if err != nil {
		return err
	}
	list, err := build.List(r.Context(), s.db, environmentOf(r), r.PathValue("application"), before, int(limit)+1)
	if err != nil {
		return err
	}
	out := struct {
		Builds []build.Build `json:"builds"`
		// Next is the value of before for the next page.
		Next string `json:"next,omitempty"`
	}{Builds: list}
	if len(list) > int(limit) {
		out.Builds = list[:limit]
		out.Next = out.Builds[limit-1].ID
	}
	return answer(w, out, nil)
}

func (s *Server) getSource(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	box, err := application.Box(r.Context(), s.db, environmentOf(r), r.PathValue("application"))
	if err != nil {
		return err
	}
	source, err := github.GetSource(r.Context(), s.db, box)
	return answer(w, source, err)
}

func (s *Server) connectSource(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	switch {
	case s.github == nil:
		return result{}, errNoGitHub
	case s.registry == nil:
		return result{}, errNoRegistry
	}
	var in struct {
		InstallationID int64  `json:"installationId"`
		Repository     string `json:"repository"`
		Branch         string `json:"branch"`
		Directory      string `json:"directory"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	name := r.PathValue("application")
	box, err := application.LockForBuilds(r.Context(), tx, environmentOf(r), name)
	if err != nil {
		return result{}, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	t := github.Target{Box: box, Tenant: r.PathValue("tenant"), Project: r.PathValue("project"), Environment: r.PathValue("environment"), Application: name}
	source, err := s.github.Connect(ctx, tx, t, s.registry.Audience(), in.InstallationID, in.Repository, in.Branch, in.Directory)
	return result{status: http.StatusOK, body: source, target: targetOf(r, name)}, err
}

func (s *Server) disconnectSource(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	name := r.PathValue("application")
	box, err := application.Lock(r.Context(), tx, environmentOf(r), name)
	if err != nil {
		return result{}, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	removed, err := s.github.Disconnect(ctx, tx, r.PathValue("tenant"), box)
	return result{status: http.StatusOK, target: targetOf(r, name), body: struct {
		Removed bool `json:"workflowRemoved"`
	}{removed}}, err
}

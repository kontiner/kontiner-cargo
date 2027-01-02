package server

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/activity"
	"github.com/kontiner/kontiner-cargo/internal/application"
	"github.com/kontiner/kontiner-cargo/internal/auth"
)

func (s *Server) databaseRoutes() {
	const (
		all = "/v1/tenants/{tenant}/projects/{project}/environments/{environment}/databases"
		one = all + "/{database}"
	)
	s.handle("GET /v1/templates", auth.ReadStatus, s.listTemplates)
	s.handle("GET /v1/application-templates", auth.ReadStatus, func(w http.ResponseWriter, _ *http.Request, _ auth.Key) error {
		return answerList(w, "templates", application.ApplicationTemplates(), nil)
	})
	s.handle("GET "+all, auth.ReadStatus, s.listDatabases)
	s.change("POST "+all, auth.ManageProjects, "database.create", s.createDatabase)
	s.handle("GET "+one, auth.ReadStatus, s.getDatabase)
	s.handle("GET "+one+"/credentials", auth.ManageProjects, s.getCredentials)
	s.change("PATCH "+one, auth.SetLimits, "database.update", s.updateDatabase)
	s.change("DELETE "+one, auth.ManageProjects, "database.delete", s.deleteDatabase)
}

func (s *Server) listTemplates(w http.ResponseWriter, _ *http.Request, _ auth.Key) error {
	return answerList(w, "templates", application.Templates(), nil)
}

func (s *Server) listDatabases(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := application.Databases(r.Context(), s.db, environmentOf(r))
	return answerList(w, "databases", list, err)
}

func (s *Server) getDatabase(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	d, err := application.GetDatabase(r.Context(), s.db, environmentOf(r), r.PathValue("database"))
	return answer(w, d, err)
}

// getCredentials shows a password, so the activity log has who asked for it.
func (s *Server) getCredentials(w http.ResponseWriter, r *http.Request, key auth.Key) error {
	user, err := userOf(r)
	if err != nil {
		return err
	}
	name := r.PathValue("database")
	list, err := application.Credentials(r.Context(), s.db, s.seal, environmentOf(r), name)
	if err != nil {
		return err
	}
	if err := activity.Record(r.Context(), s.db, activity.Entry{
		Tenant: r.PathValue("tenant"), Action: "database.credentials", Target: targetOf(r, name), User: user,
		Key:       &activity.Key{ID: key.ID, Role: key.Role, Name: key.Name},
		RequestID: w.Header().Get(requestIDHeader),
	}); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return answerList(w, "variables", list, nil)
}

func (s *Server) createDatabase(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	in := struct {
		Name        string `json:"name"`
		Template    string `json:"template"`
		Application string `json:"application"`
		Variable    string `json:"variable"`
		application.DatabaseSettings
	}{Template: application.DefaultTemplate, DatabaseSettings: application.DatabaseDefaults}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	// The application is locked meanwhile.
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	d, err := application.CreateDatabase(ctx, tx, s.cluster, s.seal, environmentOf(r), in.Name, in.Template, in.Application, in.Variable, in.DatabaseSettings)
	return result{status: http.StatusAccepted, body: d, target: targetOf(r, d.Name)}, err
}

func (s *Server) updateDatabase(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	name := r.PathValue("database")
	d, err := application.UpdateDatabase(r.Context(), tx, s.cluster, environmentOf(r), name, func(now *application.DatabaseSettings) error {
		return readJSON(r, now) // what is not in the body stays
	})
	return result{status: http.StatusAccepted, body: d, target: targetOf(r, name)}, err
}

func (s *Server) deleteDatabase(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	name := r.PathValue("database")
	op, err := application.DeleteDatabase(r.Context(), tx, environmentOf(r), name)
	return result{status: http.StatusAccepted, body: op, target: targetOf(r, name)}, err
}

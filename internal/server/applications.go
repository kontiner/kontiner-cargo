package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner/sdk"

	"github.com/kontiner/kontiner-cargo/internal/application"
	"github.com/kontiner/kontiner-cargo/internal/auth"
	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

func (s *Server) applicationRoutes() {
	const (
		all         = "/v1/tenants/{tenant}/projects/{project}/environments/{environment}/applications"
		one         = all + "/{application}"
		deployments = one + "/deployments"
	)
	s.handle("GET "+all, auth.ReadStatus, s.listApplications)
	s.change("POST "+all, auth.ManageProjects, "application.create", s.createApplication)
	s.handle("GET "+one, auth.ReadStatus, s.getApplication)
	s.change("PATCH "+one, auth.SetLimits, "application.update", s.updateApplication)
	s.change("DELETE "+one, auth.ManageProjects, "application.delete", s.deleteApplication)
	s.handle("GET "+one+"/status", auth.ReadStatus, s.getApplicationStatus)

	s.handle("GET "+one+"/rollbacks", auth.ReadStatus, s.listRollbacks)
	s.change("POST "+one+"/rollbacks", auth.Deploy, "application.rollback", s.rollback)
	s.change("PUT "+one+"/automatic-deploys", auth.Deploy, "application.automatic-deploys", setAutomaticDeploys)

	s.change("PUT "+one+"/subdomain", auth.SetLimits, "application.subdomain", changeSubdomain)
	s.change("PUT "+one+"/custom-domain", auth.SetLimits, "application.custom-domain", setCustomDomain)

	// The values of variables are for those who may change them.
	s.handle("GET "+one+"/variables", auth.EditVariables, s.listVariables)
	s.change("PATCH "+one+"/variables", auth.EditVariables, "application.variables", s.changeVariables)

	s.handle("GET "+deployments, auth.ReadStatus, s.listDeployments)
	s.change("POST "+deployments, auth.Deploy, "application.deploy", s.deploy)
	s.handle("GET "+deployments+"/{deployment}", auth.ReadStatus, s.getDeployment)
}

// errNoCluster means that the operator has not connected Kontiner.
var errNoCluster = errors.New("no Kontiner cluster is set")

// connected is for requests that need the tenant in the cluster, now or in an
// operation.
func (s *Server) connected(r *http.Request, db database.DB) error {
	if s.cluster == nil {
		return errNoCluster
	}
	return s.cluster.Check(r.Context(), db, r.PathValue("tenant"))
}

// unavailable reports whether Kontiner could not answer. What the reason is
// matters to the operator only.
func unavailable(err error) bool {
	var transport *sdk.TransportError
	var api *sdk.APIError
	return errors.Is(err, errNoCluster) || errors.As(err, &transport) || errors.As(err, &api)
}

func environmentOf(r *http.Request) application.Environment {
	return application.Environment{Tenant: r.PathValue("tenant"), Project: r.PathValue("project"), Name: r.PathValue("environment")}
}

// targetOf names the application in the path, for the activity log.
func targetOf(r *http.Request, name string) string {
	return r.PathValue("project") + "/" + r.PathValue("environment") + "/" + name
}

func (s *Server) listApplications(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := application.List(r.Context(), s.db, environmentOf(r))
	return answerList(w, "applications", list, err)
}

func (s *Server) createApplication(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	in := struct {
		Name     string `json:"name"`
		Template string `json:"template"`
		application.Settings
	}{Settings: application.Defaults}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	a, err := application.Create(r.Context(), tx, s.cluster, environmentOf(r), in.Name, in.Settings, in.Template)
	return result{status: http.StatusCreated, body: a, target: targetOf(r, a.Name)}, err
}

func (s *Server) getApplication(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	a, err := application.Get(r.Context(), s.db, environmentOf(r), r.PathValue("application"))
	return answer(w, a, err)
}

func (s *Server) updateApplication(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	name := r.PathValue("application")
	a, err := application.Update(r.Context(), tx, s.cluster, environmentOf(r), name, func(now *application.Settings) error {
		return readJSON(r, now) // what is not in the body stays
	})
	return result{status: http.StatusOK, body: a, target: targetOf(r, name)}, err
}

func (s *Server) deleteApplication(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	name := r.PathValue("application")
	box, err := application.Box(r.Context(), tx, environmentOf(r), name)
	if err != nil {
		return result{}, err
	}
	op, err := application.Delete(r.Context(), tx, environmentOf(r), name)
	if err != nil {
		return result{}, err
	}
	// The builds end too. GitHub must not keep anybody from deleting it.
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if _, err := s.github.Disconnect(ctx, tx, r.PathValue("tenant"), box); err != nil && !errors.Is(err, store.ErrNotFound) {
		return result{}, err
	}
	return result{status: http.StatusAccepted, body: op, target: targetOf(r, name)}, err
}

func (s *Server) getApplicationStatus(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	if s.cluster == nil {
		return errNoCluster
	}
	status, err := application.GetStatus(r.Context(), s.db, s.cluster, environmentOf(r), r.PathValue("application"))
	return answer(w, status, err)
}

// buildNotice is for the user, whenever a variable is for the build.
const buildNotice = "Everyone who can read the image, or the frontend that is built, can read the values of the variables for the build. " +
	"Do not put a secret there. A build gets them when it starts, so a new value needs a new build."

// variableList has the notice only if it is about something in the list.
type variableList struct {
	Variables  []application.Variable  `json:"variables"`
	Deployment *application.Deployment `json:"deployment,omitempty"`
	Notice     string                  `json:"notice,omitempty"`
}

func newVariableList(list []application.Variable, d *application.Deployment) variableList {
	out := variableList{Variables: list, Deployment: d}
	if list == nil {
		out.Variables = []application.Variable{}
	}
	if slices.ContainsFunc(list, func(v application.Variable) bool { return v.Build }) {
		out.Notice = buildNotice
	}
	return out
}

func (s *Server) listVariables(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := application.Variables(r.Context(), s.db, environmentOf(r), r.PathValue("application"))
	return answer(w, newVariableList(list, nil), err)
}

func (s *Server) changeVariables(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	var in struct {
		Set    []application.SetVariable `json:"set"`
		Remove []string                  `json:"remove"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	// The application is locked meanwhile.
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	name := r.PathValue("application")
	list, d, err := application.ChangeVariables(ctx, tx, s.cluster, environmentOf(r), name, in.Set, in.Remove)
	return result{status: http.StatusOK, target: targetOf(r, name), body: newVariableList(list, d)}, err
}

func (s *Server) deploy(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	var in struct {
		Image string `json:"image"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	if err := s.registry.MayUse(r.PathValue("tenant"), in.Image); err != nil {
		return result{}, err
	}
	name := r.PathValue("application")
	if s.registry.Has(in.Image) {
		if err := application.UsePrivateImages(r.Context(), tx, environmentOf(r), name); err != nil {
			return result{}, err
		}
	}
	d, err := application.Deploy(r.Context(), tx, environmentOf(r), name, in.Image)
	return result{status: http.StatusAccepted, body: d, target: targetOf(r, name)}, err
}

// rollbackNotice is for the user, before and after a rollback.
const rollbackNotice = "A rollback brings back the image of an earlier deployment, with the variables and settings of today. " +
	"It does not restore the content of databases or volumes. Automatic deploys stop until they are turned on again."

func (s *Server) listRollbacks(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := application.RollbackTargets(r.Context(), s.db, environmentOf(r), r.PathValue("application"))
	if list == nil {
		list = []application.Deployment{}
	}
	return answer(w, struct {
		Deployments []application.Deployment `json:"deployments"`
		Notice      string                   `json:"notice"`
	}{list, rollbackNotice}, err)
}

func (s *Server) rollback(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if err := s.connected(r, tx); err != nil {
		return result{}, err
	}
	var in struct {
		Deployment string `json:"deployment"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	if !application.ValidDeploymentID(in.Deployment) {
		return result{}, input.Error("deployment must be the ID of a deployment")
	}
	name := r.PathValue("application")
	d, err := application.Rollback(r.Context(), tx, environmentOf(r), name, in.Deployment)
	return result{status: http.StatusAccepted, target: targetOf(r, name), body: struct {
		Deployment application.Deployment `json:"deployment"`
		Notice     string                 `json:"notice"`
	}{d, rollbackNotice}}, err
}

func setAutomaticDeploys(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	if in.Enabled == nil {
		return result{}, input.Error("enabled is missing")
	}
	name := r.PathValue("application")
	a, err := application.SetAutomaticDeploys(r.Context(), tx, environmentOf(r), name, *in.Enabled)
	return result{status: http.StatusOK, body: a, target: targetOf(r, name)}, err
}

func changeSubdomain(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in struct {
		Subdomain string `json:"subdomain"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	name := r.PathValue("application")
	a, err := application.ChangeSubdomain(r.Context(), tx, environmentOf(r), name, in.Subdomain)
	return result{status: http.StatusOK, body: a, target: targetOf(r, name)}, err
}

func setCustomDomain(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in struct {
		Domain *string `json:"domain"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	if in.Domain == nil { // a typo must not remove it
		return result{}, input.Error(`domain is missing: give "" for none`)
	}
	name := r.PathValue("application")
	a, err := application.SetCustomDomain(r.Context(), tx, environmentOf(r), name, *in.Domain)
	return result{status: http.StatusOK, body: a, target: targetOf(r, name)}, err
}

func (s *Server) listDeployments(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	before := r.URL.Query().Get("before")
	if before != "" && !application.ValidDeploymentID(before) {
		return input.Error("before must be the ID of a deployment")
	}
	list, err := application.Deployments(r.Context(), s.db, environmentOf(r), r.PathValue("application"), before, int(limit)+1)
	if err != nil {
		return err
	}
	out := struct {
		Deployments []application.Deployment `json:"deployments"`
		// Next is the value of before for the next page.
		Next string `json:"next,omitempty"`
	}{Deployments: list}
	if len(list) > int(limit) {
		out.Deployments = list[:limit]
		out.Next = out.Deployments[limit-1].ID
	}
	if out.Deployments == nil {
		out.Deployments = []application.Deployment{}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) getDeployment(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	d, err := application.GetDeployment(r.Context(), s.db, environmentOf(r), r.PathValue("application"), r.PathValue("deployment"))
	return answer(w, d, err)
}

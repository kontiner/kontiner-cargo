package server

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/input"
	"github.com/savana-id/kontiner-cargo/internal/link"
	"github.com/savana-id/kontiner-cargo/internal/registry"
	"github.com/savana-id/kontiner-cargo/internal/tenant"
)

func (s *Server) tenantRoutes() {
	const (
		tenants      = "/v1/tenants"
		oneTenant    = tenants + "/{tenant}"
		projects     = oneTenant + "/projects"
		project      = projects + "/{project}"
		environments = project + "/environments"
		environment  = environments + "/{environment}"
	)
	s.handle("GET "+tenants, auth.ManageTenants, s.listTenants)
	s.change("POST "+tenants, auth.ManageTenants, "tenant.create", s.createTenant)
	s.handle("GET "+oneTenant, auth.ReadStatus, s.getTenant)
	s.change("PATCH "+oneTenant, auth.ManageTenants, "tenant.update", updateTenant)
	s.change("DELETE "+oneTenant, auth.ManageTenants, "tenant.delete", deleteTenant)
	s.handle("GET "+oneTenant+"/cluster", auth.ManageTenants, s.getConnection)
	s.change("PUT "+oneTenant+"/cluster", auth.ManageTenants, "tenant.connect", s.connectTenant)
	s.handle("GET "+oneTenant+"/quota", auth.ReadStatus, s.getQuota)
	s.change("PUT "+oneTenant+"/quota", auth.ManageTenants, "tenant.quota", s.setQuota)
	s.change("PUT "+oneTenant+"/quota/images", auth.ManageTenants, "tenant.quota.images", s.setImageQuota)
	s.handle("GET "+oneTenant+"/volumes", auth.ReadStatus, s.listVolumes)
	s.handle("GET /v1/deleted-tenants/{name}", auth.ManageTenants, s.getDeletedTenant)

	s.handle("GET "+projects, auth.ReadStatus, s.listProjects)
	s.change("POST "+projects, auth.ManageProjects, "project.create", createProject)
	s.handle("GET "+project, auth.ReadStatus, s.getProject)
	s.change("PATCH "+project, auth.ManageProjects, "project.update", updateProject)
	s.change("DELETE "+project, auth.ManageProjects, "project.delete", deleteProject)

	s.handle("GET "+environments, auth.ReadStatus, s.listEnvironments)
	s.change("POST "+environments, auth.ManageProjects, "environment.create", createEnvironment)
	s.handle("GET "+environment, auth.ReadStatus, s.getEnvironment)
	s.change("DELETE "+environment, auth.ManageProjects, "environment.delete", deleteEnvironment)
}

type named struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// readDisplayName reads the body of a PATCH. Nothing else can change: names
// are in hostnames and in the activity log.
func readDisplayName(r *http.Request) (string, error) {
	var in struct {
		DisplayName *string `json:"displayName"`
	}
	if err := readJSON(r, &in); err != nil {
		return "", err
	}
	if in.DisplayName == nil {
		return "", input.Error("displayName is missing")
	}
	return *in.DisplayName, nil
}

// answerList answers with {field: list}. An empty list is [] and not null.
func answerList[T any](w http.ResponseWriter, field string, list []T, err error) error {
	if err != nil {
		return err
	}
	if list == nil {
		list = []T{}
	}
	writeJSON(w, http.StatusOK, map[string][]T{field: list})
	return nil
}

func answer(w http.ResponseWriter, v any, err error) error {
	if err == nil {
		writeJSON(w, http.StatusOK, v)
	}
	return err
}

func (s *Server) listTenants(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	limit, err := queryInt(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	after := r.URL.Query().Get("after")
	if after != "" && !input.ValidName(after) {
		return input.Error("after must be the name of a tenant")
	}
	list, err := tenant.List(r.Context(), s.db, after, int(limit)+1)
	if err != nil {
		return err
	}
	out := struct {
		Tenants []tenant.Tenant `json:"tenants"`
		// Next is the value of after for the next page.
		Next string `json:"next,omitempty"`
	}{Tenants: list}
	if len(list) > int(limit) {
		out.Tenants = list[:limit]
		out.Next = out.Tenants[limit-1].Name
	}
	if out.Tenants == nil {
		out.Tenants = []tenant.Tenant{}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) createTenant(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in struct {
		named
		UseExisting bool         `json:"useExisting"`
		Quota       *link.Limits `json:"quota"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	if in.Quota != nil && s.cluster == nil {
		return result{}, errNoCluster
	}
	t, err := tenant.Create(r.Context(), tx, in.Name, in.DisplayName)
	if err == nil && s.cluster != nil {
		// Last, so that hardly anything can fail after it.
		_, err = s.cluster.Connect(r.Context(), tx, t.Name, in.UseExisting, in.Quota)
	}
	return result{status: http.StatusCreated, body: t, target: t.Name, tenant: t.Name}, err
}

func (s *Server) getConnection(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	if s.cluster == nil {
		return errNoCluster
	}
	c, err := s.cluster.Get(r.Context(), s.db, r.PathValue("tenant"))
	return answer(w, c, err)
}

func (s *Server) connectTenant(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if s.cluster == nil {
		return result{}, errNoCluster
	}
	var in struct {
		UseExisting bool `json:"useExisting"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	name := r.PathValue("tenant")
	c, err := s.cluster.Connect(r.Context(), tx, name, in.UseExisting, nil)
	return result{status: http.StatusOK, body: c, target: name}, err
}

func (s *Server) getQuota(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	if s.cluster == nil {
		return errNoCluster
	}
	name := r.PathValue("tenant")
	q, err := s.cluster.Quota(r.Context(), s.db, name)
	if err != nil {
		return err
	}
	return answer(w, struct {
		link.Quota
		Images *registry.Quota `json:"images,omitempty"`
	}{q, s.registry.Quota(r.Context(), name)}, nil)
}

func (s *Server) setImageQuota(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if s.registry == nil {
		return result{}, errNoRegistry
	}
	var in struct {
		LimitMiB int64 `json:"limitMiB"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	name := r.PathValue("tenant")
	q, err := s.registry.SetQuota(r.Context(), tx, name, in.LimitMiB)
	return result{status: http.StatusOK, body: q, target: name}, err
}

func (s *Server) setQuota(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	if s.cluster == nil {
		return result{}, errNoCluster
	}
	var in link.Limits
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	name := r.PathValue("tenant")
	q, err := s.cluster.SetQuota(r.Context(), tx, name, in)
	return result{status: http.StatusOK, body: q, target: name}, err
}

func (s *Server) listVolumes(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	if s.cluster == nil {
		return errNoCluster
	}
	list, err := application.Volumes(r.Context(), s.db, s.cluster, r.PathValue("tenant"))
	return answerList(w, "volumes", list, err)
}

func (s *Server) getTenant(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	t, err := tenant.Get(r.Context(), s.db, r.PathValue("tenant"))
	return answer(w, t, err)
}

func updateTenant(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	displayName, err := readDisplayName(r)
	if err != nil {
		return result{}, err
	}
	t, err := tenant.Update(r.Context(), tx, r.PathValue("tenant"), displayName)
	return result{status: http.StatusOK, body: t, target: t.Name}, err
}

func deleteTenant(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	// Not in a body: some programs send none with DELETE.
	if r.URL.Query().Get("deleteImages") != "true" {
		return result{}, input.Error("this deletes all images of the tenant too, for good; add ?deleteImages=true to confirm that")
	}
	name := r.PathValue("tenant")
	d, err := tenant.Delete(r.Context(), tx, name)
	return result{status: http.StatusAccepted, body: d, target: name}, err
}

func (s *Server) getDeletedTenant(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	d, err := tenant.GetDeleted(r.Context(), s.db, r.PathValue("name"))
	return answer(w, d, err)
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := tenant.ListProjects(r.Context(), s.db, r.PathValue("tenant"))
	return answerList(w, "projects", list, err)
}

func createProject(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in named
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	p, err := tenant.CreateProject(r.Context(), tx, r.PathValue("tenant"), in.Name, in.DisplayName)
	return result{status: http.StatusCreated, body: p, target: p.Name}, err
}

func (s *Server) getProject(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	p, err := tenant.GetProject(r.Context(), s.db, r.PathValue("tenant"), r.PathValue("project"))
	return answer(w, p, err)
}

func updateProject(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	displayName, err := readDisplayName(r)
	if err != nil {
		return result{}, err
	}
	p, err := tenant.UpdateProject(r.Context(), tx, r.PathValue("tenant"), r.PathValue("project"), displayName)
	return result{status: http.StatusOK, body: p, target: p.Name}, err
}

func deleteProject(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	name := r.PathValue("project")
	return result{status: http.StatusNoContent, target: name},
		tenant.DeleteProject(r.Context(), tx, r.PathValue("tenant"), name)
}

func (s *Server) listEnvironments(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	list, err := tenant.ListEnvironments(r.Context(), s.db, r.PathValue("tenant"), r.PathValue("project"))
	return answerList(w, "environments", list, err)
}

func createEnvironment(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return result{}, err
	}
	project := r.PathValue("project")
	e, err := tenant.CreateEnvironment(r.Context(), tx, r.PathValue("tenant"), project, in.Name)
	return result{status: http.StatusCreated, body: e, target: project + "/" + e.Name}, err
}

func (s *Server) getEnvironment(w http.ResponseWriter, r *http.Request, _ auth.Key) error {
	e, err := tenant.GetEnvironment(r.Context(), s.db, r.PathValue("tenant"), r.PathValue("project"), r.PathValue("environment"))
	return answer(w, e, err)
}

func deleteEnvironment(r *http.Request, _ auth.Key, tx pgx.Tx) (result, error) {
	project, name := r.PathValue("project"), r.PathValue("environment")
	return result{status: http.StatusNoContent, target: project + "/" + name},
		tenant.DeleteEnvironment(r.Context(), tx, r.PathValue("tenant"), project, name)
}

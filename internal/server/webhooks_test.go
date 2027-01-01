package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/operation"
)

// events takes the events that are to be sent, and compares them with the
// description.
func (a *api) events() (list []map[string]any) {
	a.Helper()
	d := describe()
	if d.err != nil {
		a.Fatal(d.err)
	}
	rows, err := a.db.Query(context.Background(), "DELETE FROM webhooks RETURNING body")
	if err != nil {
		a.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		var e map[string]any
		if err := rows.Scan(&body); err != nil {
			a.Fatal(err)
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			a.Fatal(err)
		}
		if err := d.doc.Components.Schemas["WebhookEvent"].Value.VisitJSON(e, openapi3.EnableFormatValidation()); err != nil {
			a.Errorf("%s is not as described: %v", body, err)
		}
		list = append(list, e)
	}
	if err := rows.Err(); err != nil {
		a.Fatal(err)
	}
	return list
}

func (a *api) eventually(what string, ok func() bool) {
	a.Helper()
	for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			a.Fatalf("timeout: %s", what)
		}
	}
}

func TestEvents(t *testing.T) {
	a := newAppAPI(t)
	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	w := operation.NewWorker(a.db, log, application.Handlers(a.db, log, a.s.cluster, nil))
	w.Finished, w.Poll = application.Finished, 20*time.Millisecond
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	one := func(kind string) map[string]any {
		t.Helper()
		var list []map[string]any
		a.eventually(kind, func() bool { list = a.events(); return len(list) > 0 })
		if len(list) != 1 || list[0]["type"] != kind {
			t.Fatalf("got %v, want %s", list, kind)
		}
		return list[0]["data"].(map[string]any)
	}
	deploy := func() (id, kontiner string) {
		t.Helper()
		var d struct{ ID, Operation string }
		if err := json.Unmarshal([]byte(a.want(202, "owner", "POST", deploymentsPath, `{"image":"`+image+`"}`)), &d); err != nil {
			t.Fatal(err)
		}
		a.eventually("Kontiner has it", func() bool {
			return a.db.QueryRow(ctx, "SELECT progress->>'operation' FROM operations WHERE id = $1 AND progress IS NOT NULL", d.Operation).Scan(&kontiner) == nil
		})
		return d.ID, kontiner
	}
	a.cluster.Hold()
	id, op := deploy()
	if list := a.events(); len(list) != 0 {
		t.Errorf("before it ended: %v", list)
	}
	a.cluster.Finish(op, sdk.PhaseSucceeded, "")
	if e := one(application.DeploymentSucceeded); e["deployment"] != id || e["tenant"] != "acme" || e["project"] != "shop" ||
		e["environment"] != "production" || e["application"] != "web" || e["image"] != image || e["reason"] != nil {
		t.Errorf("got %v", e)
	}
	id, op = deploy()
	a.cluster.Finish(op, sdk.PhaseFailed, "not ready")
	if e := one(application.DeploymentFailed); e["deployment"] != id || e["reason"] != "The rollout failed: not ready" {
		t.Errorf("got %v", e)
	}

	// A database makes no event, but its volume does.
	a.want(202, "owner", "POST", environmentsPath+"/production/databases", `{"name":"main","application":"web"}`)
	var box string
	if err := a.db.QueryRow(ctx, "SELECT box FROM databases").Scan(&box); err != nil {
		t.Fatal(err)
	}
	check := func(volumes ...sdk.Volume) []map[string]any {
		t.Helper()
		a.cluster.SetVolumes(volumes...)
		if err := application.CheckVolumes(ctx, a.db, a.s.cluster); err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(a.events(), func(e map[string]any) bool { return e["type"] != application.VolumeAlmostFull })
	}
	used := func(n uint64) sdk.Volume {
		return sdk.Volume{Name: box, SizeBytes: 1000, Usage: &sdk.VolumeUsage{UsedBytes: &n}}
	}
	none := func(when string, volumes ...sdk.Volume) {
		t.Helper()
		if list := check(volumes...); len(list) != 0 {
			t.Errorf("%s: %v", when, list)
		}
	}
	other := used(1000)
	other.Name = "of-the-operator"
	unlimited := used(1000)
	unlimited.SizeBytes = 0
	none("unknown usage", sdk.Volume{Name: box, SizeBytes: 1000})
	none("no limit", unlimited)
	none("84.9%", used(849), other)
	if list := check(used(850)); len(list) != 1 {
		t.Errorf("85%%: %v", list)
	} else if e := list[0]["data"].(map[string]any); e["database"] != "main" || e["tenant"] != "acme" || e["usedBytes"] != 850.0 || e["limitBytes"] != 1000.0 {
		t.Errorf("got %v", e)
	}
	none("told before", used(990))
	none("around the limit", used(840))
	none("still around the limit", used(860))
	none("there is room again", used(799))
	limit := uint64(900) // what the filesystem says counts more than the manifest
	full := used(800)
	full.Usage.LimitBytes = &limit
	if list := check(full); len(list) != 1 {
		t.Errorf("full again: %v", list)
	}

	// Another tenant has one too, and Kontiner has a problem with the first.
	if _, err := a.db.Exec(ctx, `WITH p AS (INSERT INTO projects (tenant, name) VALUES ('other', 'shop')),
			e AS (INSERT INTO environments (tenant, project, name) VALUES ('other', 'shop', 'production')),
			a AS (INSERT INTO applications (tenant, project, environment, name, box, port, health_path, replicas, cpu_millis, memory_mib, storage_mib)
				SELECT 'other', project, environment, name, 'other-app', port, health_path, replicas, cpu_millis, memory_mib, storage_mib FROM applications),
			o AS (INSERT INTO operations (id, tenant, kind, target, input) VALUES ('op_other', 'other', 'x', 'x', '{}'))
		INSERT INTO databases (box, tenant, project, environment, name, application, variable, secret, secret_size, storage_gib, memory_mib, cpu_millis, operation)
			SELECT 'other-db', 'other', project, environment, name, 'other-app', variable, 'other', secret_size, storage_gib, memory_mib, cpu_millis, 'op_other' FROM databases`); err != nil {
		t.Fatal(err)
	}
	theirs := used(900)
	theirs.Name = "other-db"
	a.all.Of("other").SetVolumes(theirs)
	a.cluster.Fail(&sdk.APIError{Status: 500, Message: "no"})
	if err := application.CheckVolumes(ctx, a.db, a.s.cluster); err == nil || !strings.Contains(err.Error(), "acme") {
		t.Errorf("got %v", err)
	}
	found := slices.ContainsFunc(a.events(), func(e map[string]any) bool {
		d, _ := e["data"].(map[string]any)
		return e["type"] == application.VolumeAlmostFull && d["tenant"] == "other"
	})
	if !found {
		t.Error("the problem of one tenant hides the volume of another")
	}
}

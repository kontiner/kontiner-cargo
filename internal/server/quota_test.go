package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/operation"
)

const quotaPath = "/v1/tenants/acme/quota"

func TestQuota(t *testing.T) {
	a := newAppAPI(t)
	if b := a.want(200, "viewer", "GET", quotaPath, ""); strings.TrimSpace(b) != `{"limits":{"cpuMillis":null,"memoryMiB":null,"storageMiB":null,"boxes":null,"instances":null},`+
		`"used":{"cpuMillis":0,"memoryMiB":0,"storageMiB":0,"boxes":0,"instances":0},"left":{"cpuMillis":null,"memoryMiB":null,"storageMiB":null,"boxes":null,"instances":null}}` {
		t.Errorf("got %s", b)
	}
	const quota = `{"cpuMillis":2000,"memoryMiB":2048,"storageMiB":30000,"boxes":2,"instances":3}`
	for _, key := range []string{"owner", "developer", "viewer"} {
		wantError(t, a.call(key, "PUT", quotaPath, quota), http.StatusForbidden, CodeForbidden)
	}
	for _, body := range []string{`{}`, strings.Replace(quota, "2000", "0", 1), strings.Replace(quota, "2000", "-1", 1), strings.Replace(quota, "2048", "9000000000000", 1),
		strings.Replace(quota, `,"instances":3`, "", 1), strings.Replace(quota, "2000", `"2"`, 1), strings.Replace(quota, "boxes", "Boxen", 1)} {
		wantError(t, a.call("platform", "PUT", quotaPath, body), http.StatusBadRequest, CodeInvalidRequest)
	}
	// What an operator set and the API does not know stays.
	if _, err := a.cluster.SetTenantQuota(t.Context(), sdk.TenantQuota{Operations: 4, Boxes: 9}); err != nil {
		t.Fatal(err)
	}
	a.want(200, "platform", "PUT", quotaPath, quota)
	if s, err := a.cluster.TenantUsage(t.Context()); err != nil || s.Quota != (sdk.TenantQuota{CPUMillis: 2000, MemBytes: 2 << 30, StorageBytes: 30000 << 20, Boxes: 2, Instances: 3, Operations: 4}) {
		t.Errorf("got %+v, %v", s, err)
	}

	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	w := operation.NewWorker(a.db, log, application.Handlers(a.db, log, a.s.cluster, nil))
	w.Poll = 20 * time.Millisecond
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	defer func() { cancel(); <-done }()
	a.want(202, "developer", "POST", deploymentsPath, `{"image":"`+image+`"}`)
	left := func(want string) {
		t.Helper()
		var q struct{ Used, Left json.RawMessage }
		for end := time.Now().Add(15 * time.Second); string(q.Left) != want; time.Sleep(20 * time.Millisecond) {
			if err := json.Unmarshal([]byte(a.want(200, "viewer", "GET", quotaPath, "")), &q); err != nil {
				t.Fatal(err)
			}
			if time.Now().After(end) {
				t.Fatalf("got %s, want %s", q.Left, want)
			}
		}
	}
	left(`{"cpuMillis":1500,"memoryMiB":1536,"storageMiB":28976,"boxes":1,"instances":2}`)

	// An owner stays within it, and a developer sets no limits.
	wantError(t, a.call("developer", "PATCH", appsPath+"/web", `{"cpuMillis":600}`), http.StatusForbidden, CodeForbidden)
	b := a.call("owner", "PATCH", appsPath+"/web", `{"cpuMillis":2001}`)
	wantError(t, b, http.StatusConflict, CodeOverQuota)
	if got := a.app().CPUMillis; got != 500 {
		t.Errorf("a change that was refused is kept: %d", got)
	}
	wantError(t, a.call("owner", "PATCH", appsPath+"/web", `{"replicas":4,"cpuMillis":100,"memoryMiB":100}`), http.StatusConflict, CodeOverQuota)
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"cpuMillis":2000}`) // all of it
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"cpuMillis":500}`)
	wantError(t, a.call("owner", "POST", appsPath, `{"name":"big","memoryMiB":1537}`), http.StatusConflict, CodeOverQuota)
	a.want(404, "owner", "GET", appsPath+"/big", "")
	a.want(201, "owner", "POST", appsPath, `{"name":"fits","memoryMiB":1536}`)
	const databases = environmentsPath + "/production/databases"
	wantError(t, a.call("owner", "POST", databases, `{"name":"main","application":"web","storageGiB":28}`), http.StatusConflict, CodeOverQuota)
	a.want(202, "owner", "POST", databases, `{"name":"main","application":"web","storageGiB":20}`)
	left(`{"cpuMillis":1000,"memoryMiB":1024,"storageMiB":7472,"boxes":0,"instances":1}`)
	wantError(t, a.call("owner", "PATCH", databases+"/main", `{"storageGiB":28}`), http.StatusConflict, CodeOverQuota)
	wantError(t, a.call("owner", "POST", appsPath, `{"name":"third"}`), http.StatusConflict, CodeOverQuota) // Boxes

	// Kontiner is needed only if the limits change.
	a.cluster.Fail(&sdk.APIError{Status: 502, Message: "away"})
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"port":3000}`)
	wantError(t, a.call("owner", "PATCH", appsPath+"/web", `{"cpuMillis":600}`), http.StatusServiceUnavailable, CodeKontinerUnavailable)
	a.cluster.Fail(nil)

	// Lower than what is used.
	a.want(200, "platform", "PUT", quotaPath, `{"cpuMillis":100,"memoryMiB":null,"storageMiB":null,"boxes":1,"instances":null}`)
	left(`{"cpuMillis":0,"memoryMiB":null,"storageMiB":null,"boxes":0,"instances":null}`)
	a.want(200, "owner", "PATCH", appsPath+"/web", `{"cpuMillis":200}`) // less is always possible
	wantError(t, a.call("owner", "PATCH", appsPath+"/web", `{"cpuMillis":501}`), http.StatusConflict, CodeOverQuota)
}

func TestQuotaOfANewTenant(t *testing.T) {
	a := newAPI(t)
	const make = "/v1/tenants"
	const quota = `"quota":{"cpuMillis":1000,"memoryMiB":1024,"storageMiB":null,"boxes":5,"instances":null}`
	a.want(201, "platform", "POST", make, `{"name":"toko",`+quota+`}`)
	if s, err := a.all.Of("toko").TenantUsage(t.Context()); err != nil || s.Quota != (sdk.TenantQuota{CPUMillis: 1000, MemBytes: 1 << 30, Boxes: 5}) {
		t.Errorf("got %+v, %v", s, err)
	}
	wantError(t, a.call("platform", "POST", make, `{"name":"warung","quota":{"boxes":0}}`), http.StatusBadRequest, CodeInvalidRequest)
	if err := a.all.CreateTenant(t.Context(), "warung", sdk.TenantQuota{Boxes: 3}); err != nil {
		t.Fatal(err)
	}
	wantError(t, a.call("platform", "POST", make, `{"name":"warung","useExisting":true,`+quota+`}`), http.StatusBadRequest, CodeInvalidRequest)
	a.want(201, "platform", "POST", make, `{"name":"warung","useExisting":true}`)
	if s, err := a.all.Of("warung").TenantUsage(t.Context()); err != nil || s.Quota != (sdk.TenantQuota{Boxes: 3}) {
		t.Errorf("the quota did not stay: %+v, %v", s, err)
	}
	a.s.cluster = nil
	wantError(t, a.call("platform", "POST", make, `{"name":"later",`+quota+`}`), http.StatusServiceUnavailable, CodeKontinerUnavailable)
	wantError(t, a.call("platform", "GET", quotaPath, ""), http.StatusServiceUnavailable, CodeKontinerUnavailable)
}

func TestVolumes(t *testing.T) {
	a := newAppAPI(t)
	const path = "/v1/tenants/acme/volumes"
	if b := a.want(200, "viewer", "GET", path, ""); strings.TrimSpace(b) != `{"volumes":[]}` {
		t.Errorf("got %s", b)
	}
	a.want(202, "owner", "POST", environmentsPath+"/production/databases", `{"name":"main","application":"web"}`)
	box := ""
	if err := a.db.QueryRow(t.Context(), "SELECT box FROM databases").Scan(&box); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{"acme", "other"} { // the second is not shown
		if _, err := a.db.Exec(t.Context(), "INSERT INTO left_volumes (volume, tenant, project, environment, database) VALUES ($1, $2, 'shop', 'production', 'old')", "left-"+tenant, tenant); err != nil {
			t.Fatal(err)
		}
	}
	bytes := func(n uint64) *uint64 { return &n }
	a.cluster.SetVolumes(sdk.Volume{Name: box, SizeBytes: 10 << 30, Usage: &sdk.VolumeUsage{UsedBytes: bytes(9<<30 + 1)}},
		sdk.Volume{Name: "left-acme", SizeBytes: 1 << 30}, sdk.Volume{Name: "left-other", SizeBytes: 1 << 30, Usage: &sdk.VolumeUsage{UsedBytes: bytes(0), LimitBytes: bytes(2 << 30)}})
	want := `{"volumes":[{"name":"` + box + `","project":"shop","environment":"production","database":"main","deleted":false,"sizeMiB":10240,"usedMiB":9217},` +
		`{"name":"left-acme","project":"shop","environment":"production","database":"old","deleted":true,"sizeMiB":1024},` +
		`{"name":"left-other","deleted":false,"sizeMiB":2048,"usedMiB":0}]}`
	if b := a.want(200, "viewer", "GET", path, ""); strings.TrimSpace(b) != want {
		t.Errorf("got %s\nwant %s", b, want)
	}
	a.want(404, "other-owner", "GET", path, "")
}

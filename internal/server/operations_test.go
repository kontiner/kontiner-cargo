package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/operation"
)

func (a *api) operation(tenant, target string) operation.Operation {
	a.Helper()
	var op operation.Operation
	if err := pgx.BeginFunc(context.Background(), a.db, func(tx pgx.Tx) (err error) {
		op, err = operation.Start(context.Background(), tx, tenant, "test", target, map[string]string{"password": "hunter2"})
		return err
	}); err != nil {
		a.Fatal(err)
	}
	return op
}

func TestReadOperations(t *testing.T) {
	a := newAPI(t)
	const path = "/v1/tenants/acme/operations"
	if b := a.want(200, "viewer", "GET", path, ""); !strings.Contains(b, "[]") {
		t.Errorf("none: %s", b)
	}
	var ids []string
	for range 5 {
		ids = append(ids, a.operation("acme", "shop").ID)
	}
	theirs := a.operation("other", "shop").ID

	b := a.want(200, "viewer", "GET", path+"/"+ids[0], "")
	if !strings.Contains(b, `"queued"`) || strings.Contains(b, "hunter2") {
		t.Errorf("got %s", b)
	}
	for _, id := range []string{theirs, "op_missing", "a%00b"} {
		wantError(t, a.call("owner", "GET", path+"/"+id, ""), http.StatusNotFound, CodeNotFound)
	}

	var got []string
	for before := ""; ; {
		var page struct {
			Operations []struct{ ID string }
			Next       string
		}
		if err := json.Unmarshal([]byte(a.want(200, "viewer", "GET", path+"?limit=2"+before, "")), &page); err != nil {
			t.Fatal(err)
		}
		for _, op := range page.Operations {
			got = append(got, op.ID)
		}
		if page.Next == "" {
			break
		}
		before = "&before=" + page.Next
	}
	slices.Reverse(got)
	if !slices.Equal(got, ids) {
		t.Errorf("got %v, want %v", got, ids)
	}
	if b := a.want(200, "owner", "GET", path+"?before="+theirs, ""); !strings.Contains(b, "[]") {
		t.Errorf("a page after an operation of another tenant: %s", b)
	}
	a.want(400, "owner", "GET", path+"?before=x", "")
}

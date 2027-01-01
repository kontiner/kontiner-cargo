package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/savana-id/kontiner-cargo/internal/activity"
	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/database/dbtest"
)

func TestPlatformKey(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.URL(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := platformKey(ctx, db, args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}

	secret := run("create", "website", "1h")
	key, err := auth.NewKeys(db).Find(ctx, secret)
	if err != nil || key.Role != auth.Platform || key.ExpiresAt == nil {
		t.Fatalf("got %+v, %v", key, err)
	}
	if list := run("list"); !strings.Contains(list, key.ID) || strings.Contains(list, secret) {
		t.Errorf("list: %s", list)
	}
	run("revoke", key.ID)
	if _, err := auth.NewKeys(db).Find(ctx, secret); err != auth.ErrInvalidKey {
		t.Errorf("after revoke: %v", err)
	}

	log, err := activity.List(ctx, db, "", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 || log[0].Action != "key.revoke" || log[1].Action != "key.create" ||
		log[1].Target != key.ID || log[1].Key != nil {
		t.Errorf("log: %+v", log)
	}
	for _, args := range [][]string{nil, {"create"}, {"create", "x", "soon"}, {"create", "x", "-1h"}, {"revoke", "key_missing"}} {
		if err := platformKey(ctx, db, args, io.Discard, io.Discard); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}

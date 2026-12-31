package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaults(t *testing.T) {
	c, err := Load(env(map[string]string{"KONTINER_CARGO_DATABASE_URL": "postgres://db/x"}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{":8080", "postgres://db/x", slog.LevelInfo, 20 * time.Second}); c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
}

func TestSettings(t *testing.T) {
	c, err := Load(env(map[string]string{
		"KONTINER_CARGO_LISTEN":       "127.0.0.1:9000",
		"KONTINER_CARGO_DATABASE_URL": "postgres://db/x",
		"KONTINER_CARGO_LOG_LEVEL":    "debug",
		"KONTINER_CARGO_STOP_TIMEOUT": "5s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{"127.0.0.1:9000", "postgres://db/x", slog.LevelDebug, 5 * time.Second}); c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
}

func TestEveryWrongSettingIsNamed(t *testing.T) {
	bad := map[string]string{
		"KONTINER_CARGO_LISTEN":       "8080",
		"KONTINER_CARGO_DATABASE_URL": "",
		"KONTINER_CARGO_LOG_LEVEL":    "loud",
		"KONTINER_CARGO_STOP_TIMEOUT": "-1s",
	}
	_, err := Load(env(bad))
	if err == nil {
		t.Fatal("no error")
	}
	for name := range bad {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error does not name %s: %v", name, err)
		}
	}
}

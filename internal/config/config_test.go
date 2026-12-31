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
	if want := (Config{Listen: ":8080", DatabaseURL: "postgres://db/x", LogLevel: slog.LevelInfo, StopTimeout: 20 * time.Second}); c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
}

func TestSettings(t *testing.T) {
	c, err := Load(env(map[string]string{
		"KONTINER_CARGO_LISTEN":         "127.0.0.1:9000",
		"KONTINER_CARGO_DATABASE_URL":   "postgres://db/x",
		"KONTINER_CARGO_LOG_LEVEL":      "debug",
		"KONTINER_CARGO_WEBHOOK_URL":    "https://example.com/hook",
		"KONTINER_CARGO_WEBHOOK_SECRET": "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw",
		"KONTINER_CARGO_KONTINER_URL":   "https://k:6443",
		"KONTINER_CARGO_KONTINER_CERTS": "/certs",
		"KONTINER_CARGO_LOKI_URL":       "http://10.0.0.5:30310",
		"KONTINER_CARGO_STOP_TIMEOUT":   "5s",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{Listen: "127.0.0.1:9000", DatabaseURL: "postgres://db/x", KontinerURL: "https://k:6443", KontinerCerts: "/certs", LokiURL: "http://10.0.0.5:30310",
		WebhookURL: "https://example.com/hook", WebhookSecret: "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", LogLevel: slog.LevelDebug, StopTimeout: 5 * time.Second}); c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
}

func TestEveryWrongSettingIsNamed(t *testing.T) {
	bad := map[string]string{
		"KONTINER_CARGO_LISTEN":         "8080",
		"KONTINER_CARGO_DATABASE_URL":   "",
		"KONTINER_CARGO_LOG_LEVEL":      "loud",
		"KONTINER_CARGO_WEBHOOK_URL":    "https://10.0.0.1/hook",
		"KONTINER_CARGO_WEBHOOK_SECRET": "",
		"KONTINER_CARGO_STOP_TIMEOUT":   "-1s",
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

func TestKontinerNeedsBothSettings(t *testing.T) {
	for _, names := range [][2]string{
		{"KONTINER_CARGO_KONTINER_URL", "KONTINER_CARGO_KONTINER_CERTS"},
		{"KONTINER_CARGO_KONTINER_CERTS", "KONTINER_CARGO_KONTINER_URL"},
	} {
		_, err := Load(env(map[string]string{"KONTINER_CARGO_DATABASE_URL": "postgres://db/x", names[0]: "x"}))
		if err == nil || !strings.HasPrefix(err.Error(), names[1]+":") {
			t.Errorf("only %s: got %v", names[0], err)
		}
	}
}

func TestGitHubNeedsAllSettings(t *testing.T) {
	all := map[string]string{"KONTINER_CARGO_GITHUB_APP": "cargo", "KONTINER_CARGO_GITHUB_CLIENT_ID": "id", "KONTINER_CARGO_GITHUB_CLIENT_SECRET": "hunter2",
		"KONTINER_CARGO_GITHUB_PRIVATE_KEY_FILE": "/key.pem", "KONTINER_CARGO_GITHUB_WEBHOOK_SECRET": "0123456789abcdefghij"}
	load := func(without, short string) error {
		_, err := Load(func(name string) string {
			switch name {
			case "KONTINER_CARGO_DATABASE_URL":
				return "postgres://db/x"
			case without:
				return ""
			case short:
				return "hunter2"
			}
			return all[name]
		})
		return err
	}
	if err := load("", ""); err != nil {
		t.Error(err)
	}
	for name := range all {
		if err := load(name, ""); err == nil || !strings.HasPrefix(err.Error(), name+":") {
			t.Errorf("without %s: %v", name, err)
		}
	}
	if err := load("", "KONTINER_CARGO_GITHUB_WEBHOOK_SECRET"); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a short secret: %v", err)
	}
}

func TestWrongLokiURL(t *testing.T) {
	for _, v := range []string{"10.0.0.5:30310", "ftp://loki", "http://", "http://user:hunter2@loki", "http://loki?hunter2", ":hunter2"} {
		_, err := Load(func(name string) string {
			return map[string]string{"KONTINER_CARGO_DATABASE_URL": "postgres://db/x", "KONTINER_CARGO_LOKI_URL": v}[name]
		})
		if err == nil || !strings.Contains(err.Error(), "KONTINER_CARGO_LOKI_URL") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", v, err)
		}
	}
}

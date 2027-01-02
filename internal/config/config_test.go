package config

import (
	"log/slog"
	"os"
	"path/filepath"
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
	if want := (Config{Listen: ":8080", DatabaseURL: "postgres://db/x", ActivityDays: 90, LogLevel: slog.LevelInfo, StopTimeout: 20 * time.Second}); c != want {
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
		"KONTINER_CARGO_APPS_DOMAIN":    "apps.example.com",
		"KONTINER_CARGO_STOP_TIMEOUT":   "5s",
		"KONTINER_CARGO_ACTIVITY_DAYS":  "30",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{Listen: "127.0.0.1:9000", DatabaseURL: "postgres://db/x", KontinerURL: "https://k:6443", KontinerCerts: "/certs", AppsDomain: "apps.example.com", LokiURL: "http://10.0.0.5:30310",
		WebhookURL: "https://example.com/hook", WebhookSecret: "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", ActivityDays: 30, LogLevel: slog.LevelDebug, StopTimeout: 5 * time.Second}); c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
}

func TestEveryWrongSettingIsNamed(t *testing.T) {
	bad := map[string]string{
		"KONTINER_CARGO_ENCRYPTION_KEY": "short",
		"KONTINER_CARGO_LISTEN":         "8080",
		"KONTINER_CARGO_DATABASE_URL":   "",
		"KONTINER_CARGO_LOG_LEVEL":      "loud",
		"KONTINER_CARGO_WEBHOOK_URL":    "https://10.0.0.1/hook",
		"KONTINER_CARGO_WEBHOOK_SECRET": "",
		"KONTINER_CARGO_APPS_DOMAIN":    "*.example.com",
		"KONTINER_CARGO_STOP_TIMEOUT":   "-1s",
		"KONTINER_CARGO_ACTIVITY_DAYS":  "0",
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

func TestHarborNeedsAllSettings(t *testing.T) {
	all := map[string]string{"KONTINER_CARGO_URL": "https://cargo.example.com", "KONTINER_CARGO_HARBOR_URL": "https://registry.example.com",
		"KONTINER_CARGO_HARBOR_USER": "robot$cargo", "KONTINER_CARGO_HARBOR_PASSWORD": "hunter2"}
	app := map[string]string{"KONTINER_CARGO_DATABASE_URL": "postgres://db/x", "KONTINER_CARGO_GITHUB_APP": "cargo", "KONTINER_CARGO_GITHUB_CLIENT_ID": "id",
		"KONTINER_CARGO_GITHUB_CLIENT_SECRET": "x", "KONTINER_CARGO_GITHUB_PRIVATE_KEY_FILE": "/key.pem", "KONTINER_CARGO_GITHUB_WEBHOOK_SECRET": "0123456789abcdefghij"}
	load := func(change map[string]string) error {
		_, err := Load(func(name string) string {
			for _, m := range []map[string]string{change, all, app} {
				if v, ok := m[name]; ok {
					return v
				}
			}
			return ""
		})
		return err
	}
	if err := load(nil); err != nil {
		t.Error(err)
	}
	for name := range all {
		if err := load(map[string]string{name: ""}); err == nil || !strings.HasPrefix(err.Error(), name+":") {
			t.Errorf("without %s: %v", name, err)
		}
	}
	if err := load(map[string]string{"KONTINER_CARGO_HARBOR_URL": "http://hunter2"}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a wrong address: %v", err)
	}
	none := map[string]string{}
	for name := range app {
		if strings.Contains(name, "GITHUB") {
			none[name] = ""
		}
	}
	if err := load(none); err == nil || !strings.HasPrefix(err.Error(), "KONTINER_CARGO_GITHUB_APP:") {
		t.Errorf("without a GitHub App: %v", err)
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

func TestSettingsInFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(m map[string]string) (Config, error) {
		m["KONTINER_CARGO_SETTINGS"] = dir
		return Load(env(m))
	}
	write("KONTINER_CARGO_DATABASE_URL", "postgres://db/x\n")
	write("KONTINER_CARGO_LOG_LEVEL", "debug\r\n")
	write("github.pem", "a key") // only a file
	c, err := load(map[string]string{"KONTINER_CARGO_LISTEN": ":9000"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{Listen: ":9000", DatabaseURL: "postgres://db/x", ActivityDays: 90, LogLevel: slog.LevelDebug, StopTimeout: 20 * time.Second}); c != want {
		t.Errorf("got %+v, want %+v", c, want)
	}
	if _, err := load(map[string]string{"KONTINER_CARGO_LOG_LEVEL": "warn"}); err == nil || !strings.HasPrefix(err.Error(), "KONTINER_CARGO_LOG_LEVEL:") {
		t.Errorf("set twice: %v", err)
	}
	write("KONTINER_CARGO_HARBOR_PASWORD", "hunter2")
	if _, err := load(map[string]string{}); err == nil || !strings.HasPrefix(err.Error(), "KONTINER_CARGO_HARBOR_PASWORD:") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a wrong name: %v", err)
	}
	dir = filepath.Join(dir, "missing")
	if _, err := load(map[string]string{"KONTINER_CARGO_DATABASE_URL": "postgres://db/x"}); err == nil || !strings.HasPrefix(err.Error(), "KONTINER_CARGO_SETTINGS:") {
		t.Errorf("no directory: %v", err)
	}
}

func TestActivityDays(t *testing.T) {
	for v, want := range map[string]int{"": 90, "1": 1, "3650": 3650, "forever": 0, "0": -1, "-5": -1, "3651": -1, "90d": -1, "never": -1} {
		c, err := Load(env(map[string]string{"KONTINER_CARGO_DATABASE_URL": "postgres://db/x", "KONTINER_CARGO_ACTIVITY_DAYS": v}))
		if (err != nil) != (want < 0) || err == nil && c.ActivityDays != want {
			t.Errorf("%q: got %d, %v", v, c.ActivityDays, err)
		}
	}
}

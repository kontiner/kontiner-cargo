package application

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"go.yaml.in/yaml/v3"
)

// TestPostgresInAContainer runs what the manifest says in a container that has
// no more rights than one of Kontiner. It needs Docker, so only
// scripts/contract.sh runs it.
func TestPostgresInAContainer(t *testing.T) {
	if os.Getenv("KONTINER_CARGO_TEST_DOCKER") == "" {
		t.Skip("KONTINER_CARGO_TEST_DOCKER is not set")
	}
	ctx := context.Background()
	manifest, err := databaseManifest(Environment{"acme", "shop", "production"}, templates[0], "cargo-x", "cargo-web", DatabaseDefaults)
	if err != nil {
		t.Fatal(err)
	}
	var w databaseWorkload
	for d := yaml.NewDecoder(strings.NewReader(manifest)); w.Image == ""; {
		var doc struct {
			Kind string
			Spec yaml.Node
		}
		if err := d.Decode(&doc); err != nil {
			t.Fatal(err)
		}
		if doc.Kind == "Workload" {
			if err := doc.Spec.Decode(&w); err != nil {
				t.Fatal(err)
			}
		}
	}

	docker := func(args ...string) string {
		t.Helper()
		// Apart from the output: there it says that it downloads the image.
		var stderr strings.Builder
		cmd := exec.Command("docker", args...)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s%s", args, err, out, &stderr)
		}
		return strings.TrimSpace(string(out))
	}
	logs := func(id string) string { // PostgreSQL writes them to stderr
		t.Helper()
		out, err := exec.Command("docker", "logs", id).CombinedOutput()
		if err != nil {
			t.Fatalf("docker logs: %v\n%s", err, out)
		}
		return string(out)
	}
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(dir, filepath.Base(name))
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	volume := docker("volume", "create")
	args := []string{"run", "-d", "--user", w.User, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--memory", "512m",
		"--pids-limit", "512", "--stop-signal", "SIGTERM", "--stop-timeout", "30", "-p", "127.0.0.1::5432", "-p", "127.0.0.1::8081",
		// As in Kontiner, no name can be looked up, not even localhost.
		"--dns", "127.0.0.1", "-v", write("hosts", "") + ":/etc/hosts:ro",
		"-v", volume + ":" + w.Volumes[0].MountPath, "-v", write("password", "abc123") + ":" + w.Secrets[0].MountPath + "/password:ro"}
	for _, f := range w.Files {
		args = append(args, "-v", write(f.Path, f.Content)+":"+f.Path+":ro")
	}
	args = append(append(append(args, "--entrypoint", w.Command[0], w.Image), w.Command[1:]...), w.Args...)

	run := func() (id string, connect func(password string) (*pgx.Conn, error)) {
		t.Helper()
		id = docker(args...)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
		port := func(p string) string { return strings.Split(docker("port", id, p), "\n")[0] }
		ready := "http://" + port("8081") + w.Readiness.Path
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if res, err := http.Get(ready); err == nil {
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(end) {
				t.Fatalf("not ready:\n%s", logs(id))
			}
		}
		address := port("5432")
		return id, func(password string) (*pgx.Conn, error) {
			return pgx.Connect(ctx, "postgresql://app:"+password+"@"+address+"/app?sslmode=disable")
		}
	}
	t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", volume).Run() })

	id, connect := run()
	if c, err := connect("wrong"); err == nil {
		_ = c.Close(ctx)
		t.Error("takes any password")
	}
	// As soon as it is ready it takes connections.
	c, err := connect("abc123")
	if err != nil {
		t.Fatal(err)
	}
	var super bool
	if err := c.QueryRow(ctx, "SELECT rolsuper OR rolcreaterole OR rolcreatedb FROM pg_roles WHERE rolname = current_user").Scan(&super); err != nil || super {
		t.Errorf("too many rights: %v, %v", super, err)
	}
	if _, err := c.Exec(ctx, "CREATE EXTENSION pgcrypto; CREATE TABLE t AS SELECT 1 AS n"); err != nil {
		t.Error(err)
	}
	// c stays open: the stop must not wait for it.
	start := time.Now()
	docker("stop", id)
	if took, code := time.Since(start), docker("inspect", "-f", "{{.State.ExitCode}}", id); took > 15*time.Second || code != "0" {
		t.Errorf("stopped after %s with exit code %s", took, code)
	}
	if log := logs(id); !strings.Contains(log, "database system is shut down") || strings.Contains(log, "abc123") {
		t.Errorf("log:\n%s", log)
	}

	id, connect = run() // a new container with the old volume
	if c, err = connect("abc123"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	n := 0
	if err := c.QueryRow(ctx, "SELECT n FROM t").Scan(&n); err != nil || n != 1 {
		t.Errorf("the data is gone: %v", err)
	}
	if log := logs(id); strings.Contains(log, "not properly shut down") {
		t.Errorf("log:\n%s", log)
	}
}

package application

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/operation"
)

func TestTemplates(t *testing.T) {
	seen := map[string]bool{}
	for _, x := range Templates() {
		if seen[x.ID] || x.Name == "" || x.Description == "" || x.Version == "" || !regexp.MustCompile(`^[A-Z_]+$`).MatchString(x.Variable) {
			t.Errorf("%+v", x)
		}
		seen[x.ID] = true
		if !regexp.MustCompile(`^docker\.io/library/[a-z]+:` + regexp.QuoteMeta(x.Version) + `(-alpine)?@sha256:[0-9a-f]{64}$`).MatchString(x.image) {
			t.Errorf("%s: image %s", x.ID, x.image)
		}
		if got := x.connection("cargo-x", "secret"); !strings.Contains(got, ":secret@"+x.ID+".cargo-x.kontiner.internal:") {
			t.Errorf("%s: %s", x.ID, got)
		}
		names := map[string]bool{}
		for _, c := range x.credentials("cargo-x", x.Variable, "secret") {
			if names[c.Name] || !variableRE.MatchString(c.Name) || c.Value == nil || *c.Value == "" {
				t.Errorf("%s: %+v", x.ID, c)
			}
			names[c.Name] = true
		}
		for _, end := range []string{"_URL", "_HOST", "_PORT", "_USER", "_PASSWORD"} {
			if !names[x.prefix+end] {
				t.Errorf("%s: no %s", x.ID, x.prefix+end)
			}
		}
		s := DatabaseDefaults
		s.MemoryMiB = x.MinMemoryMiB - 1
		if x.fits(s) == nil {
			t.Errorf("%s runs with too little memory", x.ID)
		}
	}
}

// Another template than the default, which is stopped and goes on.
func TestInstallTemplate(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	install := func(name, template, variable string) (d Database, err error) {
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			d, err = CreateDatabase(ctx, tx, f.all, testKey, f.env, name, template, "web", variable, DatabaseDefaults)
			return err
		})
		return d, err
	}
	done := func() (d Database) {
		t.Helper()
		f.eventually("the operation ends", func() bool {
			var err error
			d, err = GetDatabase(ctx, f.db, f.env, "cache")
			return err == nil && d.State == operation.Succeeded
		})
		return d
	}
	for _, x := range []string{"", "oracle", "../postgres"} {
		if _, err := install("cache", x, ""); err == nil {
			t.Errorf("%q is installed", x)
		}
	}
	if _, err := install("cache", "mongodb", ""); err == nil {
		t.Error("MongoDB has too little memory")
	}
	if d, err := install("cache", "redis", ""); err != nil || d.Template != "redis" || d.Variable != "REDIS_URL" {
		t.Fatalf("got %+v, %v", d, err)
	}
	if d := done(); !d.Connected || d.Stopped {
		t.Errorf("got %+v", d)
	}
	for _, stopped := range []bool{true, false} {
		f.do(func(tx pgx.Tx) error {
			_, err := UpdateDatabase(ctx, tx, f.all, f.env, "cache", func(s *DatabaseSettings) error { s.Stopped = stopped; return nil })
			return err
		})
		d := done()
		want := "replicas: 1\n"
		if stopped {
			want = "replicas: 0\n"
		}
		if m := f.fake.Manifest(d.box); d.Stopped != stopped || d.Template != "redis" || !strings.Contains(m, want) || !strings.Contains(m, "redis:8") {
			t.Errorf("stopped %t: %+v\n%s", stopped, d, m)
		}
	}
}

// TestTemplatesInAContainer runs the templates other than PostgreSQL in
// containers that have no more rights than those of Kontiner. It needs Docker,
// so only scripts/contract.sh runs it.
func TestTemplatesInAContainer(t *testing.T) {
	if os.Getenv("KONTINER_CARGO_TEST_DOCKER") == "" {
		t.Skip("KONTINER_CARGO_TEST_DOCKER is not set")
	}
	const password = "abc123xyz"
	// Each writes and reads as the application would, with this password.
	type client struct{ write, read, admin, want string }
	clients := map[string]client{
		"mariadb": {
			write: `mariadb -h 127.0.0.1 -uapp -p"$P" app -e "CREATE TABLE t (n int); INSERT INTO t VALUES (42)"`,
			read:  `mariadb -h 127.0.0.1 -uapp -p"$P" app -Ne "SELECT n FROM t"`,
			admin: `mariadb -h 127.0.0.1 -uapp -p"$P" -e "CREATE DATABASE other"`,
			want:  "42",
		},
		"redis": {
			write: `REDISCLI_AUTH="$P" redis-cli -e set n 42`,
			read:  `REDISCLI_AUTH="$P" redis-cli -e get n`,
			want:  "42",
		},
		"mongodb": {
			write: `HOME=/tmp mongosh --quiet "mongodb://app:$P@127.0.0.1/app" --eval 'db.t.insertOne({n: 42}).acknowledged || quit(1)'`,
			read:  `HOME=/tmp mongosh --quiet "mongodb://app:$P@127.0.0.1/app" --eval 'print(db.t.findOne().n)'`,
			admin: `HOME=/tmp mongosh --quiet "mongodb://app:$P@127.0.0.1/app" --eval 'db.getSiblingDB("other").t.insertOne({})'`,
			want:  "42",
		},
	}
	for _, x := range Templates() {
		c, ok := clients[x.ID]
		if x.ID == DefaultTemplate {
			continue // TestPostgresInAContainer
		}
		if !ok {
			t.Errorf("%s has no test", x.ID)
			continue
		}
		t.Run(x.ID, func(t *testing.T) {
			t.Parallel()
			docker := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("docker", args...).Output()
				if err != nil {
					t.Fatalf("docker %v: %v", args, err)
				}
				return strings.TrimSpace(string(out))
			}
			dir := t.TempDir()
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			write := func(name, content string) string {
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
				return path
			}
			s := DatabaseDefaults
			s.MemoryMiB = max(512, x.MinMemoryMiB)
			memory := s.MemoryMiB * mib
			files, err := x.scripts()
			if err != nil {
				t.Fatal(err)
			}
			volume := docker("volume", "create")
			t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", volume).Run() })
			args := []string{"run", "-d", "--user", x.user, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--memory", strconv.Itoa(memory), "--memory-swap", strconv.Itoa(memory),
				"--pids-limit", "512", "--stop-signal", "SIGTERM", "--stop-timeout", "30", "-p", "127.0.0.1::8081",
				// As in Kontiner, no name can be looked up, not even localhost.
				"--dns", "127.0.0.1", "-v", write("hosts", "") + ":/etc/hosts:ro",
				"-v", volume + ":" + x.data, "-v", write("password", password) + ":/run/secrets/credentials/password:ro"}
			for _, f := range files {
				args = append(args, "-v", write(filepath.Base(f.Path), f.Content)+":"+f.Path+":ro")
			}
			args = append(append(args, "--entrypoint", "sh", x.image, scripts+"start.sh"), x.args(s)...)
			start := func() (id string) {
				t.Helper()
				id = docker(args...)
				t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
				ready := "http://" + strings.Split(docker("port", id, "8081"), "\n")[0]
				for end := time.Now().Add(40 * time.Second); ; time.Sleep(100 * time.Millisecond) {
					if res, err := http.Get(ready); err == nil {
						_ = res.Body.Close()
						if res.StatusCode == http.StatusOK {
							return id
						}
					}
					if time.Now().After(end) {
						out, _ := exec.Command("docker", "logs", id).CombinedOutput()
						t.Fatalf("not ready:\n%s", out)
					}
				}
			}
			run := func(id, p, script string) (string, error) {
				out, err := exec.Command("docker", "exec", "-e", "P="+p, id, "sh", "-c", script).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}

			id := start()
			if out, err := run(id, "wrong", c.write); err == nil {
				t.Errorf("takes any password: %s", out)
			}
			if out, err := run(id, password, c.write); err != nil { // as soon as it is ready
				t.Errorf("write: %v\n%s", err, out)
			}
			if c.admin != "" {
				if out, err := run(id, password, c.admin); err == nil {
					t.Errorf("too many rights: %s", out)
				}
			}
			if out := docker("top", id, "-eo", "pid,args"); strings.Contains(out, password) {
				t.Errorf("the password is in the list of processes:\n%s", out)
			}
			docker("stop", id)
			if code := docker("inspect", "-f", "{{.State.ExitCode}}", id); code != "0" {
				t.Errorf("exit code %s", code)
			}
			if out, err := exec.Command("docker", "logs", id).CombinedOutput(); err != nil || strings.Contains(string(out), password) {
				t.Errorf("log: %v\n%s", err, out)
			}
			id = start() // a new container with the old volume
			if out, err := run(id, password, c.read); err != nil || !strings.HasSuffix(out, c.want) {
				t.Errorf("the data is gone: %v\n%s", err, out)
			}
		})
	}
}

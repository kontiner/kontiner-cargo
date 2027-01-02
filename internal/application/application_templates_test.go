package application

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

func TestApplicationTemplates(t *testing.T) {
	seen := map[string]bool{}
	for _, x := range ApplicationTemplates() {
		if seen[x.ID] || !input.ValidName(x.ID) || x.Name == "" || x.Description == "" || x.Version == "" || x.user == "" || x.data == "" || !imageRE.MatchString(x.image) {
			t.Errorf("%+v", x)
		}
		seen[x.ID] = true
		s := Defaults
		s.MemoryMiB, s.Port, s.HealthPath, s.VolumeGiB = x.MinMemoryMiB, x.port, x.path, 5
		if err := errors.Join(s.check(), x.fits(s)); err != nil {
			t.Errorf("%s: %v", x.ID, err)
		}
	}
}

func TestInstallApplication(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	create := func(name string, s Settings, template string) (a Application, err error) {
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			a, err = Create(ctx, tx, f.all, f.env, name, s, template)
			return err
		})
		return a, err
	}
	two, small, three, huge := Defaults, Defaults, Defaults, Defaults
	two.Replicas, small.MemoryMiB, three.VolumeGiB, huge.VolumeGiB = 2, 256, 3, 1001
	for what, x := range map[string]struct {
		s        Settings
		template string
	}{
		"unknown":           {Defaults, "nothing"},
		"database":          {Defaults, "redis"},
		"volume alone":      {three, ""},
		"volume too big":    {huge, "uptime-kuma"},
		"two replicas":      {two, "uptime-kuma"},
		"too little memory": {small, "uptime-kuma"},
	} {
		if _, err := create("watch", x.s, x.template); !errors.As(err, new(input.Error)) {
			t.Errorf("%s: %v", what, err)
		}
	}
	a, err := create("watch", three, "uptime-kuma")
	if err != nil || a.Port != 3001 || a.Template != "uptime-kuma" || a.VolumeGiB != 3 || a.need().StorageMiB != 1024+3*1024 {
		t.Fatalf("%+v, %v", a, err)
	}
	deploy := func(image string) (d Deployment, err error) {
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error { d, err = Deploy(ctx, tx, f.env, "watch", image); return err })
		return d, err
	}
	finished := func(d Deployment) {
		t.Helper()
		f.eventually("deployed", func() bool {
			now, err := GetDeployment(ctx, f.db, f.env, "watch", d.ID)
			return err == nil && now.State == operation.Succeeded
		})
	}
	if _, err := deploy(image("a")); !errors.Is(err, errFixedImage) {
		t.Errorf("another image: %v", err)
	}
	f.do(func(tx pgx.Tx) error {
		if _, err := LockForBuilds(ctx, tx, f.env, "watch"); !errors.Is(err, errFixedImage) {
			t.Errorf("a repository: %v", err)
		}
		_, err := LockForBuilds(ctx, tx, f.env, "web")
		return err
	})
	d, err := deploy("")
	if err != nil {
		t.Fatal(err)
	}
	finished(d)
	m := f.fake.Manifest(a.box)
	for _, want := range []string{"louislam/uptime-kuma:", "user: node\n", "mountPath: /app/data\n", "size: 3Gi\n", "name: UPTIME_KUMA_DB_TYPE\n", "value: \"3001\"\n"} {
		if !strings.Contains(m, want) {
			t.Errorf("no %q in\n%s", want, m)
		}
	}

	// The settings that the template decides stay, and others can change.
	update := func(change func(*Settings)) error {
		return pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			_, err := Update(ctx, tx, f.all, f.env, "watch", func(s *Settings) error { change(s); return nil })
			return err
		})
	}
	for _, change := range []func(*Settings){
		func(s *Settings) { s.Replicas = 2 }, func(s *Settings) { s.Port = 8080 }, func(s *Settings) { s.HealthPath = "/x" }, func(s *Settings) { s.MemoryMiB = 128 },
		func(s *Settings) { s.VolumePath = "/data" }, func(s *Settings) { s.VolumeGiB = 2 }, func(s *Settings) { s.VolumeGiB = 1001 },
	} {
		if err := update(change); !errors.As(err, new(input.Error)) {
			t.Errorf("got %v", err)
		}
	}
	if err := update(func(s *Settings) { s.MemoryMiB, s.VolumeGiB = 1024, 7 }); err != nil {
		t.Fatal(err)
	}
	if a, err := Get(ctx, f.db, f.env, "watch"); err != nil || a.VolumeGiB != 7 || a.need().StorageMiB != 1024+7*1024 {
		t.Errorf("%+v, %v", a, err)
	}
	f.do(func(tx pgx.Tx) error {
		if _, err := Update(ctx, tx, f.all, f.env, "web", func(s *Settings) error { s.VolumeGiB = 5; return nil }); !errors.As(err, new(input.Error)) {
			t.Errorf("a volume without a path: %v", err)
		}
		return nil
	})
	if d, err = deploy(""); err != nil {
		t.Fatal(err)
	}
	finished(d)
	if m := f.fake.Manifest(a.box); !strings.Contains(m, "memory: 1024Mi") || !strings.Contains(m, "size: 7Gi\n") || !strings.Contains(m, "louislam/uptime-kuma:") {
		t.Errorf("manifest:\n%s", m)
	}

	// Its volume stays, and is known.
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "watch"); return err })
	f.eventually("it is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "watch")
		return errors.Is(err, store.ErrNotFound)
	})
	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	f.eventually("the other is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "web")
		return errors.Is(err, store.ErrNotFound)
	})
	var volume, name string
	if err := f.db.QueryRow(ctx, "SELECT volume, database FROM left_volumes WHERE application").Scan(&volume, &name); err != nil || volume != a.box || name != "watch" {
		t.Errorf("%s of %s, %v", volume, name, err)
	}
	n := 0
	if err := f.db.QueryRow(ctx, "SELECT count(*) FROM left_volumes").Scan(&n); err != nil || n != 1 {
		t.Errorf("%d volumes, %v", n, err) // the other has none
	}
}

// TestApplicationTemplatesInAContainer runs each with no more rights than in
// Kontiner, and again with the same data. It needs Docker.
func TestApplicationTemplatesInAContainer(t *testing.T) {
	if os.Getenv("KONTINER_CARGO_TEST_DOCKER") == "" {
		t.Skip("KONTINER_CARGO_TEST_DOCKER is not set")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, x := range applicationTemplates {
		t.Run(x.ID, func(t *testing.T) {
			hosts := filepath.Join(t.TempDir(), "hosts")
			if err := os.WriteFile(hosts, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			volume := docker("volume", "create")
			t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", "-f", volume).Run() })
			docker("run", "--rm", "--user", "0", "--entrypoint", "chown", "-v", volume+":/v", x.image, x.user, "/v")
			for range 2 {
				port := strconv.Itoa(x.port)
				args := []string{"run", "-d", "--user", x.user, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--dns", "127.0.0.1",
					"-v", hosts + ":/etc/hosts:ro", "--memory", strconv.Itoa(x.MinMemoryMiB) + "m", "--pids-limit", "512",
					"-v", volume + ":" + x.data, "-p", "127.0.0.1::" + port, "-e", "PORT=" + port}
				for _, v := range x.env {
					args = append(args, "-e", v.Name+"="+v.Value)
				}
				id := docker(append(args, x.image)...)
				t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
				url := "http://" + docker("port", id, port) + x.path
				client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
				ready := false
				for end := time.Now().Add(time.Minute); !ready && time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
					if r, err := client.Get(url); err == nil {
						_ = r.Body.Close()
						ready = r.StatusCode >= 200 && r.StatusCode < 400
					}
				}
				if !ready {
					t.Fatalf("not ready:\n%s", docker("logs", id))
				}
				docker("stop", "-t", "10", id)
			}
		})
	}
}

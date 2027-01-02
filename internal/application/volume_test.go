package application

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

func TestCheckVolume(t *testing.T) {
	with := func(gib int, path string, replicas int) Settings {
		s := Defaults
		s.VolumeGiB, s.VolumePath, s.Replicas = gib, path, replicas
		return s
	}
	for _, s := range []Settings{with(0, "", 2), with(5, "/data", 1), with(1000, "/app/public/uploads", 1), with(5, "/var/www/my-files_2.d", 1),
		with(5, "/usr/src/app/data", 1), with(5, "/usr/share/nginx/html/files", 1)} {
		if err := s.checkVolume(); err != nil {
			t.Errorf("%d %s: %v", s.VolumeGiB, s.VolumePath, err)
		}
	}
	for _, s := range []Settings{with(5, "", 1), with(0, "/data", 1), with(5, "/data", 2), with(-1, "/data", 1), with(1001, "/data", 1),
		with(5, "/", 1), with(5, "data", 1), with(5, "/data/", 1), with(5, "//data", 1), with(5, "/app/../etc", 1), with(5, "/./data", 1), with(5, "/a b", 1),
		with(5, "/a\nb", 1), with(5, "/etc", 1), with(5, "/usr", 1), with(5, "/usr/src", 1), with(5, "/usr/local/bin", 1), with(5, "/proc/1", 1), with(5, "/run/secrets", 1), with(5, "/"+strings.Repeat("a", 200), 1)} {
		if err := s.checkVolume(); !errors.As(err, new(input.Error)) {
			t.Errorf("%d %q %d: %v", s.VolumeGiB, s.VolumePath, s.Replicas, err)
		}
	}
}

func TestVolumeOfAnApplication(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	update := func(change func(*Settings)) (a Application, err error) {
		err = pgx.BeginFunc(ctx, f.db, func(tx pgx.Tx) error {
			a, err = Update(ctx, tx, f.all, f.env, "web", func(s *Settings) error { change(s); return nil })
			return err
		})
		return a, err
	}
	manifest := func() string {
		t.Helper()
		var d Deployment
		f.do(func(tx pgx.Tx) (err error) { d, err = Deploy(ctx, tx, f.env, "web", image("a")); return err })
		f.eventually("deployed", func() bool {
			now, err := GetDeployment(ctx, f.db, f.env, "web", d.ID)
			return err == nil && now.State == operation.Succeeded
		})
		box, err := Box(ctx, f.db, f.env, "web")
		if err != nil {
			t.Fatal(err)
		}
		return f.fake.Manifest(box)
	}
	if m := manifest(); strings.Contains(m, "Volume") || strings.Contains(m, "volumes:") {
		t.Errorf("a volume that nobody asked for:\n%s", m)
	}
	a, err := update(func(s *Settings) { s.Replicas, s.VolumeGiB, s.VolumePath = 1, 5, "/app/data" })
	if err != nil || a.VolumeGiB != 5 || a.VolumePath != "/app/data" || a.need().StorageMiB != int64(a.StorageMiB)+5*1024 {
		t.Fatalf("%+v, %v", a, err)
	}
	if m := manifest(); !strings.Contains(m, "mountPath: /app/data\n") || !strings.Contains(m, "size: 5Gi\n") || strings.Contains(m, "user:") {
		t.Errorf("manifest:\n%s", m)
	}
	for _, change := range []func(*Settings){
		func(s *Settings) { s.VolumeGiB, s.VolumePath = 0, "" }, func(s *Settings) { s.VolumeGiB = 4 }, func(s *Settings) { s.Replicas = 2 },
	} {
		if _, err := update(change); !errors.As(err, new(input.Error)) {
			t.Errorf("got %v", err)
		}
	}
	if _, err := update(func(s *Settings) { s.VolumePath = "/data" }); err != nil {
		t.Fatal(err)
	}
	if m := manifest(); !strings.Contains(m, "mountPath: /data\n") {
		t.Errorf("manifest:\n%s", m)
	}

	f.do(func(tx pgx.Tx) error { _, err := Delete(ctx, tx, f.env, "web"); return err })
	f.eventually("it is gone", func() bool {
		_, err := Get(ctx, f.db, f.env, "web")
		return errors.Is(err, store.ErrNotFound)
	})
	var volume string
	if err := f.db.QueryRow(ctx, "SELECT volume FROM left_volumes WHERE application AND database = 'web'").Scan(&volume); err != nil || volume != a.box {
		t.Errorf("%s, %v", volume, err)
	}
}

package install

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

type mount struct {
	Ref       string
	Name      string
	MountPath string `yaml:"mountPath"`
}

type workload struct {
	Image         string
	User          string
	Command, Args []string
	Env           []struct{ Name, Value string }
	Volumes       []mount
	Secrets       []mount
	Files         []struct{ Path, Content string }
	Readiness     struct {
		Path string
		Port string
	}
}

func workloads(t *testing.T) map[string]workload {
	t.Helper()
	out := map[string]workload{}
	for name, spec := range specs(t, "Workload") {
		var w workload
		if err := spec.Decode(&w); err != nil {
			t.Fatal(err)
		}
		out[name] = w
	}
	return out
}

// specs are those of the documents of one kind, by name.
func specs(t *testing.T, kind string) map[string]yaml.Node {
	t.Helper()
	f, err := os.Open("box.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	out := map[string]yaml.Node{}
	for d := yaml.NewDecoder(f); ; {
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Spec     yaml.Node
		}
		if err := d.Decode(&doc); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		if doc.Kind == kind {
			out[doc.Metadata.Name] = doc.Spec
		}
	}
}

// The scripts and the image are those that customers get, which other tests run.
func TestPostgresIsTheOneOfCustomers(t *testing.T) {
	w := workloads(t)["postgres"]
	if len(w.Files) != 2 {
		t.Fatalf("%d files", len(w.Files))
	}
	for _, f := range w.Files {
		name, ok := map[string]string{"start.sh": "postgres.sh", "ready.sh": "postgres-ready.sh"}[filepath.Base(f.Path)]
		if !ok {
			t.Fatalf("no template has %s", f.Path)
		}
		want, err := os.ReadFile(filepath.Join("../internal/application/templates", name))
		if err != nil {
			t.Fatal(err)
		}
		if f.Content != string(want) {
			t.Errorf("%s differs from internal/application/templates/%s", f.Path, name)
		}
	}
	source, err := os.ReadFile("../internal/application/templates.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), `"`+w.Image+`"`) {
		t.Errorf("customers get another image than %s", w.Image)
	}
}

// Strangers are limited only by the entrance. A website has one address for
// all its customers, so many tenants must fit in the limits of one address.
func TestEntranceLimits(t *testing.T) {
	var spec struct {
		Limits struct {
			RequestsPerSecond int `yaml:"requestsPerSecond"`
			Burst             int
			RequestsAtOnce    int `yaml:"requestsAtOnce"`
		}
	}
	node := specs(t, "Ingress")["cargo"]
	if err := node.Decode(&spec); err != nil {
		t.Fatal(err)
	}
	// What internal/server allows one tenant: 20 a second, 200 in a burst, and 40 at once.
	if l := spec.Limits; l.RequestsPerSecond < 5*20 || l.Burst < 5*200 || l.RequestsAtOnce < 5*40 {
		t.Errorf("too low, or none: %+v", l)
	}
}

// TestImage builds the image, and runs it with its database as the manifest
// says, with no more rights than in Kontiner. It needs Docker, so only
// scripts/contract.sh runs it.
func TestImage(t *testing.T) {
	if os.Getenv("KONTINER_CARGO_TEST_DOCKER") == "" {
		t.Skip("KONTINER_CARGO_TEST_DOCKER is not set")
	}
	docker := func(args ...string) string {
		t.Helper()
		var stderr strings.Builder
		cmd := exec.Command("docker", args...)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s%s", args, err, out, &stderr)
		}
		return strings.TrimSpace(string(out))
	}
	clean := func(args ...string) { t.Cleanup(func() { _ = exec.Command("docker", args...).Run() }) }
	name := "cargo-install-" + strings.ToLower(rand.Text()[:8])
	docker("build", "-q", "-f", "Containerfile", "-t", "localhost/"+name, "..")
	clean("rmi", "-f", "localhost/"+name)
	docker("network", "create", name)
	clean("network", "rm", name)
	docker("volume", "create", name)
	clean("volume", "rm", "-f", name)

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path string, content []byte) {
		t.Helper()
		path = filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cert, key := certificate(t)
	write("kontiner/ca.crt", cert)
	write("kontiner/tls.crt", cert)
	write("kontiner/tls.key", key)
	write("database/password", []byte("abc123"))
	write("settings/KONTINER_CARGO_DATABASE_URL", []byte("postgres://app:abc123@postgres/app?sslmode=disable\n"))
	write("settings/KONTINER_CARGO_KONTINER_URL", []byte("https://127.0.0.1:9433"))

	run := func(as string, image string, w workload) (id, address string) {
		t.Helper()
		args := []string{"run", "-d", "--network", name, "--network-alias", as, "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"--stop-signal", "SIGTERM", "--stop-timeout", "30", "-p", "127.0.0.1::" + w.Readiness.Port}
		if w.User != "" {
			args = append(args, "--user", w.User)
		}
		for _, e := range w.Env {
			args = append(args, "-e", e.Name+"="+e.Value)
		}
		for _, v := range w.Volumes {
			args = append(args, "-v", name+":"+v.MountPath)
		}
		for _, s := range w.Secrets {
			args = append(args, "-v", filepath.Join(dir, s.Ref)+":"+s.MountPath+":ro")
		}
		for _, f := range w.Files {
			write("files/"+filepath.Base(f.Path), []byte(f.Content))
			args = append(args, "-v", filepath.Join(dir, "files", filepath.Base(f.Path))+":"+f.Path+":ro")
		}
		if len(w.Command) > 0 {
			args = append(args, "--entrypoint", w.Command[0])
		}
		args = append(args, image)
		id = docker(append(args, slices.Concat(w.Command[min(1, len(w.Command)):], w.Args)...)...)
		clean("rm", "-f", id)
		address = "http://" + strings.Split(docker("port", id, w.Readiness.Port), "\n")[0]
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if res, err := http.Get(address + w.Readiness.Path); err == nil {
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK {
					return id, address
				}
			}
			if time.Now().After(end) {
				log, _ := exec.Command("docker", "logs", id).CombinedOutput()
				t.Fatalf("%s is not ready:\n%s", as, log)
			}
		}
	}
	// kt setup cargo installs the Box that is in the image.
	made := docker("create", "localhost/"+name)
	clean("rm", "-f", made)
	docker("cp", made+":/box.yaml", filepath.Join(dir, "box.yaml"))
	inImage, _ := os.ReadFile(filepath.Join(dir, "box.yaml"))
	if box, err := os.ReadFile("box.yaml"); err != nil || !bytes.Equal(inImage, box) {
		t.Errorf("box.yaml in the image differs: %v", err)
	}
	all := workloads(t)
	run("postgres", all["postgres"].Image, all["postgres"])
	id, address := run("cargo", "localhost/"+name, all["cargo"])

	// As the guide does with kt exec.
	secret := docker("exec", id, "/kontiner-cargo", "platform-key", "create", "website")
	r, err := http.NewRequest("GET", address+"/v1/tenants", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+secret)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Errorf("with the new key: %d", res.StatusCode)
	}
	docker("stop", id)
	if code := docker("inspect", "-f", "{{.State.ExitCode}}", id); code != "0" {
		t.Errorf("stopped with exit code %s", code)
	}
}

func certificate(t *testing.T) (cert, key []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})
}

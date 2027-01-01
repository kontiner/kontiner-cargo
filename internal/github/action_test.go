package github

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

type action struct {
	Description string
	Inputs      map[string]struct {
		Required bool
		Default  string
	}
	Runs struct {
		Steps []struct {
			Name, ID, Run string
			Env           map[string]string
		}
	}
}

func readAction(t *testing.T) (a action) {
	t.Helper()
	b, err := os.ReadFile("../../action.yml")
	if err == nil {
		err = yaml.Unmarshal(b, &a)
	}
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// run is one run of the action on a runner of GitHub, as far as it needs one.
type run struct {
	t         *testing.T
	env       []string // for every step
	inputs    map[string]string
	workspace string
}

var expression = regexp.MustCompile(`\$\{\{ *([a-z.-]+) *\}\}`)

// do runs the steps of action.yml, the last one also after a failure, and
// returns what they print.
func (r run) do() (string, error) {
	values := map[string]string{}
	for name, v := range r.inputs {
		values["inputs."+name] = v
	}
	var out strings.Builder
	var failed error
	for i, s := range readAction(r.t).Runs.Steps {
		if i > 0 && values["steps.push.outputs.username"] == "" {
			break // what its "if" says
		}
		output := filepath.Join(r.t.TempDir(), "output")
		c := exec.Command("bash", "-c", s.Run)
		c.Dir = r.workspace
		c.Env = append(append(os.Environ(), r.env...), "GITHUB_OUTPUT="+output)
		for name, v := range s.Env {
			c.Env = append(c.Env, name+"="+expression.ReplaceAllStringFunc(v, func(e string) string {
				return values[expression.FindStringSubmatch(e)[1]]
			}))
		}
		b, err := c.CombinedOutput()
		out.Write(b)
		if err != nil && failed == nil {
			failed = fmt.Errorf("%s: %w", s.Name, err)
		}
		b, _ = os.ReadFile(output)
		for line := range strings.Lines(string(b)) {
			name, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			values["steps."+s.ID+".outputs."+name] = v
		}
	}
	return out.String(), failed
}

// Runs action.yml with real builds, against a registry in a container and a
// copy of what Kontiner Cargo answers. Needs Docker with buildx, and the internet.
func TestActionBuilds(t *testing.T) {
	if os.Getenv("KONTINER_CARGO_TEST_DOCKER") == "" {
		t.Skip("KONTINER_CARGO_TEST_DOCKER is not set; run `make action`")
	}
	// Apart from the settings and builders of whoever runs this.
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	id := docker("run", "-d", "--rm", "-p", "127.0.0.1::5000", "registry:2")
	id = id[strings.LastIndex(id, "\n")+1:]
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", id).Run() })
	registry := docker("port", id, "5000/tcp")
	// The action uses a builder that is there. This one reaches the registry.
	docker("buildx", "create", "--name", "kontiner-cargo", "--driver", "docker-container", "--driver-opt", "network=host")
	t.Cleanup(func() { exec.Command("docker", "buildx", "rm", "-f", "kontiner-cargo").Run() })

	var mu sync.Mutex
	var calls []string
	refuse := ""
	var digest string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/token" {
			if r.Header.Get("Authorization") != "Bearer of-github" || r.URL.Query().Get("audience") == "" {
				w.WriteHeader(http.StatusForbidden)
			}
			fmt.Fprint(w, `{"value":"signed"}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		name := strings.TrimPrefix(r.URL.Path, "/github/")
		calls = append(calls, name)
		switch {
		case r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer signed":
			w.WriteHeader(http.StatusUnauthorized)
		case name == refuse:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"message":"this is only a test"}}`)
		case name == "build-variables":
			fmt.Fprint(w, `{"variables":[{"name":"API_URL","value":"https://one.example.com/?a=1&b=\"2\"\n"}]}`)
		case name == "registry-login":
			json.NewEncoder(w).Encode(map[string]string{"registry": registry, "repository": registry + "/cargo-trial", "username": "build-1", "password": "hunter2"})
		case name == "deploy":
			var d struct{ Digest string }
			json.Unmarshal(body, &d)
			digest = d.Digest
			fmt.Fprint(w, `{"deployment":{"id":"dep_1"}}`)
		case name == "registry-logout":
			if string(body) != "{\n  \"username\": \"build-1\"\n}\n" && !strings.Contains(string(body), `"build-1"`) {
				t.Errorf("gave back %s", body)
			}
		}
	}))
	defer s.Close()

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("b", 40)
	start := func(t *testing.T, files map[string]string) (string, error) {
		t.Helper()
		mu.Lock()
		calls, digest = nil, ""
		mu.Unlock()
		workspace := t.TempDir()
		for name, text := range files {
			file := filepath.Join(workspace, "apps/web", name)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		began := time.Now()
		out, err := run{t: t, workspace: workspace,
			inputs: map[string]string{"cargo-url": s.URL, "application": "shop/production/web", "directory": "apps/web"},
			env: []string{"GITHUB_ACTION_PATH=" + root, "GITHUB_SHA=" + commit, "RUNNER_TEMP=" + t.TempDir(),
				"ACTIONS_ID_TOKEN_REQUEST_TOKEN=of-github", "ACTIONS_ID_TOKEN_REQUEST_URL=" + s.URL + "/token?v=1"}}.do()
		t.Logf("took %s", time.Since(began).Round(time.Second))
		return out, err
	}
	works := func(t *testing.T, out string, err error, want string, command ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if got := strings.Join(calls, " "); got != "build-variables registry-login deploy registry-logout" {
			t.Errorf("asked for %s", got)
		}
		if !strings.Contains(out, "::notice::Kontiner Cargo deploys this as dep_1.") || !strings.Contains(out, "::add-mask::hunter2") {
			t.Errorf("printed %s", out)
		}
		image := registry + "/cargo-trial/shop/production/web"
		docker("pull", "-q", image+":"+commit)
		t.Cleanup(func() { exec.Command("docker", "rmi", "-f", image+":"+commit, image+"@"+digest).Run() })
		if got := docker(append([]string{"run", "--rm", image + "@" + digest}, command...)...); got != want {
			t.Errorf("the image prints %q, want %q", got, want)
		}
	}

	t.Run("Dockerfile", func(t *testing.T) {
		out, err := start(t, map[string]string{"Dockerfile": "FROM busybox:1.37\nARG API_URL\nRUN printf %s \"$API_URL\" >/built\nCMD [\"cat\", \"/built\"]\n"})
		works(t, out, err, `https://one.example.com/?a=1&b="2"`)
	})
	t.Run("Railpack", func(t *testing.T) {
		out, err := start(t, map[string]string{
			"package.json": `{"name":"trial","version":"1.0.0","private":true,"engines":{"node":"24"},"scripts":{"build":"node build.js","start":"node server.js"}}`,
			"build.js":     "require('fs').writeFileSync('built', process.env.API_URL)",
			"server.js":    "process.stdout.write(require('fs').readFileSync('built', 'utf8'))",
		})
		works(t, out, err, `https://one.example.com/?a=1&b="2"`, "node server.js")
	})
	t.Run("refused", func(t *testing.T) {
		refuse = "registry-login"
		out, err := start(t, map[string]string{"Dockerfile": "FROM busybox:1.37\n"})
		if err == nil || !strings.Contains(out, "::error::Kontiner Cargo refused registry-login: this is only a test (403)") {
			t.Errorf("%v, and printed %s", err, out)
		}
		if got := strings.Join(calls, " "); got != "build-variables registry-login" {
			t.Errorf("asked for %s", got)
		}
	})
}

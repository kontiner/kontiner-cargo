package github

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestWorkflow(t *testing.T) {
	text := Workflow(Target{Project: "shop", Environment: "production", Application: "web"}, "https://cargo.example.com", "release/1.0", "apps/web")
	// To check it with other programs, such as actionlint.
	if file := os.Getenv("WORKFLOW_FILE"); file != "" {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var w struct {
		On struct {
			Push struct{ Branches []string }
		}
		Permissions map[string]string
		Jobs        map[string]struct {
			Env   map[string]string
			Steps []struct {
				Uses, Run string
				Env       map[string]string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(text), &w); err != nil {
		t.Fatal(err)
	}
	build := w.Jobs["build"]
	if strings.Contains(text, "@@") || !strings.HasPrefix(text, marker) || len(w.On.Push.Branches) != 1 || w.On.Push.Branches[0] != "release/1.0" ||
		len(w.Permissions) != 2 || w.Permissions["contents"] != "read" || build.Env["CARGO_URL"] != "https://cargo.example.com" ||
		build.Steps[1].Env["DIRECTORY"] != "apps/web" || build.Steps[1].Env["IMAGE"] != "shop/production/web" {
		t.Errorf("got %s", text)
	}
	for _, s := range build.Steps {
		if strings.Contains(s.Run, "${{") {
			t.Error("GitHub would write a value into the shell script")
		}
		if s.Uses != "" && len(s.Uses[strings.Index(s.Uses, "@")+1:]) != 40 {
			t.Errorf("%s is not pinned to a commit", s.Uses)
		}
	}
}

func TestPaths(t *testing.T) {
	for _, s := range []string{"main", "release/1.0", "a_b-c", "apps/web"} {
		if !validPath(s) {
			t.Errorf("%s is refused", s)
		}
	}
	for _, s := range []string{"", "/", "/a", "a/", "a//b", "../a", "a/../b", "a..b", ".git", "-a", "a b", `a"`, "a\n", "a$b", "a*", "!a", "a+", "[a]", "a@@b", "${{a}}", strings.Repeat("a", 201)} {
		if validPath(s) {
			t.Errorf("%q is allowed", s)
		}
	}
}

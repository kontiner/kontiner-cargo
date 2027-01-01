package github

import (
	"maps"
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestWorkflow(t *testing.T) {
	actionCommit = strings.Repeat("a", 40)
	defer func() { actionCommit = "" }()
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
			Steps []struct {
				Uses, Run string
				With      map[string]string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(text), &w); err != nil {
		t.Fatal(err)
	}
	build := w.Jobs["build"]
	if strings.Contains(text, "@@") || !strings.HasPrefix(text, marker) || len(w.On.Push.Branches) != 1 || w.On.Push.Branches[0] != "release/1.0" ||
		len(w.Permissions) != 2 || w.Permissions["contents"] != "read" ||
		len(build.Steps) != 2 || build.Steps[1].Uses != "kontiner/kontiner-cargo@"+actionCommit || !maps.Equal(build.Steps[1].With, map[string]string{
		"cargo-url": "https://cargo.example.com", "application": "shop/production/web", "directory": "apps/web"}) {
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

	// GitHub only warns about an input that the action does not have.
	a := readAction(t)
	if n := len(a.Description); n == 0 || n >= 125 {
		t.Errorf("the description has %d characters: the Marketplace of GitHub wants less than 125", n)
	}
	for name := range build.Steps[1].With {
		if _, ok := a.Inputs[name]; !ok {
			t.Errorf("action.yml has no input %s", name)
		}
	}
	for name, in := range a.Inputs {
		if _, ok := build.Steps[1].With[name]; in.Required && !ok {
			t.Errorf("the workflow does not set %s", name)
		}
	}
	for _, s := range a.Runs.Steps {
		if strings.Contains(s.Run, "${{") {
			t.Error("GitHub would write a value into the shell script of the action")
		}
	}
}

func TestActionOfAnUnknownCommit(t *testing.T) {
	if uses, pinned := Action(); uses != "kontiner/kontiner-cargo@main" || pinned {
		t.Errorf("got %s, %t", uses, pinned)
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

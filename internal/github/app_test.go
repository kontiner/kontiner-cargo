package github_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savana-id/kontiner-cargo/internal/github"
	"github.com/savana-id/kontiner-cargo/internal/github/githubtest"
)

// The example of GitHub's documentation.
func TestSigned(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(file, githubtest.Key(t), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := github.New(github.Settings{Name: "x", PrivateKeyFile: file, WebhookSecret: "It's a Secret to Everybody"})
	if err != nil {
		t.Fatal(err)
	}
	const good = "sha256=757107ea0eb2509fc211221cce984b8a37570b6d7586c22c46f4379c8b043e17"
	if !a.Signed([]byte("Hello, World!"), good) || a.Signed([]byte("Hello, World"), good) {
		t.Error("the signature is not as documented")
	}
}

func TestWrongSettings(t *testing.T) {
	dir := t.TempDir()
	for name, s := range map[string]string{"text": "hunter2", "other": "-----BEGIN PRIVATE KEY-----\naHVudGVyMg==\n-----END PRIVATE KEY-----\n"} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := github.New(github.Settings{Name: "x", PrivateKeyFile: file}); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for _, s := range []github.Settings{{Name: "x", PrivateKeyFile: dir + "/missing"}, {Name: "https://github.com/apps/x"}, {}} {
		if _, err := github.New(s); err == nil {
			t.Errorf("%+v is accepted", s)
		}
	}
}

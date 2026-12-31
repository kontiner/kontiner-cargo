package registry

import (
	"regexp"
	"strings"
	"testing"
)

func TestProjectNames(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*$`) // of Harbor 2.15.0
	seen := map[string]string{}
	for _, tenant := range []string{"acme", "a", "a-b", "a--b", "a---b", "a-b--c", "0", strings.Repeat("a", 30), "a" + strings.Repeat("-", 28) + "b"} {
		p := Project(tenant)
		if !valid.MatchString(p) || seen[p] != "" {
			t.Errorf("%s has the project %s, as %q", tenant, p, seen[p])
		}
		seen[p] = tenant
	}
}

func TestCheckURL(t *testing.T) {
	if err := CheckURL("https://registry.example.com:8443"); err != nil {
		t.Error(err)
	}
	for _, s := range []string{"", "http://x.com", "https://", "https://x.com/", "https://x.com/hunter2", "https://hunter2@x.com", "https://x.com?hunter2", ":hunter2"} {
		if err := CheckURL(s); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %v", s, err)
		}
	}
}

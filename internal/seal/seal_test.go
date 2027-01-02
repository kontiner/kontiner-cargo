package seal

import (
	"bytes"
	"errors"
	"testing"
)

const key = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

func TestSeal(t *testing.T) {
	k, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	a, b := k.Seal("secret", "x"), k.Seal("secret", "x")
	if bytes.Equal(a, b) || bytes.Contains(a, []byte("secret")) {
		t.Errorf("%x, %x", a, b)
	}
	if got, err := k.Open(a, "x"); err != nil || got != "secret" {
		t.Errorf("got %q, %v", got, err)
	}
	other, err := New("YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE=")
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Clone(a)
	changed[len(changed)-1] ^= 1
	for what, open := range map[string]func() (string, error){
		"another owner": func() (string, error) { return k.Open(a, "y") },
		"another key":   func() (string, error) { return other.Open(a, "x") },
		"changed":       func() (string, error) { return k.Open(changed, "x") },
		"empty":         func() (string, error) { return k.Open(nil, "x") },
	} {
		if got, err := open(); !errors.Is(err, ErrOpen) || got != "" {
			t.Errorf("%s: %q, %v", what, got, err)
		}
	}
}

func TestNew(t *testing.T) {
	if k, err := New(""); k != nil || err != nil {
		t.Errorf("none: %v, %v", k, err)
	}
	for _, bad := range []string{"x", "c2hvcnQ=", key + "\n\x00", key[:40]} {
		if _, err := New(bad); !errors.Is(err, ErrKey) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

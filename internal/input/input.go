// Package input checks values that callers give.
package input

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Error says what is wrong with a value. The caller sees it.
type Error string

func (e Error) Error() string { return string(e) }

// Names become part of hostnames and of the names of Boxes, which have at
// most 63 characters in all.
var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$`)

// ValidName reports whether s can be the name of a tenant, a project, or an
// environment.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// Name is ValidName with an error for the caller.
func Name(s string) error {
	if !ValidName(s) {
		return Error("name must have 1 to 30 characters: a-z, 0-9, and -, but not - at the start or end")
	}
	return nil
}

// Text checks one line of text for people, with at most 100 characters.
func Text(field, s string) error {
	if utf8.RuneCountInString(s) > 100 || strings.ContainsFunc(s, unicode.IsControl) {
		return Error(field + " must have at most 100 characters, on one line")
	}
	return nil
}

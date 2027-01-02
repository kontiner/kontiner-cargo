package application

import (
	"fmt"
	"slices"

	"github.com/kontiner/kontiner-cargo/internal/input"
)

// ApplicationTemplate is a program that Kontiner Cargo can install as an
// application of its own. It keeps its data in a volume.
type ApplicationTemplate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Version is the one of new applications.
	Version string `json:"version"`
	// MinMemoryMiB is the least that it runs with.
	MinMemoryMiB int `json:"minMemoryMiB"`

	image string // with a digest
	user  string // who owns the volume
	port  int
	path  string // answers once it is ready
	data  string // where the volume is
	env   []variable
}

// applicationTemplates has what can be installed. Applications have the ID:
// never change or remove one.
var applicationTemplates = []ApplicationTemplate{
	{
		ID: "uptime-kuma", Name: "Uptime Kuma", Description: "Watches websites and services, and tells when they are down", Version: "2.5.14", MinMemoryMiB: 512,
		image: "docker.io/louislam/uptime-kuma:2-slim-rootless@sha256:ce95bc850984678ef0b622154b7393bdca0bdaa90a21e1171ce37fe41af637e2",
		user:  "node", port: 3001, path: "/", data: "/app/data",
		// Otherwise it asks the first visitor for a database.
		env: []variable{{"UPTIME_KUMA_DB_TYPE", "sqlite"}},
	},
}

// ApplicationTemplates returns what can be installed as an application.
func ApplicationTemplates() []ApplicationTemplate { return slices.Clone(applicationTemplates) }

func findApplicationTemplate(id string) (ApplicationTemplate, bool) {
	i := slices.IndexFunc(applicationTemplates, func(t ApplicationTemplate) bool { return t.ID == id })
	if i < 0 {
		return ApplicationTemplate{}, false
	}
	return applicationTemplates[i], true
}

const errNoVolume = input.Error("volumeGiB is only for an application from a template")

// prepare sets what the template of a new application decides. Without one, it
// runs images of the customer.
func prepare(template string, s *Settings) error {
	if template == "" {
		if s.VolumeGiB != 0 {
			return errNoVolume
		}
		return nil
	}
	t, ok := findApplicationTemplate(template)
	if !ok {
		return input.Error("template must be the ID of one in /v1/application-templates")
	}
	if s.VolumeGiB == 0 {
		s.VolumeGiB = 5
	}
	s.Port, s.HealthPath = t.port, t.path
	return t.fits(*s)
}

// fits reports what settings it cannot run with.
func (t ApplicationTemplate) fits(s Settings) error {
	switch {
	case s.Replicas != 1:
		return input.Error("replicas must be 1, because " + t.Name + " has a volume")
	case s.Port != t.port || s.HealthPath != t.path:
		return input.Error("port and healthPath of " + t.Name + " cannot be changed")
	case s.MemoryMiB < t.MinMemoryMiB:
		return input.Error(fmt.Sprintf("memoryMiB must be at least %d for %s", t.MinMemoryMiB, t.Name))
	}
	return between("volumeGiB", s.VolumeGiB, 1, 1000)
}

// errFixedImage is the answer to another image for an application from a
// template: it would get the data of that one.
const errFixedImage = input.Error("this application is from a template, so it cannot run another image")

// canBuild returns an error for an application that cannot run images of a
// repository.
func (a Application) canBuild() error {
	if a.Template != "" {
		return errFixedImage
	}
	return nil
}

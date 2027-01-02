package application

import "fmt"

const (
	// credentials is the Secret with the password. It is used when the data is
	// made, and never again.
	credentials = "credentials"
	scripts     = "/etc/kontiner-cargo/"
)

type sizedMember struct {
	member `yaml:",inline"`
	Size   string `yaml:"size,omitempty"`
}

type mount struct {
	Name      string `yaml:"name,omitempty"`
	Ref       string `yaml:"ref,omitempty"`
	MountPath string `yaml:"mountPath"`
}

type file struct {
	Path    string `yaml:"path"`
	Content string `yaml:"content"`
}

type databaseWorkload struct {
	Image       string    `yaml:"image"`
	User        string    `yaml:"user"`
	Command     []string  `yaml:"command"`
	Args        []string  `yaml:"args"`
	Replicas    int       `yaml:"replicas"`
	Resources   resources `yaml:"resources"`
	Volumes     []mount   `yaml:"volumes"`
	Secrets     []mount   `yaml:"secrets"`
	Files       []file    `yaml:"files"`
	Readiness   probe     `yaml:"readiness"`
	StopTimeout string    `yaml:"stopTimeout"`
}

// databaseManifest describes the Box of a database. The applications of the
// environment can connect to it, with its password. The one it was made for is
// named too: it joins the group only when it is deployed again.
func databaseManifest(e Environment, t Template, box, application string, s DatabaseSettings) (string, error) {
	files, err := t.scripts()
	if err != nil {
		return "", err
	}
	replicas := 1
	if s.Stopped {
		replicas = 0
	}
	return encode(
		document{version, "Box", metadata{box}, boxSpec{e.networkGroup(), []sizedMember{
			{member{"Volume", box}, fmt.Sprintf("%dGi", s.StorageGiB)}, {member{"Workload", t.ID}, ""}, {member{"Service", t.ID}, ""}}}},
		document{version, "Workload", metadata{t.ID}, databaseWorkload{
			Image:       t.image,
			User:        t.user,
			Command:     []string{"sh", scripts + "start.sh"},
			Args:        t.args(s),
			Replicas:    replicas,
			Resources:   limits(s.CPUMillis, s.MemoryMiB, databaseFilesMiB),
			Volumes:     []mount{{Name: box, MountPath: t.data}},
			Secrets:     []mount{{Ref: credentials, MountPath: "/run/secrets/credentials"}},
			Files:       files,
			Readiness:   probe{"/", 8081},
			StopTimeout: "1m",
		}},
		document{version, "Service", metadata{t.ID}, service{Workload: t.ID, Protocol: "tcp", Port: t.port,
			TargetPort: t.port, ShareWith: []string{application}}},
	)
}

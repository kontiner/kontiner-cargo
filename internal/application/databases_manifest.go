package application

import (
	_ "embed" // for the scripts
	"fmt"
)

const (
	// postgresImage has a digest, so that every database has the same version.
	// Another major version cannot read the data of this one.
	postgresImage = "docker.io/library/postgres:17-alpine@sha256:69bacad2d537e24ac7f3e54cf875c3f0c2e8a985a40db3f63d27ab777748cd67"
	postgresPort  = 5432
	// postgres names the Workload and the Service in the Box of a database, and
	// so its address.
	postgres = "postgres"
	// credentials is the Secret with the password. It is used when the data is
	// made, and never again.
	credentials = "credentials"
	scripts     = "/etc/kontiner-cargo/"
)

//go:embed postgres/start.sh
var startScript string

//go:embed postgres/ready.sh
var readyScript string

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

// databaseManifest describes the Box of a database. Only the application can
// connect to it.
func databaseManifest(box, application string, s DatabaseSettings) (string, error) {
	return encode(
		document{version, "Box", metadata{box}, map[string][]sizedMember{"members": {
			{member{"Volume", box}, fmt.Sprintf("%dGi", s.StorageGiB)}, {member{"Workload", postgres}, ""}, {member{"Service", postgres}, ""}}}},
		document{version, "Workload", metadata{postgres}, databaseWorkload{
			Image:   postgresImage,
			User:    postgres, // the image starts as root and changes the user, which needs a capability
			Command: []string{"sh", scripts + "start.sh"},
			Args: []string{
				"-c", fmt.Sprintf("shared_buffers=%dMB", s.MemoryMiB/4),
				"-c", fmt.Sprintf("effective_cache_size=%dMB", s.MemoryMiB*3/4),
				// /dev/shm has 64 MiB, too little for a big parallel query.
				"-c", "dynamic_shared_memory_type=sysv",
			},
			Replicas:    1,
			Resources:   limits(s.CPUMillis, s.MemoryMiB, databaseFilesMiB),
			Volumes:     []mount{{Name: box, MountPath: "/var/lib/postgresql/data"}},
			Secrets:     []mount{{Ref: credentials, MountPath: "/run/secrets/credentials"}},
			Files:       []file{{scripts + "start.sh", startScript}, {scripts + "ready.sh", readyScript}},
			Readiness:   probe{"/", 8081},
			StopTimeout: "1m",
		}},
		document{version, "Service", metadata{postgres}, service{Workload: postgres, Protocol: "tcp", Port: postgresPort,
			TargetPort: postgresPort, ShareWith: []string{application}}},
	)
}

package application

import (
	"embed"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kontiner/kontiner-cargo/internal/input"
)

// Template is a component that Kontiner Cargo can install for an application.
type Template struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Version is the one of new components and of those that are changed.
	Version string `json:"version"`
	// Variable gets the connection string, unless another one is asked for.
	Variable string `json:"variable"`
	// MinMemoryMiB is the least that it runs with.
	MinMemoryMiB int `json:"minMemoryMiB"`

	// image has a digest, so that every component has the same version. Another
	// major version cannot read the data of this one.
	image string
	user  string // no image can start as root and change the user: that needs a capability
	port  int
	data  string // where the volume is
	files map[string]string
	// prefix starts the names of the other variables, such as REDIS_HOST, and
	// databaseName is the end of the one with the name of the database, if any.
	prefix, databaseName string
	// more has other names for the connection string.
	more []string
	// url is the connection string with %s for the password and the host.
	url  string
	args func(DatabaseSettings) []string
}

//go:embed templates
var templateFiles embed.FS

// DefaultTemplate is for a database that names none.
const DefaultTemplate = "postgres"

// templates has what can be installed. The ID names the Workload and the
// Service in the Box of a component, and so its address: never change one.
var templates = []Template{
	{
		ID: DefaultTemplate, Name: "PostgreSQL", Description: "Relational database", Version: "17", Variable: DefaultVariable, MinMemoryMiB: 256,
		image: "docker.io/library/postgres:17-alpine@sha256:69bacad2d537e24ac7f3e54cf875c3f0c2e8a985a40db3f63d27ab777748cd67",
		user:  "postgres", port: 5432, data: "/var/lib/postgresql/data",
		files: map[string]string{"start.sh": "postgres.sh", "ready.sh": "postgres-ready.sh"},
		// Some libraries want to use TLS if nothing is said, and PostgreSQL has no
		// certificate here. Only the application can reach it.
		url:    "postgresql://app:%s@%s/app?sslmode=disable",
		prefix: "POSTGRES", databaseName: "DB",
		args: func(s DatabaseSettings) []string {
			return []string{
				"-c", fmt.Sprintf("shared_buffers=%dMB", s.MemoryMiB/4),
				"-c", fmt.Sprintf("effective_cache_size=%dMB", s.MemoryMiB*3/4),
				// /dev/shm has 64 MiB, too little for a big parallel query.
				"-c", "dynamic_shared_memory_type=sysv",
			}
		},
	},
	{
		ID: "mariadb", Name: "MariaDB", Description: "Relational database that works with MySQL clients", Version: "11.8", Variable: DefaultVariable, MinMemoryMiB: 512,
		image: "docker.io/library/mariadb:11.8@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8",
		user:  "mysql", port: 3306, data: "/var/lib/mysql",
		files:  map[string]string{"start.sh": "mariadb.sh", "ready.pl": "ready.pl", "port.pl": "port.pl"},
		url:    "mysql://app:%s@%s/app",
		prefix: "MYSQL", databaseName: "DATABASE",
		args: func(s DatabaseSettings) []string {
			return []string{fmt.Sprintf("--innodb-buffer-pool-size=%dM", s.MemoryMiB/2)}
		},
	},
	{
		ID: "redis", Name: "Redis", Description: "Cache, queue, and key-value store", Version: "8", Variable: "REDIS_URL", MinMemoryMiB: 256,
		image: "docker.io/library/redis:8-alpine@sha256:7c001f908c1ff6b7cb87fabf75dce17abea4de0f4a4a1e26d94a43a7c2a4ddb2",
		user:  "redis", port: 6379, data: "/data",
		files:  map[string]string{"start.sh": "redis.sh", "ready.sh": "redis-ready.sh"},
		url:    "redis://default:%s@%s",
		prefix: "REDIS",
		args: func(s DatabaseSettings) []string {
			// The rest is for a copy while it writes to disk. At the limit it
			// refuses writes, and loses nothing.
			return []string{"dir /data", "appendonly yes", fmt.Sprintf("maxmemory %dmb", s.MemoryMiB*6/10), "maxmemory-policy noeviction"}
		},
	},
	{
		ID: "mongodb", Name: "MongoDB", Description: "Document database", Version: "8", Variable: "MONGODB_URL", MinMemoryMiB: 1024,
		image: "docker.io/library/mongo:8@sha256:34be06c7f5c32c92e765027e9a06b6dd7765906e724a809e3e988155695bf236",
		user:  "mongodb", port: 27017, data: "/data/db",
		files:  map[string]string{"start.sh": "mongodb.sh", "ready.pl": "ready.pl", "port.pl": "port.pl"},
		url:    "mongodb://app:%s@%s/app",
		prefix: "MONGODB", databaseName: "DATABASE", more: []string{"MONGODB_URI"},
		args: func(s DatabaseSettings) []string {
			return []string{"--wiredTigerCacheSizeGB", fmt.Sprintf("%.2f", max(0.25, float64(s.MemoryMiB)/1024*0.4))}
		},
	},
}

// Templates returns what can be installed.
func Templates() []Template { return slices.Clone(templates) }

func findTemplate(id string) (Template, bool) {
	i := slices.IndexFunc(templates, func(t Template) bool { return t.ID == id })
	if i < 0 {
		return Template{}, false
	}
	return templates[i], true
}

// fits returns an error if it cannot run with these settings.
func (t Template) fits(s DatabaseSettings) error {
	if s.MemoryMiB < t.MinMemoryMiB {
		return input.Error(fmt.Sprintf("memoryMiB must be at least %d for %s", t.MinMemoryMiB, t.Name))
	}
	return nil
}

// connection is the connection string of a component in this Box.
func (t Template) connection(box, password string) string {
	return fmt.Sprintf(t.url, password, fmt.Sprintf("%s.%s.kontiner.internal:%d", t.ID, box, t.port))
}

// Credential is a variable that an application gets for a database.
type Credential struct {
	Name string `json:"name"`
	// Value is missing if it holds the password and Kontiner Cargo does not have
	// that.
	Value *string `json:"value,omitempty"`
	// Secret says that the value holds the password.
	Secret bool `json:"secret"`
}

// credentials are all variables for a component in this Box. The first has the
// connection string. Without a password, those that hold it have no value.
func (t Template) credentials(box, variable, password string) []Credential {
	var out []Credential
	add := func(name, value string, secret bool) {
		if slices.ContainsFunc(out, func(c Credential) bool { return c.Name == name }) {
			return
		}
		c := Credential{Name: name, Secret: secret}
		if !secret || password != "" {
			c.Value = &value
		}
		out = append(out, c)
	}
	url := t.connection(box, password)
	for _, name := range append([]string{variable, t.prefix + "_URL"}, t.more...) {
		add(name, url, true)
	}
	user, _, _ := strings.Cut(t.url[strings.Index(t.url, "//")+2:], ":")
	add(t.prefix+"_HOST", fmt.Sprintf("%s.%s.kontiner.internal", t.ID, box), false)
	add(t.prefix+"_PORT", strconv.Itoa(t.port), false)
	add(t.prefix+"_USER", user, false)
	add(t.prefix+"_PASSWORD", password, true)
	if t.databaseName != "" {
		add(t.prefix+"_"+t.databaseName, "app", false)
	}
	return out
}

// scripts are the files of the component in its container.
func (t Template) scripts() ([]file, error) {
	var out []file
	for name, from := range t.files {
		b, err := templateFiles.ReadFile("templates/" + from)
		if err != nil {
			return nil, err
		}
		out = append(out, file{scripts + name, string(b)})
	}
	slices.SortFunc(out, func(a, b file) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

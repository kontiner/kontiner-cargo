// Package config reads the settings of the program from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kontiner/kontiner-cargo/internal/application"
	"github.com/kontiner/kontiner-cargo/internal/github"
	"github.com/kontiner/kontiner-cargo/internal/registry"
	"github.com/kontiner/kontiner-cargo/internal/seal"
	"github.com/kontiner/kontiner-cargo/internal/webhook"
)

// Config holds the settings of the program.
type Config struct {
	// Listen is the address that the API listens on.
	Listen string
	// DatabaseURL is the address of PostgreSQL. It holds a password, so it must
	// not be logged.
	DatabaseURL string
	// KontinerURL is the address of the API of Kontiner, and KontinerCerts the
	// directory with ca.crt, tls.crt, and tls.key for it. Both or none are set.
	KontinerURL, KontinerCerts string
	// AppsDomain is the domain that every public application gets a subdomain of, or
	// empty.
	AppsDomain string
	// EncryptionKey encrypts the passwords of databases that are kept to be shown
	// again, or is empty. It must not be logged.
	EncryptionKey string
	// LokiURL is the address of the Loki of the cluster, if it has one.
	LokiURL string
	// WebhookURL is the address of the website that is told about events, and
	// WebhookSecret signs them. Both or none are set.
	WebhookURL, WebhookSecret string
	// GitHub is the GitHub App. All of it or nothing is set.
	GitHub github.Settings
	// Registry is the Harbor. All of it or nothing is set, and it needs the
	// GitHub App.
	Registry registry.Settings
	// ActivityDays is how long entries of the activity log are kept, or 0 for
	// ever.
	ActivityDays int
	// LogLevel is the lowest level that is logged.
	LogLevel slog.Level
	// StopTimeout is how long requests may take to finish when the program
	// stops.
	StopTimeout time.Duration
}

// Load reads the settings with getenv, such as os.Getenv. The error names
// every setting that is wrong, not only the first. A setting can also be a file
// with its name, in the directory KONTINER_CARGO_SETTINGS.
func Load(getenv func(string) string) (Config, error) {
	files, err := readDir(getenv("KONTINER_CARGO_SETTINGS"))
	if err != nil {
		return Config{}, fmt.Errorf("KONTINER_CARGO_SETTINGS: %w", err)
	}
	var wrong []error
	known := map[string]bool{}
	c, err := load(func(name string) string {
		value, isFile := files[name]
		if env := getenv(name); env != "" {
			if isFile && !known[name] {
				wrong = append(wrong, fmt.Errorf("%s: is set in the environment and as a file", name))
			}
			value = env
		}
		known[name] = true
		return value
	})
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if !known[name] {
			wrong = append(wrong, fmt.Errorf("%s: there is no such setting", name))
		}
	}
	return c, errors.Join(append(wrong, err)...)
}

const prefix = "KONTINER_CARGO_"

// readDir returns the settings in a directory, without the newline that an
// editor puts at the end. Other files are for the settings to point to.
func readDir(dir string) (map[string]string, error) {
	if dir == "" {
		return nil, nil
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for _, f := range list {
		if strings.HasPrefix(f.Name(), prefix) {
			b, err := os.ReadFile(filepath.Join(dir, f.Name()))
			if err != nil {
				return nil, err
			}
			files[f.Name()] = strings.TrimRight(string(b), "\r\n")
		}
	}
	return files, nil
}

func load(getenv func(string) string) (Config, error) {
	c := Config{Listen: ":8080", ActivityDays: 90, LogLevel: slog.LevelInfo, StopTimeout: 20 * time.Second}
	var errs []error
	bad := func(name string, err error) {
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}

	if v := getenv("KONTINER_CARGO_LISTEN"); v != "" {
		if _, _, err := net.SplitHostPort(v); err != nil {
			bad("KONTINER_CARGO_LISTEN", err)
		}
		c.Listen = v
	}
	if c.DatabaseURL = getenv("KONTINER_CARGO_DATABASE_URL"); c.DatabaseURL == "" {
		bad("KONTINER_CARGO_DATABASE_URL", errors.New("must be set"))
	}
	c.KontinerURL, c.KontinerCerts = getenv("KONTINER_CARGO_KONTINER_URL"), getenv("KONTINER_CARGO_KONTINER_CERTS")
	if c.KontinerURL != "" && c.KontinerCerts == "" {
		bad("KONTINER_CARGO_KONTINER_CERTS", errors.New("must be set with KONTINER_CARGO_KONTINER_URL"))
	}
	if c.KontinerURL == "" && c.KontinerCerts != "" {
		bad("KONTINER_CARGO_KONTINER_URL", errors.New("must be set with KONTINER_CARGO_KONTINER_CERTS"))
	}
	if c.AppsDomain = getenv("KONTINER_CARGO_APPS_DOMAIN"); c.AppsDomain != "" {
		if err := application.CheckDomain(c.AppsDomain); err != nil {
			bad("KONTINER_CARGO_APPS_DOMAIN", err)
		}
	}
	c.EncryptionKey = getenv("KONTINER_CARGO_ENCRYPTION_KEY")
	if _, err := seal.New(c.EncryptionKey); err != nil {
		bad("KONTINER_CARGO_ENCRYPTION_KEY", err) // without the value
	}
	if c.LokiURL = getenv("KONTINER_CARGO_LOKI_URL"); c.LokiURL != "" {
		u, err := url.Parse(c.LokiURL)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			// Without the value, which can have a password.
			bad("KONTINER_CARGO_LOKI_URL", errors.New("must be like http://10.0.0.5:30310, without a user, query, or fragment"))
		}
	}
	c.WebhookURL, c.WebhookSecret = getenv("KONTINER_CARGO_WEBHOOK_URL"), getenv("KONTINER_CARGO_WEBHOOK_SECRET")
	if c.WebhookURL != "" || c.WebhookSecret != "" {
		// The errors do not hold the values.
		if err := webhook.CheckURL(c.WebhookURL); err != nil {
			bad("KONTINER_CARGO_WEBHOOK_URL", err)
		}
		if err := webhook.CheckSecret(c.WebhookSecret); err != nil {
			bad("KONTINER_CARGO_WEBHOOK_SECRET", err)
		}
	}
	app := []struct {
		name  string
		value *string
	}{
		{"KONTINER_CARGO_GITHUB_APP", &c.GitHub.Name},
		{"KONTINER_CARGO_GITHUB_CLIENT_ID", &c.GitHub.ClientID},
		{"KONTINER_CARGO_GITHUB_CLIENT_SECRET", &c.GitHub.ClientSecret},
		{"KONTINER_CARGO_GITHUB_PRIVATE_KEY_FILE", &c.GitHub.PrivateKeyFile},
		{"KONTINER_CARGO_GITHUB_WEBHOOK_SECRET", &c.GitHub.WebhookSecret},
	}
	for _, x := range app {
		*x.value = getenv(x.name)
	}
	if c.GitHub != (github.Settings{}) {
		for _, x := range app {
			if *x.value == "" {
				bad(x.name, errors.New("must be set with the other settings of the GitHub App"))
			}
		}
		if n := len(c.GitHub.WebhookSecret); n > 0 && n < 20 {
			bad("KONTINER_CARGO_GITHUB_WEBHOOK_SECRET", errors.New("must have at least 20 characters"))
		}
	}
	harbor := []struct {
		name  string
		value *string
	}{
		{"KONTINER_CARGO_URL", &c.Registry.Audience},
		{"KONTINER_CARGO_HARBOR_URL", &c.Registry.URL},
		{"KONTINER_CARGO_HARBOR_USER", &c.Registry.User},
		{"KONTINER_CARGO_HARBOR_PASSWORD", &c.Registry.Password},
	}
	for _, x := range harbor {
		*x.value = getenv(x.name)
	}
	if c.Registry != (registry.Settings{}) {
		for i, x := range harbor {
			if *x.value == "" {
				bad(x.name, errors.New("must be set with the other settings of Harbor"))
			} else if i < 2 {
				if err := registry.CheckURL(*x.value); err != nil {
					bad(x.name, err)
				}
			}
		}
		if c.GitHub == (github.Settings{}) {
			bad("KONTINER_CARGO_GITHUB_APP", errors.New("must be set with KONTINER_CARGO_HARBOR_URL"))
		}
	}
	switch v := getenv("KONTINER_CARGO_ACTIVITY_DAYS"); v {
	case "":
	case "forever":
		c.ActivityDays = 0
	default:
		// 0 is refused, because it could mean to keep nothing.
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 3650 {
			bad("KONTINER_CARGO_ACTIVITY_DAYS", errors.New("must be from 1 to 3650, or forever"))
		}
		c.ActivityDays = n
	}
	if v := getenv("KONTINER_CARGO_LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			bad("KONTINER_CARGO_LOG_LEVEL", err)
		}
	}
	if v := getenv("KONTINER_CARGO_STOP_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil && d <= 0 {
			err = errors.New("must be more than zero")
		}
		if err != nil {
			bad("KONTINER_CARGO_STOP_TIMEOUT", err)
		}
		c.StopTimeout = d
	}
	return c, errors.Join(errs...)
}

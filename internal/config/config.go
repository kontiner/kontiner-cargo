// Package config reads the settings of the program from the environment.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"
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
	// LogLevel is the lowest level that is logged.
	LogLevel slog.Level
	// StopTimeout is how long requests may take to finish when the program
	// stops.
	StopTimeout time.Duration
}

// Load reads the settings with getenv, such as os.Getenv. The error names
// every setting that is wrong, not only the first.
func Load(getenv func(string) string) (Config, error) {
	c := Config{Listen: ":8080", LogLevel: slog.LevelInfo, StopTimeout: 20 * time.Second}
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

// Command kontiner-cargo serves the Kontiner Cargo API.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/savana-id/kontiner-cargo/internal/application"
	"github.com/savana-id/kontiner-cargo/internal/config"
	"github.com/savana-id/kontiner-cargo/internal/database"
	"github.com/savana-id/kontiner-cargo/internal/kontiner"
	"github.com/savana-id/kontiner-cargo/internal/logs"
	"github.com/savana-id/kontiner-cargo/internal/operation"
	"github.com/savana-id/kontiner-cargo/internal/server"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "kontiner-cargo:", err)
		os.Exit(1)
	}
}

func run() error {
	args := os.Args[1:]
	if len(args) > 0 && args[0] != "platform-key" {
		return errUsage
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	db, err := database.Open(ctx, cfg.DatabaseURL, log)
	if err != nil {
		return err
	}
	defer db.Close()
	if len(args) > 0 {
		return platformKey(ctx, db, args[1:], os.Stdout, os.Stderr)
	}

	var cluster kontiner.Cluster
	var handlers map[string]operation.Handler
	if cfg.KontinerURL == "" {
		log.Warn("no Kontiner cluster is set, so nothing can be deployed")
	} else {
		if cluster, err = kontiner.Connect(cfg.KontinerURL, cfg.KontinerCerts); err != nil {
			return err
		}
		handlers = application.Handlers(db, log, cluster)
	}

	var history *logs.History
	if cfg.LokiURL != "" {
		history = logs.NewHistory(cfg.LokiURL)
	}

	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("listening", "address", l.Addr().String())
	worker := operation.NewWorker(db, log, handlers)
	worked := make(chan struct{})
	go func() { defer close(worked); worker.Run(ctx) }()
	err = server.New(log, db, cluster, history).Serve(ctx, l, cfg.StopTimeout)
	cancel() // also if the server failed
	<-worked
	return err
}

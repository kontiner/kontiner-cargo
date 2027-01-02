// Command kontiner-cargo serves the Kontiner Cargo API.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/kontiner/kontiner-cargo/internal/activity"
	"github.com/kontiner/kontiner-cargo/internal/application"
	"github.com/kontiner/kontiner-cargo/internal/build"
	"github.com/kontiner/kontiner-cargo/internal/config"
	"github.com/kontiner/kontiner-cargo/internal/database"
	"github.com/kontiner/kontiner-cargo/internal/github"
	"github.com/kontiner/kontiner-cargo/internal/kontiner"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/logs"
	"github.com/kontiner/kontiner-cargo/internal/operation"
	"github.com/kontiner/kontiner-cargo/internal/registry"
	"github.com/kontiner/kontiner-cargo/internal/seal"
	"github.com/kontiner/kontiner-cargo/internal/server"
	"github.com/kontiner/kontiner-cargo/internal/webhook"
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

	if err := application.SetDomain(ctx, db, cfg.AppsDomain); err != nil {
		return err
	}
	if cfg.AppsDomain == "" {
		log.Warn("no domain is set, so applications cannot be reached from the internet")
	}

	var cluster *link.Cluster
	if cfg.KontinerURL == "" {
		log.Warn("no Kontiner cluster is set, so nothing can be deployed")
	} else {
		client, err := kontiner.Connect(cfg.KontinerURL, cfg.KontinerCerts)
		if err != nil {
			return err
		}
		id, err := kontiner.ID(cfg.KontinerCerts)
		if err != nil {
			return err
		}
		cluster = link.New(kontiner.New(client, id))
		missing, err := cluster.Unconnected(ctx, db)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			log.Warn("these tenants cannot be used before a platform key connects them to the cluster", "tenants", missing, "cluster", id)
		}
	}

	var history *logs.History
	if cfg.LokiURL != "" {
		history = logs.NewHistory(cfg.LokiURL)
	}

	var app *github.App
	if cfg.GitHub != (github.Settings{}) {
		if app, err = github.New(cfg.GitHub); err != nil {
			return err
		}
		if action, pinned := github.Action(); !pinned {
			log.Warn("this program does not know its commit, so new workflows use an action that can change", "action", action)
		}
	}

	var images *registry.Registry
	var preparePull func(context.Context, string) error
	if cfg.Registry != (registry.Settings{}) {
		if images, err = registry.New(db, log, app, cluster, cfg.Registry); err != nil {
			return err
		}
		preparePull = images.PreparePull
	}

	handlers := map[string]operation.Handler{}
	if cluster != nil {
		handlers = application.Handlers(db, log, cluster, preparePull)
	}
	worker := operation.NewWorker(db, log, handlers)
	background := []func(context.Context){worker.Run}
	if cfg.ActivityDays > 0 {
		background = append(background, func(ctx context.Context) { activity.Clean(ctx, db, log, cfg.ActivityDays) })
	}
	if images != nil {
		background = append(background, images.Run, func(ctx context.Context) { build.Watch(ctx, db, log, app) })
	}
	if cfg.WebhookURL != "" {
		sender, err := webhook.NewSender(db, log, cfg.WebhookURL, cfg.WebhookSecret)
		if err != nil {
			return err
		}
		worker.Finished = application.Finished
		background = append(background, sender.Run)
		if cluster != nil {
			background = append(background, func(ctx context.Context) { application.WatchVolumes(ctx, db, log, cluster) })
		}
	}

	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	log.Info("listening", "address", l.Addr().String())
	var wg sync.WaitGroup
	for _, run := range background {
		wg.Go(func() { run(ctx) })
	}
	key, err := seal.New(cfg.EncryptionKey)
	if err != nil {
		return err
	}
	if key == nil {
		log.Warn("no encryption key is set, so the passwords of new databases cannot be shown")
	}
	api := server.New(log, db, cluster, history, app, images)
	api.UseKey(key)
	err = api.Serve(ctx, l, cfg.StopTimeout)
	cancel() // also if the server failed
	wg.Wait()
	return err
}

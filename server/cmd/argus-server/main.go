// Command argus-server runs the argus central server: it ingests agent
// reports and serves the admin API. The dashboard is a separate static web app
// served by nginx in production and by Vite during local development.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/terobox/argus/server/alert"
	"github.com/terobox/argus/server/api"
	"github.com/terobox/argus/server/auth"
	"github.com/terobox/argus/server/config"
	"github.com/terobox/argus/server/monitor"
	"github.com/terobox/argus/server/storage"
)

// serverVersion is stamped at build time via
// -ldflags "-X main.serverVersion=v1.2.3".
var serverVersion = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(os.Args[1:]); err != nil {
		slog.Error("server exited", "err", err)
		os.Exit(1)
	}
}

// run dispatches the "version" subcommand and otherwise runs the server with
// the standard -config flag. Version management belongs to the deployment tool
// (shipit), not to the server binary, so there is deliberately no "update".
func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "update":
			return fmt.Errorf("argus-server is deployed and updated by shipit; on the server run: sudo shipit deploy argus-server")
		case "version":
			fmt.Println(serverVersion)
			return nil
		}
	}

	fs := flag.NewFlagSet("argus-server", flag.ExitOnError)
	configPath := fs.String("config", "server/config.local.yaml", "path to the server config file")
	fs.Parse(args)
	return runServer(*configPath)
}

func runServer(configPath string) error {
	cfg, err := config.LoadServer(configPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w\nhint: run `make run-server` to create a local config, or pass -config <path>", err)
		}
		return err
	}

	store, err := storage.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.Migrate(context.Background()); err != nil {
		return err
	}

	// Bootstrap the initial admin on first start, from the environment.
	username := os.Getenv("ARGUS_ADMIN_USERNAME")
	if username == "" {
		username = "admin"
	}
	created, err := auth.Bootstrap(context.Background(), store, username, os.Getenv("ARGUS_ADMIN_PASSWORD"))
	if err != nil {
		return err
	}
	if created {
		slog.Info("created initial admin", "username", username)
	}
	if n, err := store.CountAdmins(context.Background()); err != nil {
		return err
	} else if n == 0 {
		slog.Warn("no admin configured; complete first-time setup in the web UI, " +
			"or set ARGUS_ADMIN_PASSWORD to create one on next start")
	}

	authSvc := auth.New(store, slog.Default(), cfg.CookieSecure, cfg.SessionTTL.D())
	// Build the channels once: the evaluator delivers alerts through them and the
	// API exposes the same sender for the "send test notification" button.
	sender := buildSender(cfg.Alert)
	// Every successful sign-in is announced on the same channels, independently of
	// the alert rules: it works whenever a webhook is configured, even with
	// alerting switched off.
	if sender != nil {
		authSvc.SetLoginNotifier(auth.NewLoginNotifier(func(ctx context.Context, title, message string) error {
			return sender.Notify(ctx, title, message, alert.PriorityNormal)
		}, slog.Default()))
	}
	srv := api.New(store, slog.Default(), authSvc, buildAlerts(store, cfg.Alert, sender, slog.Default()))
	srv.SetNotifier(sender)
	hs := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Availability probes are an independent module: they never touch the agent
	// ingest path, and disabling them leaves the nodes dashboard untouched.
	if cfg.Monitor.Enabled {
		var notifier monitor.Notifier
		if cfg.Monitor.Notify && cfg.Alert.Enabled && sender != nil {
			notifier = sender
		}
		runner := monitor.NewRunner(store, slog.Default(), monitor.NewProber(), monitor.Config{
			DefaultInterval:   cfg.Monitor.DefaultInterval.D(),
			DefaultTimeout:    cfg.Monitor.DefaultTimeout.D(),
			FailureThreshold:  cfg.Monitor.FailureThreshold,
			MaxConcurrency:    cfg.Monitor.MaxConcurrency,
			Retention:         cfg.Monitor.Retention.D(),
			NotifyCooldown:    cfg.Monitor.NotifyCooldown.D(),
			NotifyCooldownMax: cfg.Monitor.NotifyCooldownMax.D(),
		}, notifier, srv.PublishMonitor)
		srv.SetMonitors(runner)
		go runner.Run(ctx)
		slog.Info("availability monitors enabled",
			"interval", cfg.Monitor.DefaultInterval.D(),
			"timeout", cfg.Monitor.DefaultTimeout.D(),
			"threshold", cfg.Monitor.FailureThreshold,
			"retention", cfg.Monitor.Retention.D(),
			"notify", notifier != nil)
	} else {
		slog.Info("availability monitors disabled")
	}

	go srv.RunJobs(ctx, cfg.JobInterval.D())
	go srv.RunStatusBroadcast(ctx)

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdownCtx)
	}()

	slog.Info("server listening", "addr", cfg.ListenAddr, "db", cfg.DBPath, "version", serverVersion)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// buildAlerts returns an alert evaluator when alerting is enabled, or nil to
// disable it. sender is built once by the caller from the same config, so the
// evaluator and the test-notification route share one set of channels.
func buildAlerts(store *storage.Store, ac config.AlertConfig, sender alert.Sender, logger *slog.Logger) *alert.Evaluator {
	if !ac.Enabled || sender == nil {
		return nil
	}
	return alert.NewEvaluator(store, sender, alert.Config{
		Enabled:       true,
		WebhookURL:    ac.WebhookURL,
		OfflineAfter:  ac.OfflineAfter.D(),
		Sustain:       ac.Sustain.D(),
		CPUThreshold:  ac.CPUThreshold,
		MemThreshold:  ac.MemThreshold,
		DiskThreshold: ac.DiskThreshold,
		Cooldown:      ac.Cooldown.D(),
		CooldownMax:   ac.CooldownMax.D(),
	}, logger)
}

// buildSender assembles the notification channels from the alert config. An
// empty result means no channel is configured (valid only while alerting is
// disabled; Validate rejects that combination when enabled). Multiple channels
// fan out concurrently via alert.Multi.
func buildSender(ac config.AlertConfig) alert.Sender {
	var senders []alert.Sender
	if ac.WebhookURL != "" {
		senders = append(senders, alert.NewDispatcher(ac.WebhookURL))
	}
	if ac.DiscordWebhookURL != "" {
		senders = append(senders, alert.NewDiscord(ac.DiscordWebhookURL))
	}
	switch len(senders) {
	case 0:
		return nil
	case 1:
		return senders[0]
	default:
		return alert.Multi(senders)
	}
}

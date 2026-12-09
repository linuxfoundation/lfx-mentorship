// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// audit-bootstrap registers the starting state of every existing program, term and member with
// the indexer as projection-only backfill events, before mutation dispatch goes live (spec User
// Story 3, contracts/configuration.md "Commands"). It runs in one of four modes:
//
//	audit-bootstrap --dry-run   build every event and report counts and unregistrable rows; write nothing
//	audit-bootstrap             append one backfill per row that has none; safe to run again
//	audit-bootstrap --refresh   re-adoption after a rollback: advance every revision and re-register every row
//	audit-bootstrap --verify    delivery check: every row's newest backfill is sent at its current revision
//
// The writing modes need AUDIT_CAPTURE_ENABLED and AUDIT_WRITES_PAUSED, so no write races the
// bootstrap, and AUDIT_SERVICE_ACTOR for attribution. The output holds counts and IDs only.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/audit"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/db"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	if err := run(logger, os.Args[1:]); err != nil {
		logger.Error("audit-bootstrap failed", "error", err)
		os.Exit(1)
	}
}

// mode is the one action a run takes.
type mode string

const (
	modeRun     mode = "run"
	modeDryRun  mode = "dry-run"
	modeRefresh mode = "refresh"
	modeVerify  mode = "verify"
)

func parseMode(args []string) (mode, error) {
	flags := flag.NewFlagSet("audit-bootstrap", flag.ContinueOnError)
	dryRun := flags.Bool("dry-run", false, "build every event and report, writing nothing")
	refresh := flags.Bool("refresh", false, "advance every revision and re-register every row (re-adoption after a rollback)")
	verify := flags.Bool("verify", false, "check that every row's newest backfill was delivered at its current revision")
	if err := flags.Parse(args); err != nil {
		return "", err
	}
	if flags.NArg() > 0 {
		return "", fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	selected := modeRun
	count := 0
	for m, on := range map[mode]bool{modeDryRun: *dryRun, modeRefresh: *refresh, modeVerify: *verify} {
		if on {
			selected = m
			count++
		}
	}
	if count > 1 {
		return "", errors.New("--dry-run, --refresh and --verify are mutually exclusive")
	}
	return selected, nil
}

// checkSettings refuses a writing run unless capture is on and writes are paused: a backfill
// registered before capture is on would miss the changes that follow it.
func checkSettings(m mode, settings audit.Settings) error {
	if m != modeRun && m != modeRefresh {
		return nil
	}
	switch {
	case !settings.CaptureEnabled:
		return errors.New("AUDIT_CAPTURE_ENABLED must be true before the bootstrap writes")
	case !settings.WritesPaused:
		return errors.New("AUDIT_WRITES_PAUSED must be true while the bootstrap writes")
	case settings.ServiceActor == "":
		return errors.New("AUDIT_SERVICE_ACTOR is required to attribute backfill events")
	}
	return nil
}

// dryRunActor attributes the events a dry run builds when no service actor is configured. The
// builder rejects an empty actor, and a dry run writes nothing, so this name is never recorded.
const dryRunActor domain.AuditActor = "service:audit-bootstrap-dry-run"

// bootstrapActor is the service actor, or for a dry run before one is configured, dryRunActor.
func bootstrapActor(m mode, settings audit.Settings) domain.AuditActor {
	if m == modeDryRun && settings.ServiceActor == "" {
		return dryRunActor
	}
	return settings.ServiceActor
}

func run(logger *slog.Logger, args []string) error {
	m, err := parseMode(args)
	if err != nil {
		return err
	}
	settings, err := audit.SettingsFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if err := checkSettings(m, settings); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	start := time.Now()

	pool, err := db.NewPool(ctx, db.PoolConfig{MaxConns: 2, MinConns: 1, ConnMaxLifetime: 5 * time.Minute})
	if err != nil {
		return fmt.Errorf("database pool: %w", err)
	}
	defer pool.Close()

	bootstrapper := db.NewAuditBootstrapper(pool, audit.NewBuilder(audit.DefaultSchemas()...), bootstrapActor(m, settings))
	logger.Info("audit-bootstrap starting", "mode", m)

	if m == modeVerify {
		report, err := bootstrapper.Verify(ctx)
		if err != nil {
			return err
		}
		logger.Info("audit-bootstrap verify finished",
			"check", "delivery to the broker only; it does not prove the indexer applied the backfill",
			"duration", time.Since(start).String(),
			"rows", report.Rows,
			"gaps", report.Gaps,
		)
		if report.HasGaps() {
			return errors.New("some rows have no delivered backfill at their current revision")
		}
		return nil
	}

	report, err := bootstrapper.Run(ctx, db.BootstrapOptions{DryRun: m == modeDryRun, Refresh: m == modeRefresh})
	logger.Info("audit-bootstrap finished",
		"mode", m,
		"duration", time.Since(start).String(),
		"registered", report.Registered,
		"already_registered", report.Skipped,
		"unregistrable", report.Unregistrable,
	)
	if err != nil {
		return err
	}
	if m != modeDryRun && len(report.Unregistrable) > 0 {
		return fmt.Errorf("%d rows could not be registered; repair them and run again", len(report.Unregistrable))
	}
	return nil
}

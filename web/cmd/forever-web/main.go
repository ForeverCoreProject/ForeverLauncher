// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Command forever-web is the public website: account sign-up through the worldserver's SOAP, the server's status,
// the launcher's downloads, self-update, news and addons. It reads the same environment as the Python website.
//
// Run it from web/ (or give -static): it serves app/static, as the Python website did.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/blairham/ForeverLauncher/web/internal/closer"
	"github.com/blairham/ForeverLauncher/web/internal/config"
	"github.com/blairham/ForeverLauncher/web/internal/site"
	"github.com/blairham/ForeverLauncher/web/internal/soap"
	"github.com/blairham/ForeverLauncher/web/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("forever-web", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	flag.StringVar(&cfg.Addr, "addr", cfg.Addr, "address to listen on")
	flag.StringVar(&cfg.StaticDir, "static", cfg.StaticDir, "the static files' folder")
	flag.Parse()

	db, err := store.Open(cfg.DB, nil)
	if err != nil {
		return err
	}
	defer func() { closer.Check(db.Close()) }()
	soapClient := soap.New(cfg.SOAPURL, cfg.SOAPUser, cfg.SOAPPassword)

	web, err := site.New(cfg)
	if err != nil {
		return err
	}
	web.Players = db.PlayersOnline
	web.SOAP = func(ctx context.Context, command string) (string, error) { return soapClient.Command(ctx, command, "") }

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go bootstrap(ctx, db, cfg)
	web.Background(ctx)

	srv := &http.Server{Addr: cfg.Addr, Handler: web, ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	slog.Info("forever-web listening", "addr", cfg.Addr)
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// bootstrap creates the SOAP admin once the auth database exists, which is after the worldserver's first start.
func bootstrap(ctx context.Context, db *store.Store, cfg *config.Config) {
	for {
		id, err := db.EnsureSOAPAdmin(ctx, cfg.SOAPUser, cfg.SOAPPassword)
		if err == nil {
			slog.Info("SOAP admin account ready", "user", cfg.SOAPUser, "id", id)
			return
		}
		slog.Info("waiting for the auth database", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

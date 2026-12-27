// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Command forever-web is the public website: account sign-up through the worldserver's SOAP, the server's status,
// the launcher's downloads, self-update, news and addons, on :8000. It is configured by the environment
// (package config).
//
// It serves its static files from ./static (or -static): the image runs it from /srv, where they are.
//
// `forever-web authenticator` is not the website: it answers one question of ForeverDeploy's `forever authenticator`
// about an administrator's account (package authenticator), reading it on stdin, and exits.
//
// `forever-web admin` is the administrators' web page (site.AdminSite), on :8001 (k8s/admin).
//
// `forever-web addons DIR` writes DIR/catalog.json from the addon zips in DIR.
//
// `forever-web index [-code] [-sources FILE] [-zips FILE] [-limit N] OUT` builds the WoW Forever addon index from
// GitHub into OUT (package addonindex).
//
// `forever-web healthcheck` asks the website's own http://127.0.0.1:8000/healthz and exits 0
// on a 200: the image's HEALTHCHECK, which has no shell or HTTP client of its own to ask with.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/authenticator"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/site"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/soap"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/store"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(healthURL, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "addons" {
		os.Exit(addonsCatalog(os.Args[1:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "index" {
		os.Exit(addonIndex(os.Args[2:], os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		if err := admin(os.Args[2:]); err != nil {
			slog.Error("forever-web admin", "error", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "authenticator" {
		if err := authenticate(); err != nil {
			fmt.Fprintln(os.Stderr, "forever-web authenticator:", err)
			os.Exit(1)
		}
		return
	}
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
	web.SOAPAt = soapClient.Command
	web.Admin.DB = db.DB()
	web.Admin.SOAP = web.SOAP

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

// authenticate is `forever-web authenticator`, with the website's own database settings.
func authenticate() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	db, err := store.Open(cfg.DB, nil)
	if err != nil {
		return err
	}
	defer func() { closer.Check(db.Close()) }()
	return authenticator.Run(context.Background(), db.DB(), os.Stdin, os.Stdout)
}

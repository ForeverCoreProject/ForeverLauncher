// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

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

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/site"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/soap"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/store"
)

// admin is `forever-web admin`: the administrators' web page, with the website's database, SOAP and CA settings.
func admin(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("forever-web admin", flag.ContinueOnError)
	addr := flags.String("addr", ":8001", "address to listen on")
	flags.StringVar(&cfg.StaticDir, "static", cfg.StaticDir, "the static files' folder")
	if parseErr := flags.Parse(args); parseErr != nil {
		return parseErr
	}

	db, err := store.Open(cfg.DB, nil)
	if err != nil {
		return err
	}
	defer func() { closer.Check(db.Close()) }()
	soapClient := soap.New(cfg.SOAPURL, cfg.SOAPUser, cfg.SOAPPassword)

	page, err := site.NewAdminSite(cfg)
	if err != nil {
		return err
	}
	page.DB = db.DB()
	page.Kube.DB = db.DB()
	page.SOAP = soapClient.Command

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: *addr, Handler: page, ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	slog.Info("forever-web admin listening", "addr", *addr)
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

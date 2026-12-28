// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addonindex"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// addonIndex is `forever-web index OUT`: it writes OUT/addons-index.json (the index) and OUT/zips.json (what each
// zip said, for the next run's -zips); its exit status. The token is GITHUB_TOKEN.
func addonIndex(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("index", flag.ContinueOnError)
	flags.SetOutput(stderr)
	code := flags.Bool("code", false, "also use GitHub's code search (needs GITHUB_TOKEN)")
	sources := flags.String("sources", "", "the curated sources.json, indexed first")
	zips := flags.String("zips", "", "the previous run's zips.json, so known versions are not downloaded again")
	limit := flags.Int("limit", 0, "index at most this many discovered repositories (0: all)")
	previous := flags.String("previous", "", "the last addons-index.json, whose addons are checked again")
	if err := flags.Parse(args); err != nil || flags.NArg() != 1 {
		const usage = "usage: forever-web index [-code] [-sources FILE] [-zips FILE] [-previous FILE] [-limit N] OUT"
		fmt.Fprintln(stderr, usage) //nolint:errcheck // exiting
		return 2
	}
	out := flags.Arg(0)
	g := community.NewGitHub("")
	g.WaitOnLimit = true
	if *zips != "" {
		if data, err := os.ReadFile(*zips); err == nil {
			if err := g.SeedZips(data); err != nil {
				slog.Warn("forever-web index: previous zips.json ignored", "error", err)
			}
		}
	}
	opts := addonindex.Options{Code: *code && g.Token != "", Limit: *limit}
	if *previous != "" {
		if data, err := os.ReadFile(*previous); err == nil {
			if opts.Previous, err = addonindex.PreviousRepos(data); err != nil {
				slog.Warn("forever-web index: previous addons-index.json ignored", "error", err)
			}
		}
	}
	if *sources != "" {
		opts.Sources = community.LoadSourcesFile(*sources)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	index := addonindex.Build(ctx, g, opts)
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "forever-web index: interrupted") //nolint:errcheck // exiting
		return 1
	}
	text, err := pyjson.DumpsIndent(index, 1)
	if err == nil {
		err = os.MkdirAll(out, 0o755) //nolint:gosec // a folder to publish
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(out, "addons-index.json"), []byte(text+"\n"), 0o644) //nolint:gosec // public
	}
	if err == nil {
		var cache []byte
		if cache, err = g.ZipCache(); err == nil {
			err = os.WriteFile(filepath.Join(out, "zips.json"), cache, 0o644) //nolint:gosec // public
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "forever-web index:", err) //nolint:errcheck // exiting
		return 1
	}
	slog.Info("forever-web index: written", "addons", pyjson.Get(index, "count"), "out", out)
	return 0
}

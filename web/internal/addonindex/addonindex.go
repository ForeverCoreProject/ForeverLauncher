// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package addonindex is the WoW Forever addon index: every GitHub repository whose release carries an addon for WoW
// Forever, found without anyone having to list it, and a source of the launcher's Addons tab that reads it.
//
// `forever-web index` builds it (Build), and .github/workflows/addon-index.yml runs that every few hours and
// publishes the result on GitHub Pages. Repositories are found three ways (Discover):
//
//  1. a curated list (addon-index/sources.json, the same entries as a server's sources.json; "skip": true leaves a
//     repository out of the index),
//  2. GitHub's repository search: the wow-forever-addon topic, and Lua repositories with the wow-forever topic,
//  3. GitHub's code search (with a token): TOC files that list interface 16001.
//
// Each one then goes through package community's checks, exactly as a server's own sources.json does: a release whose
// release.json or TOC says WoW Forever, a zip that matches GitHub's published SHA-256, safe top-level folders. A
// repository that fails is listed under "skipped" with the reason, so an author can see why theirs is missing.
//
// The website reads the published index (Remote, ADDONS_INDEX_URL) and offers its entries after the server's own and
// its sources.json's, before WowUp Hub's. Entries point at the authors' own GitHub downloads; nothing is re-hosted.
package addonindex

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Format is the index file's format version; a reader ignores an index of another format.
const Format = 1

const (
	perPage  = 100
	maxPages = 10 // GitHub's search answers at most 1,000 results a query
)

var (
	// RepoQueries are the repository searches, most specific first.
	RepoQueries = []string{"topic:wow-forever-addon", "topic:wow-forever language:Lua"}
	// CodeQueries are the code searches (a token is required): TOCs that list WoW Forever's interface.
	CodeQueries = []string{"16001 extension:toc"}
	// CodePause is the time between code search requests: GitHub allows ten a minute.
	CodePause = 7 * time.Second
)

// A Candidate is a repository that may carry a WoW Forever addon.
type Candidate struct {
	Repo   string
	Topics []string // its GitHub topics, when the repository search found it
	Stars  int
	Code   bool // found by code search only (its stars and topics are unknown)
}

// Discover is the repositories GitHub's searches find, the most starred first and code search's after them, each
// once; and each query that failed, with why (a failed query does not stop the others).
func Discover(ctx context.Context, g *community.GitHub, code bool) ([]Candidate, map[string]string) {
	failed := map[string]string{}
	seen := map[string]bool{}
	var found []Candidate
	add := func(c Candidate) {
		key := strings.ToLower(c.Repo)
		if !community.Repo.MatchString(c.Repo) || seen[key] {
			return
		}
		seen[key] = true
		found = append(found, c)
	}
	for _, q := range RepoQueries {
		err := search(ctx, g, "repositories", q, 0, func(item any) {
			stars, err := strconv.Atoi(pyjson.Str(pyjson.Or(pyjson.Get(item, "stargazers_count"), "0")))
			if err != nil {
				stars = 0
			}
			add(Candidate{Repo: pyjson.Str(pyjson.Get(item, "full_name")), Stars: stars, Topics: topicsOf(item)})
		})
		if err != nil {
			failed[q] = err.Error()
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Stars > found[j].Stars })
	if code {
		for _, q := range CodeQueries {
			err := search(ctx, g, "code", q, CodePause, func(item any) {
				add(Candidate{Repo: pyjson.Str(pyjson.Get(pyjson.Get(item, "repository"), "full_name")), Code: true})
			})
			if err != nil {
				failed[q] = err.Error()
			}
		}
	}
	return found, failed
}

// search reads every page of one GitHub search (at most 1,000 results), pausing between pages.
func search(ctx context.Context, g *community.GitHub, kind, q string, pause time.Duration, each func(any)) error {
	for page := 1; page <= maxPages; page++ {
		if page > 1 && pause > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pause):
			}
		}
		u := fmt.Sprintf("%s/search/%s?q=%s&per_page=%d&page=%d", community.API, kind, url.QueryEscape(q), perPage, page)
		if kind == "repositories" {
			u += "&sort=stars&order=desc"
		}
		status, doc, err := g.GetJSON(ctx, u)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			if page > 1 && status == http.StatusUnprocessableEntity {
				return nil // past what the search will page through
			}
			return fmt.Errorf("%s search: %d %s", kind, status, pyjson.Str(pyjson.Or(pyjson.Get(doc, "message"), "")))
		}
		items := pyjson.As[[]any](pyjson.Get(doc, "items"))
		for _, item := range items {
			each(item)
		}
		if len(items) < perPage {
			return nil
		}
	}
	return nil
}

// Options says what Build indexes.
type Options struct {
	// Sources are the curated entries, indexed first and in their order: a name, tags, an asset prefix or a pinned
	// tag, as a server's sources.json gives them. An entry with "skip": true leaves its repository out.
	Sources []*pyjson.Object
	// Code turns on code search, which needs a token.
	Code bool
	// Limit stops after that many discovered repositories (0: all of them), for a trial run.
	Limit int
	// Previous is the repositories of the last index's addons, checked again after the searches' finds: GitHub's code
	// search answers a different, incomplete subset each time, so an addon it found once stays listed until its
	// repository fails the checks, rather than coming and going with the search.
	Previous []string
}

// PreviousRepos is the repositories of an index's addons (an addons-index.json), each once.
func PreviousRepos(data []byte) ([]string, error) {
	doc, err := pyjson.Decode(data)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range pyjson.As[[]any](pyjson.Get(doc, "addons")) {
		repo := pyjson.As[string](pyjson.Get(e, "repo"))
		if community.Repo.MatchString(repo) && !seen[strings.ToLower(repo)] {
			seen[strings.ToLower(repo)] = true
			out = append(out, repo)
		}
	}
	return out, nil
}

// Build is the index: the entries of every repository found that carries a WoW Forever addon, the reason each other
// one was left out, and the searches that failed.
func Build(ctx context.Context, g *community.GitHub, opts Options) *pyjson.Object {
	skip := map[string]bool{}
	var sources []*pyjson.Object
	listed := map[string]bool{}
	for _, s := range opts.Sources {
		repo := strings.ToLower(pyjson.Str(pyjson.Get(s, "repo")))
		if pyjson.Truthy(pyjson.Get(s, "skip")) {
			skip[repo] = true
			continue
		}
		listed[repo] = true
		sources = append(sources, s)
	}
	found, failed := Discover(ctx, g, opts.Code)
	topics := map[string][]string{}
	for _, c := range found {
		if !c.Code {
			topics[strings.ToLower(c.Repo)] = c.Topics
		}
	}
	discovered := 0
	for _, c := range found {
		key := strings.ToLower(c.Repo)
		if skip[key] || listed[key] {
			continue
		}
		if opts.Limit > 0 && discovered >= opts.Limit {
			break
		}
		discovered++
		listed[key] = true
		sources = append(sources, pyjson.Obj("repo", c.Repo))
	}
	kept := 0
	for _, repo := range opts.Previous {
		key := strings.ToLower(repo)
		if skip[key] || listed[key] {
			continue
		}
		kept++
		listed[key] = true
		sources = append(sources, pyjson.Obj("repo", repo))
	}
	slog.Info("addon index: indexing", "curated", len(sources)-discovered-kept, "discovered", discovered,
		"kept", kept)

	entries, skipped := []any{}, pyjson.NewObject()
	for i, source := range sources {
		if ctx.Err() != nil {
			break
		}
		e, why, err := g.Entry(ctx, source)
		if err != nil {
			e, why = nil, "error: "+err.Error()
		}
		key := pyjson.Str(pyjson.Get(source, "repo"))
		if a := pyjson.Get(source, "asset"); pyjson.Truthy(a) {
			key += " (" + pyjson.Str(a) + ")"
		}
		if e != nil {
			if !pyjson.Has(source, "tags") { // a curated entry's own tags win over its topics
				categorize(ctx, g, e, topics)
			}
			entries = append(entries, e)
		} else {
			skipped.Set(key, why)
		}
		if (i+1)%50 == 0 {
			slog.Info("addon index: progress", "done", i+1, "of", len(sources), "addons", len(entries))
		}
	}
	entries = firstPerFolder(entries)
	queries := pyjson.NewObject()
	for _, q := range slices.Sorted(maps.Keys(failed)) {
		queries.Set(q, failed[q])
	}
	return pyjson.Obj(
		"format", Format,
		"generated", time.Now().UTC().Format(time.RFC3339),
		"count", len(entries),
		"addons", entries,
		"skipped", skipped,
		"failed_queries", queries,
	)
}

// firstPerFolder keeps the first entry claiming each addon folder: curated ones and the most starred come first, so
// a copy of an addon in another repository never replaces the original.
func firstPerFolder(entries []any) []any {
	out := []any{}
	taken := map[string]bool{}
	for _, e := range entries {
		folders := pyjson.As[[]any](pyjson.Get(e, "folders"))
		if slices.ContainsFunc(folders, func(f any) bool { return taken[strings.ToLower(pyjson.Str(f))] }) {
			continue
		}
		for _, f := range folders {
			taken[strings.ToLower(pyjson.Str(f))] = true
		}
		out = append(out, e)
	}
	return out
}

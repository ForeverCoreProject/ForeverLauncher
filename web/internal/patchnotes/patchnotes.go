// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package patchnotes is the launcher's Patch Notes tab: the release notes of the server core (PATCH_NOTES_REPO) and
// of the launcher itself (LAUNCHER_REPO), read from their GitHub releases and served together at /api/patchnotes.
//
// A release's body is Markdown and is passed on as written; the launcher draws it with DOM nodes, never as HTML.
// Drafts are skipped. GitHub is asked at most every ten minutes; when it does not answer, the last list stays.
//
// Pins map a kind to a release tag (the launcher's is LAUNCHER_TAG): releases GitHub lists before the pinned one,
// that is newer than it, are left out, so the notes never advertise a launcher the website does not offer. A pin
// that is not among the PerRepo releases read leaves the list as it is.
package patchnotes

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// API is GitHub's API.
const API = "https://api.github.com"

const (
	// CacheSeconds is how long a list is served before GitHub is asked again.
	CacheSeconds = 600
	// PerRepo is the releases kept per repository.
	PerRepo = 30
	// MaxBody is the characters of one release's notes.
	MaxBody = 40_000
)

var (
	// Repo is an owner/repo.
	Repo    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\z`)
	version = regexp.MustCompile(`\d.*$`)
)

// VersionOf is the version in a release tag: v0.1.42 and forever-0.1.42 are both 0.1.42; a tag without digits stays
// as is.
func VersionOf(tag string) string {
	if m := version.FindString(tag); m != "" {
		return m
	}
	return tag
}

// Note is one release's notes.
type Note struct {
	Kind       string `json:"kind"`
	Version    string `json:"version"`
	Title      string `json:"title"`
	Date       string `json:"date"`
	URL        string `json:"url"`
	Body       string `json:"body"`
	Prerelease bool   `json:"prerelease"`
}

// Source is one repository and the kind of its notes.
type Source struct{ Kind, Repo string }

// PatchNotes reads and caches the notes.
type PatchNotes struct {
	// HTTP makes the requests; tests stand in for GitHub with its Transport.
	HTTP *http.Client
	// Clock is the time in seconds; tests move it.
	Clock   func() float64
	pins    map[string]string
	token   string
	sources []Source
	notes   []Note
	at      float64
	mu      sync.Mutex
}

// New reads the sources (malformed or empty repositories are ignored) with the token; an empty token reads
// GITHUB_TOKEN.
func New(sources []Source, token string, pins map[string]string) *PatchNotes {
	p := &PatchNotes{
		HTTP: &http.Client{Timeout: 10 * time.Second}, pins: map[string]string{}, notes: []Note{},
		Clock: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
		token: py.Strip(token),
	}
	if token == "" {
		p.token = py.Strip(os.Getenv("GITHUB_TOKEN"))
	}
	for _, s := range sources {
		if repo := py.Strip(s.Repo); Repo.MatchString(repo) {
			p.sources = append(p.sources, Source{s.Kind, repo})
		}
	}
	for kind, tag := range pins {
		if t := py.Strip(tag); t != "" {
			p.pins[kind] = t
		}
	}
	return p
}

// repo is the releases of one repository, newest first; ok is false when GitHub did not answer.
func (p *PatchNotes) repo(ctx context.Context, s Source) (notes []Note, ok bool) {
	u := API + "/repos/" + s.Repo + "/releases?" + url.Values{"per_page": {strconv.Itoa(PerRepo)}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "forever-web")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		slog.Warn("patch notes", "repo", s.Repo, "error", err)
		return nil, false
	}
	defer func() { closer.Check(resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		slog.Warn("patch notes", "repo", s.Repo, "status", resp.StatusCode)
		return nil, false
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, false
	}
	decoded, err := pyjson.Decode(data)
	if err != nil {
		return nil, false
	}
	list := pyjson.As[[]any](decoded)
	var releases []any
	for _, r := range list {
		if _, isObj := r.(*pyjson.Object); isObj {
			releases = append(releases, r)
		}
	}
	if pin := p.pins[s.Kind]; pin != "" {
		// GitHub lists newest first: everything before the pinned release is newer than it
		at := -1
		for i, rel := range releases {
			if tag, isText := pyjson.Get(rel, "tag_name").(string); isText && tag == pin {
				at = i
				break
			}
		}
		if at < 0 {
			slog.Warn("patch notes: pinned release not among the last read", "repo", s.Repo, "pin", pin, "read", PerRepo)
		} else {
			releases = releases[at:]
		}
	}
	notes = []Note{}
	for _, rel := range releases {
		if pyjson.Truthy(pyjson.Get(rel, "draft")) {
			continue
		}
		tag := pyjson.Str(pyjson.Or(pyjson.Get(rel, "tag_name"), ""))
		notes = append(notes, Note{
			Kind:    s.Kind,
			Version: VersionOf(tag),
			Title:   pyjson.Str(pyjson.Or(pyjson.Get(rel, "name"), tag)),
			Date: py.Head(
				pyjson.Str(pyjson.Or(pyjson.Or(pyjson.Get(rel, "published_at"), pyjson.Get(rel, "created_at")), "")),
				10,
			),
			URL:        pyjson.Str(pyjson.Or(pyjson.Get(rel, "html_url"), "")),
			Prerelease: pyjson.Truthy(pyjson.Get(rel, "prerelease")),
			Body:       py.Head(pyjson.Str(pyjson.Or(pyjson.Get(rel, "body"), "")), MaxBody),
		})
	}
	return notes, true
}

// Get is every source's releases, newest first (cached).
func (p *PatchNotes) Get(ctx context.Context) []Note {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sources) == 0 || p.Clock()-p.at < CacheSeconds {
		return p.notes
	}
	fresh, failed := []Note{}, false
	for _, s := range p.sources {
		notes, ok := p.repo(ctx, s)
		if !ok {
			failed = true
			// keep what this source said last time
			for _, n := range p.notes {
				if n.Kind == s.Kind {
					fresh = append(fresh, n)
				}
			}
			continue
		}
		fresh = append(fresh, notes...)
	}
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].Date > fresh[j].Date })
	p.notes = fresh
	// a failure is asked again in a minute rather than in ten
	p.at = p.Clock()
	if failed {
		p.at -= CacheSeconds - 60
	}
	return p.notes
}

// MarshalJSON writes a note with its keys in the website's order.
func (n Note) MarshalJSON() ([]byte, error) {
	return pyjson.Marshal(pyjson.Obj(
		"kind", n.Kind, "version", n.Version, "title", n.Title, "date", n.Date, "url", n.URL,
		"prerelease", n.Prerelease, "body", n.Body,
	))
}

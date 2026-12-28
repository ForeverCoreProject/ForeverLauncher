// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package addonindex

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addons"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// SyncEvery is how often the website reads the published index again (it is rebuilt every few hours).
const SyncEvery = time.Hour

const maxIndex = 64 * 1024 * 1024

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}\z`)

// Remote is the published index as a source of the Addons tab: its entries, kept in memory and in a cache file so a
// restart, or the index being unreachable, does not empty the list.
type Remote struct {
	HTTP    *http.Client
	URL     string
	cache   string
	entries []any
	mu      sync.Mutex
}

// NewRemote is the index at url, cached in the cache file.
func NewRemote(url, cache string) *Remote {
	r := &Remote{URL: url, cache: cache, HTTP: &http.Client{Timeout: 60 * time.Second}, entries: []any{}}
	if data, err := os.ReadFile(cache); err == nil { //nolint:gosec // the website's own cache file
		if v, err := pyjson.Decode(data); err == nil {
			if l, ok := v.([]any); ok {
				r.entries = Valid(l)
			}
		}
	}
	return r
}

// Entries is the index's entries.
func (r *Remote) Entries() []any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.entries
}

// Sync reads the index again; on any failure the last entries stay.
func (r *Remote) Sync(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, http.NoBody)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "forever-web")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { closer.Check(resp.Body.Close()) }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("addon index: %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxIndex))
	if err != nil {
		return err
	}
	doc, err := pyjson.Decode(data)
	if err != nil {
		return err
	}
	if !pyjson.EqInt(pyjson.Get(doc, "format"), Format) {
		return fmt.Errorf("addon index: format %s, not %d", pyjson.Repr(pyjson.Get(doc, "format")), Format)
	}
	entries := Valid(pyjson.As[[]any](pyjson.Get(doc, "addons")))
	r.mu.Lock()
	r.entries = entries
	r.mu.Unlock()
	if out, err := pyjson.Marshal(entries); err == nil {
		if err := os.WriteFile(r.cache, out, 0o600); err != nil {
			slog.Warn("addon index: cache not saved", "path", r.cache, "error", err)
		}
	}
	return nil
}

// RunForever syncs now and every SyncEvery until ctx ends.
func (r *Remote) RunForever(ctx context.Context) {
	for {
		if err := r.Sync(ctx); err != nil {
			slog.Warn("addon index: not read", "url", r.URL, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(SyncEvery):
		}
	}
}

// Valid is the entries a launcher can install as they are: a GitHub release download of the entry's own repository,
// its SHA-256, and safe addon folders. The index is another site's file, so nothing else is taken on trust; the
// launcher checks the download again.
func Valid(entries []any) []any {
	out := []any{}
	for _, e := range entries {
		o, ok := e.(*pyjson.Object)
		if !ok {
			continue
		}
		repo := pyjson.As[string](pyjson.Get(o, "repo"))
		download := pyjson.As[string](pyjson.Get(o, "download"))
		sum := pyjson.As[string](pyjson.Get(o, "sha256"))
		id := pyjson.As[string](pyjson.Get(o, "id"))
		raw := pyjson.As[[]any](pyjson.Get(o, "folders"))
		folders := make([]string, 0, len(raw))
		for _, f := range raw {
			if s, ok := f.(string); ok {
				folders = append(folders, s)
			}
		}
		if pyjson.Get(o, "source") != "github" || !community.Repo.MatchString(repo) ||
			!strings.HasPrefix(download, "https://github.com/"+repo+"/releases/download/") || !sha256Hex.MatchString(sum) ||
			len(folders) == 0 || len(folders) != len(raw) || !addons.AllSafe(folders) || id != folders[0] {
			continue
		}
		out = append(out, o)
	}
	return out
}

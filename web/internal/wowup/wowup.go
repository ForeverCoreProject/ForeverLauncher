// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package wowup is WowUp Hub as a source for the launcher's Addons tab: the index behind the open-source WowUp addon
// manager, which crawls authors' GitHub releases (the BigWigs packager's) and has a "forever" game type.
//
// Endpoints, as WowUp's own client calls them (github.com/WowUp/WowUp, wowup-addon-provider.ts):
//
//	GET https://hub.wowup.io/addons/featured/forever?count=N  -> {addons: [...], recent: [...]}
//	GET https://hub.wowup.io/addons/category/{n}/forever      -> {addons: [...]}   (n: AddonCategory 2-27)
//
// An addon has releases (GitHub releases: download_url on github.com, addonFolders, game_versions per game type).
//
// It is WowUp's service, not offered as a public API, so it is used sparingly: only this website calls it (never the
// players' launchers), at most every few hours, with a plain User-Agent, and the result is cached so the list stays up
// if the hub changes or says no. The hub gives no checksums: each zip is downloaded once per version from GitHub to
// compute its SHA-256 and read its real folders, so the launcher's checks are the same as for every other source.
package wowup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addons"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/curseforge"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// The hub and how this website introduces itself to it.
const (
	Hub       = "https://hub.wowup.io"
	GameType  = "forever"
	UserAgent = "forever-web/1.0 (addon catalog; syncs a few times a day)"
	SyncEvery = 6 * time.Hour
	maxZip    = 160 * 1024 * 1024 // Questie, GW2 UI and Musician are 85-100 MB
)

// CategoryPause is the time between category requests: gentle on their service.
var CategoryPause = 200 * time.Millisecond

var (
	githubDownload = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/releases/download/`)
	color          = regexp.MustCompile(`\|c[0-9a-fA-F]{8}|\|r|\|T[^|]*\|t`)
)

// Categories is WowUp's AddonCategory enum (wowup-lib/src/types.ts), 2-27; 1 ("all") comes back empty.
var Categories = []string{
	2: "Achievements", 3: "Action Bars", 4: "Auction & Economy", 5: "Bags & Inventory", 6: "Boss Encounters",
	7: "Buffs & Debuffs", 8: "Bundles", 9: "Chat & Communication", 10: "Class", 11: "Combat", 12: "Companions",
	13: "Data Export", 14: "Development Tools", 15: "Guild", 16: "Libraries", 17: "Mail", 18: "Map & Minimap",
	19: "Miscellaneous", 20: "Missions", 21: "Plugins", 22: "Professions", 23: "PvP", 24: "Quests & Leveling",
	25: "Roleplay", 26: "Tooltips", 27: "Unit Frames",
}

func list(v any) []any {
	l := pyjson.As[[]any](v)
	return l
}

// ForeverRelease is the newest non-prerelease release with a WoW Forever game version, and that game version.
func ForeverRelease(addon any) (release, gameVersion any) {
	for _, r := range list(pyjson.Get(addon, "releases")) {
		if pyjson.Truthy(pyjson.Get(r, "prerelease")) {
			continue
		}
		var gv any
		for _, g := range list(pyjson.Get(r, "game_versions")) {
			if pyjson.Get(g, "game_type") == GameType {
				gv = g
				break
			}
		}
		published := pyjson.Str(pyjson.Or(pyjson.Get(r, "published_at"), ""))
		if gv != nil && (release == nil || published > pyjson.Str(pyjson.Or(pyjson.Get(release, "published_at"), ""))) {
			release, gameVersion = r, gv
		}
	}
	return release, gameVersion
}

// ZipInfo is what a release zip said.
type ZipInfo struct {
	SHA256  string   `json:"sha256"`
	Folders []string `json:"folders"`
	Size    int      `json:"size"`
}

// HubSource is the synced entries, in memory and in a cache file.
type HubSource struct {
	HTTP    *http.Client
	zips    map[string]ZipInfo
	skipped map[string]string
	cache   string
	entries []any
	mu      sync.Mutex
}

// New is the hub's addons, cached in the cache file.
func New(cache string) *HubSource {
	h := &HubSource{
		cache:   cache,
		HTTP:    &http.Client{Timeout: 60 * time.Second},
		entries: []any{},
		zips:    map[string]ZipInfo{},
		skipped: map[string]string{},
	}
	data, err := os.ReadFile(cache) //nolint:gosec // the website's own cache file
	if err != nil {
		return h
	}
	saved, err := pyjson.Decode(data)
	if err != nil {
		return h
	}
	if e, ok := pyjson.Get(saved, "entries").([]any); ok {
		h.entries = e
	}
	if z, ok := pyjson.Get(saved, "zips").(*pyjson.Object); ok {
		if raw, err := pyjson.Marshal(z); err == nil {
			if err := json.Unmarshal(raw, &h.zips); err != nil {
				h.zips = map[string]ZipInfo{} // a cache of another shape: download the zips again
			}
		}
	}
	return h
}

// Entries is the synced entries.
func (h *HubSource) Entries() []any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entries
}

// Skipped is each skipped addon and why.
func (h *HubSource) Skipped() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.skipped
}

// HasZip reports whether a download's zip is known.
func (h *HubSource) HasZip(url string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.zips[url]
	return ok
}

func (h *HubSource) get(ctx context.Context, url string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := h.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { closer.Check(resp.Body.Close()) }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxZip+1))
	return resp.StatusCode, body, err
}

// StatusError is the hub answering an error to the featured list, which fails the sync.
type StatusError struct{ Status int }

func (e StatusError) Error() string { return fmt.Sprintf("hub answered %d", e.Status) }

// addons is every Forever addon the hub lists (featured, recent, each category), and the categories each is in.
func (h *HubSource) addons(ctx context.Context) (*pyjson.Object, map[string][]string, error) {
	found, tags := pyjson.NewObject(), map[string][]string{}
	status, body, err := h.get(ctx, Hub+"/addons/featured/"+GameType+"?count=200")
	if err != nil {
		return nil, nil, err
	}
	if status >= 400 {
		return nil, nil, StatusError{status}
	}
	d, err := pyjson.Decode(body)
	if err != nil {
		return nil, nil, err
	}
	for _, a := range append(list(pyjson.Get(d, "addons")), list(pyjson.Get(d, "recent"))...) {
		found.Set(pyjson.Repr(pyjson.Get(a, "id")), a)
	}
	for n := 2; n < len(Categories); n++ {
		status, body, err := h.get(ctx, fmt.Sprintf("%s/addons/category/%d/%s", Hub, n, GameType))
		if err != nil {
			continue
		}
		if status != http.StatusOK {
			continue
		}
		d, err := pyjson.Decode(body)
		if err != nil {
			return nil, nil, err
		}
		for _, a := range list(pyjson.Get(d, "addons")) {
			id := pyjson.Repr(pyjson.Get(a, "id"))
			if _, ok := found.Get(id); !ok {
				found.Set(id, a)
			}
			tags[id] = append(tags[id], Categories[n])
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(CategoryPause):
		}
	}
	return found, tags, nil
}

// zipInfo is the SHA-256, size and real top-level folders of a release zip, downloaded once per version; ok is false
// for a zip that is unusable.
func (h *HubSource) zipInfo(ctx context.Context, url string, known map[string]ZipInfo) (ZipInfo, bool, error) {
	if info, ok := known[url]; ok {
		return info, true, nil
	}
	status, data, err := h.get(ctx, url)
	if err != nil {
		return ZipInfo{}, false, err
	}
	if status != http.StatusOK || len(data) > maxZip {
		return ZipInfo{}, false, nil
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ZipInfo{}, false, nil //nolint:nilerr // not a zip: the addon is skipped, the sync goes on
	}
	tops, unsafe := addons.TopFolders(z.File, false)
	if unsafe != "" || len(tops) == 0 || !addons.AllSafe(tops) {
		return ZipInfo{}, false, nil
	}
	sum := sha256.Sum256(data)
	info := ZipInfo{SHA256: hex.EncodeToString(sum[:]), Size: len(data), Folders: tops}
	known[url] = info
	return info, true, nil
}

func entry(addon, release, gv any, info ZipInfo, tags []string) *pyjson.Object {
	clean := func(v any) string { return py.Strip(color.ReplaceAllString(pyjson.Str(pyjson.Or(v, "")), "")) }
	description := curseforge.HTMLToText(pyjson.Str(pyjson.Or(pyjson.Get(addon, "description"), "")))
	summary := ""
	for p := range strings.SplitSeq(description, "\n\n") {
		if p != "" && !strings.HasPrefix(p, "#") {
			summary = py.Head(p, 200)
			break
		}
	}
	name := any(clean(pyjson.Get(gv, "title")))
	name = pyjson.Or(pyjson.Or(name, clean(pyjson.Get(release, "toc_title"))), getOr(addon, "repository_name", ""))
	author := pyjson.Or(py.Head(clean(pyjson.Get(gv, "authors")), 80), getOr(addon, "owner_name", ""))
	v := pyjson.Str(pyjson.Or(pyjson.Or(pyjson.Get(gv, "version"), pyjson.Get(release, "tag_name")), ""))
	parts := strings.Split(v, " (")
	version := pyjson.Or(strings.TrimRight(parts[len(parts)-1], ")"), getOr(release, "tag_name", ""))
	if len(tags) > 3 {
		tags = tags[:3]
	}
	folders := make([]any, len(info.Folders))
	for i, f := range info.Folders {
		folders[i] = f
	}
	tagList := make([]any, len(tags))
	for i, t := range tags {
		tagList[i] = t
	}
	readme := pyjson.Str(pyjson.Or(pyjson.Get(addon, "description"), ""))
	return pyjson.Obj(
		"id",
		info.Folders[0],
		"source",
		"wowup",
		"name",
		name,
		"author",
		author,
		"summary",
		summary,
		"description",
		py.Head(description, 8000),
		"version",
		version,
		"download",
		pyjson.Get(release, "download_url"),
		"sha256",
		info.SHA256,
		"size",
		info.Size,
		"icon",
		pyjson.Or(pyjson.Or(pyjson.Get(addon, "image_url"), pyjson.Get(addon, "owner_image_url")), ""),
		"homepage",
		pyjson.Or(pyjson.Get(addon, "repository"), ""),
		"tags",
		tagList,
		"folders",
		folders,
		"featured",
		false,
		"changelog",
		"",
		"updated",
		py.Head(pyjson.Str(pyjson.Or(pyjson.Get(release, "published_at"), "")), 10),
		"downloads",
		pyjson.Or(pyjson.Get(addon, "total_download_count"), 0),
		// the hub keeps the README as HTML: its images are the addon's screenshots
		"screenshots",
		gallery.FromReadme(readme, gallery.RawBase(pyjson.Str(pyjson.Or(pyjson.Get(addon, "repository"), "")), "")),
	)
}

func getOr(v any, k string, def any) any {
	if pyjson.Has(v, k) {
		return pyjson.Get(v, k)
	}
	return def
}

func downloads(e any) *big.Float {
	f := new(big.Float)
	if n, ok := pyjson.Get(e, "downloads").(json.Number); ok {
		f.SetString(string(n))
	}
	return f
}

// Sync reads the hub again; on an error the last list stays.
func (h *HubSource) Sync(ctx context.Context) ([]any, error) {
	found, tags, err := h.addons(ctx)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	known := make(map[string]ZipInfo, len(h.zips))
	for k, v := range h.zips {
		known[k] = v
	}
	h.mu.Unlock()
	out, skipped := []any{}, map[string]string{}
	for _, aid := range found.Keys() {
		addon, _ := found.Get(aid)
		name := pyjson.Str(getOr(addon, "repository_name", aid))
		release, gv := ForeverRelease(addon)
		if release == nil {
			skipped[name] = "no WoW Forever release"
			continue
		}
		url := pyjson.Str(getOr(release, "download_url", ""))
		if !githubDownload.MatchString(url) {
			skipped[name] = "download isn't a GitHub release file"
			continue
		}
		info, ok, err := h.zipInfo(ctx, url, known)
		if err != nil {
			skipped[name] = "download failed: " + err.Error()
		}
		if !ok {
			if _, done := skipped[name]; !done {
				skipped[name] = "zip unusable (unsafe paths, too large or not a zip)"
			}
			continue
		}
		out = append(out, entry(addon, release, gv, info, tags[aid]))
	}
	sort.SliceStable(out, func(i, j int) bool { return downloads(out[i]).Cmp(downloads(out[j])) > 0 })
	// The most downloaded dozen are the hub's Discover picks.
	for i := 0; i < len(out) && i < 12; i++ {
		if o, ok := out[i].(*pyjson.Object); ok {
			o.Set("featured", true)
		}
	}
	out = dedup(out)
	live := map[string]bool{}
	for _, e := range out {
		live[pyjson.Str(pyjson.Get(e, "download"))] = true
	}
	for u := range known {
		if !live[u] {
			delete(known, u) // forget old versions
		}
	}
	h.mu.Lock()
	h.entries, h.zips, h.skipped = out, known, skipped
	h.mu.Unlock()
	if data, err := pyjson.Marshal(pyjson.Obj("entries", out, "zips", known)); err == nil {
		if err := os.WriteFile(h.cache, data, 0o600); err != nil {
			slog.Warn("wowup: cache not saved", "path", h.cache, "error", err)
		}
	}
	slog.Info("wowup: synced", "addons", len(out), "skipped", len(skipped))
	return out, nil
}

func dedup(entries []any) []any {
	out := []any{}
	seen := map[string]bool{}
	for _, e := range entries {
		id := pyjson.Repr(pyjson.Get(e, "id"))
		if !seen[id] {
			seen[id] = true
			out = append(out, e)
		}
	}
	return out
}

// RunForever syncs now and every SyncEvery until ctx ends; the hub down or changed keeps the cached list.
func (h *HubSource) RunForever(ctx context.Context) {
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("wowup: sync failed; keeping the cached list", "error", r)
				}
			}()
			if _, err := h.Sync(ctx); err != nil {
				slog.Error("wowup: sync failed; keeping the cached list", "error", err)
			}
		}()
		select {
		case <-ctx.Done():
			return
		case <-time.After(SyncEvery):
		}
	}
}

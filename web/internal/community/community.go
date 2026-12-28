// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package community is community addons from their authors' own GitHub releases, a second source for the launcher's
// Addons tab.
//
// Most WoW addons are published by the BigWigs packager, which attaches the same zip it uploads to CurseForge to the
// repository's GitHub release, with a release.json that lists the game flavors each zip supports - including
// "flavor": "forever" (interface 16001). So this needs no CurseForge key: the server keeps a list of repositories
// (sources.json in ADDONS_DIR), and every few hours reads each one's latest release:
//
//  1. release.json names the zip that supports Forever; without one, any zip whose TOC lists interface 16001.
//  2. GitHub publishes each asset's SHA-256 (digest); the zip is downloaded once per version to check it and to read
//     its TOC (name, version, author, notes) and top-level folders.
//  3. The entry points the launcher at the GitHub download itself: nothing is re-hosted here, and the author and the
//     repository are shown with it.
//
// sources.json: [{"repo": "funkydude/BugSack", "tags": ["Debug"], "featured": false}, ...]
//
// "asset": "<prefix>" picks the one zip whose name starts with the prefix, for a repository that releases several
// addons at once (each its own entry). "tag": "<release tag>" pins an entry to that release instead of the latest; the
// entry then carries "pinned": true, and the launcher offers and installs that release rather than asking the
// repository for its latest (app/src-tauri/src/addon_releases.rs).
package community

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addons"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// API is GitHub's API.
const API = "https://api.github.com"

const (
	foreverInterface = "16001"
	maxZip           = 160 * 1024 * 1024 // Questie, GW2 UI and Musician are 85-100 MB
	// SyncEvery is how often the releases are read again.
	SyncEvery = 6 * time.Hour
)

var (
	// Repo is an owner/repo.
	Repo           = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}/[A-Za-z0-9_.-]{1,100}\z`)
	githubDownload = regexp.MustCompile(`^https://github\.com/[^/]+/[^/]+/releases/download/`)
	sha256Hex      = regexp.MustCompile(`^[0-9a-f]{64}\z`)
	digits         = regexp.MustCompile(`\d+`)
)

// ReleaseURL is the GitHub API address of a source's release: the one its "tag" names (a pin), else the latest.
func ReleaseURL(source *pyjson.Object) string {
	repo := pyjson.Str(pyjson.Get(source, "repo"))
	if tag := py.Strip(pyjson.Str(pyjson.Or(pyjson.Get(source, "tag"), ""))); tag != "" {
		return API + "/repos/" + repo + "/releases/tags/" + py.Quote(tag, "")
	}
	return API + "/repos/" + repo + "/releases/latest"
}

// LoadSources is sources.json's entries with a well-formed repo.
func LoadSources(folder string) []*pyjson.Object {
	return LoadSourcesFile(filepath.Join(folder, "sources.json"))
}

// LoadSourcesFile is the entries with a well-formed repo of a sources.json at path.
func LoadSourcesFile(path string) []*pyjson.Object {
	data, err := os.ReadFile(path) //nolint:gosec // the operator's addons folder, or the index's curated list
	if err != nil || !utf8.Valid(data) {
		return nil
	}
	v, err := pyjson.Decode(data)
	list, ok := v.([]any)
	if err != nil || !ok {
		return nil
	}
	var out []*pyjson.Object
	for _, s := range list {
		if o, ok := s.(*pyjson.Object); ok && Repo.MatchString(pyjson.Str(pyjson.Or(pyjson.Get(o, "repo"), ""))) {
			if !pyjson.Has(o, "repo") {
				continue
			}
			out = append(out, o)
		}
	}
	return out
}

// zipInfo is what a zip said: its folders, its main TOC and whether a TOC lists Forever's interface.
type zipInfo struct {
	TOC     map[string]string `json:"toc"`
	Folders []string          `json:"folders"`
	Size    int               `json:"size"`
	Forever bool              `json:"forever"`
}

// GitHub reads releases.
type GitHub struct {
	// HTTP makes the requests; tests stand in for GitHub with its Transport.
	HTTP  *http.Client
	zips  map[string]*zipInfo // asset digest -> what the zip said (nil: unusable), so a version is downloaded once
	Token string
	// WaitOnLimit waits out GitHub's rate limit (the reset its headers name, at most an hour) and asks again, rather
	// than taking the refusal as the answer: the addon index's long runs set it, the website does not.
	WaitOnLimit bool
	mu          sync.Mutex
}

// maxLimitWait is the longest a rate-limited request waits before it is asked again.
const maxLimitWait = 65 * time.Minute

// limitWait is how long GitHub asks a refused request to wait (Retry-After, or the primary limit's reset), zero when
// the answer is not a rate limit.
func limitWait(status int, header http.Header, now time.Time) time.Duration {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return 0
	}
	if s, err := strconv.Atoi(header.Get("Retry-After")); err == nil && s >= 0 {
		return min(time.Duration(s+1)*time.Second, maxLimitWait)
	}
	if header.Get("X-RateLimit-Remaining") != "0" {
		return 0
	}
	reset, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return 0
	}
	return min(max(time.Unix(reset, 0).Sub(now)+time.Second, time.Second), maxLimitWait)
}

// ZipCache is what every zip read so far said, by digest (null: unusable), as JSON: the addon index carries it from
// one run to the next, so each version is downloaded once rather than once a run.
func (g *GitHub) ZipCache() ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return json.Marshal(g.zips)
}

// SeedZips adds a ZipCache's entries; a malformed cache adds nothing.
func (g *GitHub) SeedZips(data []byte) error {
	var known map[string]*zipInfo
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for digest, info := range known {
		if sha256Hex.MatchString(digest) && (info == nil || len(info.Folders) > 0 && addons.AllSafe(info.Folders)) {
			g.zips[digest] = info
		}
	}
	return nil
}

// NewGitHub reads releases with the token; an empty token reads GITHUB_TOKEN.
func NewGitHub(token string) *GitHub {
	if token == "" {
		token = py.Strip(os.Getenv("GITHUB_TOKEN"))
	}
	return &GitHub{Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}, zips: map[string]*zipInfo{}}
}

func (g *GitHub) get(ctx context.Context, url string) (int, []byte, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "forever-web")
		if g.Token != "" {
			req.Header.Set("Authorization", "Bearer "+g.Token)
		}
		resp, err := g.HTTP.Do(req)
		if err != nil {
			return 0, nil, err
		}
		if wait := limitWait(resp.StatusCode, resp.Header, time.Now()); g.WaitOnLimit && wait > 0 && attempt < 3 {
			closer.Check(resp.Body.Close())
			slog.Info("community: rate limited, waiting", "for", wait.Round(time.Second))
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxZip+1))
		closer.Check(resp.Body.Close())
		return resp.StatusCode, body, err
	}
}

// GetJSON is a GitHub API answer: its status and its JSON (pyjson values).
func (g *GitHub) GetJSON(ctx context.Context, url string) (int, any, error) {
	return g.getJSON(ctx, url)
}

func (g *GitHub) getJSON(ctx context.Context, url string) (int, any, error) {
	status, body, err := g.get(ctx, url)
	if err != nil {
		return status, nil, err
	}
	v, err := pyjson.Decode(body)
	return status, v, err
}

func list(v any) []any {
	l := pyjson.As[[]any](v)
	return l
}

// chooseFromReleaseJSON is the asset release.json names for Forever, nil when it names none.
func (g *GitHub) chooseFromReleaseJSON(ctx context.Context, assets *pyjson.Object) (any, error) {
	meta, _ := assets.Get("release.json")
	_, doc, err := g.getJSON(ctx, pyjson.Str(pyjson.Get(meta, "browser_download_url")))
	if err != nil {
		return nil, err
	}
	for _, item := range list(pyjson.Get(doc, "releases")) {
		forever := false
		for _, m := range list(pyjson.Or(pyjson.Get(item, "metadata"), []any{})) {
			if pyjson.Get(m, "flavor") == "forever" || pyjson.EqInt(pyjson.Get(m, "interface"), 16001) {
				forever = true
			}
		}
		name, isText := pyjson.Get(item, "filename").(string)
		if forever && !pyjson.Truthy(pyjson.Get(item, "nolib")) && isText {
			if a, ok := assets.Get(name); ok {
				return a, nil
			}
		}
	}
	return nil, nil //nolint:nilnil // release.json names no Forever zip
}

// Entry is the catalog entry for one repository, or nil and why it was skipped.
func (g *GitHub) Entry(ctx context.Context, source *pyjson.Object) (*pyjson.Object, string, error) {
	status, body, err := g.get(ctx, ReleaseURL(source))
	if err != nil {
		return nil, "", err
	}
	if status != http.StatusOK {
		if tag := py.Strip(pyjson.Str(pyjson.Or(pyjson.Get(source, "tag"), ""))); tag != "" {
			return nil, fmt.Sprintf("no release %s (%d)", tag, status), nil
		}
		return nil, fmt.Sprintf("no release (%d)", status), nil
	}
	rel, err := pyjson.Decode(body)
	if err != nil {
		return nil, "", err
	}
	assets := pyjson.NewObject()
	for _, a := range list(pyjson.Or(pyjson.Get(rel, "assets"), []any{})) {
		assets.Set(pyjson.Str(pyjson.Get(a, "name")), a)
	}
	var chosen any
	if prefix := pyjson.Str(pyjson.Or(pyjson.Get(source, "asset"), "")); prefix != "" {
		// One addon of a multi-addon release: its zip is named for it, release.json does not apply.
		filtered := pyjson.NewObject()
		for _, n := range assets.Keys() {
			if strings.HasPrefix(n, prefix) {
				a, _ := assets.Get(n)
				filtered.Set(n, a)
			}
		}
		assets = filtered
	} else if _, ok := assets.Get("release.json"); ok {
		if chosen, err = g.chooseFromReleaseJSON(ctx, assets); err != nil {
			return nil, "", err
		}
		if chosen == nil {
			return nil, "release.json lists no WoW Forever zip", nil
		}
	}
	zips := []any{chosen}
	if chosen == nil {
		zips = nil
		for _, n := range assets.Keys() {
			if strings.HasSuffix(strings.ToLower(n), ".zip") && !strings.Contains(strings.ToLower(n), "nolib") {
				a, _ := assets.Get(n)
				zips = append(zips, a)
			}
		}
	}
	for _, asset := range zips {
		entry, err := g.tryAsset(ctx, source, rel, asset, chosen != nil)
		if err != nil || entry != nil {
			return entry, "ok", err
		}
	}
	return nil, "no zip for WoW Forever", nil
}

func (g *GitHub) tryAsset(
	ctx context.Context,
	source *pyjson.Object,
	rel, asset any,
	chosen bool,
) (*pyjson.Object, error) {
	repo := pyjson.Str(pyjson.Get(source, "repo"))
	digest := strings.TrimPrefix(pyjson.Str(pyjson.Or(pyjson.Get(asset, "digest"), "")), "sha256:")
	link := pyjson.Str(pyjson.Get(asset, "browser_download_url"))
	if !pyjson.Has(asset, "browser_download_url") {
		link = ""
	}
	if utf8.RuneCountInString(digest) != 64 || !githubDownload.MatchString(link) {
		return nil, nil //nolint:nilnil // no published checksum, or not a release file: not offered
	}
	info, err := g.zipOf(ctx, repo, asset, link, digest)
	if err != nil {
		return nil, err
	}
	if info == nil || (!chosen && !info.Forever) {
		return nil, nil //nolint:nilnil // not usable, or not for Forever
	}
	_, repoInfo, err := g.getJSON(ctx, API+"/repos/"+repo)
	if err != nil {
		return nil, err
	}
	shots := gallery.Listed(pyjson.Get(source, "screenshots"), "")
	if len(shots) == 0 {
		shots = g.ReadmeShots(ctx, repo)
	}
	return entry(source, rel, asset, digest, info, repoInfo, shots), nil
}

// ReadmeShots is the preview images in the repository's README, its relative links read against the README's own
// folder.
func (g *GitHub) ReadmeShots(ctx context.Context, repo string) []gallery.Shot {
	status, meta, err := g.getJSON(ctx, API+"/repos/"+repo+"/readme")
	if err != nil || status != http.StatusOK {
		if err != nil {
			slog.Warn("community: README", "repo", repo, "error", err)
		}
		return []gallery.Shot{}
	}
	text, err := base64.StdEncoding.DecodeString(pyjson.Str(pyjson.Or(pyjson.Get(meta, "content"), "")))
	if err != nil {
		// Python's b64decode skips characters outside the alphabet, such as the line breaks GitHub inserts
		text, err = base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
			if strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=", r) {
				return r
			}
			return -1
		}, pyjson.Str(pyjson.Get(meta, "content"))))
		if err != nil {
			slog.Warn("community: README", "repo", repo, "error", err)
			return []gallery.Shot{}
		}
	}
	dl := pyjson.Str(pyjson.Or(pyjson.Get(meta, "download_url"), ""))
	base := dl
	if i := strings.LastIndex(dl, "/"); i >= 0 {
		base = dl[:i]
	}
	base += "/"
	if !strings.HasPrefix(base, "https://") {
		base = ""
	}
	return gallery.FromReadme(strings.ToValidUTF8(string(text), "\ufffd"), base)
}

func readZip(data []byte) *zipInfo {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil
	}
	tops, unsafe := addons.TopFolders(z.File, false)
	if unsafe != "" || len(tops) == 0 || !addons.AllSafe(tops) {
		return nil
	}
	tocFile := addons.MainTOC(z.File, tops[0])
	if tocFile == nil {
		return nil
	}
	text, err := addons.ReadFile(tocFile)
	if err != nil {
		return nil
	}
	return &zipInfo{Folders: tops, TOC: addons.ParseTOC(text), Forever: supportsForever(z, tops), Size: len(data)}
}

// supportsForever is true when a TOC of the zip's main folder lists interface 16001 (multi-interface TOCs:
// "11509, 16001, ...").
func supportsForever(z *zip.Reader, folders []string) bool {
	for _, f := range z.File {
		parts := strings.Split(f.Name, "/")
		if len(parts) == 2 && parts[0] == folders[0] && strings.HasSuffix(strings.ToLower(f.Name), ".toc") {
			text, err := addons.ReadFile(f)
			if err != nil {
				continue
			}
			if slices.Contains(digits.FindAllString(addons.ParseTOC(text)["interface"], -1), foreverInterface) {
				return true
			}
		}
	}
	return false
}

func entry(
	source *pyjson.Object,
	rel, asset any,
	digest string,
	info *zipInfo,
	repoInfo any,
	shots []gallery.Shot,
) *pyjson.Object {
	clean := func(s string) string { return py.Strip(addons.Color.ReplaceAllString(s, "")) }
	owner := pyjson.Or(pyjson.Get(repoInfo, "owner"), pyjson.NewObject())
	folders := make([]any, len(info.Folders))
	for i, f := range info.Folders {
		folders[i] = f
	}
	getOr := func(v any, k string, def any) any {
		if pyjson.Has(v, k) {
			return pyjson.Get(v, k)
		}
		return def
	}
	toc := func(k string) any {
		if v, ok := info.TOC[k]; ok {
			return v
		}
		return nil
	}
	tocText := func(k string) string { return pyjson.As[string](toc(k)) }
	version := any(strings.TrimPrefix(pyjson.Str(pyjson.Or(pyjson.Get(rel, "tag_name"), "")), "v"))
	version = pyjson.Or(pyjson.Or(version, toc("version")), "")
	repo := pyjson.Get(source, "repo")
	return pyjson.Obj(
		"id",
		info.Folders[0],
		"source",
		"github",
		"name",
		pyjson.Or(pyjson.Or(pyjson.Get(source, "name"), clean(tocText("title"))), info.Folders[0]),
		"author",
		pyjson.Or(toc("author"), getOr(owner, "login", "")),
		"summary",
		pyjson.Or(
			pyjson.Or(pyjson.Or(pyjson.Get(source, "summary"), clean(tocText("notes"))), pyjson.Get(repoInfo, "description")),
			"",
		),
		"description",
		pyjson.Or(pyjson.Get(repoInfo, "description"), ""),
		// The release tag, not the TOC's version: the launcher asks the repository itself for its latest release
		// (repo, asset below) and compares tags, so both sides must speak the same version.
		"version",
		version,
		"repo",
		repo,
		"asset",
		pyjson.Or(pyjson.Get(source, "asset"), ""),
		"download",
		pyjson.Get(asset, "browser_download_url"),
		"sha256",
		digest,
		"size",
		info.Size,
		"icon",
		getOr(owner, "avatar_url", ""),
		"homepage",
		pyjson.Or(pyjson.Get(repoInfo, "html_url"), "https://github.com/"+pyjson.Str(repo)),
		"tags",
		pyjson.Or(pyjson.Get(source, "tags"), []any{}),
		"folders",
		folders,
		"featured",
		pyjson.Truthy(pyjson.Get(source, "featured")),
		"pinned",
		py.Strip(pyjson.Str(pyjson.Or(pyjson.Get(source, "tag"), ""))) != "",
		"changelog",
		py.Head(pyjson.Str(pyjson.Or(pyjson.Get(rel, "body"), "")), 8000),
		"updated",
		py.Head(pyjson.Str(pyjson.Or(pyjson.Get(rel, "published_at"), "")), 10),
		"screenshots",
		shots,
	)
}

// Community is the synced entries, kept in memory and in a cache file so a restart does not refetch everything.
type Community struct {
	GitHub  *GitHub
	skipped *pyjson.Object
	folder  string
	cache   string
	entries []any
	mu      sync.Mutex
}

// New is the community addons of folder's sources.json, cached in the cache file.
func New(folder, cache string, github *GitHub) *Community {
	if github == nil {
		github = NewGitHub("")
	}
	c := &Community{folder: folder, cache: cache, GitHub: github, entries: []any{}, skipped: pyjson.NewObject()}
	if data, err := os.ReadFile(cache); err == nil { //nolint:gosec // the website's own cache file
		if v, err := pyjson.Decode(data); err == nil {
			if l, ok := v.([]any); ok {
				c.entries = l
			}
		}
	}
	return c
}

// Entries is the synced entries.
func (c *Community) Entries() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries
}

// Skipped is each skipped source and why.
func (c *Community) Skipped() *pyjson.Object {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.skipped
}

// Sync reads every source's release again.
func (c *Community) Sync(ctx context.Context) []any {
	out, skipped := []any{}, pyjson.NewObject()
	for _, source := range LoadSources(c.folder) {
		e, why, err := c.GitHub.Entry(ctx, source)
		if err != nil {
			e, why = nil, "error: "+err.Error()
		}
		if e != nil {
			out = append(out, e)
			continue
		}
		key := pyjson.Str(pyjson.Get(source, "repo"))
		if a := pyjson.Get(source, "asset"); pyjson.Truthy(a) {
			key += " (" + pyjson.Str(a) + ")"
		}
		skipped.Set(key, why)
	}
	out = dedup(out) // two repos, one folder: the first wins
	c.mu.Lock()
	c.entries, c.skipped = out, skipped
	c.mu.Unlock()
	if data, err := pyjson.Marshal(out); err == nil {
		if err := os.WriteFile(c.cache, data, 0o600); err != nil {
			slog.Warn("community: cache not saved", "path", c.cache, "error", err)
		}
	}
	for _, repo := range skipped.Keys() {
		why, _ := skipped.Get(repo)
		slog.Info("community: skipped", "repo", repo, "why", why)
	}
	return out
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

// RunForever syncs now and every SyncEvery until ctx ends; a failed sync keeps the last list.
func (c *Community) RunForever(ctx context.Context) {
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("community: sync failed", "error", r)
				}
			}()
			c.Sync(ctx)
		}()
		select {
		case <-ctx.Done():
			return
		case <-time.After(SyncEvery):
		}
	}
}

// ErrBadEntry is an addon entry Python could not read the folders of, which failed the whole /api/addons.
var ErrBadEntry = errors.New("an addon entry is malformed")

// folders is Python's iteration of e.get("folders", []): a list's items, a string's characters, an object's keys.
func folders(e any) ([]string, error) {
	o, ok := e.(*pyjson.Object)
	if !ok {
		return nil, ErrBadEntry
	}
	v, ok := o.Get("folders")
	if !ok {
		return nil, nil
	}
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, f := range t {
			s, ok := f.(string)
			if !ok {
				return nil, ErrBadEntry
			}
			out = append(out, s)
		}
		return out, nil
	case string:
		out := []string{}
		for _, r := range t {
			out = append(out, string(r))
		}
		return out, nil
	case *pyjson.Object:
		return t.Keys(), nil
	}
	return nil, ErrBadEntry
}

// Merged is the server's own addons first; a community entry for the same folder is left out. It fails where the
// Python website did: an entry that is not an object, or folders that are not text.
func Merged(own, community []any) ([]any, error) {
	taken := map[string]bool{}
	for _, e := range own {
		fs, err := folders(e)
		if err != nil {
			return nil, err
		}
		for _, f := range fs {
			taken[strings.ToLower(f)] = true
		}
	}
	out := append([]any{}, own...)
	for _, e := range community {
		fs, err := folders(e)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(fs, func(f string) bool { return taken[strings.ToLower(f)] }) {
			out = append(out, e)
		}
	}
	return out, nil
}

// zipOf is what the release zip at link says, downloaded once per digest; nil when it is too large or does not match
// its published digest.
func (g *GitHub) zipOf(ctx context.Context, repo string, asset any, link, digest string) (*zipInfo, error) {
	g.mu.Lock()
	info, known := g.zips[digest]
	g.mu.Unlock()
	if known {
		return info, nil
	}
	if size, ok := pyjson.Get(asset, "size").(json.Number); ok {
		if f, ok := new(big.Float).SetString(string(size)); ok && f.Cmp(big.NewFloat(maxZip)) > 0 {
			return nil, nil //nolint:nilnil // too large
		}
	}
	_, data, err := g.get(ctx, link)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		slog.Warn("community: a zip does not match its published digest", "repo", repo, "asset", pyjson.Get(asset, "name"))
		return nil, nil //nolint:nilnil // never offered
	}
	info = readZip(data)
	g.mu.Lock()
	g.zips[digest] = info
	g.mu.Unlock()
	return info, nil
}

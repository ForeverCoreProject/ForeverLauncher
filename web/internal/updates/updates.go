// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package updates is the launcher's self-update: the update manifest (latest.json, as
// .github/workflows/launcher.yml writes it next to a release's files) answered per system at
// /api/launcher/update/<target>/<arch>/<version>, in the form Tauri's updater reads.
//
// Where the manifest comes from, first match wins:
//
//  1. LAUNCHER_UPDATE_URL: a latest.json anywhere (a CDN next to the LAUNCHER_*_URL files); its links are used as is.
//  2. latest.json in DOWNLOADS_DIR, beside the files it names.
//  3. the latest.json asset of LAUNCHER_REPO's latest release (a private repository needs GITHUB_TOKEN), or of the
//     release tagged LAUNCHER_TAG when that is set: a deployment pins the launcher it offers (ReleaseURL).
//
// For 2 and 3 the links point back at this website (/api/launcher/files/<name>), which serves the file or sends the
// launcher on to GitHub, so a private repository works too. Only files the manifest names are served.
//
// The website only says what is available: the launcher installs nothing whose signature does not match the server's
// update key, and never a version older than its own.
package updates

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// API is GitHub's API.
const API = "https://api.github.com"

const (
	cacheSeconds = 300
	manifestName = "latest.json"
)

var (
	// Name is a file name, never a path.
	Name = regexp.MustCompile(`^[A-Za-z0-9 _.+-]{1,200}\z`)
	// Part is a target (linux, windows, darwin) or an arch (x86_64, aarch64).
	Part = regexp.MustCompile(`^[a-z0-9_]{1,20}\z`)
)

// ReleaseURL is the GitHub API address of repo's release: the one tagged tag (LAUNCHER_TAG, a pin), else the latest.
func ReleaseURL(repo, tag string) string {
	tag = py.Strip(tag)
	if tag != "" {
		return API + "/repos/" + repo + "/releases/tags/" + py.Quote(tag, "")
	}
	return API + "/repos/" + repo + "/releases/latest"
}

// unavailableError is the manifest's source not answering; the last manifest read stays.
type unavailableError struct{ msg string }

func (e unavailableError) Error() string { return e.msg }

// FileName is the file a manifest link names (its last path segment), when it is a plain file name.
func FileName(url string) string {
	name := py.PathName(py.URLParse(url, "").Path)
	if Name.MatchString(name) {
		return name
	}
	return ""
}

// Updates answers the launcher's updater.
type Updates struct {
	// HTTP makes the requests; tests stand in for GitHub with its Transport.
	HTTP *http.Client
	// Clock is the time in seconds; tests move it.
	Clock        func() float64
	manifest     *pyjson.Object
	DownloadsDir string
	Repo         string
	Token        string
	ManifestURL  string
	Tag          string
	source       string
	at           float64
	mu           sync.Mutex
}

// New is the updates of a downloads folder and a release source.
func New(downloadsDir, repo, token, manifestURL, tag string) *Updates {
	return &Updates{
		DownloadsDir: downloadsDir, Repo: py.Strip(repo), Token: py.Strip(token), ManifestURL: py.Strip(manifestURL),
		Tag: py.Strip(tag), HTTP: &http.Client{Timeout: 15 * time.Second},
		Clock: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
	}
}

// FromEnv is New from LAUNCHER_REPO, GITHUB_TOKEN, LAUNCHER_UPDATE_URL and LAUNCHER_TAG.
func FromEnv(downloadsDir string) *Updates {
	return New(downloadsDir, os.Getenv("LAUNCHER_REPO"), os.Getenv("GITHUB_TOKEN"), os.Getenv("LAUNCHER_UPDATE_URL"),
		os.Getenv("LAUNCHER_TAG"))
}

func (u *Updates) get(ctx context.Context, url, accept string, github, follow bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	if github {
		req.Header.Set("Accept", accept)
		req.Header.Set("User-Agent", "forever-web")
		if u.Token != "" {
			req.Header.Set("Authorization", "Bearer "+u.Token)
		}
	}
	client := u.HTTP
	if !follow {
		c := *u.HTTP
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &c
	}
	return client.Do(req)
}

func readJSON(resp *http.Response) (any, error) {
	defer func() { closer.Check(resp.Body.Close()) }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return pyjson.Decode(data)
}

// releaseAssets is the assets of the release, by name in order.
func (u *Updates) releaseAssets(ctx context.Context) (*pyjson.Object, error) {
	assets := pyjson.NewObject()
	if u.Repo == "" {
		return assets, nil
	}
	resp, err := u.get(ctx, ReleaseURL(u.Repo, u.Tag), "application/vnd.github+json", true, true)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		closer.Check(resp.Body.Close())
		tag := u.Tag
		if tag == "" {
			tag = "latest"
		}
		return nil, unavailableError{fmt.Sprintf("release %s of %s: HTTP %d", tag, u.Repo, resp.StatusCode)}
	}
	rel, err := readJSON(resp)
	if err != nil {
		return nil, err
	}
	list := pyjson.As[[]any](pyjson.Get(rel, "assets"))
	for _, a := range list {
		assets.Set(pyjson.Str(pyjson.Get(a, "name")), a)
	}
	return assets, nil
}

// sourceURL is a manifest read from LAUNCHER_UPDATE_URL, whose links are used as they are.
const sourceURL = "url"

// load is the manifest and its source: "url", "local" or "release".
func (u *Updates) load(ctx context.Context) (any, string, error) {
	if u.ManifestURL != "" {
		resp, err := u.get(ctx, u.ManifestURL, "", false, true)
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode != http.StatusOK {
			closer.Check(resp.Body.Close())
			return nil, "", unavailableError{fmt.Sprintf("%s: HTTP %d", u.ManifestURL, resp.StatusCode)}
		}
		m, err := readJSON(resp)
		return m, sourceURL, err
	}
	local := filepath.Join(u.DownloadsDir, manifestName)
	if st, err := os.Stat(local); err == nil && st.Mode().IsRegular() {
		data, err := os.ReadFile(local) //nolint:gosec // the operator's downloads folder
		if err != nil {
			return nil, "", err
		}
		if !utf8.Valid(data) {
			return nil, "", errors.New("latest.json is not UTF-8")
		}
		m, err := pyjson.Decode(data)
		return m, "local", err
	}
	assets, err := u.releaseAssets(ctx)
	if err != nil {
		return nil, "", err
	}
	asset, ok := assets.Get(manifestName)
	if !ok {
		return nil, "", nil
	}
	resp, err := u.get(ctx, pyjson.Str(pyjson.Get(asset, "url")), "application/octet-stream", true, true)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		closer.Check(resp.Body.Close())
		return nil, "", unavailableError{fmt.Sprintf("%s of %s: HTTP %d", manifestName, u.Repo, resp.StatusCode)}
	}
	m, err := readJSON(resp)
	return m, "release", err
}

// ErrBadManifest is a manifest that is JSON but not an object, which the Python website failed on.
var ErrBadManifest = errors.New("the update manifest is not a JSON object")

// Manifest is the manifest and its source, asked again at most every five minutes; when it cannot be read, the last
// one stays.
func (u *Updates) Manifest(ctx context.Context) (*pyjson.Object, string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.Clock()-u.at < cacheSeconds {
		return u.manifest, u.source, nil
	}
	m, source, err := u.load(ctx)
	switch {
	case err != nil:
		slog.Warn("launcher update", "error", err)
	case m == nil:
		u.manifest, u.source = nil, source
	default:
		o, ok := m.(*pyjson.Object)
		if !ok {
			return nil, "", ErrBadManifest
		}
		if _, ok := pyjson.Get(o, "platforms").(*pyjson.Object); !ok {
			slog.Warn("launcher update: the manifest has no platforms")
			o, source = nil, ""
		}
		u.manifest, u.source = o, source
	}
	u.at = u.Clock()
	return u.manifest, u.source, nil
}

// Entry is what the updater of target-arch should install, as Tauri reads it, or nil when nothing is listed for
// it. base is this website's address, for the links back to it.
func (u *Updates) Entry(ctx context.Context, target, arch, base string) (*pyjson.Object, error) {
	if !Part.MatchString(target) || !Part.MatchString(arch) {
		return nil, nil //nolint:nilnil // nothing for that system
	}
	m, source, err := u.Manifest(ctx)
	if err != nil || m == nil {
		return nil, err
	}
	platform, ok := pyjson.Get(pyjson.Get(m, "platforms"), target+"-"+arch).(*pyjson.Object)
	if !ok || !pyjson.Truthy(pyjson.Get(platform, "url")) || !pyjson.Truthy(pyjson.Get(platform, "signature")) {
		return nil, nil //nolint:nilnil // nothing for that system
	}
	url := pyjson.Str(pyjson.Get(platform, "url"))
	if source != sourceURL {
		name := FileName(url)
		if name == "" {
			return nil, nil //nolint:nilnil // a link that is not a plain file name
		}
		url = strings.TrimRight(base, "/") + "/api/launcher/files/" + py.Quote(name, "/")
	}
	version := ""
	if pyjson.Has(m, "version") {
		version = pyjson.Str(pyjson.Get(m, "version"))
	}
	if version == "" {
		return nil, nil //nolint:nilnil // a manifest without a version
	}
	out := pyjson.Obj("version", version, "url", url, "signature", pyjson.Str(pyjson.Get(platform, "signature")))
	if v := pyjson.Get(m, "notes"); pyjson.Truthy(v) {
		out.Set("notes", pyjson.Str(v))
	}
	if v := pyjson.Get(m, "pub_date"); pyjson.Truthy(v) {
		out.Set("pub_date", pyjson.Str(v))
	}
	return out, nil
}

// File is a file the manifest names: the local path, or a URL to send the launcher to; both empty when there is
// none.
func (u *Updates) File(ctx context.Context, name string) (path, redirect string, err error) {
	m, source, err := u.Manifest(ctx)
	if err != nil || m == nil || source == sourceURL || !Name.MatchString(name) {
		return "", "", err
	}
	named := false
	platforms := pyjson.As[*pyjson.Object](pyjson.Get(m, "platforms"))
	for _, k := range platforms.Keys() {
		p, _ := platforms.Get(k)
		if _, ok := p.(*pyjson.Object); ok {
			url := ""
			if pyjson.Has(p, "url") {
				url = pyjson.Str(pyjson.Get(p, "url"))
			}
			if FileName(url) == name {
				named = true
			}
		}
	}
	if !named {
		return "", "", nil
	}
	if source == "local" {
		p := filepath.Join(u.DownloadsDir, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p, "", nil
		}
		return "", "", nil
	}
	return "", u.assetLink(ctx, name), nil
}

// assetLink is the short-lived signed link GitHub answers for a release file, or "".
func (u *Updates) assetLink(ctx context.Context, name string) string {
	assets, err := u.releaseAssets(ctx)
	if err != nil {
		slog.Warn("launcher update", "file", name, "error", err)
		return ""
	}
	asset, ok := assets.Get(name)
	if !ok {
		return ""
	}
	resp, err := u.get(ctx, pyjson.Str(pyjson.Get(asset, "url")), "application/octet-stream", true, false)
	if err != nil {
		slog.Warn("launcher update", "file", name, "error", err)
		return ""
	}
	closer.Check(resp.Body.Close())
	switch resp.StatusCode {
	case 301, 302, 303, 307, 308:
		if loc := resp.Header.Get("Location"); loc != "" {
			return loc
		}
	}
	slog.Warn("launcher update", "file", name, "status", resp.StatusCode)
	return ""
}

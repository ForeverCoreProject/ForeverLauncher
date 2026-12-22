// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package curseforge is CurseForge as a second addon source for the launcher, through the website.
//
// The API key stays here (CURSEFORGE_API_KEY, from the curseforge Kubernetes secret): the launcher never sees it, and
// CurseForge wants the key for file downloads too, so the website also proxies the download. Results are filtered to
// WoW Forever (CurseForge's game version type 88568) and shaped like the server's own catalog entries (package
// addons), with source "curseforge".
//
// API reference: https://docs.curseforge.com/rest-api (base https://api.curseforge.com, header x-api-key). Where the
// page is silent (what a null downloadUrl means, the names of the sort fields) the code takes the safe reading: no
// downloadUrl, or allowModDistribution false, means not installable from here, only viewable on curseforge.com.
package curseforge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// API is CurseForge's API.
const API = "https://api.curseforge.com"

const (
	gameWoW     = 1
	hashSHA1    = 1 // HashAlgo: 1 Sha1, 2 Md5
	release     = 1 // FileReleaseType: 1 Release, 2 Beta, 3 Alpha
	maxDownload = 160 * 1024 * 1024
	cacheFor    = 300 * time.Second
	// versionTypeField names the game version type in the API's queries and answers.
	versionTypeField = "gameVersionTypeId"
)

// VersionType is CurseForge's game version type of WoW Forever (CURSEFORGE_VERSION_TYPE).
var VersionType = func() int64 {
	if v, err := strconv.ParseInt(py.Strip(os.Getenv("CURSEFORGE_VERSION_TYPE")), 10, 64); err == nil {
		return v
	}
	return 88568
}()

// sortFields are ModsSearchSortField values (the reference lists 1-12 without names; these are CurseForge's
// long-standing ones).
var sortFields = map[string]int{"popular": 2, "updated": 3, "name": 4, "downloads": 6}

// SafeFolder is an addon folder the launcher may write.
var SafeFolder = regexp.MustCompile(`^[A-Za-z0-9!_][A-Za-z0-9!_. -]{0,63}\z`)

// cdnHosts are where CurseForge serves files from; a download URL anywhere else is refused.
var cdnHosts = []string{"forgecdn.net", "curseforge.com"}

// APIKey is CURSEFORGE_API_KEY, read on every call.
func APIKey() string { return py.Strip(os.Getenv("CURSEFORGE_API_KEY")) }

// Enabled reports whether CurseForge is set up.
func Enabled() bool { return APIKey() != "" }

// Error is CurseForge refusing or failing; the message is fit to show.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

type cached struct {
	at   time.Time
	data any
}

// Client is a small cached client.
type Client struct {
	// HTTP makes the requests; tests stand in for api.curseforge.com with its Transport.
	HTTP  *http.Client
	cache map[string]cached
	Key   string
	API   string
	mu    sync.Mutex
}

// New is a client with the key; an empty key reads CURSEFORGE_API_KEY.
func New(key string) *Client {
	if key == "" {
		key = APIKey()
	}
	return &Client{Key: key, API: API, HTTP: &http.Client{Timeout: 15 * time.Second}, cache: map[string]cached{}}
}

func (c *Client) get(ctx context.Context, path string, params url.Values, body any) (any, error) {
	key := path + "?" + params.Encode() + "&" + fmt.Sprint(body)
	c.mu.Lock()
	hit, ok := c.cache[key]
	c.mu.Unlock()
	if ok && time.Since(hit.at) < cacheFor {
		return hit.data, nil
	}
	u := c.API + path
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	method, reader := http.MethodGet, io.Reader(nil)
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		method, reader = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", c.Key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { closer.Check(resp.Body.Close()) }()
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return nil, fail("CurseForge refused this server's API key (not approved for WoW addons yet?)")
	case resp.StatusCode == http.StatusNotFound:
		return nil, fail("not found on CurseForge")
	case resp.StatusCode >= 400:
		return nil, fail("CurseForge answered %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	doc, err := pyjson.Decode(raw)
	if err != nil {
		return nil, err
	}
	data := pyjson.Get(doc, "data")
	c.mu.Lock()
	c.cache[key] = cached{time.Now(), data}
	c.mu.Unlock()
	return data, nil
}

func list(v any) []any {
	l := pyjson.As[[]any](v)
	return l
}

func isForever(f any) bool {
	for _, v := range list(pyjson.Get(f, "sortableGameVersions")) {
		if pyjson.EqInt(pyjson.Get(v, versionTypeField), VersionType) {
			return true
		}
	}
	return false
}

func getOr(v any, key string, def any) any {
	if pyjson.Has(v, key) {
		return pyjson.Get(v, key)
	}
	return def
}

// foreverFile is the newest WoW Forever file of a mod: a release if there is one, else the newest of any kind.
func (c *Client) foreverFile(ctx context.Context, mod any) (any, error) {
	var files []any
	for _, f := range list(pyjson.Get(mod, "latestFiles")) {
		if isForever(f) && pyjson.Truthy(getOr(f, "isAvailable", true)) {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		path := "/v1/mods/" + pyjson.Str(pyjson.Get(mod, "id")) + "/files"
		params := url.Values{versionTypeField: {strconv.FormatInt(VersionType, 10)}, "pageSize": {"5"}}
		data, err := c.get(ctx, path, params, nil)
		if _, refused := err.(*Error); refused { //nolint:errorlint // only CurseForge's own refusals mean "none"
			return nil, nil //nolint:nilnil // no file, as the Python returned None
		}
		if err != nil {
			return nil, err
		}
		files = list(data)
	}
	if len(files) == 0 {
		return nil, nil //nolint:nilnil // no file
	}
	files = append([]any(nil), files...)
	rank := func(f any) (bool, string) {
		return pyjson.EqInt(pyjson.Get(f, "releaseType"), release), pyjson.Str(pyjson.Or(pyjson.Get(f, "fileDate"), ""))
	}
	sort.SliceStable(files, func(i, j int) bool { // sorted(reverse=True): greater first, ties keep their order
		ri, di := rank(files[i])
		rj, dj := rank(files[j])
		if ri != rj {
			return ri
		}
		return di > dj
	})
	return files[0], nil
}

// Entries is each mod with a Forever file, as catalog entries.
func (c *Client) Entries(ctx context.Context, mods []any) ([]any, error) {
	out := []any{}
	for _, mod := range mods {
		f, err := c.foreverFile(ctx, mod)
		if err != nil {
			return nil, err
		}
		if f != nil {
			out = append(out, ToEntry(mod, f))
		}
	}
	return out, nil
}

// Search is the Forever addons matching query, sorted by sort, page by page of 50.
func (c *Client) Search(ctx context.Context, query, sortBy string, page *big.Int) ([]any, error) {
	field, ok := sortFields[sortBy]
	if !ok {
		field = 2
	}
	order := "desc"
	if sortBy == "name" {
		order = "asc"
	}
	index := new(big.Int).Mul(page, big.NewInt(50))
	if page.Sign() < 0 {
		index.SetInt64(0)
	}
	params := url.Values{
		"gameId": {strconv.Itoa(gameWoW)}, versionTypeField: {strconv.FormatInt(VersionType, 10)},
		"sortField": {strconv.Itoa(field)}, "sortOrder": {order}, "pageSize": {"50"}, "index": {index.String()},
	}
	if query != "" {
		params.Set("searchFilter", py.Head(query, 100))
	}
	data, err := c.get(ctx, "/v1/mods/search", params, nil)
	if err != nil {
		return nil, err
	}
	return c.Entries(ctx, list(data))
}

// Featured is CurseForge's featured, popular and recently updated Forever addons, each once.
func (c *Client) Featured(ctx context.Context) ([]any, error) {
	body := map[string]any{"gameId": gameWoW, "excludedModIds": []int{}, versionTypeField: VersionType}
	data, err := c.get(ctx, "/v1/mods/featured", nil, body)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var mods []any
	for _, g := range []struct {
		name string
		flag bool
	}{{"featured", true}, {"popular", false}, {"recentlyUpdated", false}} {
		for _, m := range list(pyjson.Get(data, g.name)) {
			id := pyjson.Repr(pyjson.Get(m, "id"))
			if seen[id] {
				continue
			}
			seen[id] = true
			o, ok := m.(*pyjson.Object)
			if !ok {
				continue
			}
			c := o.Copy()
			c.Set("isFeatured", g.flag || pyjson.Truthy(getOr(m, "isFeatured", false)))
			mods = append(mods, c)
		}
	}
	return c.Entries(ctx, mods)
}

// Mod is one addon with its description and the changelog of its Forever file, for the launcher's addon page.
func (c *Client) Mod(ctx context.Context, modID *big.Int) (any, error) {
	mod, err := c.get(ctx, "/v1/mods/"+modID.String(), nil, nil)
	if err != nil {
		return nil, err
	}
	f, err := c.foreverFile(ctx, mod)
	if err != nil {
		return nil, err
	}
	if f == nil {
		return nil, fail("this addon has no WoW Forever file")
	}
	entry := ToEntry(mod, f)
	if d, err := c.get(ctx, "/v1/mods/"+modID.String()+"/description", nil, nil); err == nil {
		entry.Set("description", HTMLToText(pyjson.Text(d)))
	} else if _, refused := err.(*Error); !refused { //nolint:errorlint // only refusals are skipped
		return nil, err
	}
	fileID := pyjson.Str(pyjson.Get(f, "id"))
	if d, err := c.get(ctx, "/v1/mods/"+modID.String()+"/files/"+fileID+"/changelog", nil, nil); err == nil {
		entry.Set("changelog", HTMLToText(pyjson.Text(d)))
	} else if _, refused := err.(*Error); !refused { //nolint:errorlint // only refusals are skipped
		return nil, err
	}
	return entry, nil
}

func eqBig(v any, n *big.Int) bool {
	num, ok := v.(json.Number)
	if !ok {
		return n.IsInt64() && pyjson.EqInt(v, n.Int64())
	}
	f, ok := new(big.Float).SetString(string(num))
	return ok && f.Cmp(new(big.Float).SetInt(n)) == 0
}

// Download is the file's bytes, fetched here with the key: only files of that mod, from CurseForge's CDN.
func (c *Client) Download(ctx context.Context, modID, fileID *big.Int) ([]byte, error) {
	mod, err := c.get(ctx, "/v1/mods/"+modID.String(), nil, nil)
	if err != nil {
		return nil, err
	}
	if v, ok := pyjson.Get(mod, "allowModDistribution").(bool); ok && !v {
		return nil, fail("the author doesn't allow downloads outside curseforge.com")
	}
	base := "/v1/mods/" + modID.String() + "/files/" + fileID.String()
	f, err := c.get(ctx, base, nil, nil)
	if err != nil {
		return nil, err
	}
	if !eqBig(pyjson.Get(f, "modId"), modID) {
		return nil, fail("that file isn't part of that addon")
	}
	link := pyjson.Get(f, "downloadUrl")
	if !pyjson.Truthy(link) {
		if link, err = c.get(ctx, base+"/download-url", nil, nil); err != nil {
			return nil, err
		}
	}
	u := pyjson.Text(link)
	if u == "" || !CDNURL(u) {
		return nil, fail("CurseForge gave no download for this file")
	}
	return c.fetch(ctx, u)
}

// fetch follows redirects by hand, so every hop stays on CurseForge's hosts.
func (c *Client) fetch(ctx context.Context, u string) ([]byte, error) {
	client := &http.Client{
		Transport:     c.HTTP.Transport,
		Timeout:       120 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var status int
	for range 5 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
		if err != nil {
			return nil, err
		}
		req.Header.Set("x-api-key", c.Key)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		status = resp.StatusCode
		switch status {
		case 301, 302, 303, 307, 308:
			closer.Check(resp.Body.Close())
			u = resp.Header.Get("Location")
			if !CDNURL(u) {
				return nil, fail("the download left CurseForge's servers; refused")
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
		closer.Check(resp.Body.Close())
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fail("the download answered %d", status)
		}
		if len(data) > maxDownload {
			return nil, fail("the download is too large")
		}
		return data, nil
	}
	return nil, fail("the download answered %d", status)
}

// Hostname is urlparse(u).hostname: the netloc without its user, port and IPv6 brackets, lower-cased.
func Hostname(netloc string) string {
	if i := strings.LastIndex(netloc, "@"); i >= 0 {
		netloc = netloc[i+1:]
	}
	if strings.HasPrefix(netloc, "[") {
		if end := strings.Index(netloc, "]"); end > 0 {
			return strings.ToLower(netloc[1:end])
		}
	}
	host, _, _ := strings.Cut(netloc, ":")
	return strings.ToLower(host)
}

// CDNURL reports whether u is an https URL on CurseForge's file hosts.
func CDNURL(u string) bool {
	p := py.URLParse(u, "")
	host := Hostname(p.Netloc)
	if p.Scheme != "https" {
		return false
	}
	for _, h := range cdnHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

func head(v any, n int) []any {
	l := list(v)
	if len(l) > n {
		return l[:n]
	}
	return l
}

// ToEntry is a CurseForge mod and its Forever file as a launcher catalog entry.
func ToEntry(mod, f any) *pyjson.Object {
	modules := list(pyjson.Get(f, "modules"))
	folders := make([]any, 0, len(modules))
	for _, m := range modules {
		folders = append(folders, getOr(m, "name", ""))
	}
	sha1 := any("")
	for _, h := range list(pyjson.Get(f, "hashes")) {
		if pyjson.EqInt(pyjson.Get(h, "algo"), hashSHA1) {
			sha1 = getOr(h, "value", "")
			break
		}
	}
	allow, isBool := pyjson.Get(mod, "allowModDistribution").(bool)
	distributable := (!isBool || allow) && pyjson.Truthy(getOr(f, "downloadUrl", true))
	installable := len(folders) > 0 && pyjson.Truthy(sha1) && distributable
	for _, x := range folders {
		if !SafeFolder.MatchString(pyjson.Text(x)) {
			installable = false
		}
	}
	links := pyjson.Or(pyjson.Get(mod, "links"), pyjson.NewObject())
	named := head(pyjson.Get(mod, "authors"), 2)
	authors := make([]string, 0, len(named))
	for _, a := range named {
		authors = append(authors, pyjson.Str(getOr(a, "name", "")))
	}
	modID, fileID := pyjson.Str(pyjson.Get(mod, "id")), pyjson.Str(pyjson.Get(f, "id"))
	download := ""
	if installable {
		download = "/api/curseforge/download/" + modID + "/" + fileID
	}
	categories := head(pyjson.Get(mod, "categories"), 3)
	tags := make([]any, 0, len(categories))
	for _, cat := range categories {
		tags = append(tags, getOr(cat, "name", ""))
	}
	return pyjson.Obj(
		"id", "cf-"+modID,
		"source", "curseforge",
		"name", getOr(mod, "name", ""),
		"author", strings.Join(authors, ", "),
		"summary", getOr(mod, "summary", ""),
		"version", pyjson.Or(pyjson.Or(pyjson.Get(f, "displayName"), pyjson.Get(f, "fileName")), fileID),
		"download", download,
		"sha256", "",
		"sha1", sha1,
		"size", pyjson.Or(pyjson.Get(f, "fileLength"), 0),
		"icon", getOr(pyjson.Or(pyjson.Get(mod, "logo"), pyjson.NewObject()), "thumbnailUrl", ""),
		"homepage", getOr(links, "websiteUrl", ""),
		"tags", tags,
		"folders", folders,
		"featured", pyjson.Truthy(pyjson.Get(mod, "isFeatured")),
		"updated", py.Head(pyjson.Str(pyjson.Or(pyjson.Get(f, "fileDate"), "")), 10),
		"screenshots", gallery.Listed(pyjson.Get(mod, "screenshots"), ""),
		"downloads", pyjson.Or(pyjson.Get(mod, "downloadCount"), 0),
		"installable", installable,
	)
}

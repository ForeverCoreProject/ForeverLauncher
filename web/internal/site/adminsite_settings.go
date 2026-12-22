// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyyaml"
)

// The Settings tab (web/app/admin_settings.py): a realm's whitelisted settings (adminapi.Settings), read from its
// ConfigMaps in the cluster and changed through a pull request on the site repo (ForeverDeploy tools/gitops.py:
// settings/<app>/forever-env.yaml and overrides.yaml, ConfigMap patches the realm's overlay names). Merged and synced
// by Argo CD, a change takes effect when the realm restarts. Nothing here writes to the cluster.
//
// The site repo is the one Argo CD deploys from (an application's spec.source.repoURL on GitHub), or SETTINGS_REPO
// (owner/name). It needs GITHUB_TOKEN, a token that may write contents and open pull requests there; without it the
// tab shows the settings and changes nothing.

// settingError is admin_settings.Failed: GitHub or the site repo refused, in words for the administrator.
type settingError struct{ msg string }

func (f *settingError) Error() string { return f.msg }

func (a *AdminSite) settingsEnabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settingsRepo != "" && a.opts.githubToken != ""
}

func (a *AdminSite) repo() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settingsRepo
}

var githubURL = regexp.MustCompile(`^https://github\.com/([\w.-]+/[\w.-]+?)(?:\.git)?/?\z`)

// useRepoOf takes the site repo from Argo CD's applications when SETTINGS_REPO does not name one; once found, it is
// kept.
func (a *AdminSite) useRepoOf(applications []any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.settingsRepo != "" {
		return
	}
	for _, app := range applications {
		if m := githubURL.FindStringSubmatch(pyjson.Text(get(app, "spec", "source", "repoURL"))); m != nil {
			a.settingsRepo = m[1]
			return
		}
	}
}

// appOf is the realm's Argo CD application, and its folder under settings/: <group>-<ruleset>.
func appOf(group, world string) string { return group + "-" + strings.TrimPrefix(world, "world-") }

// settingLabels are the settings' names on the page.
var settingLabels = map[string]string{
	"Playerbot.World.Enable":           "Bots in the world",
	"Playerbot.World.MaxBots":          "Most bots on the realm",
	"Playerbot.World.BotsPerPlayer":    "Bots per player",
	"Playerbot.World.CityBots":         "Bots in each capital",
	"Playerbot.World.ZoneBots":         "Bots in each zone",
	"Playerbot.World.CitySpawnPerTick": "Capital bots spawned per second",
	"AuctionHouseBot.Seller.Enabled":   "Auction house seller bot",
	"BOT_BRIDGE":                       "Bots talk through the chat model",
	"BOT_SWEARING":                     "Bots may swear",
	"BOT_BRIDGE_MODEL":                 "Chat model",
	"Rate.XP.Kill":                     "Experience from kills",
	"Rate.XP.Quest":                    "Experience from quests",
	"Rate.XP.Explore":                  "Experience from exploring",
	"Rate.Drop.Money":                  "Money dropped",
	"Rate.Reputation.Gain":             "Reputation gained",
	"MMAP_PATHFINDING":                 "Pathfinding (mmaps)",
}

func label(key string) string {
	if l, ok := settingLabels[key]; ok {
		return l
	}
	return key
}

// settingItem is a setting as the tab shows it: its value now in the cluster, or its default.
type settingItem struct {
	Value, Default, Min, Max any
	Key, Label, Type         string
	Set                      bool
}

// The template's view of an item.
func (s settingItem) On() bool     { return pyjson.Truthy(s.Value) }
func (s settingItem) HasMin() bool { return s.Min != nil }
func (s settingItem) HasMax() bool { return s.Max != nil }

type settingGroup struct {
	ID, Title string
	Settings  []settingItem
}

// cmText is a ConfigMap's data value: the text, or nil.
func cmText(data *pyjson.Object, key string) *string {
	v, ok := data.Get(key)
	if !ok || v == nil {
		return nil
	}
	s := pyjson.Str(v)
	return &s
}

// currentSettings is the settings by group, each with its value now in the cluster.
func currentSettings(envCM, overridesCM any) []settingGroup {
	env := pyjson.As[*pyjson.Object](pyjson.Get(envCM, "data"))
	over := adminapi.OverrideValues(pyjson.Text(pyjson.Get(pyjson.Get(overridesCM, "data"), adminapi.OverridesKey)))
	var out []settingGroup
	for _, group := range adminapi.Groups() {
		var list []settingItem
		for _, s := range adminapi.Settings {
			if s.Group != group || s.Key == "REALM_NAME" || s.Key == "CLIENT_BUILD" { // the realm's identity
				continue
			}
			var text *string
			if s.Source == "env" {
				text = cmText(env, s.Key)
			} else if v, ok := over[s.Key]; ok {
				text = &v
			}
			value := adminapi.Parse(s, text)
			item := settingItem{
				Key: s.Key, Label: label(s.Key), Type: s.Type, Value: value, Default: s.Default,
				Min: s.Min, Max: s.Max, Set: value != nil,
			}
			if value == nil {
				item.Value = s.Default
			}
			list = append(list, item)
		}
		if len(list) > 0 {
			out = append(out, settingGroup{ID: group, Title: py.Capitalize(group), Settings: list})
		}
	}
	return out
}

// pyEqual is Python's == of two setting values: bool, int (int or *big.Int), float64 or string.
func pyEqual(a, b any) bool {
	num := func(v any) (*big.Float, bool) {
		switch t := v.(type) {
		case bool:
			if t {
				return big.NewFloat(1), true
			}
			return big.NewFloat(0), true
		case int:
			return new(big.Float).SetInt64(int64(t)), true
		case *big.Int:
			return new(big.Float).SetInt(t), true
		case json.Number:
			f, ok := new(big.Float).SetString(string(t))
			return f, ok
		case float64:
			if math.IsNaN(t) || math.IsInf(t, 0) {
				return nil, false
			}
			return big.NewFloat(t), true
		}
		return nil, false
	}
	if x, ok := num(a); ok {
		if y, ok := num(b); ok {
			return x.Cmp(y) == 0
		}
		return false
	}
	if sa, ok := a.(string); ok {
		sb, ok := b.(string)
		return ok && sa == sb
	}
	if fa, ok := a.(float64); ok { // inf == inf; NaN never equals
		fb, ok := b.(float64)
		return ok && fa == fb
	}
	return false
}

type settingChange struct{ key, value string }

// wanted is the form's values that differ from now, as the text to store; *adminapi.InvalidError for a bad one.
func wanted(form map[string]string, now []settingGroup) ([]settingChange, error) {
	var changes []settingChange
	for _, group := range now {
		for _, item := range group.Settings {
			s := adminapi.ByKey[item.Key]
			raw, present := form[item.Key]
			var value any
			switch {
			case s.Type == "bool":
				value = present && raw == "on"
			case !present || py.Strip(raw) == "":
				continue
			case s.Type == "int":
				n, ok := py.Int(raw)
				if !ok {
					return nil, &adminapi.InvalidError{Key: s.Key, Reason: "not_int"}
				}
				value = json.Number(n.String())
			case s.Type == "float":
				f, ok := py.Float(raw)
				if !ok {
					return nil, &adminapi.InvalidError{Key: s.Key, Reason: "not_number"}
				}
				value = f
			default:
				value = py.Strip(raw)
			}
			if pyEqual(value, item.Value) {
				continue
			}
			text, bad := adminapi.Validate(s, value)
			if bad != nil {
				return nil, bad
			}
			changes = append(changes, settingChange{s.Key, text})
		}
	}
	return changes, nil
}

// errNotText is what Python raised for a YAML file whose data holds something other than text: a server error.
var errNotText = errors.New("a ConfigMap value that is not text")

// yamlTruthy is Python's bool() of a loaded YAML value.
func yamlTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int64:
		return t != 0
	case *big.Int:
		return t.Sign() != 0
	case float64:
		return t != 0
	case []any:
		return len(t) > 0
	case *pyyaml.Map:
		return t.Len() > 0
	}
	return true
}

// newFiles is settings/<app>/*.yaml with the changes made, from what the repo has (nil: the file is missing).
func newFiles(app string, files map[string]any, liveOverrides string, changes []settingChange) ([][2]string, error) {
	var out [][2]string
	for _, name := range []string{fileEnv, "overrides"} {
		var data []settingChange
		for _, c := range changes {
			if (name == fileEnv) == (adminapi.ByKey[c.key].Source == "env") {
				data = append(data, c)
			}
		}
		if len(data) == 0 {
			continue
		}
		if !yamlTruthy(files[name]) {
			return nil, &settingError{fmt.Sprintf("settings/%s/%s.yaml is not in the site repo: run make gitops there first.",
				app, name)}
		}
		doc, ok := files[name].(*pyyaml.Map)
		if !ok {
			return nil, errNotText // doc.get of a document that is not a mapping
		}
		storedValue, _ := doc.Get("data")
		stored := &pyyaml.Map{}
		if m, isMap := storedValue.(*pyyaml.Map); isMap {
			stored = m.Copy()
		} else if yamlTruthy(storedValue) {
			return nil, errNotText // dict() of something that is not a mapping
		}
		if name == fileEnv {
			for _, c := range data {
				stored.Set(c.key, c.value)
			}
		} else {
			// the site's file replaces the realm's whole overrides: the first change starts from what runs now
			text := liveOverrides
			if v, has := stored.Get(adminapi.OverridesKey); has {
				s, isText := v.(string)
				if !isText {
					return nil, errNotText
				}
				text = s
			}
			list := make([]adminapi.Change, len(data))
			for i, c := range data {
				list[i] = adminapi.Change{Key: c.key, Value: c.value}
			}
			stored.Set(adminapi.OverridesKey, adminapi.EditOverrides(text, list))
		}
		whole := doc.Copy()
		whole.Set("data", stored)
		text, err := dumpSettings(whole)
		if err != nil {
			return nil, err
		}
		out = append(out, [2]string{"settings/" + app + "/" + name + ".yaml", text})
	}
	return out, nil
}

// dumpSettings writes a settings file: its comment, then the document, each multi-line value as a literal block.
func dumpSettings(doc *pyyaml.Map) (string, error) {
	whole := doc.Copy()
	data := &pyyaml.Map{}
	d, _ := doc.Get("data")
	if m, isMap := d.(*pyyaml.Map); isMap {
		for _, k := range m.Keys() {
			v, _ := m.Get(k)
			s, isText := v.(string)
			if !isText {
				return "", errNotText // '\n' in a value that is not text
			}
			if strings.Contains(s, "\n") {
				data.Set(k, pyyaml.Block(s))
			} else {
				data.Set(k, s)
			}
		}
	} else if yamlTruthy(d) {
		return "", errNotText
	}
	whole.Set("data", data)
	text, err := pyyaml.Dump(whole)
	if err != nil {
		return "", err
	}
	return "# Changed by the admin page's Settings tab (or by hand): this realm's settings on this site.\n" + text, nil
}

// github is one call of the GitHub API: its decoded answer, or *settingError.
func (a *AdminSite) github(ctx context.Context, method, path string, params [][2]string, payload any) (any, error) {
	var reader io.Reader
	if payload != nil {
		data, err := pyjson.Marshal(payload)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	target := a.githubURL + path
	if len(params) > 0 {
		pairs := make([]string, 0, 2*len(params))
		for _, p := range params {
			pairs = append(pairs, p[0], p[1])
		}
		target += "?" + py.URLEncode(pairs...)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.opts.githubToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := a.GitHubHTTP
	if client == nil {
		client = &http.Client{Timeout: githubTimeout, CheckRedirect: noRedirects}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, &settingError{fmt.Sprintf("GitHub cannot be reached (%s).", adminapi.ErrorName(err))}
	}
	defer func() { closer.Check(res.Body.Close()) }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, &settingError{fmt.Sprintf("GitHub cannot be reached (%s).", adminapi.ErrorName(err))}
	}
	if res.StatusCode >= 300 {
		message, err := githubMessage(res, data)
		if err != nil {
			return nil, err
		}
		return nil, &settingError{py.Strip(fmt.Sprintf("GitHub refused it: HTTP %d %s", res.StatusCode, message))}
	}
	if len(data) == 0 {
		return pyjson.NewObject(), nil
	}
	return pyjson.Loads(data)
}

// b64decode is base64.b64decode without validation: characters outside the alphabet (GitHub's line breaks) are
// dropped first.
func b64decode(s string) ([]byte, error) {
	var b strings.Builder
	for _, c := range s {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' {
			b.WriteRune(c)
		}
	}
	clean := strings.TrimRight(b.String(), "=")
	return base64.RawStdEncoding.DecodeString(clean)
}

// readSettings is settings/<app>/*.yaml on the branch: each document (nil when missing) and its blob sha.
func (a *AdminSite) readSettings(ctx context.Context, app string) (docs, shas map[string]any, err error) {
	docs, shas = map[string]any{}, map[string]any{}
	repo := a.repo()
	for _, name := range []string{fileEnv, "overrides"} {
		found, err := a.github(ctx, http.MethodGet, "/repos/"+repo+"/contents/settings/"+app+"/"+name+".yaml",
			[][2]string{{"ref", a.opts.settingsBranch}}, nil)
		var failed *settingError
		if errors.As(err, &failed) && strings.Contains(failed.msg, "HTTP 404") {
			docs[name], shas[name] = nil, nil
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if !pyjson.Has(found, "content") || !pyjson.Has(found, "sha") {
			return nil, nil, errors.New("GitHub's answer has no content or sha")
		}
		raw, err := b64decode(pyjson.Text(pyjson.Get(found, "content")))
		if err != nil {
			return nil, nil, err
		}
		doc, err := pyyaml.Load(raw)
		if err != nil {
			return nil, nil, err
		}
		docs[name], shas[name] = doc, pyjson.Get(found, "sha")
	}
	return docs, shas, nil
}

// propose opens the pull request and returns its URL.
func (a *AdminSite) propose(ctx context.Context, app, realmName, who string, changes []settingChange,
	liveOverrides string,
) (string, error) {
	docs, shas, err := a.readSettings(ctx, app)
	if err != nil {
		return "", err
	}
	files, err := newFiles(app, docs, liveOverrides, changes)
	if err != nil {
		return "", err
	}
	repo := a.repo()
	branch := "admin/settings-" + app + "-" + a.Now().UTC().Format("20060102-150405")
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = label(c.key) + " " + c.value
	}
	summary := strings.Join(parts, ", ")
	head, err := a.github(ctx, http.MethodGet, "/repos/"+repo+"/git/ref/heads/"+a.opts.settingsBranch, nil, nil)
	if err != nil {
		return "", err
	}
	sha := get(head, "object", "sha")
	if !pyjson.Has(pyjson.Get(head, "object"), "sha") {
		return "", errors.New("GitHub's ref has no object sha")
	}
	if _, err = a.github(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", nil,
		pyjson.Obj("ref", "refs/heads/"+branch, "sha", sha)); err != nil {
		return "", err
	}
	for _, f := range files {
		name := strings.TrimSuffix(f[0][strings.LastIndex(f[0], "/")+1:], ".yaml")
		if _, err = a.github(ctx, http.MethodPut, "/repos/"+repo+"/contents/"+f[0], nil, pyjson.Obj(
			"message", "settings: "+realmName+": "+summary, "branch", branch, "sha", shas[name],
			"content", base64.StdEncoding.EncodeToString([]byte(f[1])),
		)); err != nil {
			return "", err
		}
	}
	lines := make([]string, len(changes))
	for i, c := range changes {
		lines[i] = fmt.Sprintf("- %s (%#q): %s", label(c.key), c.key, c.value)
	}
	body := "Asked for on the admin page by " + who + ".\n\n" + strings.Join(lines, "\n") +
		fmt.Sprintf("\n\nAfter merging, sync the Argo CD application %#q (Releases tab), then restart %s (Realms tab).",
			app, realmName)
	pr, err := a.github(ctx, http.MethodPost, "/repos/"+repo+"/pulls", nil, pyjson.Obj(
		"title", py.Head("settings: "+realmName+": "+summary, 250), "head", branch, "base", a.opts.settingsBranch,
		"body", body,
	))
	if err != nil {
		return "", err
	}
	if !pyjson.Has(pr, "html_url") {
		return "", errors.New("GitHub's pull request has no html_url")
	}
	return pyjson.Str(pyjson.Get(pr, "html_url")), nil
}

// githubTimeout is admin_settings.client's timeout.
const githubTimeout = 20 * time.Second

// noRedirects is httpx's default: a redirect is the answer, not followed.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// githubMessage is the message of GitHub's JSON error, "" when its answer is not JSON. An answer that says it is JSON
// and is not, or is not an object, is a server error, as r.json().get raised it.
func githubMessage(res *http.Response, data []byte) (string, error) {
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return "", nil
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return "", err
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return "", errors.New("GitHub's error is not an object")
	}
	m, has := o.Get("message")
	if !has {
		return "", nil
	}
	return pyjson.Str(m), nil // a null message is None in the text, as the f-string wrote it
}

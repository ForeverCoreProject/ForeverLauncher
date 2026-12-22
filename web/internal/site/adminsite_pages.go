// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"embed"
	"fmt"
	"math/big"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"text/template"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/accounts"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// The admin page's templates are web/app/templates/admin's, one for one, in text/template: as on the public page,
// every value goes through esc (markupsafe's escape) and TestEveryAdminActionIsEscaped walks them. Jinja's extends is
// base's {{block}}s, its include and macro are {{template}}s of the same set.

//go:embed templates/admin/*.tmpl
var adminTemplateFiles embed.FS

// pyStr is Python's str() of a value a template writes.
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		return pyjson.FloatRepr(t)
	case *big.Int:
		return t.String()
	case fmt.Stringer:
		return t.String()
	}
	return fmt.Sprint(v)
}

var adminFuncs = template.FuncMap{
	"esc":        func(v any) string { return py.Escape(pyStr(v)) },
	"lower":      py.Lower,
	"upper":      py.Upper,
	"capitalize": py.Capitalize,
	"head":       py.Head,
	"replace":    strings.ReplaceAll,
	"join":       strings.Join,
	"urlquote":   func(s string) string { return py.Quote(s, "/") }, // Jinja's urlencode filter of a string
	"first": func(list []string, n int) []string {
		if len(list) > n {
			return list[:n]
		}
		return list
	},
	"last": func(i int, list any) bool { return i == reflect.ValueOf(list).Len()-1 },
	"typed": func(p *adminPage, verb string) typedArgs {
		return typedArgs{Realm: p.Realm, Verb: verb}
	},
}

// typedArgs is the realms page's typed(verb) macro's: the realm shown, and what typing its name allows.
type typedArgs struct {
	Realm *realmInfo
	Verb  string
}

var adminPages = func() map[string]*template.Template {
	baseSrc, err := adminTemplateFiles.ReadFile("templates/admin/base.html.tmpl")
	if err != nil {
		panic(err)
	}
	// Jinja drops a template's final newline (keep_trailing_newline is off)
	base := template.Must(template.New("base").Funcs(adminFuncs).Parse(strings.TrimSuffix(string(baseSrc), "\n")))
	pages := map[string]*template.Template{}
	for name, files := range map[string][]string{
		"sign-in":    {"sign-in"},
		pageRealms:   {pageRealms, "player-dialogs"},
		pageReleases: {pageReleases},
		pageActivity: {pageActivity},
		pagePlayers:  {pagePlayers, "player-dialogs"},
		pageAccounts: {pageAccounts},
		pageSettings: {pageSettings},
		pageConsole:  {pageConsole},
		pageCopy:     {pageCopy},
	} {
		t := template.Must(base.Clone())
		for _, f := range files {
			src, err := adminTemplateFiles.ReadFile("templates/admin/" + f + ".html.tmpl")
			if err != nil {
				panic(err)
			}
			template.Must(t.Parse(strings.TrimRight(string(src), "\n")))
		}
		pages[name] = t
	}
	return pages
}()

// The pages, and the tabs that show them.
const (
	pageRealms   = "realms"
	pageReleases = "releases"
	pageActivity = "activity"
	pagePlayers  = "players"
	pageAccounts = "accounts"
	pageSettings = "settings"
	pageConsole  = "console"
)

type adminTab struct{ Key, URL, Label string }

var adminTabs = []adminTab{
	{pageRealms, "/", "Realms"},
	{pagePlayers, pathPlayers, "Players"},
	{pageAccounts, "/accounts", "Accounts"},
	{pageReleases, "/releases", "Releases"},
	{pageSettings, "/settings", "Settings"},
	{pageCopy, pathCopy, "Copy character"},
	{pageConsole, "/console", "Console"},
	{pageActivity, "/activity", "Activity"},
}

// sessionView is what the templates read of the session.
type sessionView struct {
	Email, CSRF, LastPR string
	BnetID              int64
}

// adminPage is a page's context: base.html's, then each page's own.
type adminPage struct {
	Session       *sessionView
	Flash         *[2]string
	Realm         *realmInfo
	Asset         string
	Tab           string
	Step          string
	Email         string
	Error         string
	BackTo        string
	LiveStage     string
	Q             string
	UnbanOn       string
	Repo          string
	AppName       string
	Chosen        string
	Tabs          []adminTab
	Realms        []*realmInfo
	Groups        []realmGroup
	People        []*realmInfo
	Countdowns    []int
	Durations     [][2]string
	Apps          []appInfo
	Stages        []*stageInfo
	Recent        []activityRow
	Characters    []characterRow
	Copyable      []copyRow
	Unknown       []string
	Banned        []banRow
	Accounts      []accountRow
	Known         []accounts.Realm
	Levels        [][2]string
	SettingGroups []settingGroup
	Entries       []consoleEntry
	Restarting    int64
	BannedKnown   bool
	AccountsKnown bool
	More          bool
	Enabled       bool
}

type realmGroup struct {
	Grouper string
	List    []*realmInfo
}

// groupBy is Jinja's groupby('group'): sorted by group (stably), then grouped.
func groupBy(realms []*realmInfo) []realmGroup {
	sorted := slices.Clone(realms)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Group < sorted[j].Group })
	var out []realmGroup
	for _, r := range sorted {
		if len(out) == 0 || out[len(out)-1].Grouper != r.Group {
			out = append(out, realmGroup{Grouper: r.Group})
		}
		out[len(out)-1].List = append(out[len(out)-1].List, r)
	}
	return out
}

type activityRow struct{ Time, Who, Action, Text, Target, Result, Reason string }

// render is templates.TemplateResponse: the page, as HTML, with the asset version every page links its files with.
func (a *AdminSite) render(w http.ResponseWriter, name string, status int, p *adminPage) {
	p.Asset = a.assetVersion
	p.Tabs = adminTabs
	var out bytes.Buffer
	if err := adminPages[name].Execute(&out, p); err != nil {
		a.fail(w, name, err)
		return
	}
	body(w, status, "text/html; charset=utf-8", out.Bytes())
}

// view is a signed-in page: its tab, the session, and the last action's message, shown once.
func (a *AdminSite) view(w http.ResponseWriter, name string, s *adminSession, p *adminPage) {
	a.mu.Lock()
	p.Flash, s.flash = s.flash, nil
	p.Session = &sessionView{Email: s.email, CSRF: s.csrf, LastPR: s.lastPR, BnetID: s.bnetID}
	a.mu.Unlock()
	p.Tab = name
	a.render(w, name, http.StatusOK, p)
}

// signInAgain is why sign-in starts again: a key in the address, so a link cannot put its own text on the page.
var signInAgain = map[string]string{"expired": "Sign in again.", "codes": "Too many wrong codes: sign in again."}

// scenes is a realm's artwork, by its ruleset (our own scenes, the launcher's).
var scenes = map[string]string{"normal": "kingdom", "pvp": "runegate", "rp": "winter"}

func (a *AdminSite) realmsPage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		seeOther(w, "/sign-in")
		return
	}
	all, err := a.realms(r.Context())
	if err != nil {
		a.fail(w, pageRealms, err)
		return
	}
	for _, rl := range all {
		rl.Ruleset = strings.TrimPrefix(rl.Name, "world-")
		rl.Scene = scenes[rl.Ruleset]
		if rl.Scene == "" {
			rl.Scene = "kingdom"
		}
	}
	// no realm named: all of them, as cards
	key := query(r)[fieldRealm]
	p := &adminPage{Realms: all, Groups: groupBy(all), Countdowns: countdownChoices, Durations: durations}
	for _, rl := range all {
		if rl.Key == key {
			p.Realm = rl
			break
		}
	}
	p.People = all
	if p.Realm != nil {
		p.People = []*realmInfo{p.Realm}
		p.Restarting = a.countdown(p.Realm)
		p.BackTo = fieldRealm
	}
	a.view(w, pageRealms, found, p)
}

// countdown is the minutes until the restart announced from this page, or 0.
func (a *AdminSite) countdown(rl *realmInfo) int64 {
	key := [2]string{rl.Group, rl.Name}
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	at, ok := a.countdowns[key]
	if !ok || at < now {
		delete(a.countdowns, key)
		return 0
	}
	return max(1, pyRound((at-now)/60))
}

func (a *AdminSite) releasesPage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		seeOther(w, "/sign-in")
		return
	}
	apps, err := a.applications(r.Context())
	if err != nil {
		a.fail(w, "applications", err)
		return
	}
	stages, err := a.releases(r.Context())
	if err != nil {
		a.fail(w, pageReleases, err)
		return
	}
	a.view(w, pageReleases, found, &adminPage{Apps: apps, Stages: stages, LiveStage: a.opts.liveStage})
}

func auditText(o *pyjson.Object, key string) string {
	v, ok := o.Get(key)
	if !ok {
		return ""
	}
	return pyStr(v)
}

func (a *AdminSite) activityPage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		seeOther(w, "/sign-in")
		return
	}
	a.mu.Lock()
	rows := make([]activityRow, 0, len(a.recent))
	for i := len(a.recent) - 1; i >= 0; i-- {
		o := a.recent[i]
		rows = append(rows, activityRow{
			Time: auditText(o, "time"), Who: auditText(o, "who"), Action: auditText(o, "action"),
			Text: auditText(o, "text"), Target: auditText(o, "target"), Result: auditText(o, "result"),
			Reason: auditText(o, "reason"),
		})
	}
	a.mu.Unlock()
	a.view(w, pageActivity, found, &adminPage{Recent: rows})
}

func (a *AdminSite) consolePage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		seeOther(w, "/sign-in")
		return
	}
	all, err := a.realms(r.Context())
	if err != nil {
		a.fail(w, pageRealms, err)
		return
	}
	a.mu.Lock()
	entries := slices.Clone(found.console)
	a.mu.Unlock()
	slices.Reverse(entries)
	a.view(w, pageConsole, found, &adminPage{Realms: all, Chosen: query(r)[fieldRealm], Entries: entries})
}

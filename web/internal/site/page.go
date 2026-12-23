// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"context"
	_ "embed"
	"net/http"
	"strings"
	"text/template"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/i18n"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/launchernews"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

// The page is text/template, not html/template, and every value is escaped by hand with esc (markupsafe's escape).
// html/template escapes differently from Jinja (+ as &#43;, URLs rewritten, quotes as &#34; in other places), and the
// page must stay byte for byte what the Python website served. TestEveryActionIsEscaped walks the template's parse
// tree and fails on any output that is neither esc(...) nor one of the page's own HTML texts ($.T, JSTexts).

//go:embed templates/index.html.tmpl
var indexSource string

// escFuncs are the public pages' template functions: esc, and initial (a name's first letter, upper case, for esc).
var escFuncs = template.FuncMap{"esc": py.Escape, "initial": initial}

func initial(name string) string {
	r, _ := utf8.DecodeRuneInString(name)
	if r == utf8.RuneError {
		return ""
	}
	return strings.ToUpper(string(r))
}

var index = template.Must(template.Must(template.New("index").Funcs(escFuncs).
	// Jinja drops the template's final newline (keep_trailing_newline is off)
	Parse(strings.TrimSuffix(indexSource, "\n"))).Parse(accountMenuSource))

//go:embed templates/account-menu.html.tmpl
var accountMenuSource string

// accountMenu is the bar's Account menu, on the home page and the account overview: log in or create an account,
// or the signed-in player's name, BattleTag number and e-mail, and logging out.
type accountMenu struct {
	Lang, Name, Tag, Email, CSRF string
	SignedIn, CopyOpen           bool
}

// T is a text of the menu's language, as HTML.
func (m *accountMenu) T(key string, values ...any) string { return i18n.T(m.Lang, key, values...) }

// menuOf is the menu for a session, or for nobody signed in when found is nil.
func (s *Site) menuOf(lang string, found *playerSession) *accountMenu {
	m := &accountMenu{Lang: lang, CopyOpen: s.copyOpen()}
	if found != nil {
		m.SignedIn, m.Email, m.CSRF = true, found.email, found.csrf
		m.Name, m.Tag, _ = strings.Cut(found.battleTag, "#")
		if m.Name == "" {
			m.Name, _, _ = strings.Cut(found.email, "@")
		}
	}
	return m
}

// status is the server's state on the page: nil when it was not asked (the sign-up's answers).
type status struct {
	PlayersKey string
	Players    int
	Online     bool
	Counted    bool
}

type download struct {
	ID        string
	Name      string
	Available bool
}

// pageData is what the page shows; T and JSTexts are its texts in its language.
type pageData struct {
	Status       *status
	Lang         string
	Languages    []i18n.Language
	ServerName   string
	GameVersion  string
	AssetVersion string
	Online       string
	Downloads    []download
	News         []launchernews.Post
	// CopyOpen shows the links to copy a character to the PTR.
	CopyOpen bool
	Menu     *accountMenu
}

// T is a text of the page's language, as HTML: its {name} fields filled with escaped values.
func (p *pageData) T(key string, values ...any) string { return i18n.T(p.Lang, key, values...) }

// JSTexts is the script's texts, as Jinja's tojson wrote them.
func (p *pageData) JSTexts() string { return i18n.JSTexts(p.Lang) }

// page is the home page, in the visitor's language; ?lang= is remembered in a cookie.
func (s *Site) page(ctx context.Context, w http.ResponseWriter, r *http.Request, code int, p *pageData) {
	q := query(r)
	queryLang, asked := q["lang"]
	p.Lang = i18n.PickLanguage(queryLang, cookie(r, "lang"), r.Header.Get("Accept-Language"))
	p.Languages = i18n.Languages
	p.ServerName, p.GameVersion, p.AssetVersion = s.cfg.ServerName, s.cfg.GameVersion, s.assetVersion
	var err error
	if p.Downloads, err = s.downloads(ctx); err != nil {
		s.fail(w, "downloads", err)
		return
	}
	p.News = launchernews.Load(s.cfg.NewsDir, p.Lang)
	p.CopyOpen = s.copyOpen()
	p.Menu = s.menuOf(p.Lang, s.playerSessionOf(r))
	switch {
	case p.Status == nil:
		p.Online = "unknown"
	case p.Status.Online:
		p.Online = "yes"
	default:
		p.Online = "no"
	}
	var out bytes.Buffer
	if err := index.Execute(&out, p); err != nil {
		s.fail(w, "page", err)
		return
	}
	if asked && i18n.Known(queryLang) {
		w.Header().Set("Set-Cookie", "lang="+queryLang+"; Max-Age=31536000; Path=/; SameSite=lax")
	}
	body(w, code, "text/html; charset=utf-8", out.Bytes())
}

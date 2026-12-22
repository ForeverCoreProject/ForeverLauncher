// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package launchernews is the news cards of the website's News section and of the launcher's home page (/api/news).
//
// They come from launcher_news.json in NEWS_DIR (in EKS the optional ConfigMap forever-breaking-news mounted there,
// beside the game's Breaking News files): a list of posts, newest first.
//
//	[
//	  {"tag": "Server", "title": "Welcome to the realm", "body": "Optional line under the title",
//	   "url": "https://play.example.com/blog/1", "image": "/static/img/post.png", "date": "2026-12-13",
//	   "locales": {"fr": {"tag": "Serveur", "title": "Bienvenue sur le royaume"}}}
//	]
//
// title is required; tag, body, url, image and date are optional. locales maps a language (fr, en, es, pt) to the
// fields that differ in it; the others are the item's own. Links are kept only when they are https://, http:// or a
// path on this website (/...). Texts are plain text, escaped when drawn.
//
// The file is read on every request, so changing it needs no restart. No file, a file that is not a list of posts,
// or one with no post that has a title means the built-in cards (news1... in i18n) on the website, and an empty
// /api/news, on which the launcher shows its own built-in cards.
package launchernews

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// File is the news file's name in the news folder.
const File = "launcher_news.json"

// MaxItems is the most posts served.
const MaxItems = 12

// Post is one news card. Its fields are in the order the website wrote them.
type Post struct {
	Tag   string `json:"tag"`
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Image string `json:"image"`
	Date  string `json:"date"`
}

var limits = []struct {
	set   func(*Post, string)
	field string
	limit int
}{
	{func(p *Post, s string) { p.Tag = s }, "tag", 60},
	{func(p *Post, s string) { p.Title = s }, "title", 200},
	{func(p *Post, s string) { p.Body = s }, "body", 600},
	{func(p *Post, s string) { p.URL = s }, "url", 500},
	{func(p *Post, s string) { p.Image = s }, "image", 500},
	{func(p *Post, s string) { p.Date = s }, "date", 40},
}

// Link reports whether s may be a card's link or image: http(s):// and a non-space, or a path on this website, with
// no whitespace anywhere (Python's ^(https?://[^\s]+|/(?!/)[^\s]*)\Z).
func Link(s string) bool {
	if strings.IndexFunc(s, py.IsSpace) >= 0 {
		return false
	}
	for _, p := range []string{"https://", "http://"} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			return rest != ""
		}
	}
	return strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//")
}

func post(item any, lang string) (Post, bool) {
	o, ok := item.(*pyjson.Object)
	if !ok {
		return Post{}, false
	}
	merged := o.Copy()
	if loc, ok := pyjson.Get(o, "locales").(*pyjson.Object); ok {
		if over, ok := pyjson.Get(loc, lang).(*pyjson.Object); ok {
			for _, k := range over.Keys() {
				v, _ := over.Get(k)
				merged.Set(k, v)
			}
		}
	}
	var p Post
	for _, f := range limits {
		if s, ok := pyjson.Get(merged, f.field).(string); ok {
			f.set(&p, py.Head(py.Strip(s), f.limit))
		}
	}
	if p.URL != "" && !Link(p.URL) {
		p.URL = ""
	}
	if p.Image != "" && !Link(p.Image) {
		p.Image = ""
	}
	return p, p.Title != ""
}

// Load is the posts in lang, or nil when the file is absent or holds none (the built-in cards are shown then).
func Load(newsDir, lang string) []Post {
	path := filepath.Join(newsDir, File)
	data, err := os.ReadFile(path) //nolint:gosec // a fixed name inside the operator's news folder
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
		return nil
	}
	if err != nil {
		slog.Warn("launcher news unreadable", "path", path, "error", err)
		return nil
	}
	text, ok := py.ReadText(data)
	if !ok {
		slog.Warn("launcher news is not UTF-8", "path", path)
		return nil
	}
	parsed, err := pyjson.Decode([]byte(text))
	if err != nil {
		slog.Warn("launcher news is not JSON", "path", path, "error", err)
		return nil
	}
	list, ok := parsed.([]any)
	if !ok {
		slog.Warn("launcher news is not a list of posts", "path", path)
		return nil
	}
	var posts []Post
	for _, item := range list {
		if p, ok := post(item, lang); ok {
			posts = append(posts, p)
		}
	}
	if len(posts) > MaxItems {
		posts = posts[:MaxItems]
	}
	return posts
}

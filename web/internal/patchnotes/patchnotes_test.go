// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package patchnotes

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
)

// test_patchnotes.py, against a stand-in GitHub serving /repos/<repo>/releases.

func release(tag, date, body string, draft bool) map[string]any {
	if body == "" {
		body = "- fixed things"
	}
	return map[string]any{
		"tag_name": tag, "name": "Forever " + tag, "published_at": date + "T10:00:00Z", "body": body,
		"html_url": "https://github.com/x/y/releases/tag/" + tag, "draft": draft, "prerelease": false,
	}
}

type fakeGitHub struct {
	repos map[string]any // repo -> releases, or an int status
	calls int
}

func (g *fakeGitHub) serve(r *http.Request) *http.Response {
	g.calls++
	for repo, answer := range g.repos {
		if r.URL.Path == "/repos/"+repo+"/releases" {
			if status, ok := answer.(int); ok {
				return fakehttp.JSON(status, map[string]any{"message": "nope"})
			}
			return fakehttp.JSON(200, answer)
		}
	}
	return fakehttp.JSON(404, map[string]any{})
}

type clock struct{ now float64 }

func newNotes(repos map[string]any, sources []Source, c *clock, pins map[string]string) (*PatchNotes, *fakeGitHub) {
	gh := &fakeGitHub{repos: repos}
	p := New(sources, "-", pins)
	p.token = ""
	p.HTTP = fakehttp.Client(gh.serve)
	if c == nil {
		c = &clock{10_000}
	}
	p.Clock = func() float64 { return c.now }
	return p, gh
}

var ctx = context.Background()

func pairs(notes []Note) [][2]string {
	out := make([][2]string, 0, len(notes))
	for _, n := range notes {
		out = append(out, [2]string{n.Kind, n.Version})
	}
	return out
}

func versions(notes []Note) []string {
	out := make([]string, 0, len(notes))
	for _, n := range notes {
		out = append(out, n.Version)
	}
	return out
}

func rels(r ...map[string]any) []any {
	out := make([]any, 0, len(r))
	for _, x := range r {
		out = append(out, x)
	}
	return out
}

func TestBothSourcesNewestFirstWithoutDrafts(t *testing.T) {
	p, _ := newNotes(map[string]any{
		"o/core": rels(
			release("v0.1.42", "2026-12-12", "## Raids\n- Hyjal", false),
			release("v0.1.43", "2026-12-20", "", true),
		),
		"o/launcher": rels(release("v1.1.0", "2026-12-13", "", false)),
	}, []Source{{"server", "o/core"}, {"launcher", "o/launcher"}}, nil, nil)
	got := p.Get(ctx)
	if !reflect.DeepEqual(pairs(got), [][2]string{{"launcher", "1.1.0"}, {"server", "0.1.42"}}) {
		t.Errorf("got %v", pairs(got))
	}
	if got[1].Body != "## Raids\n- Hyjal" || got[1].Date != "2026-12-12" {
		t.Errorf("got %+v", got[1])
	}
}

func TestVersionsComeFromPrefixedTags(t *testing.T) {
	for tag, want := range map[string]string{"v0.1.42": "0.1.42", "forever-0.1.42.1": "0.1.42.1", "init": "init"} {
		if got := VersionOf(tag); got != want {
			t.Errorf("VersionOf(%q) = %q", tag, got)
		}
	}
	p, _ := newNotes(map[string]any{"o/core": rels(release("forever-0.1.42", "2026-12-12", "", false))},
		[]Source{{"server", "o/core"}}, nil, nil)
	if v := p.Get(ctx)[0].Version; v != "0.1.42" {
		t.Error(v)
	}
}

func TestUnsetOrMalformedReposAreNotAsked(t *testing.T) {
	p, gh := newNotes(map[string]any{}, []Source{{"server", ""}, {"launcher", "not a repo/../x"}}, nil, nil)
	if got := p.Get(ctx); len(got) != 0 || gh.calls != 0 {
		t.Errorf("got %v, %d calls", got, gh.calls)
	}
}

func TestCachedThenRefreshed(t *testing.T) {
	c := &clock{10_000}
	p, gh := newNotes(
		map[string]any{"o/core": rels(release("v1", "2026-12-01", "", false))},
		[]Source{{"server", "o/core"}},
		c,
		nil,
	)
	p.Get(ctx)
	p.Get(ctx)
	if gh.calls != 1 {
		t.Errorf("calls %d", gh.calls)
	}
	c.now += CacheSeconds + 1
	p.Get(ctx)
	if gh.calls != 2 {
		t.Errorf("calls %d", gh.calls)
	}
}

func TestAFailingSourceKeepsItsLastNotes(t *testing.T) {
	c := &clock{10_000}
	repos := map[string]any{
		"o/core":     rels(release("v1", "2026-12-01", "", false)),
		"o/launcher": rels(release("v2", "2026-12-02", "", false)),
	}
	p, gh := newNotes(repos, []Source{{"server", "o/core"}, {"launcher", "o/launcher"}}, c, nil)
	p.Get(ctx)
	repos["o/core"] = 502
	repos["o/launcher"] = rels(release("v3", "2026-12-03", "", false), release("v2", "2026-12-02", "", false))
	c.now += CacheSeconds + 1
	if got := versions(p.Get(ctx)); !reflect.DeepEqual(got, []string{"3", "2", "1"}) {
		t.Errorf("got %v", got)
	}
	// the failure is retried within a minute, not ten
	calls := gh.calls
	c.now += 61
	p.Get(ctx)
	if gh.calls <= calls {
		t.Error("not retried")
	}
}

func TestAPinnedLauncherHidesNewerReleases(t *testing.T) {
	repos := map[string]any{
		"o/launcher": rels(
			release("v1.6.0", "2026-12-14", "", false),
			release("v1.5.0", "2026-12-10", "", false),
			release("v1.4.0", "2026-12-01", "", false),
		),
		"o/core": rels(release("v0.2.0", "2026-12-15", "", false)),
	}
	p, _ := newNotes(
		repos,
		[]Source{{"server", "o/core"}, {"launcher", "o/launcher"}},
		nil,
		map[string]string{"launcher": "v1.5.0"},
	)
	if got := pairs(
		p.Get(ctx),
	); !reflect.DeepEqual(
		got,
		[][2]string{{"server", "0.2.0"}, {"launcher", "1.5.0"}, {"launcher", "1.4.0"}},
	) {
		t.Errorf("got %v", got)
	}
}

func TestUnpinnedOrUnknownPinKeepsEveryRelease(t *testing.T) {
	repos := map[string]any{
		"o/launcher": rels(release("v1.6.0", "2026-12-14", "", false), release("v1.5.0", "2026-12-10", "", false)),
	}
	for _, pins := range []map[string]string{nil, {"launcher": ""}, {"launcher": "v0.9.0"}} {
		p, _ := newNotes(repos, []Source{{"launcher", "o/launcher"}}, nil, pins)
		if got := versions(p.Get(ctx)); !reflect.DeepEqual(got, []string{"1.6.0", "1.5.0"}) {
			t.Errorf("%v: got %v", pins, got)
		}
	}
}

func TestLongNotesAreCut(t *testing.T) {
	p, _ := newNotes(map[string]any{"o/core": rels(release("v1", "2026-12-01", strings.Repeat("x", MaxBody+50), false))},
		[]Source{{"server", "o/core"}}, nil, nil)
	if n := len(p.Get(ctx)[0].Body); n != MaxBody {
		t.Errorf("len %d", n)
	}
}

// test_validators.py: the allowlist refuses a trailing newline.
func TestRepoRefusesATrailingNewline(t *testing.T) {
	if !Repo.MatchString("ForeverCoreProject/ForeverCore") || Repo.MatchString("ForeverCoreProject/ForeverCore\n") ||
		Repo.MatchString("ForeverCoreProject/ForeverCore\r\n") {
		t.Error("Repo")
	}
}

"""Patch notes (app/patchnotes.py) against a stand-in GitHub serving /repos/<repo>/releases."""

import asyncio
import unittest

import httpx

from app import patchnotes


def release(tag, date, body="- fixed things", draft=False, name=None):
    return {"tag_name": tag, "name": name or f"Forever {tag}", "published_at": f"{date}T10:00:00Z", "body": body,
            "html_url": f"https://github.com/x/y/releases/tag/{tag}", "draft": draft, "prerelease": False}


class FakeGitHub:
    def __init__(self, repos):
        self.repos = repos   # repo -> list of releases, or an int status
        self.calls = 0

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.calls += 1
        for repo, answer in self.repos.items():
            if req.url.path == f"/repos/{repo}/releases":
                if isinstance(answer, int):
                    return httpx.Response(answer, json={"message": "nope"})
                return httpx.Response(200, json=answer)
        return httpx.Response(404, json={})


class Clock:
    def __init__(self):
        self.now = 10_000.0

    def __call__(self):
        return self.now


def make(repos, sources, clock=None, pins=None):
    gh = FakeGitHub(repos)
    notes = patchnotes.PatchNotes(sources, token="", transport=httpx.MockTransport(gh), clock=clock or Clock(), pins=pins)
    return notes, gh


class PatchNotesTest(unittest.TestCase):
    def test_both_sources_newest_first_without_drafts(self):
        notes, _ = make({
            "o/core": [release("v0.1.42", "2026-12-12", "## Raids\n- Hyjal"), release("v0.1.43", "2026-12-20", draft=True)],
            "o/launcher": [release("v1.1.0", "2026-12-13")],
        }, {"server": "o/core", "launcher": "o/launcher"})
        got = asyncio.run(notes.get())
        self.assertEqual([(n["kind"], n["version"]) for n in got], [("launcher", "1.1.0"), ("server", "0.1.42")])
        self.assertEqual(got[1]["body"], "## Raids\n- Hyjal")
        self.assertEqual(got[1]["date"], "2026-12-12")

    def test_versions_come_from_prefixed_tags(self):
        self.assertEqual(patchnotes.version_of("v0.1.42"), "0.1.42")
        self.assertEqual(patchnotes.version_of("forever-0.1.42.1"), "0.1.42.1")
        self.assertEqual(patchnotes.version_of("init"), "init")
        notes, _ = make({"o/core": [release("forever-0.1.42", "2026-12-12")]}, {"server": "o/core"})
        self.assertEqual(asyncio.run(notes.get())[0]["version"], "0.1.42")

    def test_unset_or_malformed_repos_are_not_asked(self):
        notes, gh = make({}, {"server": "", "launcher": "not a repo/../x"})
        self.assertEqual(asyncio.run(notes.get()), [])
        self.assertEqual(gh.calls, 0)

    def test_cached_then_refreshed(self):
        clock = Clock()
        notes, gh = make({"o/core": [release("v1", "2026-12-01")]}, {"server": "o/core"}, clock)
        asyncio.run(notes.get())
        asyncio.run(notes.get())
        self.assertEqual(gh.calls, 1)
        clock.now += patchnotes.CACHE_SECONDS + 1
        asyncio.run(notes.get())
        self.assertEqual(gh.calls, 2)

    def test_a_failing_source_keeps_its_last_notes(self):
        clock = Clock()
        repos = {"o/core": [release("v1", "2026-12-01")], "o/launcher": [release("v2", "2026-12-02")]}
        notes, gh = make(repos, {"server": "o/core", "launcher": "o/launcher"}, clock)
        asyncio.run(notes.get())
        repos["o/core"] = 502
        repos["o/launcher"] = [release("v3", "2026-12-03"), release("v2", "2026-12-02")]
        clock.now += patchnotes.CACHE_SECONDS + 1
        got = asyncio.run(notes.get())
        self.assertEqual([n["version"] for n in got], ["3", "2", "1"])
        # the failure is retried within a minute, not ten
        calls = gh.calls
        clock.now += 61
        asyncio.run(notes.get())
        self.assertGreater(gh.calls, calls)

    def test_a_pinned_launcher_hides_newer_releases(self):
        repos = {"o/launcher": [release("v1.6.0", "2026-12-14"), release("v1.5.0", "2026-12-10"), release("v1.4.0", "2026-12-01")],
                 "o/core": [release("v0.2.0", "2026-12-15")]}
        notes, _ = make(repos, {"server": "o/core", "launcher": "o/launcher"}, pins={"launcher": "v1.5.0"})
        got = asyncio.run(notes.get())
        self.assertEqual([(n["kind"], n["version"]) for n in got],
                         [("server", "0.2.0"), ("launcher", "1.5.0"), ("launcher", "1.4.0")])

    def test_unpinned_or_unknown_pin_keeps_every_release(self):
        repos = {"o/launcher": [release("v1.6.0", "2026-12-14"), release("v1.5.0", "2026-12-10")]}
        for pins in (None, {"launcher": ""}, {"launcher": "v0.9.0"}):
            notes, _ = make(repos, {"launcher": "o/launcher"}, pins=pins)
            self.assertEqual([n["version"] for n in asyncio.run(notes.get())], ["1.6.0", "1.5.0"], pins)

    def test_long_notes_are_cut(self):
        notes, _ = make({"o/core": [release("v1", "2026-12-01", "x" * (patchnotes.MAX_BODY + 50))]}, {"server": "o/core"})
        self.assertEqual(len(asyncio.run(notes.get())[0]["body"]), patchnotes.MAX_BODY)


if __name__ == "__main__":
    unittest.main()

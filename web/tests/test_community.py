"""Community addons from GitHub releases (app/community.py), against a stand-in GitHub shaped like the real one:
releases/latest with assets carrying a `digest`, the BigWigs packager's release.json, and the zips."""

import asyncio
import hashlib
import io
import json
import tempfile
import unittest
import zipfile
from pathlib import Path

import httpx

from app import community


def make_zip(folder="BugSack", interfaces="11509, 16001, 120107", version="v12.1.12", extra=None):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        z.writestr(f"{folder}/{folder}.toc", f"## Interface: {interfaces}\n## Title: {folder}\n## Notes: Shows errors\n## Author: Funkydude\n## Version: {version}\n")
        z.writestr(f"{folder}/core.lua", "-- code")
        for name, body in (extra or {}).items():
            z.writestr(name, body)
    return buf.getvalue()


class FakeGitHub:
    def __init__(self):
        self.repos = {}    # repo -> {"assets": {name: bytes}, "release_json": dict|None, "digests": {name: override}}
        self.seen = []

    def add(self, repo, assets, release_json=None, digests=None, body="## Changes\n- fixed things"):
        self.repos[repo] = {"assets": assets, "release_json": release_json, "digests": digests or {}, "body": body}

    def url(self, repo, name):
        return f"https://github.com/{repo}/releases/download/v1/{name}"

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.seen.append(str(req.url))
        u = str(req.url)
        for repo, r in self.repos.items():
            if u in (f"https://api.github.com/repos/{repo}/releases/latest", f"https://api.github.com/repos/{repo}/releases/tags/v1"):
                assets = []
                for name, data in r["assets"].items():
                    digest = r["digests"].get(name, "sha256:" + hashlib.sha256(data).hexdigest())
                    assets.append({"name": name, "size": len(data), "digest": digest, "browser_download_url": self.url(repo, name)})
                if r["release_json"] is not None:
                    data = json.dumps(r["release_json"]).encode()
                    assets.append({"name": "release.json", "size": len(data), "digest": "sha256:" + hashlib.sha256(data).hexdigest(),
                                   "browser_download_url": self.url(repo, "release.json")})
                return httpx.Response(200, json={"tag_name": "v1", "published_at": "2026-12-11T10:00:00Z", "body": r["body"], "assets": assets})
            if u == f"https://api.github.com/repos/{repo}":
                return httpx.Response(200, json={"html_url": f"https://github.com/{repo}", "description": "A repo description",
                                                 "owner": {"login": repo.split("/")[0], "avatar_url": "https://avatars.githubusercontent.com/u/1"}})
            if u == self.url(repo, "release.json"):
                return httpx.Response(200, json=r["release_json"])
            for name, data in r["assets"].items():
                if u == self.url(repo, name):
                    return httpx.Response(200, content=data)
        return httpx.Response(404, json={"message": "Not Found"})


def packager_json(filename, flavors=(("classic", 11509), ("forever", 16001)), nolib=False):
    return {"releases": [{"name": "X", "version": "v1", "filename": filename, "nolib": nolib,
                          "metadata": [{"flavor": f, "interface": i} for f, i in flavors]}]}


class CommunityTest(unittest.TestCase):
    def setUp(self):
        self.gh = FakeGitHub()
        self.github = community.GitHub(token="", transport=httpx.MockTransport(self.gh))

    def entry(self, repo, **source):
        return asyncio.run(self.github.entry({"repo": repo, **source}))

    def test_release_json_forever_zip(self):
        zip_ = make_zip()
        self.gh.add("funkydude/BugSack", {"BugSack-v12.1.12.zip": zip_}, packager_json("BugSack-v12.1.12.zip"))
        e, why = self.entry("funkydude/BugSack", tags=["Debug"], featured=True)
        self.assertEqual(why, "ok")
        self.assertEqual((e["id"], e["source"], e["name"], e["author"], e["version"]), ("BugSack", "github", "BugSack", "Funkydude", "1"))
        self.assertEqual((e["repo"], e["asset"]), ("funkydude/BugSack", ""), "the launcher checks the repository itself")
        self.assertEqual(e["sha256"], hashlib.sha256(zip_).hexdigest())
        self.assertEqual(e["download"], "https://github.com/funkydude/BugSack/releases/download/v1/BugSack-v12.1.12.zip")
        self.assertEqual(e["folders"], ["BugSack"])
        self.assertEqual((e["tags"], e["featured"], e["updated"]), (["Debug"], True, "2026-12-11"))
        self.assertIn("- fixed things", e["changelog"])
        self.assertEqual(e["homepage"], "https://github.com/funkydude/BugSack")

    def test_tag_pins_the_release(self):
        self.gh.add("funkydude/BugSack", {"BugSack-v12.1.12.zip": make_zip()}, packager_json("BugSack-v12.1.12.zip"))
        e, why = self.entry("funkydude/BugSack", tag="v1")
        self.assertEqual((why, e["version"], e["pinned"]), ("ok", "1", True))
        self.assertIn("https://api.github.com/repos/funkydude/BugSack/releases/tags/v1", self.gh.seen)
        self.assertNotIn("https://api.github.com/repos/funkydude/BugSack/releases/latest", self.gh.seen)

    def test_without_tag_the_latest_release(self):
        self.gh.add("funkydude/BugSack", {"BugSack-v12.1.12.zip": make_zip()}, packager_json("BugSack-v12.1.12.zip"))
        e, _ = self.entry("funkydude/BugSack", tag="  ")
        self.assertFalse(e["pinned"])
        self.assertIn("https://api.github.com/repos/funkydude/BugSack/releases/latest", self.gh.seen)
        self.assertFalse(any("/releases/tags/" in u for u in self.gh.seen))

    def test_a_pinned_tag_that_does_not_exist_is_skipped(self):
        self.gh.add("funkydude/BugSack", {"BugSack-v12.1.12.zip": make_zip()}, packager_json("BugSack-v12.1.12.zip"))
        e, why = self.entry("funkydude/BugSack", tag="v9")
        self.assertIsNone(e)
        self.assertEqual(why, "no release v9 (404)")

    def test_tag_is_quoted_into_one_path_segment(self):
        self.assertEqual(community.release_url({"repo": "o/r", "tag": "../../x y"}),
                         "https://api.github.com/repos/o/r/releases/tags/..%2F..%2Fx%20y")

    def test_release_json_without_forever_is_skipped(self):
        self.gh.add("a/b", {"X.zip": make_zip("X")}, packager_json("X.zip", flavors=(("classic", 11509), ("mainline", 120107))))
        e, why = self.entry("a/b")
        self.assertIsNone(e)
        self.assertIn("no WoW Forever zip", why)

    def test_nolib_zip_not_chosen(self):
        rj = {"releases": [{"filename": "X-nolib.zip", "nolib": True, "metadata": [{"flavor": "forever", "interface": 16001}]},
                           {"filename": "X.zip", "nolib": False, "metadata": [{"flavor": "forever", "interface": 16001}]}]}
        self.gh.add("a/b", {"X-nolib.zip": make_zip("X"), "X.zip": make_zip("X")}, rj)
        e, _ = self.entry("a/b")
        self.assertTrue(e["download"].endswith("/X.zip"))

    def test_no_release_json_reads_the_toc(self):
        self.gh.add("a/yes", {"Yes.zip": make_zip("Yes", "11509, 16001")})
        self.gh.add("a/no", {"No.zip": make_zip("No", "11509, 120107")})
        self.assertEqual(self.entry("a/yes")[1], "ok")
        e, why = self.entry("a/no")
        self.assertIsNone(e)
        self.assertIn("no zip for WoW Forever", why)

    def test_digest_mismatch_refused(self):
        self.gh.add("a/b", {"X.zip": make_zip("X")}, packager_json("X.zip"), digests={"X.zip": "sha256:" + "0" * 64})
        e, _ = self.entry("a/b")
        self.assertIsNone(e, "a zip that doesn't match GitHub's published digest is never offered")

    def test_no_digest_not_offered(self):
        self.gh.add("a/b", {"X.zip": make_zip("X")}, packager_json("X.zip"), digests={"X.zip": ""})
        self.assertIsNone(self.entry("a/b")[0])

    def test_unsafe_zip_refused(self):
        self.gh.add("a/b", {"X.zip": make_zip("X", extra={"../escape.lua": "x"})}, packager_json("X.zip"))
        self.assertIsNone(self.entry("a/b")[0])

    def test_zip_downloaded_once_per_version(self):
        self.gh.add("funkydude/BugSack", {"B.zip": make_zip()}, packager_json("B.zip"))
        self.entry("funkydude/BugSack")
        self.entry("funkydude/BugSack")
        self.assertEqual(sum(1 for u in self.gh.seen if u.endswith("/B.zip")), 1)

    def test_asset_prefix_picks_one_addon_of_a_pack(self):
        pack = {"ForeverDots-1.2.1.zip": make_zip("ForeverDots", "16001"), "ForeverBots-1.0.1.zip": make_zip("ForeverBots", "16001")}
        self.gh.add("me/Pack", pack)
        e, why = self.entry("me/Pack", asset="ForeverBots-")
        self.assertEqual(why, "ok")
        self.assertEqual((e["id"], e["folders"]), ("ForeverBots", ["ForeverBots"]))
        self.assertEqual((e["repo"], e["asset"]), ("me/Pack", "ForeverBots-"))
        self.assertTrue(e["download"].endswith("/ForeverBots-1.0.1.zip"))
        self.assertEqual(self.entry("me/Pack", asset="ForeverDots-")[0]["id"], "ForeverDots")

    def test_asset_prefix_matching_nothing_is_skipped(self):
        self.gh.add("me/Pack", {"ForeverDots-1.2.1.zip": make_zip("ForeverDots", "16001")})
        e, why = self.entry("me/Pack", asset="Missing-")
        self.assertIsNone(e)
        self.assertIn("no zip for WoW Forever", why)

    def test_one_repo_many_entries_in_sync(self):
        folder, cache = Path(tempfile.mkdtemp()), Path(tempfile.mkdtemp()) / "c.json"
        (folder / "sources.json").write_text(json.dumps([{"repo": "me/Pack", "asset": "A-"}, {"repo": "me/Pack", "asset": "B-"}]))
        self.gh.add("me/Pack", {"A-1.zip": make_zip("A", "16001"), "B-1.zip": make_zip("B", "16001")})
        out = asyncio.run(community.Community(folder, cache, self.github).sync())
        self.assertEqual([e["id"] for e in out], ["A", "B"])

    def test_sync_cache_and_merge(self):
        folder, cache = Path(tempfile.mkdtemp()), Path(tempfile.mkdtemp()) / "c.json"
        (folder / "sources.json").write_text(json.dumps([{"repo": "funkydude/BugSack"}, {"repo": "a/missing"}, {"repo": "bad repo name"}]))
        self.gh.add("funkydude/BugSack", {"B.zip": make_zip()}, packager_json("B.zip"))
        c = community.Community(folder, cache, self.github)
        out = asyncio.run(c.sync())
        self.assertEqual([e["id"] for e in out], ["BugSack"])
        self.assertIn("a/missing", c.skipped)
        self.assertNotIn("bad repo name", c.skipped, "a malformed repo name is ignored outright")
        self.assertEqual(community.Community(folder, cache, self.github).entries[0]["id"], "BugSack", "the cache survives a restart")
        own = [{"id": "BugSack", "folders": ["BugSack"], "source": "server"}, {"id": "Overseer", "folders": ["Overseer"]}]
        self.assertEqual([e.get("source") for e in community.merged(own, out)], ["server", None], "the server's own copy wins")
        self.assertEqual(len(community.merged([], out)), 1)


if __name__ == "__main__":
    unittest.main()

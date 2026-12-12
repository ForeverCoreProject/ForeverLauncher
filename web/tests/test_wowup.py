"""WowUp Hub (app/wowup.py) against a stand-in hub and GitHub, shaped like hub.wowup.io's real responses
(featured/{type} -> addons + recent, category/{n}/{type} -> addons; releases with game_versions per game_type)."""

import asyncio
import hashlib
import io
import json
import tempfile
import unittest
import zipfile
from pathlib import Path

import httpx

from app import wowup

wowup.CATEGORY_PAUSE = 0   # no politeness pause against the stand-in hub


def zip_(*folders, extra=None):
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        for f in folders:
            z.writestr(f"{f}/{f}.toc", "## Interface: 16001\n")
        for name, body in (extra or {}).items():
            z.writestr(name, body)
    return buf.getvalue()


def addon(aid, repo, download, game_types=("classic", "forever"), prerelease=False, published="2026-12-10T00:00:00Z", downloads=100):
    return {
        "id": aid, "repository": f"https://github.com/o/{repo}", "repository_name": repo, "source": "GitHub",
        "description": f"<h1>{repo}</h1><p>The {repo} addon does things.</p>", "owner_name": "o",
        "image_url": "https://img/x.png", "owner_image_url": "", "topics": [], "funding_links": [],
        "total_download_count": downloads,
        "releases": [{
            "id": aid * 10, "name": "v1", "tag_name": "v1.2.3", "prerelease": prerelease, "published_at": published,
            "download_url": download, "url": "", "external_id": "", "game_type": "retail", "game_version": "",
            "toc_title": repo, "toc_titles": [repo], "toc_version": "", "previews": [], "download_count": 1,
            "addonFolders": [{"folder_name": repo, "fingerprint": "x", "id": 1}],
            "game_versions": [{"game_type": g, "interface": "16001" if g == "forever" else "11509", "interfaces": [],
                               "title": f"|cff00ff00{repo}|r", "version": "1.60.1 (v1.2.3)", "authors": "Someone"}
                              for g in game_types],
        }],
    }


class FakeHub:
    def __init__(self, featured, categories=None, files=None):
        self.featured, self.categories, self.files, self.seen = featured, categories or {}, files or {}, []

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.seen.append(req)
        u = str(req.url)
        if req.url.host == "hub.wowup.io":
            assert req.headers["user-agent"] == wowup.USER_AGENT
            path = req.url.path
            if path == "/addons/featured/forever":
                return httpx.Response(200, json={"addons": self.featured, "recent": [], "count": len(self.featured), "recentCount": 0})
            if path.startswith("/addons/category/"):
                n = int(path.split("/")[3])
                return httpx.Response(200, json={"addons": self.categories.get(n, []), "count": 0})
            return httpx.Response(404)
        if u in self.files:
            return httpx.Response(200, content=self.files[u])
        return httpx.Response(404)


def gh(repo, name="x.zip"):
    return f"https://github.com/o/{repo}/releases/download/v1.2.3/{name}"


class HubTest(unittest.TestCase):
    def sync(self, fake, cache=None):
        hub = wowup.Hub(cache or Path(tempfile.mkdtemp()) / "c.json", transport=httpx.MockTransport(fake))
        return hub, asyncio.run(hub.sync())

    def test_entries_have_checksums_folders_and_text(self):
        z = zip_("Masque")
        fake = FakeHub([addon(1, "Masque", gh("Masque"), downloads=500)], categories={3: [addon(1, "Masque", gh("Masque"))]}, files={gh("Masque"): z})
        hub, out = self.sync(fake)
        e = out[0]
        self.assertEqual((e["id"], e["source"], e["name"], e["author"], e["version"]), ("Masque", "wowup", "Masque", "Someone", "v1.2.3"))
        self.assertEqual(e["sha256"], hashlib.sha256(z).hexdigest(), "the checksum is computed from the real zip")
        self.assertEqual(e["folders"], ["Masque"])
        self.assertEqual(e["download"], gh("Masque"))
        self.assertEqual(e["tags"], ["Action Bars"])
        self.assertEqual(e["summary"], "The Masque addon does things.")
        self.assertNotIn("<", e["description"])
        self.assertTrue(e["featured"], "the most downloaded are Discover picks")

    def test_only_forever_non_prerelease_github_releases(self):
        fake = FakeHub([
            addon(1, "Classic", gh("Classic"), game_types=("classic",)),
            addon(2, "Pre", gh("Pre"), prerelease=True),
            addon(3, "Elsewhere", "https://evil.example/x.zip"),
            addon(4, "Good", gh("Good")),
        ], files={gh("Good"): zip_("Good"), gh("Pre"): zip_("Pre"), gh("Classic"): zip_("Classic")})
        hub, out = self.sync(fake)
        self.assertEqual([e["id"] for e in out], ["Good"])
        self.assertIn("no WoW Forever release", hub.skipped["Classic"])
        self.assertIn("no WoW Forever release", hub.skipped["Pre"])
        self.assertIn("isn't a GitHub release", hub.skipped["Elsewhere"])
        self.assertFalse(any(r.url.host == "evil.example" for r in fake.seen), "a non-GitHub download is never fetched")

    def test_unsafe_zip_refused(self):
        fake = FakeHub([addon(1, "Bad", gh("Bad"))], files={gh("Bad"): zip_("Bad", extra={"../escape.lua": "x"})})
        hub, out = self.sync(fake)
        self.assertEqual(out, [])
        self.assertIn("zip unusable", hub.skipped["Bad"])

    def test_zip_downloaded_once_and_cache_survives(self):
        cache = Path(tempfile.mkdtemp()) / "c.json"
        fake = FakeHub([addon(1, "Masque", gh("Masque"))], files={gh("Masque"): zip_("Masque")})
        hub, _ = self.sync(fake, cache)
        asyncio.run(hub.sync())
        self.assertEqual(sum(1 for r in fake.seen if str(r.url) == gh("Masque")), 1, "one download per version")
        again = wowup.Hub(cache)
        self.assertEqual(again.entries[0]["id"], "Masque")
        self.assertIn(gh("Masque"), again.zips)

    def test_hub_down_keeps_cached_list(self):
        cache = Path(tempfile.mkdtemp()) / "c.json"
        hub, _ = self.sync(FakeHub([addon(1, "Masque", gh("Masque"))], files={gh("Masque"): zip_("Masque")}), cache)
        down = wowup.Hub(cache, transport=httpx.MockTransport(lambda req: httpx.Response(503)))
        with self.assertRaises(httpx.HTTPStatusError):
            asyncio.run(down.sync())
        self.assertEqual(down.entries[0]["id"], "Masque", "a failed sync leaves the cached list in place")


if __name__ == "__main__":
    unittest.main()

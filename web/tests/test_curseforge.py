"""CurseForge through the website, against a stand-in for api.curseforge.com (httpx.MockTransport) shaped like the
documented API (https://docs.curseforge.com/rest-api): Mod, File, the description/changelog/download-url strings."""

import asyncio
import hashlib
import json
import unittest

import httpx

from app import curseforge as cf

ZIP = b"PK\x03\x04 a pretend zip"
SHA1 = hashlib.sha1(ZIP).hexdigest()


def file_(mod_id, file_id, version_type=cf.VERSION_TYPE, modules=("Bagnon",), download=True, release=1, date="2026-12-01T10:00:00Z"):
    return {
        "id": file_id, "gameId": 1, "modId": mod_id, "isAvailable": True, "displayName": f"Bagnon-{file_id}.zip",
        "fileName": f"Bagnon-{file_id}.zip", "releaseType": release, "fileStatus": 4,
        "hashes": [{"value": SHA1, "algo": 1}, {"value": "md5md5", "algo": 2}],
        "fileDate": date, "fileLength": len(ZIP), "downloadCount": 10,
        "downloadUrl": f"https://edge.forgecdn.net/files/{file_id}/Bagnon.zip" if download else None,
        "gameVersions": ["1.60.1"],
        "sortableGameVersions": [{"gameVersionName": "1.60.1", "gameVersionPadded": "", "gameVersion": "1.60.1",
                                  "gameVersionReleaseDate": date, "gameVersionTypeId": version_type}],
        "dependencies": [], "fileFingerprint": 1, "modules": [{"name": m, "fingerprint": 1} for m in modules],
    }


def mod_(mod_id, files, allow=True, name="Bagnon"):
    return {
        "id": mod_id, "gameId": 1, "name": name, "slug": name.lower(), "summary": "Bags in one window",
        "links": {"websiteUrl": f"https://www.curseforge.com/wow/addons/{name.lower()}", "wikiUrl": "", "issuesUrl": "", "sourceUrl": ""},
        "status": 4, "downloadCount": 1234, "isFeatured": False, "primaryCategoryId": 1, "classId": 1,
        "categories": [{"id": 1, "gameId": 1, "name": "Bags & Inventory", "slug": "bags"}],
        "authors": [{"id": 1, "name": "jaliborc", "url": ""}],
        "logo": {"id": 1, "modId": mod_id, "title": "", "description": "", "thumbnailUrl": "https://media.forgecdn.net/l.png", "url": ""},
        "screenshots": [], "mainFileId": files[0]["id"] if files else 0, "latestFiles": files, "latestFilesIndexes": [],
        "dateCreated": "", "dateModified": "", "dateReleased": "", "allowModDistribution": allow,
        "gamePopularityRank": 1, "isAvailable": True, "thumbsUpCount": 0, "rating": 0,
    }


class Fake:
    """A stand-in CurseForge: mods by id, the requests it saw, and optional overrides per path."""

    def __init__(self, mods):
        self.mods = {m["id"]: m for m in mods}
        self.seen = []
        self.status = 200
        self.cdn = {}   # url -> (status, body or redirect target)

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.seen.append(req)
        url, path = str(req.url), req.url.path
        if req.url.host != "api.curseforge.com":
            status, body = self.cdn.get(url, (200, ZIP))
            if status in (301, 302):
                return httpx.Response(status, headers={"location": body})
            return httpx.Response(status, content=body)
        if req.headers.get("x-api-key") != "good-key" or self.status == 403:
            return httpx.Response(403)
        data = None
        if path == "/v1/mods/search":
            data = list(self.mods.values())
        elif path == "/v1/mods/featured":
            ms = list(self.mods.values())
            data = {"featured": ms[:1], "popular": ms, "recentlyUpdated": ms[-1:]}
        elif path.endswith("/description"):
            data = "<h2>Bagnon</h2><p>All bags in <b>one</b> window.</p><script>alert(1)</script><ul><li>Bank</li><li>Guild bank</li></ul>"
        elif path.endswith("/changelog"):
            data = "<p>Fixed &amp; improved</p>"
        elif path.endswith("/download-url"):
            data = "https://edge.forgecdn.net/files/via-endpoint/Bagnon.zip"
        else:
            parts = path.strip("/").split("/")
            mod = self.mods.get(int(parts[2])) if len(parts) > 2 else None
            if mod is None:
                return httpx.Response(404)
            if len(parts) == 3:
                data = mod
            elif len(parts) == 4 and parts[3] == "files":
                data = [f for f in mod["latestFiles"] if f["sortableGameVersions"][0]["gameVersionTypeId"] == int(req.url.params.get("gameVersionTypeId", 0))]
            elif len(parts) == 5:
                data = next((f for m in self.mods.values() for f in m["latestFiles"] if f["id"] == int(parts[4])), None)
                if data is None:
                    return httpx.Response(404)
        return httpx.Response(200, content=json.dumps({"data": data}).encode())


def run(coro):
    return asyncio.run(coro)


class CurseForgeTest(unittest.TestCase):
    def client(self, fake, key="good-key"):
        return cf.Client(key=key, transport=httpx.MockTransport(fake))

    def test_search_keeps_forever_files_and_shapes_entries(self):
        fake = Fake([mod_(1, [file_(1, 11)]), mod_(2, [file_(2, 21, version_type=67408)], name="ClassicOnly")])
        entries = run(self.client(fake).search("bag"))
        self.assertEqual([e["id"] for e in entries], ["cf-1"], "a mod without a WoW Forever file is left out")
        e = entries[0]
        self.assertEqual((e["source"], e["name"], e["author"], e["sha1"], e["folders"]), ("curseforge", "Bagnon", "jaliborc", SHA1, ["Bagnon"]))
        self.assertEqual(e["download"], "/api/curseforge/download/1/11")
        self.assertTrue(e["installable"])
        self.assertEqual(e["tags"], ["Bags & Inventory"])
        req = fake.seen[0]
        self.assertEqual(req.headers["x-api-key"], "good-key")
        self.assertEqual(req.url.params["gameVersionTypeId"], str(cf.VERSION_TYPE))
        self.assertEqual(req.url.params["searchFilter"], "bag")

    def test_release_preferred_over_newer_beta(self):
        m = mod_(1, [file_(1, 12, release=2, date="2026-12-09T00:00:00Z"), file_(1, 11, release=1, date="2026-12-01T00:00:00Z")])
        self.assertEqual(run(self.client(Fake([m])).search())[0]["download"], "/api/curseforge/download/1/11")

    def test_not_installable_cases(self):
        for m in (mod_(1, [file_(1, 11)], allow=False),
                  mod_(1, [file_(1, 11, download=False)]),
                  mod_(1, [file_(1, 11, modules=("../evil",))]),
                  mod_(1, [file_(1, 11, modules=())])):
            e = run(self.client(Fake([m])).search())[0]
            self.assertFalse(e["installable"], m)
            self.assertEqual(e["download"], "")
            self.assertTrue(e["homepage"].startswith("https://www.curseforge.com/"), "still viewable on curseforge.com")

    def test_featured_dedups_and_flags(self):
        fake = Fake([mod_(1, [file_(1, 11)]), mod_(2, [file_(2, 21)], name="Bartender")])
        entries = run(self.client(fake).featured())
        self.assertEqual([e["id"] for e in entries], ["cf-1", "cf-2"])
        self.assertTrue(entries[0]["featured"])
        self.assertEqual(json.loads(fake.seen[0].content)["gameVersionTypeId"], cf.VERSION_TYPE)

    def test_mod_page_text_never_html(self):
        e = run(self.client(Fake([mod_(1, [file_(1, 11)])])).mod(1))
        self.assertIn("# Bagnon", e["description"])
        self.assertIn("All bags in one window.", e["description"])
        self.assertIn("- Bank", e["description"])
        self.assertNotIn("<", e["description"])
        self.assertNotIn("alert", e["description"], "scripts are dropped")
        self.assertEqual(e["changelog"], "Fixed & improved")

    def test_download_proxied_and_checked(self):
        fake = Fake([mod_(1, [file_(1, 11)])])
        self.assertEqual(run(self.client(fake).download(1, 11)), ZIP)
        self.assertEqual(fake.seen[-1].url.host, "edge.forgecdn.net")
        self.assertEqual(fake.seen[-1].headers["x-api-key"], "good-key", "the key goes along to the CDN")

    def test_download_refusals(self):
        def refused(fake, mod_id, file_id, why):
            with self.assertRaisesRegex(cf.CurseForgeError, why):
                run(self.client(fake).download(mod_id, file_id))
        refused(Fake([mod_(1, [file_(1, 11)], allow=False)]), 1, 11, "doesn't allow")
        refused(Fake([mod_(1, [file_(1, 11)]), mod_(2, [file_(2, 21)])]), 1, 21, "isn't part of that addon")
        evil = Fake([mod_(1, [file_(1, 11)])])
        evil.mods[1]["latestFiles"][0]["downloadUrl"] = "https://evil.example/x.zip"
        refused(evil, 1, 11, "no download")
        hop = Fake([mod_(1, [file_(1, 11)])])
        hop.cdn["https://edge.forgecdn.net/files/11/Bagnon.zip"] = (302, "http://169.254.169.254/latest/meta-data")
        refused(hop, 1, 11, "left CurseForge")

    def test_refused_key(self):
        with self.assertRaisesRegex(cf.CurseForgeError, "refused this server's API key"):
            run(self.client(Fake([mod_(1, [file_(1, 11)])]), key="bad").search())

    def test_cdn_hosts(self):
        for ok in ["https://edge.forgecdn.net/f/a.zip", "https://mediafilez.forgecdn.net/f", "https://www.curseforge.com/x"]:
            self.assertTrue(cf.cdn_url(ok), ok)
        for bad in ["http://edge.forgecdn.net/a", "https://forgecdn.net.evil.com/a", "https://evilforgecdn.net/a", "file:///etc/passwd"]:
            self.assertFalse(cf.cdn_url(bad), bad)


if __name__ == "__main__":
    unittest.main()

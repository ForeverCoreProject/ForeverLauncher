"""Addon screenshots (app/gallery.py): what a README, CurseForge or meta.json gives the launcher's Gallery."""

import asyncio
import base64
import tempfile
import unittest
from pathlib import Path
from urllib.parse import urlparse

import httpx

from app import addons, community, curseforge, gallery

BASE = "https://raw.githubusercontent.com/o/Addon/main/"

README = """
# Addon
[![Build](https://github.com/o/Addon/actions/workflows/ci.yml/badge.svg)](x)
![Downloads](https://img.shields.io/github/downloads/o/Addon/total)
![The main window](docs/main.png)
Some text ![inline](https://i.imgur.com/abc.jpg "a title")
<img src="./docs/options.png" alt="Options">
<img src="https://github.com/o/Addon/blob/main/docs/map.png">
![logo](logo.svg)
![insecure](http://example.com/x.png)
![again](docs/main.png)
"""


class FromReadmeTest(unittest.TestCase):
    def test_screenshots_in_order_with_relative_and_blob_links_resolved(self):
        got = gallery.from_readme(README, BASE)
        self.assertEqual([s["url"] for s in got], [
            BASE + "docs/main.png",
            "https://i.imgur.com/abc.jpg",
            BASE + "docs/options.png",
            "https://raw.githubusercontent.com/o/Addon/main/docs/map.png",
        ])
        self.assertEqual([s["title"] for s in got], ["The main window", "inline", "Options", ""])

    def test_badges_svgs_http_and_repeats_are_left_out(self):
        urls = [s["url"] for s in gallery.from_readme(README, BASE)]
        self.assertFalse(any("badge" in u or urlparse(u).hostname == "img.shields.io" or u.endswith(".svg")
                             or u.startswith("http:") for u in urls))
        self.assertEqual(len(urls), len(set(urls)))

    def test_an_apostrophe_inside_a_quoted_attribute_is_part_of_it(self):
        got = gallery.from_readme('''<img src="docs/a.png" alt="The server's reply"> <img src='docs/b.png' alt='Say "hi"'>''', BASE)
        self.assertEqual([(s["url"], s["title"]) for s in got],
                         [(BASE + "docs/a.png", "The server's reply"), (BASE + "docs/b.png", 'Say "hi"')])

    def test_relative_links_need_a_base(self):
        self.assertEqual(gallery.from_readme("![a](docs/a.png)"), [])

    def test_at_most_max(self):
        text = "\n".join(f"![s{i}](https://i.imgur.com/{i}.png)" for i in range(20))
        self.assertEqual(len(gallery.from_readme(text)), gallery.MAX)

    def test_raw_base_of_a_github_repository(self):
        self.assertEqual(gallery.raw_base("https://github.com/o/Addon.git"), "https://raw.githubusercontent.com/o/Addon/HEAD/")
        self.assertEqual(gallery.raw_base("https://gitlab.com/o/Addon"), "")


class ListedTest(unittest.TestCase):
    def test_curseforge_screenshots(self):
        mod = {"id": 1, "name": "A", "screenshots": [
            {"title": "Bags", "thumbnailUrl": "https://media.forgecdn.net/t.png", "url": "https://media.forgecdn.net/b.png"},
            {"title": "bad", "url": "http://media.forgecdn.net/x.png"}]}
        entry = curseforge.to_entry(mod, {"id": 2, "modules": [{"name": "A"}], "hashes": [], "fileLength": 1})
        self.assertEqual(entry["screenshots"], [
            {"url": "https://media.forgecdn.net/b.png", "thumb": "https://media.forgecdn.net/t.png", "title": "Bags"}])

    def test_meta_json_screenshots_beside_the_zips(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / "shot.png").write_bytes(b"png")
            got = addons.screenshots(Path(d), ["shot.png", {"url": "https://i.imgur.com/x.jpg", "title": "Map"}])
            self.assertEqual([s["url"] for s in got], ["/addons/shot.png", "https://i.imgur.com/x.jpg"])
            with self.assertRaises(ValueError):
                addons.screenshots(Path(d), ["missing.png"])
            with self.assertRaises(ValueError):
                addons.screenshots(Path(d), ["../etc/passwd"])


class CommunityReadmeTest(unittest.TestCase):
    def test_readme_images_resolved_against_the_readme_folder(self):
        readme = base64.b64encode(b"![Main](img/main.png)\n![b](https://img.shields.io/x)").decode()

        def handler(req: httpx.Request) -> httpx.Response:
            if req.url.path == "/repos/o/Addon/readme":
                return httpx.Response(200, json={"content": readme, "download_url": "https://raw.githubusercontent.com/o/Addon/main/README.md"})
            return httpx.Response(404, json={})

        async def run():
            async with httpx.AsyncClient(transport=httpx.MockTransport(handler)) as c:
                return await community.GitHub._readme_shots(c, "o/Addon")

        self.assertEqual(asyncio.run(run()), [{"url": "https://raw.githubusercontent.com/o/Addon/main/img/main.png", "thumb": "", "title": "Main"}])

    def test_no_readme_no_screenshots(self):
        async def run():
            async with httpx.AsyncClient(transport=httpx.MockTransport(lambda r: httpx.Response(404, json={}))) as c:
                return await community.GitHub._readme_shots(c, "o/Addon")

        self.assertEqual(asyncio.run(run()), [])


if __name__ == "__main__":
    unittest.main()

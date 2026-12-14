"""The News cards (app/launchernews.py): launcher_news.json in NEWS_DIR, or the built-in i18n cards."""

import json
import tempfile
import unittest
from pathlib import Path

from fastapi.testclient import TestClient

from app import launchernews
from app import main as core

POSTS = [
    {"tag": "Server", "title": "Welcome <b>all</b>", "body": "Raids open", "url": "https://play.example.com/blog/1",
     "image": "/static/img/post.png", "date": "2026-12-13",
     "locales": {"fr": {"tag": "Serveur", "title": "Bienvenue"}}},
    {"title": "Launcher 1.5", "url": "javascript:alert(1)", "image": "//evil.example.com/x.png"},
]


class LoadTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self._tmp.name)

    def tearDown(self):
        self._tmp.cleanup()

    def write(self, data):
        text = data if isinstance(data, str) else json.dumps(data)
        (self.dir / launchernews.FILE).write_text(text, encoding="utf-8")

    def test_absent_file_means_built_in(self):
        self.assertIsNone(launchernews.load(self.dir, "en"))
        self.assertIsNone(launchernews.load(self.dir / "absent", "en"))

    def test_malformed_files_mean_built_in(self):
        for bad in ("{not json", '{"title": "an object, not a list"}', "[]", '[{"tag": "no title"}, 3, "x"]', ""):
            self.write(bad)
            self.assertIsNone(launchernews.load(self.dir, "en"), bad)

    def test_posts_and_their_locale(self):
        self.write(POSTS)
        en = launchernews.load(self.dir, "en")
        self.assertEqual(en[0], {"tag": "Server", "title": "Welcome <b>all</b>", "body": "Raids open",
                                 "url": "https://play.example.com/blog/1", "image": "/static/img/post.png",
                                 "date": "2026-12-13"})
        fr = launchernews.load(self.dir, "fr")
        self.assertEqual((fr[0]["tag"], fr[0]["title"], fr[0]["body"]), ("Serveur", "Bienvenue", "Raids open"))

    def test_unsafe_links_are_dropped(self):
        self.write(POSTS)
        second = launchernews.load(self.dir, "en")[1]
        self.assertEqual((second["title"], second["url"], second["image"], second["tag"]), ("Launcher 1.5", "", "", ""))

    def test_edits_show_without_restart(self):
        self.write([{"title": "first"}])
        self.assertEqual(launchernews.load(self.dir, "en")[0]["title"], "first")
        self.write([{"title": "second"}])
        self.assertEqual(launchernews.load(self.dir, "en")[0]["title"], "second")


class RouteTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self._tmp.name)
        self.old_dir, core.NEWS_DIR = core.NEWS_DIR, self.dir
        self.old_status = core.status

        async def status():
            return {"online": True, "players": 0}

        core.status = status
        self.client = TestClient(core.app)

    def tearDown(self):
        core.NEWS_DIR, core.status = self.old_dir, self.old_status
        self._tmp.cleanup()

    def test_api_news_is_empty_without_a_file(self):
        res = self.client.get("/api/news")
        self.assertEqual((res.status_code, res.json()), (200, []))
        (self.dir / launchernews.FILE).write_text("{broken", encoding="utf-8")
        self.assertEqual(self.client.get("/api/news").json(), [])

    def test_api_news_serves_the_file_in_the_asked_language(self):
        (self.dir / launchernews.FILE).write_text(json.dumps(POSTS), encoding="utf-8")
        self.assertEqual([p["title"] for p in self.client.get("/api/news").json()], ["Welcome <b>all</b>", "Launcher 1.5"])
        self.assertEqual(self.client.get("/api/news?lang=fr").json()[0]["title"], "Bienvenue")
        self.assertEqual(self.client.get("/api/news", headers={"accept-language": "fr-FR"}).json()[0]["tag"], "Serveur")

    def test_page_falls_back_to_the_built_in_cards(self):
        html = self.client.get("/?lang=en").text
        self.assertIn("New launcher: automatic login, Linux, Windows and Mac", html)
        (self.dir / launchernews.FILE).write_text("not json", encoding="utf-8")
        self.assertIn("New launcher: automatic login, Linux, Windows and Mac", self.client.get("/?lang=en").text)

    def test_page_shows_the_file_escaped(self):
        (self.dir / launchernews.FILE).write_text(json.dumps(POSTS), encoding="utf-8")
        html = self.client.get("/?lang=en").text
        self.assertNotIn("New launcher: automatic login", html)
        self.assertIn("Welcome &lt;b&gt;all&lt;/b&gt;", html)
        self.assertIn('href="https://play.example.com/blog/1"', html)
        self.assertNotIn("javascript:", html)
        self.assertIn("Bienvenue", self.client.get("/?lang=fr").text)


if __name__ == "__main__":
    unittest.main()

"""Launcher self-update (app/updates.py) against a stand-in GitHub, a stand-in CDN and a downloads folder."""

import asyncio
import json
import tempfile
import unittest
from pathlib import Path

import httpx

from app import updates

BASE = "https://play.example.com"


def manifest(version="1.2.0", url_base="https://github.com/o/l/releases/download/v1.2.0"):
    return {
        "version": version, "notes": "Faster start", "pub_date": "2026-12-13T10:00:00Z",
        "platforms": {
            "darwin-aarch64": {"signature": "SIG-MAC", "url": f"{url_base}/Forever.Launcher.app.tar.gz"},
            "windows-x86_64": {"signature": "SIG-WIN", "url": f"{url_base}/Forever.Launcher_1.2.0_x64-setup.exe"},
        },
    }


class FakeGitHub:
    """/repos/o/l/releases/latest lists the assets; an asset URL answers latest.json, or a redirect to the file."""

    def __init__(self, manifest_body=None, status=200):
        self.manifest_body = manifest_body
        self.status = status
        self.calls = 0
        self.auth = []

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.calls += 1
        self.auth.append(req.headers.get("authorization"))
        if req.url.path == "/repos/o/l/releases/latest":
            if self.status != 200:
                return httpx.Response(self.status, json={})
            names = ["Forever.Launcher.app.tar.gz", "Forever.Launcher_1.2.0_x64-setup.exe"]
            if self.manifest_body is not None:
                names.append("latest.json")
            return httpx.Response(200, json={"assets": [
                {"name": n, "url": f"https://api.github.com/repos/o/l/releases/assets/{i}"} for i, n in enumerate(names)]})
        if req.url.path.startswith("/repos/o/l/releases/assets/"):
            i = int(req.url.path.rsplit("/", 1)[1])
            if i == 2:
                return httpx.Response(200, json=self.manifest_body)
            return httpx.Response(302, headers={"location": f"https://objects.example.com/signed/{i}"})
        if req.url.host == "cdn.example.com":
            return httpx.Response(200, json=manifest(url_base="https://cdn.example.com/launchers"))
        return httpx.Response(404, json={})


class Clock:
    def __init__(self):
        self.now = 10_000.0

    def __call__(self):
        return self.now


def run(coro):
    return asyncio.run(coro)


class UpdatesTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def make(self, gh, repo="o/l", token="", url="", clock=None):
        return updates.Updates(self.dir, repo, token, url, transport=httpx.MockTransport(gh), clock=clock or Clock())

    def test_release_manifest_links_point_back_at_the_website(self):
        u = self.make(FakeGitHub(manifest()))
        got = run(u.entry("darwin", "aarch64", BASE))
        self.assertEqual(got["version"], "1.2.0")
        self.assertEqual(got["signature"], "SIG-MAC")
        self.assertEqual(got["url"], f"{BASE}/api/launcher/files/Forever.Launcher.app.tar.gz")
        self.assertEqual(got["notes"], "Faster start")
        self.assertEqual(got["pub_date"], "2026-12-13T10:00:00Z")

    def test_a_system_the_manifest_does_not_list_gets_nothing(self):
        u = self.make(FakeGitHub(manifest()))
        self.assertIsNone(run(u.entry("linux", "x86_64", BASE)))

    def test_no_manifest_in_the_release_means_no_update(self):
        u = self.make(FakeGitHub(None))
        self.assertIsNone(run(u.entry("darwin", "aarch64", BASE)))

    def test_odd_targets_are_refused_before_any_request(self):
        gh = FakeGitHub(manifest())
        u = self.make(gh)
        self.assertIsNone(run(u.entry("../etc", "x86_64", BASE)))
        self.assertIsNone(run(u.entry("darwin", "AARCH64;", BASE)))
        self.assertEqual(gh.calls, 0)

    def test_a_private_repository_is_asked_with_the_token(self):
        gh = FakeGitHub(manifest())
        u = self.make(gh, token="secret")
        run(u.entry("darwin", "aarch64", BASE))
        self.assertTrue(gh.auth and all(a == "Bearer secret" for a in gh.auth))

    def test_files_redirect_to_the_release_asset(self):
        u = self.make(FakeGitHub(manifest()))
        self.assertEqual(run(u.file("Forever.Launcher.app.tar.gz")), "https://objects.example.com/signed/0")

    def test_only_files_the_manifest_names_are_served(self):
        (self.dir / "secret.txt").write_text("no")
        u = self.make(FakeGitHub(manifest()))
        self.assertIsNone(run(u.file("secret.txt")))
        self.assertIsNone(run(u.file("../latest.json")))

    def test_downloads_folder_manifest_and_files(self):
        (self.dir / "latest.json").write_text(json.dumps(manifest()))
        (self.dir / "Forever.Launcher.app.tar.gz").write_bytes(b"tar")
        u = self.make(FakeGitHub(None), repo="")
        got = run(u.entry("darwin", "aarch64", BASE))
        self.assertEqual(got["url"], f"{BASE}/api/launcher/files/Forever.Launcher.app.tar.gz")
        self.assertEqual(run(u.file("Forever.Launcher.app.tar.gz")), self.dir / "Forever.Launcher.app.tar.gz")
        # named by the manifest but not in the folder
        self.assertIsNone(run(u.file("Forever.Launcher_1.2.0_x64-setup.exe")))

    def test_a_manifest_url_keeps_its_own_links(self):
        u = self.make(FakeGitHub(None), repo="", url="https://cdn.example.com/launchers/latest.json")
        got = run(u.entry("windows", "x86_64", BASE))
        self.assertEqual(got["url"], "https://cdn.example.com/launchers/Forever.Launcher_1.2.0_x64-setup.exe")
        self.assertIsNone(run(u.file("Forever.Launcher_1.2.0_x64-setup.exe")))

    def test_cached_and_kept_when_github_fails(self):
        clock = Clock()
        gh = FakeGitHub(manifest())
        u = self.make(gh, clock=clock)
        run(u.entry("darwin", "aarch64", BASE))
        calls = gh.calls
        run(u.entry("darwin", "aarch64", BASE))
        self.assertEqual(gh.calls, calls, "asked again inside the cache window")
        clock.now += updates.CACHE_SECONDS + 1
        gh.status = 500
        got = run(u.entry("darwin", "aarch64", BASE))
        self.assertEqual(got and got["version"], "1.2.0", "a failing GitHub keeps the last manifest")
        self.assertGreater(gh.calls, calls, "asked again once the cache expired")

    def test_a_manifest_without_platforms_is_ignored(self):
        (self.dir / "latest.json").write_text(json.dumps({"version": "9.9.9"}))
        u = self.make(FakeGitHub(None), repo="")
        self.assertIsNone(run(u.entry("darwin", "aarch64", BASE)))


if __name__ == "__main__":
    unittest.main()

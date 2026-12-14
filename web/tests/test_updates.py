"""Launcher self-update (app/updates.py) against a stand-in GitHub, a stand-in CDN and a downloads folder."""

import asyncio
import json
import os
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
        self.paths = []

    def __call__(self, req: httpx.Request) -> httpx.Response:
        self.calls += 1
        self.auth.append(req.headers.get("authorization"))
        self.paths.append(req.url.path)
        if req.url.path in ("/repos/o/l/releases/latest", "/repos/o/l/releases/tags/v1.2.0"):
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

    def make(self, gh, repo="o/l", token="", url="", clock=None, tag=""):
        return updates.Updates(self.dir, repo, token, url, transport=httpx.MockTransport(gh), clock=clock or Clock(), tag=tag)

    def test_release_manifest_links_point_back_at_the_website(self):
        u = self.make(FakeGitHub(manifest()))
        got = run(u.entry("darwin", "aarch64", BASE))
        self.assertEqual(got["version"], "1.2.0")
        self.assertEqual(got["signature"], "SIG-MAC")
        self.assertEqual(got["url"], f"{BASE}/api/launcher/files/Forever.Launcher.app.tar.gz")
        self.assertEqual(got["notes"], "Faster start")
        self.assertEqual(got["pub_date"], "2026-12-13T10:00:00Z")

    def test_release_url_latest_or_pinned(self):
        self.assertEqual(updates.release_url("o/l"), "https://api.github.com/repos/o/l/releases/latest")
        self.assertEqual(updates.release_url("o/l", " "), "https://api.github.com/repos/o/l/releases/latest")
        self.assertEqual(updates.release_url("o/l", "v1.5.0"), "https://api.github.com/repos/o/l/releases/tags/v1.5.0")
        self.assertEqual(updates.release_url("o/l", "a/../b"), "https://api.github.com/repos/o/l/releases/tags/a%2F..%2Fb")

    def test_pinned_tag_reads_that_release(self):
        gh = FakeGitHub(manifest())
        u = self.make(gh, tag="v1.2.0")
        self.assertEqual(run(u.entry("darwin", "aarch64", BASE))["version"], "1.2.0")
        self.assertIn("/repos/o/l/releases/tags/v1.2.0", gh.paths)
        self.assertNotIn("/repos/o/l/releases/latest", gh.paths)
        # the files it serves come from the pinned release too
        self.assertEqual(run(u.file("Forever.Launcher.app.tar.gz")), "https://objects.example.com/signed/0")
        self.assertNotIn("/repos/o/l/releases/latest", gh.paths)

    def test_unpinned_reads_the_latest_release(self):
        gh = FakeGitHub(manifest())
        run(self.make(gh).entry("darwin", "aarch64", BASE))
        self.assertIn("/repos/o/l/releases/latest", gh.paths)
        self.assertFalse(any("/releases/tags/" in p for p in gh.paths))

    def test_a_pin_github_does_not_know_offers_nothing(self):
        gh = FakeGitHub(manifest())
        self.assertIsNone(run(self.make(gh, tag="v9.9.9").entry("darwin", "aarch64", BASE)))

    def test_from_env_reads_launcher_tag(self):
        old = {k: os.environ.get(k) for k in ("LAUNCHER_REPO", "LAUNCHER_TAG")}
        os.environ.update(LAUNCHER_REPO="o/l", LAUNCHER_TAG="v1.5.0")
        try:
            self.assertEqual(updates.from_env(self.dir).tag, "v1.5.0")
            del os.environ["LAUNCHER_TAG"]
            self.assertEqual(updates.from_env(self.dir).tag, "")
        finally:
            for k, v in old.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v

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

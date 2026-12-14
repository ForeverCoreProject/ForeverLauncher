"""Launcher self-update: the update manifest (`latest.json`, as .github/workflows/launcher.yml writes it next to a
release's files) answered per system at `/api/launcher/update/<target>/<arch>/<version>`, in the form Tauri's updater
reads.

Where the manifest comes from, first match wins:

1. LAUNCHER_UPDATE_URL: a latest.json anywhere (a CDN next to the LAUNCHER_*_URL files); its links are used as is.
2. latest.json in DOWNLOADS_DIR, beside the files it names.
3. the latest.json asset of LAUNCHER_REPO's latest release (a private repository needs GITHUB_TOKEN), or of the
   release tagged LAUNCHER_TAG when that is set: a deployment pins the launcher it offers (`release_url`).

For 2 and 3 the links point back at this website (`/api/launcher/files/<name>`), which serves the file or sends the
launcher on to GitHub, so a private repository works too. Only files the manifest names are served.

The website only says what is available: the launcher installs nothing whose signature does not match the server's
update key, and never a version older than its own.
"""
import json
import logging
import os
import re
import time
from pathlib import Path
from urllib.parse import quote, urlparse

import httpx

log = logging.getLogger("forever-web")

API = "https://api.github.com"
CACHE_SECONDS = 300
MANIFEST = "latest.json"
NAME = re.compile(r"^[A-Za-z0-9 _.+-]{1,200}\Z")   # a file name, never a path
PART = re.compile(r"^[a-z0-9_]{1,20}\Z")           # a target (linux, windows, darwin) or an arch (x86_64, aarch64)


def release_url(repo: str, tag: str = "") -> str:
    """The GitHub API address of `repo`'s release: the one tagged `tag` (LAUNCHER_TAG, a pin), else the latest."""
    tag = tag.strip()
    if tag:
        return f"{API}/repos/{repo}/releases/tags/{quote(tag, safe='')}"
    return f"{API}/repos/{repo}/releases/latest"


class Unavailable(Exception):
    """The manifest's source did not answer; the last manifest read stays."""


def file_name(url: str) -> str | None:
    """The file a manifest link names (its last path segment), when it is a plain file name."""
    name = Path(urlparse(url).path).name
    return name if NAME.match(name) else None


class Updates:
    """`transport` and `clock` let the tests stand in for GitHub and time."""

    def __init__(self, downloads_dir: Path, repo: str = "", token: str = "", manifest_url: str = "",
                 transport: httpx.AsyncBaseTransport | None = None, clock=time.time, tag: str = ""):
        self.downloads_dir = downloads_dir
        self.repo = repo.strip()
        self.tag = tag.strip()
        self.token = token.strip()
        self.manifest_url = manifest_url.strip()
        self.transport = transport
        self.clock = clock
        self.at = 0.0
        self.cached: tuple[dict | None, str] = (None, "")

    def _client(self, accept: str = "application/vnd.github+json", follow: bool = True) -> httpx.AsyncClient:
        headers = {"Accept": accept, "User-Agent": "forever-web"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        return httpx.AsyncClient(transport=self.transport, timeout=15, headers=headers, follow_redirects=follow)

    async def _release_assets(self, client: httpx.AsyncClient) -> list[dict]:
        if not self.repo:
            return []
        r = await client.get(release_url(self.repo, self.tag))
        if r.status_code != 200:
            raise Unavailable(f"release {self.tag or 'latest'} of {self.repo}: HTTP {r.status_code}")
        return r.json().get("assets", [])

    async def _load(self) -> tuple[dict | None, str]:
        """(manifest, source), source being 'url', 'local' or 'release'."""
        if self.manifest_url:
            async with httpx.AsyncClient(transport=self.transport, timeout=15, follow_redirects=True) as client:
                r = await client.get(self.manifest_url)
            if r.status_code != 200:
                raise Unavailable(f"{self.manifest_url}: HTTP {r.status_code}")
            return r.json(), "url"
        local = self.downloads_dir / MANIFEST
        if local.is_file():
            return json.loads(local.read_text(encoding="utf-8")), "local"
        async with self._client() as client:
            assets = {a.get("name"): a for a in await self._release_assets(client)}
        if MANIFEST not in assets:
            return None, ""
        async with self._client("application/octet-stream") as client:
            r = await client.get(assets[MANIFEST]["url"])
        if r.status_code != 200:
            raise Unavailable(f"{MANIFEST} of {self.repo}: HTTP {r.status_code}")
        return r.json(), "release"

    async def manifest(self) -> tuple[dict | None, str]:
        """The manifest and its source, asked again at most every CACHE_SECONDS; when it cannot be read, the last one
        stays."""
        if self.clock() - self.at < CACHE_SECONDS:
            return self.cached
        try:
            found = await self._load()
            if found[0] is not None and not isinstance(found[0].get("platforms"), dict):
                log.warning("launcher update: the manifest has no platforms")
                found = (None, "")
            self.cached = found
        except (Unavailable, httpx.HTTPError, ValueError, OSError) as ex:
            log.warning("launcher update: %s", ex)
        self.at = self.clock()
        return self.cached

    async def entry(self, target: str, arch: str, base: str) -> dict | None:
        """What the updater of `target`-`arch` should install, as Tauri reads it, or None when nothing is listed for
        it. `base` is this website's address, for the links back to it."""
        if not (PART.match(target) and PART.match(arch)):
            return None
        manifest, source = await self.manifest()
        if not manifest:
            return None
        platform = manifest["platforms"].get(f"{target}-{arch}")
        if not isinstance(platform, dict) or not platform.get("url") or not platform.get("signature"):
            return None
        url = str(platform["url"])
        if source != "url":
            name = file_name(url)
            if not name:
                return None
            url = f"{base.rstrip('/')}/api/launcher/files/{quote(name)}"
        out = {"version": str(manifest.get("version", "")), "url": url, "signature": str(platform["signature"])}
        if manifest.get("notes"):
            out["notes"] = str(manifest["notes"])
        if manifest.get("pub_date"):
            out["pub_date"] = str(manifest["pub_date"])
        return out if out["version"] else None

    async def file(self, name: str) -> Path | str | None:
        """A file the manifest names: the local Path, a URL to send the launcher to, or None."""
        manifest, source = await self.manifest()
        if not manifest or source == "url" or not NAME.match(name):
            return None
        names = {file_name(str(p.get("url", ""))) for p in manifest["platforms"].values() if isinstance(p, dict)}
        if name not in names:
            return None
        if source == "local":
            path = self.downloads_dir / name
            return path if path.is_file() else None
        try:
            async with self._client() as client:
                assets = {a.get("name"): a for a in await self._release_assets(client)}
            if name not in assets:
                return None
            # GitHub answers with a short-lived signed link to the file
            async with self._client("application/octet-stream", follow=False) as client:
                r = await client.get(assets[name]["url"])
        except (Unavailable, httpx.HTTPError, ValueError) as ex:
            log.warning("launcher update: %s: %s", name, ex)
            return None
        if r.status_code in (301, 302, 303, 307, 308) and r.headers.get("location"):
            return r.headers["location"]
        log.warning("launcher update: %s: HTTP %s", name, r.status_code)
        return None


def from_env(downloads_dir: Path) -> Updates:
    return Updates(downloads_dir, os.environ.get("LAUNCHER_REPO", ""), os.environ.get("GITHUB_TOKEN", ""),
                   os.environ.get("LAUNCHER_UPDATE_URL", ""), tag=os.environ.get("LAUNCHER_TAG", ""))

"""Community addons from their authors' own GitHub releases, a second source for the launcher's Addons tab.

Most WoW addons are published by the BigWigs packager, which attaches the same zip it uploads to CurseForge to the
repository's GitHub release, with a `release.json` that lists the game flavors each zip supports - including
`"flavor": "forever"` (interface 16001). So this needs no CurseForge key: the server keeps a list of repositories
(`sources.json` in ADDONS_DIR), and every few hours reads each one's latest release:

1. `release.json` names the zip that supports Forever; without one, any zip whose TOC lists interface 16001.
2. GitHub publishes each asset's SHA-256 (`digest`); the zip is downloaded once per version to check it and to
   read its TOC (name, version, author, notes) and top-level folders.
3. The entry points the launcher at the GitHub download itself: nothing is re-hosted here, and the author and the
   repository are shown with it.

sources.json: [{"repo": "funkydude/BugSack", "tags": ["Debug"], "featured": false}, ...]

`"asset": "<prefix>"` picks the one zip whose name starts with the prefix, for a repository that releases several
addons at once (each its own entry): [{"repo": "me/Pack", "asset": "AddonA-"}, {"repo": "me/Pack", "asset": "AddonB-"}].

`"tag": "<release tag>"` pins an entry to that release (`releases/tags/<tag>`) instead of the latest, so a deployment
decides which version it offers: [{"repo": "funkydude/BugSack", "tag": "v12.1.12"}]. The entry then carries
`"pinned": true`. Note that the launcher asks an installed addon's repository for its latest release itself
(app/src-tauri/src/addon_releases.rs) and does not read `pinned` yet, so a pin holds for new installs from the
website's catalog but not against that check.
"""

from __future__ import annotations

import asyncio
import base64
import io
import json
import logging
import os
import re
import zipfile
from hashlib import sha256
from pathlib import Path
from urllib.parse import quote

import httpx

from . import addons, gallery

log = logging.getLogger("forever-web")
API = "https://api.github.com"
FOREVER_INTERFACE = 16001
MAX_ZIP = 160 * 1024 * 1024   # Questie, GW2 UI and Musician are 85-100 MB
SYNC_SECONDS = 6 * 3600
REPO = re.compile(r"^[A-Za-z0-9_.-]{1,64}/[A-Za-z0-9_.-]{1,100}\Z")
GITHUB_DOWNLOAD = re.compile(r"^https://github\.com/[^/]+/[^/]+/releases/download/")


def release_url(source: dict) -> str:
    """The GitHub API address of a source's release: the one its "tag" names (a pin), else the latest."""
    tag = str(source.get("tag") or "").strip()
    if tag:
        return f"{API}/repos/{source['repo']}/releases/tags/{quote(tag, safe='')}"
    return f"{API}/repos/{source['repo']}/releases/latest"


def load_sources(folder: Path) -> list[dict]:
    try:
        data = json.loads((folder / "sources.json").read_text())
    except (OSError, ValueError):
        return []
    return [s for s in data if isinstance(s, dict) and REPO.match(str(s.get("repo", "")))] if isinstance(data, list) else []


def tocs_support_forever(z: zipfile.ZipFile, folders: list[str]) -> bool:
    """True when a TOC of the zip's main folder lists interface 16001 (multi-interface TOCs: "11509, 16001, ...")."""
    for name in z.namelist():
        parts = name.split("/")
        if len(parts) == 2 and parts[0] == folders[0] and name.lower().endswith(".toc"):
            toc = addons.parse_toc(z.read(name).decode("utf-8", "replace"))
            interfaces = re.findall(r"\d+", toc.get("interface", ""))
            if str(FOREVER_INTERFACE) in interfaces:
                return True
    return False


class GitHub:
    """Reads releases. `transport` lets the tests stand in for GitHub."""

    def __init__(self, token: str | None = None, transport: httpx.AsyncBaseTransport | None = None):
        self.token = token if token is not None else os.environ.get("GITHUB_TOKEN", "").strip()
        self.transport = transport
        self.zips: dict[str, dict] = {}   # asset digest -> what the zip said, so a version is downloaded once

    def _client(self) -> httpx.AsyncClient:
        headers = {"Accept": "application/vnd.github+json", "User-Agent": "forever-web"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        return httpx.AsyncClient(transport=self.transport, timeout=30, headers=headers, follow_redirects=True)

    async def entry(self, source: dict) -> tuple[dict | None, str]:
        """The catalog entry for one repository, or None and why it was skipped."""
        repo = source["repo"]
        async with self._client() as c:
            r = await c.get(release_url(source))
            if r.status_code != 200:
                tag = str(source.get("tag") or "").strip()
                return None, f"no release {tag} ({r.status_code})" if tag else f"no release ({r.status_code})"
            rel = r.json()
            assets = {a["name"]: a for a in rel.get("assets") or []}
            chosen = None
            prefix = str(source.get("asset") or "")
            if prefix:
                # One addon of a multi-addon release: its zip is named for it, release.json does not apply.
                assets = {n: a for n, a in assets.items() if n.startswith(prefix)}
            elif "release.json" in assets:
                meta = (await c.get(assets["release.json"]["browser_download_url"])).json()
                for item in meta.get("releases") or []:
                    flavors = item.get("metadata") or []
                    forever = any(m.get("flavor") == "forever" or m.get("interface") == FOREVER_INTERFACE for m in flavors)
                    if forever and not item.get("nolib") and item.get("filename") in assets:
                        chosen = assets[item["filename"]]
                        break
                if chosen is None:
                    return None, "release.json lists no WoW Forever zip"
            zips = [chosen] if chosen else [a for n, a in assets.items() if n.lower().endswith(".zip") and "nolib" not in n.lower()]
            for asset in zips:
                digest = (asset.get("digest") or "").removeprefix("sha256:")
                if len(digest) != 64:
                    continue   # no published checksum: not offered
                if not GITHUB_DOWNLOAD.match(asset.get("browser_download_url", "")):
                    continue
                info = self.zips.get(digest)
                if info is None:
                    if asset.get("size", 0) > MAX_ZIP:
                        continue
                    data = (await c.get(asset["browser_download_url"])).content
                    if sha256(data).hexdigest() != digest:
                        log.warning("community: %s %s does not match its published digest", repo, asset["name"])
                        continue
                    info = self._read_zip(data, asset["name"])
                    self.zips[digest] = info
                if info is None or (chosen is None and not info["forever"]):
                    continue
                repo_info = (await c.get(f"{API}/repos/{repo}")).json()
                shots = gallery.listed(source.get("screenshots")) or await self._readme_shots(c, repo)
                return self._entry(source, rel, asset, digest, info, repo_info, shots), "ok"
        return None, "no zip for WoW Forever"

    @staticmethod
    async def _readme_shots(c: httpx.AsyncClient, repo: str) -> list[dict]:
        """The preview images in the repository's README, its relative links read against the README's own folder."""
        try:
            r = await c.get(f"{API}/repos/{repo}/readme")
            if r.status_code != 200:
                return []
            meta = r.json()
            text = base64.b64decode(meta.get("content") or "").decode("utf-8", "replace")
            base = (meta.get("download_url") or "").rsplit("/", 1)[0] + "/"
            return gallery.from_readme(text, base if base.startswith("https://") else "")
        except (httpx.HTTPError, ValueError) as ex:
            log.warning("community: README of %s: %s", repo, ex)
            return []

    @staticmethod
    def _read_zip(data: bytes, name: str) -> dict | None:
        try:
            with zipfile.ZipFile(io.BytesIO(data)) as z:
                tops = []
                for n in z.namelist():
                    parts = n.split("/")
                    if n.startswith("/") or ".." in parts or not parts[0]:
                        return None
                    if parts[0] not in tops:
                        tops.append(parts[0])
                if not tops or not all(addons.SAFE_FOLDER.match(t) for t in tops):
                    return None
                main = tops[0]
                toc_name = next((n for n in z.namelist() if n == f"{main}/{main}.toc"), None) or next(
                    (n for n in z.namelist() if n.startswith(f"{main}/") and n.count("/") == 1 and n.lower().endswith(".toc")), None)
                if not toc_name:
                    return None
                toc = addons.parse_toc(z.read(toc_name).decode("utf-8", "replace"))
                return {"folders": tops, "toc": toc, "forever": tocs_support_forever(z, tops), "size": len(data)}
        except zipfile.BadZipFile:
            return None

    @staticmethod
    def _entry(source: dict, rel: dict, asset: dict, digest: str, info: dict, repo_info: dict,
               screenshots: list[dict] | None = None) -> dict:
        toc, folders = info["toc"], info["folders"]
        clean = lambda s: addons._COLOR.sub("", s or "").strip()
        owner = (repo_info.get("owner") or {})
        return {
            "id": folders[0],
            "source": "github",
            "name": source.get("name") or clean(toc.get("title")) or folders[0],
            "author": toc.get("author") or owner.get("login", ""),
            "summary": source.get("summary") or clean(toc.get("notes")) or repo_info.get("description") or "",
            "description": repo_info.get("description") or "",
            # The release tag, not the TOC's version: the launcher asks the repository itself for its latest release
            # (repo, asset below) and compares tags, so both sides must speak the same version.
            "version": (rel.get("tag_name") or "").removeprefix("v") or toc.get("version") or "",
            "repo": source["repo"],
            "asset": source.get("asset") or "",
            "download": asset["browser_download_url"],
            "sha256": digest,
            "size": info["size"],
            "icon": owner.get("avatar_url", ""),
            "homepage": repo_info.get("html_url") or f"https://github.com/{source['repo']}",
            "tags": source.get("tags") or [],
            "folders": folders,
            "featured": bool(source.get("featured")),
            "pinned": bool(str(source.get("tag") or "").strip()),
            "changelog": (rel.get("body") or "")[:8000],
            "updated": (rel.get("published_at") or "")[:10],
            "screenshots": screenshots or [],
        }


class Community:
    """The synced entries, kept in memory and in a cache file so a restart doesn't refetch everything."""

    def __init__(self, folder: Path, cache: Path, github: GitHub | None = None):
        self.folder, self.cache, self.github = folder, cache, github or GitHub()
        self.entries: list[dict] = []
        self.skipped: dict[str, str] = {}
        try:
            self.entries = json.loads(cache.read_text())
        except (OSError, ValueError):
            pass

    async def sync(self) -> list[dict]:
        out, skipped = [], {}
        for source in load_sources(self.folder):
            try:
                entry, why = await self.github.entry(source)
            except (httpx.HTTPError, ValueError, KeyError) as ex:
                entry, why = None, f"error: {ex}"
            if entry:
                out.append(entry)
            else:
                skipped[source["repo"] + (f" ({source['asset']})" if source.get("asset") else "")] = why
        ids = [e["id"] for e in out]
        out = [e for i, e in enumerate(out) if e["id"] not in ids[:i]]   # two repos, one folder: the first wins
        self.entries, self.skipped = out, skipped
        try:
            self.cache.write_text(json.dumps(out))
        except OSError:
            pass
        for repo, why in skipped.items():
            log.info("community: skipped %s: %s", repo, why)
        return out

    async def run_forever(self) -> None:
        while True:
            try:
                await self.sync()
            except Exception:   # never let a bad sync stop the website
                log.exception("community: sync failed")
            await asyncio.sleep(SYNC_SECONDS)


def merged(own: list, community: list) -> list:
    """The server's own addons first; a community entry for the same folder is left out."""
    taken = {f.lower() for e in own for f in e.get("folders", [])}
    return list(own) + [e for e in community if not any(f.lower() in taken for f in e.get("folders", []))]

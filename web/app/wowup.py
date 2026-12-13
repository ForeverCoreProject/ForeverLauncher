"""WowUp Hub as a source for the launcher's Addons tab: the index behind the open-source WowUp addon manager, which
crawls authors' GitHub releases (the BigWigs packager's) and has a `forever` game type.

Endpoints, as WowUp's own client calls them (github.com/WowUp/WowUp, wowup-addon-provider.ts):
  GET https://hub.wowup.io/addons/featured/forever?count=N  -> {addons: [...], recent: [...]}
  GET https://hub.wowup.io/addons/category/{n}/forever      -> {addons: [...]}   (n: AddonCategory 2-27)
An addon has `releases` (GitHub releases: download_url on github.com, addonFolders, game_versions per game type).

It's WowUp's service, not offered as a public API, so it is used sparingly: only this website calls it (never the
players' launchers), at most every few hours, with a plain User-Agent, and the result is cached so the list stays
up if the hub changes or says no. The hub gives no checksums: each zip is downloaded once per version from GitHub
to compute its SHA-256 and read its real folders, so the launcher's checks are the same as for every other source.
"""

from __future__ import annotations

import asyncio
import io
import json
import logging
import re
import zipfile
from hashlib import sha256
from pathlib import Path

import httpx

from . import addons
from . import gallery
from .curseforge import html_to_text

log = logging.getLogger("forever-web")
HUB = "https://hub.wowup.io"
GAME_TYPE = "forever"
USER_AGENT = "forever-web/1.0 (addon catalog; syncs a few times a day)"
SYNC_SECONDS = 6 * 3600
CATEGORY_PAUSE = 0.2   # seconds between category requests: gentle on their service
MAX_ZIP = 160 * 1024 * 1024   # Questie, GW2 UI and Musician are 85-100 MB
GITHUB_DOWNLOAD = re.compile(r"^https://github\.com/[^/]+/[^/]+/releases/download/")
# WowUp's AddonCategory enum (wowup-lib/src/types.ts), 2-27; 1 ("all") comes back empty.
CATEGORIES = {
    2: "Achievements", 3: "Action Bars", 4: "Auction & Economy", 5: "Bags & Inventory", 6: "Boss Encounters",
    7: "Buffs & Debuffs", 8: "Bundles", 9: "Chat & Communication", 10: "Class", 11: "Combat", 12: "Companions",
    13: "Data Export", 14: "Development Tools", 15: "Guild", 16: "Libraries", 17: "Mail", 18: "Map & Minimap",
    19: "Miscellaneous", 20: "Missions", 21: "Plugins", 22: "Professions", 23: "PvP", 24: "Quests & Leveling",
    25: "Roleplay", 26: "Tooltips", 27: "Unit Frames",
}
_COLOR = re.compile(r"\|c[0-9a-fA-F]{8}|\|r|\|T[^|]*\|t")


def forever_release(addon: dict) -> tuple[dict, dict] | None:
    """The newest non-prerelease release with a WoW Forever game version, and that game version."""
    best = None
    for r in addon.get("releases") or []:
        if r.get("prerelease"):
            continue
        gv = next((g for g in r.get("game_versions") or [] if g.get("game_type") == GAME_TYPE), None)
        if gv and (best is None or (r.get("published_at") or "") > (best[0].get("published_at") or "")):
            best = (r, gv)
    return best


class Hub:
    """The synced entries, in memory and in a cache file. `transport` lets the tests stand in for the hub and GitHub."""

    def __init__(self, cache: Path, transport: httpx.AsyncBaseTransport | None = None):
        self.cache, self.transport = cache, transport
        self.entries: list[dict] = []
        self.zips: dict[str, dict] = {}    # download_url -> {sha256, size, folders}
        self.skipped: dict[str, str] = {}
        try:
            saved = json.loads(cache.read_text())
            self.entries, self.zips = saved.get("entries", []), saved.get("zips", {})
        except (OSError, ValueError, AttributeError):
            pass

    def _client(self) -> httpx.AsyncClient:
        return httpx.AsyncClient(transport=self.transport, timeout=60, follow_redirects=True,
                                 headers={"User-Agent": USER_AGENT, "Accept": "application/json"})

    async def _addons(self, c: httpx.AsyncClient) -> tuple[dict, dict]:
        """Every Forever addon the hub lists (featured, recent, each category), and the categories each is in."""
        found, tags = {}, {}
        r = await c.get(f"{HUB}/addons/featured/{GAME_TYPE}", params={"count": 200})
        r.raise_for_status()
        d = r.json()
        for a in (d.get("addons") or []) + (d.get("recent") or []):
            found[a["id"]] = a
        for n, name in CATEGORIES.items():
            try:
                r = await c.get(f"{HUB}/addons/category/{n}/{GAME_TYPE}")
                if r.status_code != 200:
                    continue
                for a in r.json().get("addons") or []:
                    found.setdefault(a["id"], a)
                    tags.setdefault(a["id"], []).append(name)
            except httpx.HTTPError:
                continue
            await asyncio.sleep(CATEGORY_PAUSE)
        return found, tags

    async def _zip(self, c: httpx.AsyncClient, url: str) -> dict | None:
        """SHA-256, size and real top-level folders of a release zip, downloaded once per version."""
        if url in self.zips:
            return self.zips[url]
        r = await c.get(url)
        if r.status_code != 200 or len(r.content) > MAX_ZIP:
            return None
        try:
            with zipfile.ZipFile(io.BytesIO(r.content)) as z:
                tops = []
                for n in z.namelist():
                    parts = n.split("/")
                    if n.startswith("/") or ".." in parts or not parts[0]:
                        return None
                    if parts[0] not in tops:
                        tops.append(parts[0])
        except zipfile.BadZipFile:
            return None
        if not tops or not all(addons.SAFE_FOLDER.match(t) for t in tops):
            return None
        info = {"sha256": sha256(r.content).hexdigest(), "size": len(r.content), "folders": tops}
        self.zips[url] = info
        return info

    @staticmethod
    def _entry(addon: dict, release: dict, gv: dict, info: dict, tags: list) -> dict:
        clean = lambda s: _COLOR.sub("", s or "").strip()
        description = html_to_text(addon.get("description") or "")
        summary = next((p for p in description.split("\n\n") if p and not p.startswith("#")), "")[:200]
        return {
            "id": info["folders"][0],
            "source": "wowup",
            "name": clean(gv.get("title")) or clean(release.get("toc_title")) or addon.get("repository_name", ""),
            "author": clean(gv.get("authors"))[:80] or addon.get("owner_name", ""),
            "summary": summary,
            "description": description[:8000],
            "version": (gv.get("version") or release.get("tag_name") or "").split(" (")[-1].rstrip(")") or release.get("tag_name", ""),
            "download": release["download_url"],
            "sha256": info["sha256"],
            "size": info["size"],
            "icon": addon.get("image_url") or addon.get("owner_image_url") or "",
            "homepage": addon.get("repository") or "",
            "tags": tags[:3],
            "folders": info["folders"],
            "featured": False,
            "changelog": "",
            "updated": (release.get("published_at") or "")[:10],
            "downloads": addon.get("total_download_count") or 0,
            # the hub keeps the README as HTML: its images are the addon's screenshots
            "screenshots": gallery.from_readme(addon.get("description") or "", gallery.raw_base(addon.get("repository") or "")),
        }

    async def sync(self) -> list[dict]:
        out, skipped = [], {}
        async with self._client() as c:
            found, tags = await self._addons(c)
            for aid, addon in found.items():
                name = addon.get("repository_name", str(aid))
                picked = forever_release(addon)
                if not picked:
                    skipped[name] = "no WoW Forever release"
                    continue
                release, gv = picked
                url = release.get("download_url", "")
                if not GITHUB_DOWNLOAD.match(url):
                    skipped[name] = "download isn't a GitHub release file"
                    continue
                try:
                    info = await self._zip(c, url)
                except httpx.HTTPError as ex:
                    info, skipped[name] = None, f"download failed: {ex}"
                if not info:
                    skipped.setdefault(name, "zip unusable (unsafe paths, too large or not a zip)")
                    continue
                out.append(self._entry(addon, release, gv, info, tags.get(aid, [])))
        out.sort(key=lambda e: -e["downloads"])
        # The most downloaded dozen are the hub's Discover picks.
        for e in out[:12]:
            e["featured"] = True
        ids = [e["id"] for e in out]
        out = [e for i, e in enumerate(out) if e["id"] not in ids[:i]]
        live = {e["download"] for e in out}
        self.zips = {u: z for u, z in self.zips.items() if u in live}   # forget old versions
        self.entries, self.skipped = out, skipped
        try:
            self.cache.write_text(json.dumps({"entries": out, "zips": self.zips}))
        except OSError:
            pass
        log.info("wowup: %d addons, %d skipped", len(out), len(skipped))
        return out

    async def run_forever(self) -> None:
        while True:
            try:
                await self.sync()
            except Exception:   # the hub down or changed: keep the cached list, try again later
                log.exception("wowup: sync failed; keeping the cached list")
            await asyncio.sleep(SYNC_SECONDS)

"""CurseForge as a second addon source for the launcher, through the website.

The API key stays here (CURSEFORGE_API_KEY, from the `curseforge` Kubernetes secret): the launcher never sees it,
and CurseForge now wants the key for file downloads too, so the website also proxies the download. Results are
filtered to WoW Forever (CurseForge's game version type 88568) and shaped like the server's own catalog entries
(app/addons.py), with `source: "curseforge"`.

API reference: https://docs.curseforge.com/rest-api (base https://api.curseforge.com, header x-api-key). Shapes used
here are the documented ones; where the page is silent (what a null downloadUrl means, the names of the sort
fields) the code takes the safe reading: no downloadUrl, or allowModDistribution false, means not installable from
here, only viewable on curseforge.com.
"""

from __future__ import annotations

import html
import os
import re
import time
from html.parser import HTMLParser
from urllib.parse import urlparse

import httpx

from . import gallery

API = "https://api.curseforge.com"
GAME_WOW = 1
VERSION_TYPE = int(os.environ.get("CURSEFORGE_VERSION_TYPE", "88568"))   # WoW Forever
HASH_SHA1 = 1                      # HashAlgo: 1 Sha1, 2 Md5
RELEASE = 1                        # FileReleaseType: 1 Release, 2 Beta, 3 Alpha
# ModsSearchSortField values (the reference lists 1-12 without names; these are CurseForge's long-standing ones).
SORT = {"popular": 2, "updated": 3, "name": 4, "downloads": 6}
MAX_DOWNLOAD = 160 * 1024 * 1024
CACHE_SECONDS = 300
# Where CurseForge serves files from; a download URL anywhere else is refused (no proxying arbitrary hosts).
CDN_HOSTS = ("forgecdn.net", "curseforge.com")
SAFE_FOLDER = re.compile(r"^[A-Za-z0-9!_][A-Za-z0-9!_. -]{0,63}\Z")


def api_key() -> str:
    return os.environ.get("CURSEFORGE_API_KEY", "").strip()


def enabled() -> bool:
    return bool(api_key())


class CurseForgeError(Exception):
    """CurseForge refused or failed; the message is fit to show."""


# ---------------------------------------------------------------------------------------------------- HTML to text
class _Text(HTMLParser):
    """CurseForge descriptions and changelogs are HTML; the launcher shows plain text (blank lines between
    paragraphs, "# " headings, "- " bullets), never markup."""

    BLOCK = {"p", "div", "br", "tr", "table", "section", "article", "blockquote", "pre", "hr"}

    def __init__(self):
        super().__init__(convert_charrefs=True)
        self.out: list[str] = []
        self.skip = 0

    def handle_starttag(self, tag, attrs):
        if tag in ("script", "style", "iframe"):
            self.skip += 1
        elif tag in ("h1", "h2", "h3", "h4"):
            self.out.append("\n\n# ")
        elif tag == "li":
            self.out.append("\n- ")
        elif tag in self.BLOCK:
            self.out.append("\n\n")

    def handle_endtag(self, tag):
        if tag in ("script", "style", "iframe"):
            self.skip = max(0, self.skip - 1)
        elif tag in ("h1", "h2", "h3", "h4", "ul", "ol") or tag in self.BLOCK:
            self.out.append("\n\n")

    def handle_data(self, data):
        if not self.skip:
            self.out.append(re.sub(r"\s+", " ", data))


def html_to_text(markup: str) -> str:
    p = _Text()
    p.feed(markup or "")
    p.close()
    text = html.unescape("".join(p.out))
    lines = [ln.strip() for ln in text.split("\n")]
    text = "\n".join(lines)
    text = re.sub(r"\n{3,}", "\n\n", text)
    text = re.sub(r"^# \s*$", "", text, flags=re.M)
    return text.strip()


# ---------------------------------------------------------------------------------------------------- the client
class Client:
    """A small cached client. `transport` lets the tests stand in for api.curseforge.com."""

    def __init__(self, key: str | None = None, transport: httpx.AsyncBaseTransport | None = None):
        self.key = key if key is not None else api_key()
        self.transport = transport
        self.cache: dict[str, tuple[float, object]] = {}

    def _client(self) -> httpx.AsyncClient:
        return httpx.AsyncClient(base_url=API, transport=self.transport, timeout=15,
                                 headers={"x-api-key": self.key, "Accept": "application/json"})

    async def _get(self, path: str, params: dict | None = None, body: dict | None = None):
        cache_key = f"{path}?{sorted((params or {}).items())}&{body}"
        hit = self.cache.get(cache_key)
        if hit and time.monotonic() - hit[0] < CACHE_SECONDS:
            return hit[1]
        async with self._client() as c:
            r = await (c.post(path, json=body) if body is not None else c.get(path, params=params))
        if r.status_code == 403:
            raise CurseForgeError("CurseForge refused this server's API key (not approved for WoW addons yet?)")
        if r.status_code == 404:
            raise CurseForgeError("not found on CurseForge")
        if r.status_code >= 400:
            raise CurseForgeError(f"CurseForge answered {r.status_code}")
        data = r.json().get("data")
        self.cache[cache_key] = (time.monotonic(), data)
        return data

    async def _forever_file(self, mod: dict) -> dict | None:
        """The newest WoW Forever file of a mod: a release if there is one, else the newest of any kind."""
        def forever(f):
            return any(v.get("gameVersionTypeId") == VERSION_TYPE for v in f.get("sortableGameVersions") or [])
        files = [f for f in mod.get("latestFiles") or [] if forever(f) and f.get("isAvailable", True)]
        if not files:
            try:
                files = await self._get(f"/v1/mods/{mod['id']}/files", {"gameVersionTypeId": VERSION_TYPE, "pageSize": 5}) or []
            except CurseForgeError:
                return None
        if not files:
            return None
        files.sort(key=lambda f: (f.get("releaseType") == RELEASE, f.get("fileDate") or ""), reverse=True)
        return files[0]

    async def entries(self, mods: list[dict]) -> list[dict]:
        out = []
        for mod in mods:
            f = await self._forever_file(mod)
            if f:
                out.append(to_entry(mod, f))
        return out

    async def search(self, query: str = "", sort: str = "popular", page: int = 0) -> list[dict]:
        params = {"gameId": GAME_WOW, "gameVersionTypeId": VERSION_TYPE, "sortField": SORT.get(sort, 2),
                  "sortOrder": "asc" if sort == "name" else "desc", "pageSize": 50, "index": max(0, page) * 50}
        if query:
            params["searchFilter"] = query[:100]
        return await self.entries(await self._get("/v1/mods/search", params) or [])

    async def featured(self) -> list[dict]:
        data = await self._get("/v1/mods/featured", body={"gameId": GAME_WOW, "excludedModIds": [], "gameVersionTypeId": VERSION_TYPE}) or {}
        seen, mods = set(), []
        for group, flag in (("featured", True), ("popular", False), ("recentlyUpdated", False)):
            for m in data.get(group) or []:
                if m["id"] not in seen:
                    seen.add(m["id"])
                    mods.append({**m, "isFeatured": flag or m.get("isFeatured", False)})
        return await self.entries(mods)

    async def mod(self, mod_id: int) -> dict:
        """One addon with its description and the changelog of its Forever file, for the launcher's addon page."""
        mod = await self._get(f"/v1/mods/{mod_id}")
        f = await self._forever_file(mod)
        if not f:
            raise CurseForgeError("this addon has no WoW Forever file")
        entry = to_entry(mod, f)
        try:
            entry["description"] = html_to_text(await self._get(f"/v1/mods/{mod_id}/description"))
        except CurseForgeError:
            pass
        try:
            entry["changelog"] = html_to_text(await self._get(f"/v1/mods/{mod_id}/files/{f['id']}/changelog"))
        except CurseForgeError:
            pass
        return entry

    async def download(self, mod_id: int, file_id: int) -> bytes:
        """The file's bytes, fetched here with the key. Only files of that mod, from CurseForge's CDN."""
        mod = await self._get(f"/v1/mods/{mod_id}")
        if mod.get("allowModDistribution") is False:
            raise CurseForgeError("the author doesn't allow downloads outside curseforge.com")
        f = await self._get(f"/v1/mods/{mod_id}/files/{file_id}")
        if f.get("modId") != mod_id:
            raise CurseForgeError("that file isn't part of that addon")
        url = f.get("downloadUrl") or await self._get(f"/v1/mods/{mod_id}/files/{file_id}/download-url")
        if not url or not cdn_url(url):
            raise CurseForgeError("CurseForge gave no download for this file")
        async with httpx.AsyncClient(transport=self.transport, timeout=120, follow_redirects=False,
                                     headers={"x-api-key": self.key}) as c:
            for _ in range(5):   # follow redirects by hand, so every hop stays on CurseForge's hosts
                r = await c.get(url)
                if r.status_code in (301, 302, 303, 307, 308):
                    url = r.headers.get("location", "")
                    if not cdn_url(url):
                        raise CurseForgeError("the download left CurseForge's servers; refused")
                    continue
                break
        if r.status_code != 200:
            raise CurseForgeError(f"the download answered {r.status_code}")
        if len(r.content) > MAX_DOWNLOAD:
            raise CurseForgeError("the download is too large")
        return r.content


def cdn_url(url: str) -> bool:
    u = urlparse(url)
    host = (u.hostname or "").lower()
    return u.scheme == "https" and any(host == h or host.endswith("." + h) for h in CDN_HOSTS)


def to_entry(mod: dict, f: dict) -> dict:
    """A CurseForge mod and its Forever file, as a launcher catalog entry."""
    folders = [m.get("name", "") for m in f.get("modules") or []]
    sha1 = next((h.get("value", "") for h in f.get("hashes") or [] if h.get("algo") == HASH_SHA1), "")
    distributable = mod.get("allowModDistribution") is not False and bool(f.get("downloadUrl", True))
    installable = bool(folders) and all(SAFE_FOLDER.match(x) for x in folders) and bool(sha1) and distributable
    links = mod.get("links") or {}
    return {
        "id": f"cf-{mod['id']}",
        "source": "curseforge",
        "name": mod.get("name", ""),
        "author": ", ".join(a.get("name", "") for a in (mod.get("authors") or [])[:2]),
        "summary": mod.get("summary", ""),
        "version": f.get("displayName") or f.get("fileName") or str(f["id"]),
        "download": f"/api/curseforge/download/{mod['id']}/{f['id']}" if installable else "",
        "sha256": "",
        "sha1": sha1,
        "size": f.get("fileLength") or 0,
        "icon": (mod.get("logo") or {}).get("thumbnailUrl", ""),
        "homepage": links.get("websiteUrl", ""),
        "tags": [c.get("name", "") for c in (mod.get("categories") or [])[:3]],
        "folders": folders,
        "featured": bool(mod.get("isFeatured")),
        "updated": (f.get("fileDate") or "")[:10],
        "screenshots": gallery.listed(mod.get("screenshots")),
        "downloads": mod.get("downloadCount") or 0,
        "installable": installable,
    }

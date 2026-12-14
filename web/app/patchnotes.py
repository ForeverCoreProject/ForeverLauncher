"""Patch notes for the launcher's Patch Notes tab: the release notes of the server core (PATCH_NOTES_REPO) and of the
launcher itself (LAUNCHER_REPO), read from their GitHub releases and served together at `/api/patchnotes`.

A release's body is Markdown and is passed on as written; the launcher draws it with DOM nodes, never as HTML.
Drafts are skipped. GitHub is asked at most every CACHE_SECONDS; when it does not answer, the last list stays.

`pins` maps a kind to a release tag (the launcher's is LAUNCHER_TAG): releases GitHub lists before the pinned one,
that is newer than it, are left out, so the notes never advertise a launcher the website does not offer. A pin that is
not among the PER_REPO releases read leaves the list as it is.
"""
import logging
import os
import re
import time

import httpx

log = logging.getLogger("forever-web")

API = "https://api.github.com"
CACHE_SECONDS = 600
PER_REPO = 30          # releases kept per repository
MAX_BODY = 40_000      # characters of one release's notes
REPO = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")


def version_of(tag: str) -> str:
    """The version in a release tag: v0.1.42 and forever-0.1.42 are both 0.1.42; a tag without digits stays as is."""
    m = re.search(r"\d.*$", tag)
    return m.group(0) if m else tag


class PatchNotes:
    """`sources` maps a kind ('server', 'launcher') to an owner/repo; `transport` lets the tests stand in for GitHub."""

    def __init__(self, sources: dict[str, str], token: str | None = None,
                 transport: httpx.AsyncBaseTransport | None = None, clock=time.time, pins: dict[str, str] | None = None):
        self.sources = {kind: repo.strip() for kind, repo in sources.items() if REPO.match(repo.strip() or "")}
        self.pins = {kind: tag.strip() for kind, tag in (pins or {}).items() if tag and tag.strip()}
        self.token = token if token is not None else os.environ.get("GITHUB_TOKEN", "").strip()
        self.transport = transport
        self.clock = clock
        self.at = 0.0
        self.notes: list[dict] = []

    def _client(self) -> httpx.AsyncClient:
        headers = {"Accept": "application/vnd.github+json", "User-Agent": "forever-web"}
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        return httpx.AsyncClient(transport=self.transport, timeout=10, headers=headers, follow_redirects=True)

    async def _repo(self, client: httpx.AsyncClient, kind: str, repo: str) -> list[dict] | None:
        """The releases of one repository, newest first; None when GitHub did not answer."""
        try:
            r = await client.get(f"{API}/repos/{repo}/releases", params={"per_page": PER_REPO})
        except httpx.HTTPError as ex:
            log.warning("patch notes of %s: %s", repo, ex)
            return None
        if r.status_code != 200:
            log.warning("patch notes of %s: HTTP %s", repo, r.status_code)
            return None
        try:
            releases = r.json()
        except ValueError:
            return None
        releases = [rel for rel in releases if isinstance(rel, dict)] if isinstance(releases, list) else []
        pin = self.pins.get(kind)
        if pin:
            # GitHub lists newest first: everything before the pinned release is newer than it
            at = next((i for i, rel in enumerate(releases) if rel.get("tag_name") == pin), None)
            if at is None:
                log.warning("patch notes of %s: pinned release %s not among the last %d", repo, pin, PER_REPO)
            else:
                releases = releases[at:]
        notes = []
        for rel in releases:
            if rel.get("draft"):
                continue
            tag = str(rel.get("tag_name") or "")
            notes.append({
                "kind": kind,
                "version": version_of(tag),
                "title": str(rel.get("name") or tag),
                "date": str(rel.get("published_at") or rel.get("created_at") or "")[:10],
                "url": str(rel.get("html_url") or ""),
                "prerelease": bool(rel.get("prerelease")),
                "body": str(rel.get("body") or "")[:MAX_BODY],
            })
        return notes

    async def get(self) -> list[dict]:
        """Every source's releases, newest first (cached)."""
        if not self.sources or self.clock() - self.at < CACHE_SECONDS:
            return self.notes
        fresh, failed = [], False
        async with self._client() as client:
            for kind, repo in self.sources.items():
                notes = await self._repo(client, kind, repo)
                if notes is None:
                    failed = True
                    # keep what this source said last time
                    fresh.extend(n for n in self.notes if n["kind"] == kind)
                else:
                    fresh.extend(notes)
        fresh.sort(key=lambda n: n["date"], reverse=True)
        self.notes = fresh
        # a failure is asked again in a minute rather than in ten
        self.at = self.clock() - (CACHE_SECONDS - 60 if failed else 0)
        return self.notes

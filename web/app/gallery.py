"""Screenshots for an addon's Gallery: preview images found in its README (Markdown or the HTML WowUp Hub keeps),
or listed by the source itself (CurseForge, meta.json, sources.json).

An entry's `screenshots` is a list of {url, thumb, title}; the launcher shows them in the addon page's Gallery and
Overview. Only https images are kept, badges and other decorations are skipped, and at most MAX are listed.
"""
import html
import re
from urllib.parse import urljoin, urlparse

MAX = 8

_MD_IMAGE = re.compile(r"!\[([^\]]*)\]\(\s*<?([^)\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
# an attribute's value ends at its own closing quote, so "the server's reply" keeps its apostrophe
_HTML_IMAGE = re.compile(r"<img\b[^>]*?\bsrc\s*=\s*(?:\"([^\"]+)\"|'([^']+)')[^>]*>", re.I)
_HTML_ALT = re.compile(r"\balt\s*=\s*(?:\"([^\"]*)\"|'([^']*)')", re.I)
_BLOB = re.compile(r"^https://github\.com/([^/]+)/([^/]+)/(?:blob|raw)/(.+)$")
_REPO = re.compile(r"^https://github\.com/([^/]+)/([^/#?]+)")
# badge services, shields and donation buttons: not what the addon looks like
_NOT_SCREENSHOTS = re.compile(
    r"shields\.io|badgen\.net|badge|travis-ci|circleci|codecov|coveralls|ko-fi|paypal|patreon|buymeacoffee|"
    r"discord(app)?\.com/api|/actions/workflows/|gitter\.im|liberapay|opencollective|sonarcloud|"
    r"curseforge\.com/.*/download|wago\.io/.*\.svg|\.svg(\?|$)", re.I)


def raw_base(repository: str, branch: str = "HEAD") -> str:
    """Where a GitHub repository's README-relative images live, or '' when it is not a GitHub repository."""
    m = _REPO.match((repository or "").strip())
    if not m:
        return ""
    repo = m.group(2).removesuffix(".git")
    return f"https://raw.githubusercontent.com/{m.group(1)}/{repo}/{branch or 'HEAD'}/"


def _absolute(url: str, base: str) -> str:
    url = html.unescape(url.strip())
    if url.startswith("//"):
        url = "https:" + url
    elif not urlparse(url).scheme:
        if not base:
            return ""
        url = urljoin(base, url.lstrip("./") if not url.startswith("/") else url.lstrip("/"))
    m = _BLOB.match(url)
    if m:   # a file page on github.com, not the image itself
        url = f"https://raw.githubusercontent.com/{m.group(1)}/{m.group(2)}/{m.group(3)}"
    return url


def keep(url: str) -> bool:
    """A preview image worth showing: https, and not a badge or a button."""
    parsed = urlparse(url)
    return parsed.scheme == "https" and bool(parsed.netloc) and not _NOT_SCREENSHOTS.search(url) and len(url) <= 1000


def from_readme(text: str, base: str = "") -> list[dict]:
    """The preview images in a README, Markdown or HTML, in order; relative links are read against `base`."""
    found: list[tuple[int, str, str]] = []
    for m in _MD_IMAGE.finditer(text or ""):
        found.append((m.start(), m.group(2), m.group(1)))
    for m in _HTML_IMAGE.finditer(text or ""):
        alt = _HTML_ALT.search(m.group(0))
        found.append((m.start(), m.group(1) or m.group(2), (alt.group(1) or alt.group(2) or "") if alt else ""))
    shots, seen = [], set()
    for _, url, title in sorted(found):
        url = _absolute(url, base)
        if url and url not in seen and keep(url):
            seen.add(url)
            shots.append({"url": url, "thumb": "", "title": html.unescape(title).strip()[:120]})
        if len(shots) >= MAX:
            break
    return shots


def listed(items, base: str = "") -> list[dict]:
    """Screenshots a source lists itself: URLs, or {url, thumb, title}; relative ones are read against `base`."""
    shots, seen = [], set()
    for item in items or []:
        if isinstance(item, str):
            item = {"url": item}
        if not isinstance(item, dict):
            continue
        url = _absolute(str(item.get("url") or ""), base) if base else str(item.get("url") or "").strip()
        thumb = str(item.get("thumb") or item.get("thumbnailUrl") or "").strip()
        if url.startswith("/") or keep(url):
            if url in seen:
                continue
            seen.add(url)
            shots.append({"url": url, "thumb": thumb if (thumb.startswith("/") or keep(thumb)) else "",
                          "title": str(item.get("title") or "").strip()[:120]})
        if len(shots) >= MAX:
            break
    return shots

"""The launcher's Addons tab: the server's own addon catalog.

ADDONS_DIR holds the addon zips and `catalog.json`, which the launcher reads from `/api/addons`; the zips are
served from `/addons/<file>`. Build the catalog from the zips with:

    python -m app.addons /path/to/addons

Each zip must hold one or more top-level addon folders, each with its `.toc`. The catalog entry's name, version,
author and summary come from the first folder's TOC; `meta.json` in the same folder can add or override fields
per addon id (description, homepage, tags, icon, summary, and screenshots: image files beside the zips or https
URLs, shown in the launcher's Gallery). The launcher checks every download against the
catalog's SHA-256 and refuses any path outside the listed folders, so the catalog is the source of truth.
"""

from __future__ import annotations

import datetime
import hashlib
import json
import re
import sys
import zipfile
from pathlib import Path

from . import gallery

SAFE_FILE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.(zip|png|jpg|jpeg|webp)\Z")
SAFE_FOLDER = re.compile(r"^[A-Za-z0-9!_][A-Za-z0-9!_. -]{0,63}\Z")
_COLOR = re.compile(r"\|c[0-9a-fA-F]{8}|\|r")


def safe_file(name: str) -> bool:
    """A file name /addons/<name> may serve: a plain name with an allowed extension."""
    return bool(SAFE_FILE.match(name)) and ".." not in name


def parse_toc(text: str) -> dict:
    out = {}
    for line in text.lstrip("﻿").splitlines():
        if not line.startswith("##") or ":" not in line:
            continue
        key, value = line[2:].split(":", 1)
        out[key.strip().lower()] = value.strip()
    return out


def describe_zip(path: Path) -> dict:
    """A catalog entry for one addon zip. Raises ValueError for a zip the launcher would refuse."""
    with zipfile.ZipFile(path) as z:
        names = z.namelist()
        tops = []
        for n in names:
            parts = n.replace("\\", "/").split("/")
            if n.startswith("/") or ".." in parts or not parts[0]:
                raise ValueError(f"{path.name}: unsafe path {n!r}")
            if parts[0] not in tops:
                tops.append(parts[0])
        if not tops or not all(SAFE_FOLDER.match(t) for t in tops):
            raise ValueError(f"{path.name}: top-level folders {tops!r} aren't plain addon folders")
        main = tops[0]
        toc_name = next((n for n in names if n == f"{main}/{main}.toc"), None) or next(
            (n for n in names if n.startswith(f"{main}/") and n.count("/") == 1 and n.lower().endswith(".toc")), None)
        if not toc_name:
            raise ValueError(f"{path.name}: {main} has no .toc")
        toc = parse_toc(z.read(toc_name).decode("utf-8", "replace"))
    data = path.read_bytes()
    title = _COLOR.sub("", toc.get("title", main)).strip() or main
    return {
        "id": main,
        "name": title,
        "author": toc.get("author", ""),
        "summary": _COLOR.sub("", toc.get("notes", "")).strip(),
        "version": toc.get("version", "") or "0",
        "download": f"/addons/{path.name}",
        "sha256": hashlib.sha256(data).hexdigest(),
        "size": len(data),
        "folders": tops,
        "updated": datetime.date.fromtimestamp(path.stat().st_mtime).isoformat(),
    }


def screenshots(folder: Path, items) -> list[dict]:
    """meta.json's screenshots: image files beside the zips (served at /addons/<name>) or https URLs."""
    local = []
    for item in items if isinstance(items, list) else []:
        url = item.get("url", "") if isinstance(item, dict) else str(item)
        if not url.startswith("https://"):
            if not safe_file(url) or not (folder / url).is_file():
                raise ValueError(f"screenshot {url!r}: not an image file in {folder}")
            url = f"/addons/{url}"
        local.append({**item, "url": url} if isinstance(item, dict) else url)
    return gallery.listed(local)


def build_catalog(folder: Path) -> list[dict]:
    meta_path = folder / "meta.json"
    meta = json.loads(meta_path.read_text()) if meta_path.is_file() else {}
    out = []
    for z in sorted(folder.glob("*.zip")):
        if not safe_file(z.name):
            raise ValueError(f"{z.name}: not a plain file name")
        entry = describe_zip(z)
        for key, value in meta.get(entry["id"], {}).items():
            if key in ("description", "homepage", "tags", "icon", "summary", "name", "featured", "changelog"):
                entry[key] = value
            elif key == "screenshots":
                entry[key] = screenshots(folder, value)
        out.append(entry)
    ids = [e["id"] for e in out]
    if len(ids) != len(set(ids)):
        raise ValueError("two zips install the same addon")
    return out


def load_catalog(folder: Path) -> list:
    """The catalog the website serves; empty when there is none (the launcher then shows an empty list)."""
    try:
        data = json.loads((folder / "catalog.json").read_text())
    except (OSError, ValueError):
        return []
    return data if isinstance(data, list) else []


def main(argv: list[str]) -> int:
    if len(argv) != 2:
        print("usage: python -m app.addons ADDONS_DIR", file=sys.stderr)
        return 2
    folder = Path(argv[1])
    catalog = build_catalog(folder)
    (folder / "catalog.json").write_text(json.dumps(catalog, indent=2, ensure_ascii=False) + "\n")
    for e in catalog:
        print(f"{e['id']} {e['version']} {e['sha256'][:12]} {e['size']} bytes")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))

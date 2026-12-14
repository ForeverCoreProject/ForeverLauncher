"""The games this server offers, served to the launcher at /api/games.

A deployment lists them in a JSON file (GAMES_FILE, default /games/games.json), for example WoW Forever and a
Cataclysm Classic realm. Each entry names the game's realms and how the launcher finds its client: the Battle.net
product rows of .build.info, the game folders, the executables, the macOS app and the portal. Malformed entries are
dropped; a missing or unreadable file gives the built-in list, WoW Forever alone, so a server that never wrote one
serves exactly what the launcher assumed before. The launcher keeps only the enabled games.
"""

import copy
import json
import logging
from pathlib import Path

log = logging.getLogger('forever.games')

FOREVER = {
    'id': 'forever',
    'name': 'WoW Forever',
    'flavor': 'forever',
    'enabled': True,
    'realms': ['forever'],
    'client': {
        'products': ['wowf', 'wow_classic_beta'],
        'gameDirs': ['_forever_', '_classic_beta_'],
        'exes': ['Wow.exe', 'Wow-ARM64.exe', 'WowB.exe'],
        'portal': 'trinity.actual.battle.net',
    },
}


def default() -> list[dict]:
    return [copy.deepcopy(FOREVER)]


def _text(value) -> bool:
    return isinstance(value, str) and value.strip() != ''


def _texts(value) -> bool:
    return isinstance(value, list) and len(value) > 0 and all(_text(v) for v in value)


def _plain_name(value: str) -> bool:
    """A file or folder name the launcher joins to a path: no separators, no parent references."""
    return '/' not in value and '\\' not in value and value not in ('.', '..')


def clean(entry) -> dict | None:
    """The entry as the launcher gets it, or None when it is malformed. Unknown keys are dropped."""
    if not isinstance(entry, dict):
        return None
    client = entry.get('client')
    if not all(_text(entry.get(k)) for k in ('id', 'name')) or not isinstance(client, dict):
        return None
    if not isinstance(entry.get('enabled', False), bool) or not _texts(entry.get('realms', ['x'])):
        return None
    if not all(_texts(client.get(k)) for k in ('products', 'gameDirs', 'exes')) or not _text(client.get('portal')):
        return None
    names = client['gameDirs'] + client['exes'] + ([client['macApp']] if 'macApp' in client else [])
    if 'macApp' in client and not _text(client['macApp']):
        return None
    if not all(_plain_name(n) for n in names):
        return None
    build = client.get('build')
    if build is not None and (isinstance(build, bool) or not isinstance(build, int) or build <= 0):
        return None
    out_client = {k: client[k] for k in ('products', 'gameDirs', 'exes', 'macApp', 'build', 'portal') if k in client}
    return {
        'id': entry['id'],
        'name': entry['name'],
        'flavor': entry['flavor'] if _text(entry.get('flavor')) else entry['id'],
        'enabled': entry.get('enabled', False),
        'realms': list(entry.get('realms', [])),
        'client': out_client,
    }


def load(path: Path) -> list[dict]:
    """The valid entries of the file (duplicates of an id keep the first), or the built-in list when the file is
    missing, unreadable or has no valid entry."""
    try:
        raw = json.loads(path.read_text(encoding='utf-8-sig'))
    except FileNotFoundError:
        return default()
    except (OSError, ValueError) as ex:
        log.warning('games file %s unreadable (%s): serving the built-in list', path, ex)
        return default()
    if not isinstance(raw, list):
        log.warning('games file %s is not a JSON list: serving the built-in list', path)
        return default()
    games, seen = [], set()
    for entry in raw:
        game = clean(entry)
        if game is None:
            log.warning('games file %s: dropped a malformed entry', path)
            continue
        if game['id'] in seen:
            continue
        seen.add(game['id'])
        games.append(game)
    if not games:
        log.warning('games file %s has no valid entry: serving the built-in list', path)
        return default()
    return games

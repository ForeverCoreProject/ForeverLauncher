"""What the admin page (admin_site.py) tells a world server, as the server's own commands (ForeverCore cs_ban.cpp,
cs_misc.cpp, cs_server.cpp). Each is built here from checked values: only the console tab sends what someone typed.

Also the character and ban lists those orders are given from, read from the databases.
"""
import re

import pymysql

from . import accounts, admin
from . import main as core

DURATIONS = {'1d': '1 day', '7d': '7 days', '30d': '30 days', '-1': 'For good'}
COUNTDOWNS = (1, 5, 10, 15, 30, 60)
LEVELS = {0: 'Player', 1: 'Moderator', 2: 'Game master', 3: 'Administrator'}
TEXT_MAX = 150
MAX_RESULTS = 50
DB_RE = re.compile(r'^[A-Za-z0-9_]{1,64}\Z')


class Refused(Exception):
    """Why an order is not given, in words for the administrator."""


def line(text: str, missing: str) -> str:
    """One line of chat: a control character could end the command, "|" starts the client's markup."""
    if not text.strip().isprintable():
        raise Refused('Only plain text on one line.')
    text = ' '.join(text.split())
    if not text:
        raise Refused(missing)
    if len(text) > TEXT_MAX or len(text.encode()) > 200:
        raise Refused(f'That is too long: up to {TEXT_MAX} letters.')
    if not text.isprintable() or '|' in text:
        raise Refused('Only plain text on one line.')
    return text


def character(name: str) -> str:
    if not 2 <= len(name) <= 12 or not name.isalpha():
        raise Refused("That is not a character's name.")
    return name


def game_account(name: str) -> str:
    if not accounts.USERNAME_RE.match(name):
        raise Refused('That is not a game account.')
    return name


def announce(text: str) -> str:
    return f"announce {line(text, 'Write a message first.')}"


def kick(player: str, reason: str) -> str:
    return f"kick {character(player)} {line(reason, 'Give a reason.')}"


def ban(player: str, duration: str, reason: str) -> str:
    """Bans the account the character is on."""
    if duration not in DURATIONS:
        raise Refused('Choose how long.')
    return f"ban playeraccount {character(player)} {duration} {line(reason, 'Give a reason.')}"


def unban(account: str) -> str:
    return f'unban account {game_account(account)}'


def restart(minutes: int, reason: str) -> str:
    """The server counts down in everyone's chat, saves them and ends; Kubernetes then starts it again."""
    if minutes not in COUNTDOWNS:
        raise Refused('Choose how long the countdown is.')
    reason = line(reason, 'Give a reason: players see it.')
    if re.match(r'[-\d]', reason):    # the server takes a number in front of the reason for its exit code
        raise Refused('Start the reason with a word.')
    return f'server restart {minutes * 60} {reason}'


CANCEL_RESTART = 'server restart cancel'


def database(name: str) -> str:
    if not DB_RE.match(name):
        raise Refused('The realm has no characters database.')
    return name


def find_characters(characters_db: str, query: str, online: bool) -> list[dict]:
    """Players' characters of one realm (no bots) whose name contains `query`; with `online`, only those in game."""
    db = database(characters_db)
    sql = (f'SELECT c.name, c.level, c.online, a.username, b.email FROM `{db}`.characters c '
           'JOIN auth.account a ON a.id = c.account LEFT JOIN auth.battlenet_accounts b ON b.id = a.battlenet_account '
           "WHERE c.account <> %s AND COALESCE(a.email, '') NOT LIKE %s AND COALESCE(b.email, '') NOT LIKE %s AND c.name LIKE %s {online} {bots} "
           'ORDER BY c.online DESC, c.name LIMIT %s')
    bots = f'AND c.account NOT IN (SELECT account_id FROM `{db}`.playerbot_v2_account)'
    suffix = '%' + admin.BOT_EMAIL_SUFFIX
    params = (admin.AH_BOT_ACCOUNT, suffix, suffix, accounts.like(query), MAX_RESULTS)
    only = 'AND c.online = 1' if online else ''
    with core.db() as conn, conn.cursor() as cur:
        try:
            cur.execute(sql.format(online=only, bots=bots), params)
        except pymysql.err.ProgrammingError:    # a realm without the bots' table
            cur.execute(sql.format(online=only, bots=''), params)
        rows = cur.fetchall()
    return [{'name': str(r[0]), 'level': int(r[1]), 'online': bool(r[2]), 'account': str(r[3]), 'email': str(r[4] or '')} for r in rows]


def owner(characters_db: str, player: str) -> tuple[str, int, int] | None:
    """The character's exact name, its Battle.net account and that account's highest level, on any realm."""
    db = database(characters_db)
    with core.db() as conn, conn.cursor() as cur:
        cur.execute(f'SELECT c.name, a.battlenet_account FROM `{db}`.characters c JOIN auth.account a ON a.id = c.account '
                    'WHERE c.name = %s', (player,))
        row = cur.fetchone()
        if not row:
            return None
        cur.execute('SELECT COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a JOIN auth.account_access aa ON aa.AccountID = a.id '
                    'WHERE a.battlenet_account = %s', (row[1],))
        return str(row[0]), int(row[1] or 0), int(cur.fetchone()[0])


def bans() -> list[dict]:
    """Game accounts banned now, newest first."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT a.username, b.email, ab.bandate, ab.unbandate, ab.banreason, '
                    'UNIX_TIMESTAMP() FROM auth.account_banned ab JOIN auth.account a ON a.id = ab.id '
                    'LEFT JOIN auth.battlenet_accounts b ON b.id = a.battlenet_account '
                    'WHERE ab.active = 1 AND (ab.unbandate = ab.bandate OR ab.unbandate > UNIX_TIMESTAMP()) '
                    'ORDER BY ab.bandate DESC LIMIT %s', (MAX_RESULTS,))
        rows = cur.fetchall()
    return [{'account': str(r[0]), 'email': str(r[1] or ''), 'reason': str(r[4]),
             'days': None if r[3] == r[2] else max(1, -(-(int(r[3]) - int(r[5])) // 86400))} for r in rows]

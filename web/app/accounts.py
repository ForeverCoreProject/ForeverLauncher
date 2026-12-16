"""Admin API: find accounts and set their security levels, on every realm or on one (docs/ADMIN_API.md).

Reading is SQL on the auth database; a level is set by the server itself (`account set gmlevel` over SOAP), so that its
own rules apply. Two of them matter here: a level on one realm replaces the account's level on every realm (RealmID -1),
and a level on every realm replaces the levels on single realms.
"""
import asyncio
import logging
import re

import pymysql
from fastapi import APIRouter, Request

from .admin import ADMIN_LEVEL, AH_BOT_ACCOUNT, BOT_EMAIL_SUFFIX, authenticate, core, display_name, error, json_body
from .logsafe import clean

log = logging.getLogger('forever-web.admin')

router = APIRouter(prefix='/api/admin')

ALL_REALMS = -1
MAX_RESULTS = 50
MAX_QUERY = 100
# game accounts of a Battle.net account ("42#1"): the only names that may reach the console command
USERNAME_RE = re.compile(r'^[0-9]{1,10}#[0-9]{1,3}\Z')


def like(text: str) -> str:
    """`text` as a LIKE pattern that matches it anywhere, its own wildcards taken literally."""
    for char in '\\%_':
        text = text.replace(char, '\\' + char)
    return f'%{text}%'


def find_accounts(query: str) -> tuple[list[dict], bool]:
    """Battle.net accounts whose e-mail or BattleTag contains `query` (all when empty), administrators first, with
    their game accounts and levels; and whether there are more than MAX_RESULTS. Bots are left out."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT ba.id, ba.email, ba.battle_tag, COALESCE(MAX(aa.SecurityLevel), 0) AS level '
                    'FROM auth.battlenet_accounts ba LEFT JOIN auth.account a ON a.battlenet_account = ba.id '
                    'LEFT JOIN auth.account_access aa ON aa.AccountID = a.id '
                    'WHERE ba.email NOT LIKE %s AND (ba.email LIKE %s OR ba.battle_tag LIKE %s) '
                    'GROUP BY ba.id, ba.email, ba.battle_tag ORDER BY level DESC, ba.email LIMIT %s',
                    ('%' + BOT_EMAIL_SUFFIX, like(query), like(query), MAX_RESULTS + 1))
        rows = cur.fetchall()
        more, rows = len(rows) > MAX_RESULTS, rows[:MAX_RESULTS]
        found = {int(r[0]): {'id': int(r[0]), 'email': str(r[1]), 'battleTag': str(r[2] or ''), 'gameAccounts': []}
                 for r in rows}
        if not found:
            return [], False
        marks = ', '.join(['%s'] * len(found))
        cur.execute('SELECT a.battlenet_account, a.id, a.username, aa.RealmID, aa.SecurityLevel FROM auth.account a '
                    'LEFT JOIN auth.account_access aa ON aa.AccountID = a.id '
                    f'WHERE a.battlenet_account IN ({marks}) AND a.id <> %s ORDER BY a.id, aa.RealmID',
                    (*found, AH_BOT_ACCOUNT))
        games: dict[int, dict] = {}
        for bnet_id, account_id, username, realm, level in cur.fetchall():
            if account_id not in games:
                games[account_id] = {'id': int(account_id), 'name': display_name(str(username)), 'levels': []}
                found[int(bnet_id)]['gameAccounts'].append(games[account_id])
            if level is not None:
                games[account_id]['levels'].append({'realm': int(realm), 'security': int(level)})
    return list(found.values()), more


def realms() -> list[dict]:
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT id, name FROM auth.realmlist ORDER BY id')
        return [{'id': int(r[0]), 'name': str(r[1])} for r in cur.fetchall()]


def game_account(account_id: int) -> tuple[str, int] | None:
    """(username, Battle.net account id) of a game account, or None."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT username, battlenet_account FROM auth.account WHERE id = %s', (account_id,))
        row = cur.fetchone()
    return (str(row[0]), int(row[1] or 0)) if row else None


@router.get('/accounts')
async def search(request: Request, q: str = ''):
    await authenticate(request)
    q = q.strip()
    if len(q) > MAX_QUERY:
        raise error(400, 'bad_request')
    try:
        (found, more), known = await asyncio.gather(asyncio.to_thread(find_accounts, q), asyncio.to_thread(realms))
    except pymysql.MySQLError as ex:
        log.warning('admin accounts: database error %s', ex.__class__.__name__)
        raise error(503, 'database_unavailable') from ex
    return {'accounts': found, 'more': more, 'realms': known}


def is_int(value) -> bool:
    return isinstance(value, int) and not isinstance(value, bool)


@router.put('/accounts/{account_id}/level')
async def set_level(request: Request, account_id: int):
    admin = await authenticate(request)
    body = await json_body(request)
    security, realm = body.get('security'), body.get('realm')
    if not is_int(security) or not 0 <= security <= ADMIN_LEVEL:
        raise error(400, 'invalid_security')
    try:
        account, known = await asyncio.gather(asyncio.to_thread(game_account, account_id), asyncio.to_thread(realms))
    except pymysql.MySQLError as ex:
        log.warning('admin accounts: database error %s', ex.__class__.__name__)
        raise error(503, 'database_unavailable') from ex
    if not is_int(realm) or (realm != ALL_REALMS and realm not in {r['id'] for r in known}):
        raise error(400, 'invalid_realm')
    if not account or not USERNAME_RE.match(account[0]):
        raise error(404, 'account_not_found')
    username, bnet_id = account
    # an administrator who lowers their own level has locked themselves out of this API
    if bnet_id == admin.bnet_id:
        raise error(409, 'own_account')
    command = f'account set gmlevel {username} {security} {realm}'
    log.info('admin %s: %s', clean(admin), clean(command))
    try:
        await core.soap_command(command)
    except core.SoapError as ex:
        log.warning('admin %s: %s failed: %s', clean(admin), clean(command), clean(ex))
        raise error(400, str(ex)) from ex
    return {'ok': True}

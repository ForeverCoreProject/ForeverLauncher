"""Admin API for the launcher: server status, start/stop/restart, account creation and the worldserver console.

Everything is under /api/admin/ and answers JSON with machine codes (no prose): the launcher translates them.
The caller authenticates with its launcher token (`Authorization: Bearer <64 hex>`), the one bnetserver hands out at
/bnetserver/launcher/remember/. bnetserver stores SHA-256(token) as uppercase hex in auth.battlenet_launcher_tokens;
the Battle.net account behind it must own a game account with SecurityLevel >= 3. See docs/ADMIN_API.md.

Start/stop/restart talk to the Kubernetes API with the pod's ServiceAccount (k8s/rbac.yaml grants exactly that);
outside Kubernetes (Docker Compose) they answer 501.
"""
import asyncio
import hashlib
import hmac
import importlib
import logging
import os
import re
import ssl
import time
from collections import defaultdict, deque
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path

import httpx
import pymysql
from fastapi import APIRouter, Request
from fastapi.responses import JSONResponse

from .logsafe import clean


class _Core:
    """The website's module (app.main), looked up on use: it imports this one, so neither can import the other
    at load time whichever is imported first."""

    def __getattr__(self, name):
        return getattr(importlib.import_module(__package__ + '.main'), name)


core = _Core()

log = logging.getLogger('forever-web.admin')

router = APIRouter(prefix='/api/admin')
# what any logged-in player's launcher may ask about its own account (the same launcher-token authentication)
account_router = APIRouter(prefix='/api/account')

ADMIN_LEVEL = 3
COMPONENTS = ('worldserver', 'bnetserver')
ACTIONS = ('start', 'stop', 'restart')
AH_BOT_ACCOUNT = 2000000001
BOT_EMAIL_SUFFIX = '@PLAYERBOT-V2.LOCAL'
TOKEN_RE = re.compile(r'^[0-9A-Fa-f]{64}\Z')
# failed admin authentications per client IP per hour before answering 429
AUTH_FAILURES_PER_HOUR = int(os.environ.get('ADMIN_AUTH_FAILURES_PER_IP_PER_HOUR', '10'))
# compose: components are only probed over TCP
BNET_HOST = os.environ.get('BNET_HOST', 'bnetserver')
BNET_PORT = int(os.environ.get('BNET_PORT', '1119'))

SA_DIR = Path('/var/run/secrets/kubernetes.io/serviceaccount')
# tests swap these for an httpx.MockTransport / a fixed namespace
k8s_transport: httpx.AsyncBaseTransport | None = None
K8S_URL = 'https://kubernetes.default.svc'

_auth_failures: dict[str, deque] = defaultdict(deque)


@dataclass
class Admin:
    bnet_id: int
    email: str
    accounts: list = field(default_factory=list)   # [{id, name, security}]

    def __str__(self):
        return f'{self.email} (bnet {self.bnet_id})'


class ApiError(Exception):
    def __init__(self, status: int, body: dict):
        super().__init__(body.get('error'))
        self.status, self.body = status, body


def error(status: int, code: str, **extra) -> ApiError:
    return ApiError(status, {'error': code, **extra})


async def api_error_handler(_request: Request, ex: ApiError):
    return JSONResponse(ex.body, status_code=ex.status)


# ---------------- authentication ----------------

def display_name(username: str) -> str:
    """'1#1' -> 'WoW1', like bnetserver shows game accounts."""
    pos = username.find('#')
    return 'WoW' + username[pos + 1:] if pos >= 0 else username


def lookup_token(token_hash: str) -> tuple[int, str, str] | None:
    """(bnet account id, email, stored hash) of an unexpired launcher token, or None."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT t.account_id, ba.email, t.token_hash FROM auth.battlenet_launcher_tokens t '
                    'JOIN auth.battlenet_accounts ba ON ba.id = t.account_id '
                    'WHERE t.token_hash = %s AND t.expires > UNIX_TIMESTAMP()', (token_hash,))
        row = cur.fetchone()
    return (int(row[0]), str(row[1]), str(row[2])) if row else None


def game_accounts(bnet_id: int) -> list[dict]:
    """Game accounts of a Battle.net account with their SecurityLevel on every realm (RealmID -1), as bnetserver counts it for
    the realm list: a level on one realm only (an administrator of a test realm on the same login) is not the server's."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT a.id, a.username, COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a '
                    'LEFT JOIN auth.account_access aa ON aa.AccountID = a.id AND aa.RealmID = -1 '
                    'WHERE a.battlenet_account = %s GROUP BY a.id, a.username ORDER BY a.id', (bnet_id,))
        rows = cur.fetchall()
    return [{'id': int(r[0]), 'name': display_name(str(r[1])), 'security': int(r[2])} for r in rows]


def battle_tag(bnet_id: int) -> str:
    """The Battle.net account's BattleTag ("Name#1234"), or '' when it has none."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT battle_tag FROM auth.battlenet_accounts WHERE id = %s', (bnet_id,))
        row = cur.fetchone()
    return str(row[0]) if row and row[0] else ''


def _auth_blocked(ip: str) -> bool:
    now, window = time.time(), _auth_failures[ip]
    while window and now - window[0] > 3600:
        window.popleft()
    return len(window) >= AUTH_FAILURES_PER_HOUR


def _auth_failed(ip: str, status: int, code: str, reason: str) -> ApiError:
    _auth_failures[ip].append(time.time())
    log.warning('admin auth refused from %s: %s', clean(ip), clean(reason))    # never the token
    return error(status, code)


async def authenticate_player(request: Request) -> tuple[int, str]:
    """(Battle.net account id, e-mail) behind the request's launcher token, whatever the account's level."""
    ip = core.client_ip(request)
    if _auth_blocked(ip):
        raise error(429, 'rate_limited')
    scheme, _, token = request.headers.get('authorization', '').partition(' ')
    token = token.strip()
    if scheme.lower() != 'bearer' or not TOKEN_RE.match(token):
        raise _auth_failed(ip, 401, 'unauthorized', 'malformed token')
    # bnetserver hashes the token text exactly as it handed it out (uppercase) and stores uppercase hex
    token_hash = hashlib.sha256(token.encode()).hexdigest().upper()
    try:
        found = await asyncio.to_thread(lookup_token, token_hash)
        # the lookup is by hash (no secret to leak through timing), the comparison is constant-time anyway
        if not found or not hmac.compare_digest(found[2].upper(), token_hash):
            raise _auth_failed(ip, 401, 'unauthorized', 'unknown or expired token')
    except pymysql.MySQLError as ex:
        log.warning('admin auth: database error %s', ex.__class__.__name__)
        raise error(503, 'database_unavailable') from ex
    return found[0], found[1]


async def authenticate(request: Request) -> Admin:
    bnet_id, email = await authenticate_player(request)
    try:
        accounts = await asyncio.to_thread(game_accounts, bnet_id)
    except pymysql.MySQLError as ex:
        log.warning('admin auth: database error %s', ex.__class__.__name__)
        raise error(503, 'database_unavailable') from ex
    if max((a['security'] for a in accounts), default=0) < ADMIN_LEVEL:
        raise _auth_failed(core.client_ip(request), 403, 'forbidden', f'{email} (bnet {bnet_id}) is not an administrator')
    return Admin(bnet_id, email, accounts)


# ---------------- players ----------------

def online_players() -> tuple[list[str], int]:
    """(names of real players online, number of bots online)."""
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT COUNT(*) FROM characters.characters WHERE online = 1')
        total = int(cur.fetchone()[0])
        real_sql = ('SELECT c.name FROM characters.characters c LEFT JOIN auth.account a ON a.id = c.account '
                    'WHERE c.online = 1 AND c.account <> %s AND COALESCE(a.email, \'\') NOT LIKE %s {bots} '
                    'ORDER BY c.name')
        params = (AH_BOT_ACCOUNT, '%' + BOT_EMAIL_SUFFIX)
        try:
            cur.execute(real_sql.format(
                bots='AND c.account NOT IN (SELECT account_id FROM characters.playerbot_v2_account)'), params)
        except pymysql.err.ProgrammingError:
            # no playerbot module on this server: the bot e-mail suffix is all there is to go by
            cur.execute(real_sql.format(bots=''), params)
        names = [str(r[0]) for r in cur.fetchall()]
    return names, max(total - len(names), 0)


def realm_name() -> str:
    try:
        with core.db() as conn, conn.cursor() as cur:
            cur.execute('SELECT name FROM auth.realmlist ORDER BY id LIMIT 1')
            row = cur.fetchone()
        return str(row[0]) if row else core.SERVER_NAME
    except pymysql.MySQLError:
        return core.SERVER_NAME


# ---------------- Kubernetes ----------------

def in_cluster() -> bool:
    return bool(os.environ.get('KUBERNETES_SERVICE_HOST'))


def k8s_namespace() -> str:
    try:
        return (SA_DIR / 'namespace').read_text().strip() or 'forever'
    except OSError:
        return 'forever'


# The realm and the bots' chat model can run in namespaces of their own (ForeverDeploy: realm-forever, bots); each
# defaults to the website's own. The realm's world server may run under another workload name (world-normal); the API
# still calls it worldserver.
WORLD_WORKLOAD = os.environ.get('WORLD_WORKLOAD', '') or 'worldserver'
BOTS_WORKLOADS = ('bot-chat', 'llama-gpu')


def realm_namespace() -> str:
    return os.environ.get('REALM_NAMESPACE', '') or k8s_namespace()


def bots_namespace() -> str:
    return os.environ.get('BOTS_NAMESPACE', '') or k8s_namespace()


def workload_name(name: str) -> str:
    return WORLD_WORKLOAD if name == 'worldserver' else name


def namespace_of(name: str) -> str:
    """The namespace a service the API names runs in."""
    if name == 'worldserver':
        return realm_namespace()
    if name in BOTS_WORKLOADS:
        return bots_namespace()
    return k8s_namespace()


class K8sError(Exception):
    def __init__(self, message: str, status: int | None = None):
        super().__init__(message)
        self.status = status    # HTTP status of the API's answer; None when it could not be reached


def k8s_client() -> httpx.AsyncClient:
    if k8s_transport is not None:
        return httpx.AsyncClient(base_url=K8S_URL, transport=k8s_transport, timeout=10)
    # the token is projected and rotated: read it on every call
    token = (SA_DIR / 'token').read_text().strip()
    verify = ssl.create_default_context(cafile=str(SA_DIR / 'ca.crt'))
    return httpx.AsyncClient(base_url=K8S_URL, verify=verify, timeout=10,
                             headers={'Authorization': f'Bearer {token}'})


async def k8s(method: str, path: str, json: dict | None = None, params: dict | None = None) -> dict:
    headers = {'Content-Type': 'application/merge-patch+json'} if method == 'PATCH' else {}
    try:
        async with k8s_client() as client:
            r = await client.request(method, path, json=json, params=params, headers=headers)
    except (httpx.HTTPError, OSError) as ex:
        raise K8sError(ex.__class__.__name__) from ex
    if r.status_code >= 300:
        raise K8sError(f'HTTP {r.status_code} {method} {path}', r.status_code)
    return r.json()


def workload_path(kind: str, name: str, sub: str = '') -> str:
    return f'/apis/apps/v1/namespaces/{namespace_of(name)}/{kind}/{workload_name(name)}{sub}'


def pods_path(name: str, pod: str = '') -> str:
    return f'/api/v1/namespaces/{namespace_of(name)}/pods' + (f'/{pod}' if pod else '')


async def k8s_workload(name: str) -> tuple[str, dict]:
    """The workload that runs `name`: its Deployment (the kustomize manifests), or its StatefulSet when there is no
    Deployment (kind-compose runs every service as a StatefulSet). Returns the API's resource name and the object."""
    try:
        return 'deployments', await k8s('GET', workload_path('deployments', name))
    except K8sError as ex:
        if ex.status != 404:
            raise
    return 'statefulsets', await k8s('GET', workload_path('statefulsets', name))


def pod_selector(workload: dict, name: str) -> str:
    """The label selector of the workload's pods, from its own spec.selector (kind-compose labels its pods
    kind-compose/service=<name>, the kustomize manifests app=<name>)."""
    labels = workload.get('spec', {}).get('selector', {}).get('matchLabels') or {'app': name}
    return ','.join(f'{k}={v}' for k, v in sorted(labels.items()))


def workload_ready(kind: str, workload: dict) -> bool:
    spec, status = workload.get('spec', {}), workload.get('status', {})
    replicas = int(spec.get('replicas', 1) or 0)
    ready = replicas > 0 and int(status.get('readyReplicas', 0) or 0) >= replicas
    # a StatefulSet that updates OnDelete keeps updatedReplicas behind until its pods are recreated: readiness is
    # what counts there
    if kind == 'deployments':
        ready = ready and int(status.get('updatedReplicas', 0) or 0) >= replicas
    return ready


async def k8s_component(name: str) -> dict:
    result = {'name': name, 'state': 'unknown', 'ready': False, 'replicas': 0, 'image': '', 'restarts': 0,
              'since': None}
    try:
        kind, dep = await k8s_workload(name)
        pods = await k8s('GET', pods_path(name), params={'labelSelector': pod_selector(dep, name)})
    except K8sError as ex:
        log.warning('kubernetes status of %s: %s', name, ex)
        return result
    spec = dep.get('spec', {})
    replicas = int(spec.get('replicas', 1) or 0)
    containers = spec.get('template', {}).get('spec', {}).get('containers', [])
    main = next((c for c in containers if c.get('name') in (name, workload_name(name))), containers[0] if containers else {})
    ready = workload_ready(kind, dep)
    restarts, since = 0, None
    for pod in pods.get('items', []):
        if pod.get('metadata', {}).get('deletionTimestamp'):
            continue
        for cs in pod.get('status', {}).get('containerStatuses', []):
            if cs.get('name') != main.get('name'):
                continue
            restarts += int(cs.get('restartCount', 0))
            started = cs.get('state', {}).get('running', {}).get('startedAt')
            if started and (since is None or started > since):
                since = started
    result.update(replicas=replicas, image=main.get('image', ''), ready=ready, restarts=restarts, since=since,
                  state='stopped' if replicas == 0 else 'running' if ready else 'starting')
    return result


async def k8s_act(action: str, name: str) -> None:
    kind, workload = await k8s_workload(name)
    if action != 'restart':
        await k8s('PATCH', workload_path(kind, name, '/scale'),
                  json={'spec': {'replicas': 1 if action == 'start' else 0}})
        return
    strategy = workload.get('spec', {}).get('updateStrategy', {}).get('type')
    if kind == 'statefulsets' and strategy == 'OnDelete':
        # a template change does not restart OnDelete pods: delete them, and the StatefulSet recreates them
        pods = await k8s('GET', pods_path(name), params={'labelSelector': pod_selector(workload, name)})
        for pod in pods.get('items', []):
            await k8s('DELETE', pods_path(name, pod['metadata']['name']))
        return
    stamp = datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    await k8s('PATCH', workload_path(kind, name), json={'spec': {'template': {'metadata': {'annotations': {
        'kubectl.kubernetes.io/restartedAt': stamp}}}}})


def tcp_component(name: str, host: str, port: int) -> dict:
    up = core.port_open(host, port)
    return {'name': name, 'state': 'running' if up else 'unknown', 'ready': up, 'replicas': 1 if up else 0,
            'image': '', 'restarts': 0, 'since': None}


# ---------------- request helpers ----------------

async def json_body(request: Request) -> dict:
    try:
        body = await request.json()
    except ValueError as ex:
        raise error(400, 'invalid_json') from ex
    if not isinstance(body, dict):
        raise error(400, 'invalid_json')
    return body


# commands whose arguments carry a password: (prefix words, how many arguments to keep before redacting)
_SECRET_COMMANDS = (
    (('bnetaccount', 'create'), 1),
    (('bnetaccount', 'set', 'password'), 1),
    (('bnetaccount', 'password'), 0),
    (('account', 'create'), 1),
    (('account', 'set', 'password'), 1),
    (('account', 'password'), 0),
)


def redact(command: str) -> str:
    """The command as it may be logged: password arguments replaced by ***. The server takes shortened command words
    ("bnetacc cre"), so a word counts when it begins the full one: better to hide too much."""
    words = command.split()
    lowered = [w.lower().lstrip('.') for w in words]
    for prefix, keep in _SECRET_COMMANDS:
        n = len(prefix)
        if len(lowered) >= n and all(word and full.startswith(word) for word, full in zip(lowered, prefix)):
            return ' '.join(words[:n + keep] + ['***'] * len(words[n + keep:]))
    return ' '.join(words)


# ---------------- endpoints ----------------

@router.get('/me')
async def me(request: Request):
    admin = await authenticate(request)
    return {'admin': True, 'accounts': admin.accounts}


@account_router.get('/me')
async def account_me(request: Request):
    """The caller's own account, for the launcher to name it: its BattleTag, '' when it has none."""
    bnet_id, _ = await authenticate_player(request)
    try:
        tag = await asyncio.to_thread(battle_tag, bnet_id)
    except pymysql.MySQLError as ex:
        log.warning('account: database error %s', ex.__class__.__name__)
        raise error(503, 'database_unavailable') from ex
    return {'battleTag': tag}


@router.get('/status')
async def status(request: Request):
    await authenticate(request)
    kube = in_cluster()
    if kube:
        components = list(await asyncio.gather(*(k8s_component(n) for n in COMPONENTS)))
    else:
        components = list(await asyncio.gather(
            asyncio.to_thread(tcp_component, 'worldserver', core.WORLD_HOST, core.WORLD_PORT),
            asyncio.to_thread(tcp_component, 'bnetserver', BNET_HOST, BNET_PORT)))
    try:
        players, bots = await asyncio.to_thread(online_players)
    except pymysql.MySQLError as ex:
        log.warning('admin status: players query failed (%s)', ex.__class__.__name__)
        players, bots = [], 0
    online, name = await asyncio.gather(asyncio.to_thread(core.world_online), asyncio.to_thread(realm_name))
    return {
        'orchestrator': 'kubernetes' if kube else 'none',
        'components': components,
        'players_online': len(players),
        'players': players,
        'bots_online': bots,
        'realm': {'name': name, 'online': online},
    }


@router.post('/server', status_code=202)
async def server(request: Request):
    admin = await authenticate(request)
    body = await json_body(request)
    action, component, force = body.get('action'), body.get('component'), body.get('force', False)
    if action not in ACTIONS or component not in (*COMPONENTS, 'all') or not isinstance(force, bool):
        raise error(400, 'bad_request')
    if not in_cluster():
        raise error(501, 'not_supported')
    targets = list(COMPONENTS) if component == 'all' else [component]
    if 'worldserver' in targets and not force:
        try:
            players, _ = await asyncio.to_thread(online_players)
        except pymysql.MySQLError as ex:
            raise error(503, 'database_unavailable') from ex
        if players:
            log.info('admin %s: %s %s refused, players online: %s', clean(admin), clean(action), clean(component), clean(', '.join(players)))
            raise error(409, 'players_online', players=players)
    log.info('admin %s: %s %s%s', clean(admin), clean(action), clean(component), ' (force)' if force else '')
    try:
        for name in targets:
            await k8s_act(action, name)
    except K8sError as ex:
        log.warning('admin %s: %s %s failed: %s', clean(admin), clean(action), clean(component), clean(ex))
        raise error(502, 'orchestrator_error') from ex
    return JSONResponse({'ok': True}, status_code=202)


@router.post('/accounts')
async def accounts(request: Request):
    admin = await authenticate(request)
    body = await json_body(request)
    email, password, security = body.get('email'), body.get('password'), body.get('security', 0)
    if not isinstance(email, str) or not core.EMAIL_RE.match(email.strip()) or len(email) > 320:
        raise error(400, 'invalid_email')
    email = email.strip()
    if not isinstance(password, str) or not core.PASSWORD_RE.match(password):
        raise error(400, 'invalid_password')
    if isinstance(security, bool) or not isinstance(security, int) or not 0 <= security <= ADMIN_LEVEL:
        raise error(400, 'invalid_security')
    log.info('admin %s: bnetaccount create %s *** (security %s)', clean(admin), clean(email), clean(security))
    try:
        result = await core.soap_command(f'bnetaccount create {email} {password}')
    except core.SoapError as ex:
        log.warning('admin %s: account %s not created: %s', clean(admin), clean(email), clean(ex))
        raise error(400, str(ex)) from ex
    if 'created' not in result.lower():
        log.warning('admin %s: account %s: unexpected answer %s', clean(admin), clean(email), clean(repr(result)))
        raise error(400, result or 'unexpected answer')
    # "Battle.net account created: <email> with game account <id>#1"
    found = re.search(r'game account (\S+)', result)
    if not found:
        raise error(400, 'no game account created')
    account = found.group(1)
    if security > 0:
        command = f'account set gmlevel {account} {security} -1'
        log.info('admin %s: %s', clean(admin), clean(command))
        try:
            await core.soap_command(command)
        except core.SoapError as ex:
            log.warning('admin %s: %s failed: %s', clean(admin), clean(command), clean(ex))
            raise error(400, str(ex), account=account) from ex
    return {'ok': True, 'account': account}


@router.post('/console')
async def console(request: Request):
    admin = await authenticate(request)
    body = await json_body(request)
    command = body.get('command')
    if not isinstance(command, str) or not command.strip() or len(command) > 1000:
        raise error(400, 'bad_request')
    command = command.strip()
    log.info('admin %s: console %s', clean(admin), clean(redact(command)))
    try:
        return {'ok': True, 'output': await core.soap_command(command)}
    except core.SoapError as ex:
        return {'ok': False, 'output': str(ex)}

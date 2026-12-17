"""Forever Admin: the server administrators' web page, a second app in this image (`uvicorn app.admin_site:app`).

It runs as a Deployment of its own with a ServiceAccount of its own (k8s/admin); the public website (app.main) gets no
rights from it. What it does:

- **Sign-in** with the game login: bnetserver's own password step, then its authenticator step. An account without an
  authenticator is refused, and so is one without SecurityLevel 3 on all realms (RealmID -1). No launcher token is made.
- **Reads** the realm groups (ADMIN_GROUPS: their world servers, who is online), the Argo CD applications and the Kargo
  stages and freight.
- **Acts at run time only:** start, stop and restart a world server (at once, or with a countdown players see),
  announce, kick, ban and unban, find, create and level accounts, run a console command, and promote a freight through
  Kargo (a Promotion object, which commits to git). It never applies manifests, and Argo CD ignores replica counts
  here, so nothing it does is undone by a sync.
- **Audits** every action and every sign-in, with the account, on the log `forever-admin.audit` (one JSON line each).
"""
import asyncio
import json
import logging
import os
import re
import secrets
import ssl
import time
from collections import deque
from dataclasses import dataclass, field
from pathlib import Path

import httpx
import pymysql
from fastapi import FastAPI, Form, Request
from fastapi.responses import HTMLResponse, RedirectResponse, Response
from fastapi.staticfiles import StaticFiles
from fastapi.templating import Jinja2Templates

from . import accounts, admin
from . import admin_orders as orders
from . import admin_settings
from . import settings as known_settings
from . import main as core

log = logging.getLogger('forever-admin')
audit_log = logging.getLogger('forever-admin.audit')

BNET_REST_URL = os.environ.get('BNET_REST_URL', 'https://bnetserver:8081/bnetserver').rstrip('/')
GROUPS = [g.strip() for g in os.environ.get('ADMIN_GROUPS', '').split(',') if g.strip()]
ARGOCD_NAMESPACE = os.environ.get('ARGOCD_NAMESPACE', 'argocd')
KARGO_PROJECT = os.environ.get('KARGO_PROJECT', 'forever-releases')
# the stage whose promotions reach players: promoting to it checks who is online first
LIVE_STAGE = os.environ.get('KARGO_LIVE_STAGE', 'live')
# Secure cookies need HTTPS. 1: always; 0: never (`kubectl port-forward`, http://localhost); auto: when the visitor's
# request was HTTPS at a proxy in front (CloudFront-Forwarded-Proto or X-Forwarded-Proto), so the same page works both
# through CloudFront and through a port-forward
SECURE_COOKIES = os.environ.get('ADMIN_SECURE_COOKIES', '1').strip().lower()


def secure_request(request: Request) -> bool:
    if SECURE_COOKIES == 'auto':
        return 'https' in (request.headers.get('cloudfront-forwarded-proto', ''), request.headers.get('x-forwarded-proto', ''), request.url.scheme)
    return SECURE_COOKIES != '0'
SESSION_HOURS = float(os.environ.get('ADMIN_SESSION_HOURS', '8'))
IDLE_MINUTES = float(os.environ.get('ADMIN_IDLE_MINUTES', '30'))
SIGN_IN_FAILURES_PER_HOUR = int(os.environ.get('ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR', '10'))
PENDING_SECONDS = 300
COOKIE, PENDING_COOKIE = 'forever_admin', 'forever_admin_pending'
NAME_RE = re.compile(r'^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\Z')
CODE_RE = re.compile(r'^\d{6}\Z')
CONSOLE_MAX = 1000
CONSOLE_KEPT = 20
# a session's administrator level is read again this often, and before every action
RECHECK_SECONDS = 60
# tests swap this for an httpx.MockTransport
bnet_transport: httpx.AsyncBaseTransport | None = None


# ---------------- sessions ----------------

@dataclass
class Session:
    bnet_id: int
    email: str
    csrf: str
    created: float
    seen: float
    flash: tuple[str, str] | None = None    # ('ok' | 'ko', text): what the last action did, shown once
    checked: float = 0    # when its level was last read
    last_pr: str = ''    # the pull request its last settings change opened
    console: deque = field(default_factory=lambda: deque(maxlen=CONSOLE_KEPT))    # this session's commands and answers


@dataclass
class Pending:
    cookies: dict
    email: str
    created: float
    tries: int = 0


_sessions: dict[str, Session] = {}
_pending: dict[str, Pending] = {}
_failures: dict[str, deque] = {}
countdowns: dict[tuple[str, str], float] = {}    # (group, world server) -> when its announced restart happens
recent: deque = deque(maxlen=200)    # the audit lines this process wrote, newest last, shown on the page


def audit(who: str, action: str, target: str = '', result: str = 'ok', **extra) -> None:
    line = {'time': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'who': who, 'action': action,
            'target': target, 'result': result, **extra}
    recent.append(line)
    # One record per line, whatever an administrator typed: ensure_ascii escapes every line break JSON would keep
    # (U+2028, U+0085, ...), and the replace is what code scanners recognise; it never matches escaped JSON.
    audit_log.info(json.dumps(line).replace('\r', '').replace('\n', ''))


def session_of(request: Request) -> Session | None:
    sid = request.cookies.get(COOKIE, '')
    found = _sessions.get(sid)
    now = time.time()
    if not found or now - found.created > SESSION_HOURS * 3600 or now - found.seen > IDLE_MINUTES * 60:
        _sessions.pop(sid, None)
        return None
    found.seen = now
    return found


async def signed_in(request: Request, acting: bool = False) -> Session | None:
    """The request's session while its account is still an administrator: one who lost the level is out within a minute,
    and before their next action. A database that cannot be reached signs nobody out: it is when a restart is needed."""
    found = session_of(request)
    if not found or (not acting and time.time() - found.checked < RECHECK_SECONDS):
        return found
    try:
        levels = await asyncio.to_thread(admin.game_accounts, found.bnet_id)
    except pymysql.MySQLError as ex:
        log.warning('level of %s not read: %s', found.bnet_id, ex.__class__.__name__)
        return found
    if max((a['security'] for a in levels), default=0) < admin.ADMIN_LEVEL:
        _sessions.pop(request.cookies.get(COOKIE, ''), None)
        audit(found.email, 'signed out', result='refused', reason='no longer an administrator')
        return None
    found.checked = time.time()
    return found


def blocked(ip: str) -> bool:
    window = _failures.setdefault(ip, deque())
    while window and time.time() - window[0] > 3600:
        window.popleft()
    return len(window) >= SIGN_IN_FAILURES_PER_HOUR


def failed(ip: str, email: str, reason: str) -> None:
    _failures.setdefault(ip, deque()).append(time.time())
    audit(email or '?', 'sign-in', result='refused', reason=reason, ip=ip)


def set_cookie(request: Request, response: Response, name: str, value: str, max_age: int) -> None:
    response.set_cookie(name, value, max_age=max_age, httponly=True, secure=secure_request(request), samesite='strict', path='/')


# ---------------- bnetserver ----------------

def bnet_client(cookies: dict | None = None) -> httpx.AsyncClient:
    if bnet_transport is not None:
        return httpx.AsyncClient(base_url=BNET_REST_URL, transport=bnet_transport, cookies=cookies, timeout=15)
    # bnetserver's certificate is for the game's portal name, not the Service's: verify it against the server's own CA,
    # without the host name
    context = ssl.create_default_context(cafile=str(core.CA_CERT))
    context.check_hostname = False
    return httpx.AsyncClient(base_url=BNET_REST_URL, verify=context, cookies=cookies, timeout=15)


def login_form(*inputs: tuple[str, str]) -> dict:
    return {'version': '1.0', 'inputs': [{'input_id': k, 'value': v} for k, v in inputs]}


def ticket_account(ticket: str) -> tuple[int, str] | None:
    with core.db() as conn, conn.cursor() as cur:
        cur.execute('SELECT id, email FROM auth.battlenet_accounts WHERE LoginTicket = %s AND LoginTicketExpiry > UNIX_TIMESTAMP()',
                    (ticket,))
        row = cur.fetchone()
    return (int(row[0]), str(row[1])) if row else None


# ---------------- reading the cluster ----------------

async def k8s_get(path: str, params: dict | None = None) -> dict:
    try:
        return await admin.k8s('GET', path, params=params)
    except admin.K8sError as ex:
        log.warning('kubernetes %s: %s', path, ex)
        return {}


def tag_of(image: str) -> str:
    return image.rpartition(':')[2] if ':' in image.rpartition('/')[2] else ''


def players_on(characters_db: str) -> tuple[list[str], int]:
    """(real players online, bots online) on one realm, from its characters database."""
    if not re.fullmatch(r'[A-Za-z0-9_]{1,64}', characters_db):
        return [], 0
    with core.db() as conn, conn.cursor() as cur:
        cur.execute(f'SELECT COUNT(*) FROM `{characters_db}`.characters WHERE online = 1')
        total = int(cur.fetchone()[0])
        sql = (f'SELECT c.name FROM `{characters_db}`.characters c LEFT JOIN auth.account a ON a.id = c.account '
               'WHERE c.online = 1 AND c.account <> %s AND COALESCE(a.email, \'\') NOT LIKE %s {bots} ORDER BY c.name')
        params = (admin.AH_BOT_ACCOUNT, '%' + admin.BOT_EMAIL_SUFFIX)
        try:
            cur.execute(sql.format(bots=f'AND c.account NOT IN (SELECT account_id FROM `{characters_db}`.playerbot_v2_account)'), params)
        except pymysql.err.ProgrammingError:
            cur.execute(sql.format(bots=''), params)
        names = [str(r[0]) for r in cur.fetchall()]
    return names, max(total - len(names), 0)


async def realms() -> list[dict]:
    """Every world server of the realm groups, with its realm's settings and who is online."""
    found = []
    for group in GROUPS:
        deployments, pods = await asyncio.gather(
            k8s_get(f'/apis/apps/v1/namespaces/{group}/deployments', {'labelSelector': 'app.kubernetes.io/component=world'}),
            k8s_get(f'/api/v1/namespaces/{group}/pods', {'labelSelector': 'app.kubernetes.io/component=world'}))
        for dep in deployments.get('items', []):
            name = dep['metadata']['name']
            ruleset = name.removeprefix('world-')
            env = (await k8s_get(f'/api/v1/namespaces/{group}/configmaps/forever-env-{ruleset}')).get('data', {})
            spec, status = dep.get('spec', {}), dep.get('status', {})
            replicas = int(spec.get('replicas', 1) or 0)
            containers = spec.get('template', {}).get('spec', {}).get('containers', [])
            image = containers[0].get('image', '') if containers else ''
            selector = spec.get('selector', {}).get('matchLabels', {})
            restarts = sum(int(cs.get('restartCount', 0)) for p in pods.get('items', [])
                           if all(p['metadata'].get('labels', {}).get(k) == v for k, v in selector.items())
                           for cs in p.get('status', {}).get('containerStatuses', []) if cs.get('name') == containers[0].get('name'))
            ready = admin.workload_ready('deployments', dep)
            realm = {'group': group, 'name': name, 'realm': env.get('REALM_NAME', name), 'id': env.get('REALM_ID', ''),
                     'version': tag_of(image), 'replicas': replicas, 'restarts': restarts,
                     'state': 'stopped' if replicas == 0 else 'running' if ready else 'starting',
                     'characters_db': env.get('CHARACTERS_DB', ''), 'players': [], 'bots': 0, 'players_known': False}
            if realm['characters_db']:
                try:
                    realm['players'], realm['bots'] = await asyncio.to_thread(players_on, realm['characters_db'])
                    realm['players_known'] = True
                except pymysql.MySQLError as ex:
                    log.warning('players on %s: %s', name, ex.__class__.__name__)
            found.append(realm)
    return sorted(found, key=lambda r: (r['group'], int(r['id'] or 0)))


async def applications() -> list[dict]:
    items = (await k8s_get(f'/apis/argoproj.io/v1alpha1/namespaces/{ARGOCD_NAMESPACE}/applications')).get('items', [])
    admin_settings.use_repo_of(items)
    return [{'name': a['metadata']['name'], 'sync': a.get('status', {}).get('sync', {}).get('status', 'Unknown'),
             'health': a.get('status', {}).get('health', {}).get('status', 'Unknown')} for a in items]


async def releases() -> dict:
    base = f'/apis/kargo.akuity.io/v1alpha1/namespaces/{KARGO_PROJECT}'
    freight, stages = await asyncio.gather(k8s_get(f'{base}/freights'), k8s_get(f'{base}/stages'))
    by_name = {}
    for f in freight.get('items', []):
        st = f.get('status', {})
        by_name[f['metadata']['name']] = {
            'name': f['metadata']['name'], 'alias': f.get('alias') or f['metadata'].get('labels', {}).get('kargo.akuity.io/alias', ''),
            'versions': sorted({i.get('tag', '') for i in f.get('images', [])}),
            'created': f['metadata'].get('creationTimestamp', ''),
            'verified_in': sorted(st.get('verifiedIn', {})), 'approved_for': sorted(st.get('approvedFor', {}))}
    out = []
    for s in stages.get('items', []):
        name = s['metadata']['name']
        st = s.get('status', {})
        current = ''
        history = st.get('freightHistory') or []
        if history:
            current = next(iter(history[0].get('items', {}).values()), {}).get('name', '')
        upstream = [u for r in s.get('spec', {}).get('requestedFreight', []) for u in r.get('sources', {}).get('stages', [])]
        # what this stage may take: freight verified in every upstream stage, approved for it, or any when it has none
        available = [f for f in by_name.values()
                     if (not upstream or all(u in f['verified_in'] for u in upstream) or name in f['approved_for'])]
        out.append({'name': name, 'current': by_name.get(current), 'available': sorted(available, key=lambda f: f['created'], reverse=True),
                    'promoting': (st.get('currentPromotion') or {}).get('name', ''),
                    'last': (st.get('lastPromotion') or {}).get('status', {}).get('phase', '')})
    order = {'ptr': 0, LIVE_STAGE: 1}
    return {'stages': sorted(out, key=lambda s: (order.get(s['name'], 2), s['name']))}


# ---------------- app ----------------

app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
BASE = Path(__file__).parent
app.mount('/static', StaticFiles(directory=BASE / 'static'), name='static')
templates = Jinja2Templates(directory=BASE / 'templates' / 'admin')


@app.middleware('http')
async def headers(request: Request, call_next):
    response = await call_next(request)
    response.headers['Cache-Control'] = 'no-store'
    response.headers['X-Frame-Options'] = 'DENY'
    response.headers['Referrer-Policy'] = 'no-referrer'
    response.headers['Content-Security-Policy'] = "default-src 'self'; frame-ancestors 'none'; form-action 'self'"
    return response


def page(request: Request, name: str, status_code: int = 200, **ctx) -> HTMLResponse:
    return templates.TemplateResponse(request, name, {'asset': core.ASSET_VERSION, **ctx}, status_code=status_code)


def back(session: Session, message: str = '', error: str = '', to: str = '/') -> RedirectResponse:
    session.flash = ('ko', error) if error else ('ok', message)
    return RedirectResponse(to, status_code=303)


def realm_url(group: str, name: str) -> str:
    return '/?' + str(httpx.QueryParams({'realm': f'{group}/{name}'}))


# why sign-in starts again: a key in the address, so a link cannot put its own text on the page
SIGN_IN_AGAIN = {'expired': 'Sign in again.', 'codes': 'Too many wrong codes: sign in again.'}


@app.get('/healthz')
async def healthz():
    return {'ok': True}


@app.get('/sign-in', response_class=HTMLResponse)
async def sign_in_page(request: Request, why: str = ''):
    return page(request, 'sign-in.html', step='password', error=SIGN_IN_AGAIN.get(why, ''))


@app.post('/sign-in')
async def sign_in(request: Request, email: str = Form(''), password: str = Form('')):
    ip = core.client_ip(request)
    email = email.strip()
    if blocked(ip):
        return page(request, 'sign-in.html', 429, step='password', error='Too many failed sign-ins: try again later.')
    if not core.EMAIL_RE.match(email) or not 1 <= len(password) <= 128:
        failed(ip, email, 'malformed')
        return page(request, 'sign-in.html', 400, step='password', error='Enter your account e-mail and password.')
    try:
        async with bnet_client() as client:
            r = await client.post('/login/', json=login_form(('account_name', email), ('password', password)))
            answer = r.json()
            cookies = dict(client.cookies)
    except (httpx.HTTPError, ValueError) as ex:
        log.warning('bnetserver login: %s', ex.__class__.__name__)
        return page(request, 'sign-in.html', 503, step='password', error='The login server cannot be reached.')
    if answer.get('authentication_state') != 'AUTHENTICATOR':
        # a ticket without the authenticator step: right password, but no authenticator on the account
        reason = 'no authenticator' if answer.get('login_ticket') else 'wrong e-mail or password'
        failed(ip, email, reason)
        message = ('This account has no authenticator, which the admin page requires.' if answer.get('login_ticket')
                   else 'Wrong e-mail or password.')
        return page(request, 'sign-in.html', 401, step='password', error=message)
    pid = secrets.token_urlsafe(32)
    _pending[pid] = Pending(cookies, email, time.time())
    response = page(request, 'sign-in.html', step='code', email=email)
    set_cookie(request, response, PENDING_COOKIE, pid, PENDING_SECONDS)
    return response


@app.post('/sign-in/code')
async def sign_in_code(request: Request, code: str = Form('')):
    ip = core.client_ip(request)
    pid = request.cookies.get(PENDING_COOKIE, '')
    pending = _pending.get(pid)
    if not pending or time.time() - pending.created > PENDING_SECONDS or blocked(ip):
        _pending.pop(pid, None)
        return RedirectResponse('/sign-in?why=expired', status_code=303)
    code = re.sub(r'\D', '', code)
    if not CODE_RE.match(code):
        return page(request, 'sign-in.html', 400, step='code', email=pending.email, error='The code is six digits.')
    try:
        async with bnet_client(pending.cookies) as client:
            r = await client.post('/login/authenticator/', json=login_form(('authenticator_input', code)))
            answer = r.json()
    except (httpx.HTTPError, ValueError) as ex:
        log.warning('bnetserver authenticator: %s', ex.__class__.__name__)
        return page(request, 'sign-in.html', 503, step='code', email=pending.email, error='The login server cannot be reached.')
    ticket = answer.get('login_ticket', '')
    if not ticket:
        failed(ip, pending.email, 'wrong authenticator code')
        if answer.get('authentication_state') == 'AUTHENTICATOR':
            return page(request, 'sign-in.html', 401, step='code', email=pending.email, error='Wrong code: try the next one.')
        _pending.pop(pid, None)
        return RedirectResponse('/sign-in?why=codes', status_code=303)
    _pending.pop(pid, None)
    try:
        account = await asyncio.to_thread(ticket_account, ticket)
        levels = await asyncio.to_thread(admin.game_accounts, account[0]) if account else []
    except pymysql.MySQLError as ex:
        log.warning('sign-in: database error %s', ex.__class__.__name__)
        return page(request, 'sign-in.html', 503, step='password', error='The database cannot be reached.')
    if not account or max((a['security'] for a in levels), default=0) < admin.ADMIN_LEVEL:
        failed(ip, pending.email, 'not an administrator')
        return page(request, 'sign-in.html', 403, step='password', error='This account is not a server administrator.')
    sid = secrets.token_urlsafe(32)
    now = time.time()
    _sessions[sid] = Session(account[0], account[1], secrets.token_urlsafe(24), now, now)
    audit(account[1], 'sign-in', ip=ip)
    response = RedirectResponse('/', status_code=303)
    set_cookie(request, response, COOKIE, sid, int(SESSION_HOURS * 3600))
    response.delete_cookie(PENDING_COOKIE, path='/')
    return response


@app.post('/sign-out')
async def sign_out(request: Request, csrf: str = Form('')):
    found = session_of(request)
    if found and secrets.compare_digest(csrf, found.csrf):
        _sessions.pop(request.cookies.get(COOKIE, ''), None)
        audit(found.email, 'sign-out')
    response = RedirectResponse('/sign-in', status_code=303)
    response.delete_cookie(COOKIE, path='/')
    return response


# a realm's artwork, by its ruleset (our own scenes, the launcher's)
SCENES = {'normal': 'kingdom', 'pvp': 'runegate', 'rp': 'winter'}


def view(request: Request, name: str, tab: str, session: Session, **ctx) -> HTMLResponse:
    flash, session.flash = session.flash, None
    return page(request, name, tab=tab, session=session, flash=flash, **ctx)


def countdown(realm: dict) -> int | None:
    """Minutes until the restart announced from this page, or None."""
    at = countdowns.get((realm['group'], realm['name']))
    if at is None or at < time.time():
        countdowns.pop((realm['group'], realm['name']), None)
        return None
    return max(1, round((at - time.time()) / 60))


@app.get('/', response_class=HTMLResponse)
async def realms_page(request: Request, realm: str = ''):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    all_realms = await realms()
    for r in all_realms:
        r['key'] = f"{r['group']}/{r['name']}"
        r['url'] = realm_url(r['group'], r['name'])
        r['ruleset'] = r['name'].removeprefix('world-')
        r['scene'] = SCENES.get(r['ruleset'], 'kingdom')
    # no realm named: all of them, as cards
    chosen = next((r for r in all_realms if r['key'] == realm), None)
    return view(request, 'realms.html', 'realms', found, realms=all_realms, realm=chosen,
                restarting=countdown(chosen) if chosen else None, countdowns=orders.COUNTDOWNS, durations=orders.DURATIONS)


@app.get('/releases', response_class=HTMLResponse)
async def releases_page(request: Request):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    apps, kargo = await asyncio.gather(applications(), releases())
    return view(request, 'releases.html', 'releases', found, apps=apps, stages=kargo['stages'], live_stage=LIVE_STAGE)


@app.get('/activity', response_class=HTMLResponse)
async def activity_page(request: Request):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    return view(request, 'activity.html', 'activity', found, recent=list(reversed(recent)))


async def acting(request: Request, csrf: str) -> Session | None:
    found = session_of(request)
    if not found or not secrets.compare_digest(csrf.encode(), found.csrf.encode()):
        return None
    return await signed_in(request, acting=True)


def valid_realm(group: str, name: str) -> bool:
    return group in GROUPS and bool(NAME_RE.match(name)) and name.startswith('world-')


async def realm_players(group: str, name: str) -> list[str] | None:
    """Real players online on one world server; None when that cannot be told."""
    for r in await realms():
        if r['group'] == group and r['name'] == name:
            return r['players'] if r['players_known'] else None
    return None


async def players_allow(found: Session, group: str, name: str, confirm: str, action: str) -> tuple[list[str], str]:
    """(who is online, '') when a world server may go away at once, else why not: with players online, or when that
    cannot be told, its name has to be typed."""
    players = await realm_players(group, name)
    if confirm == name or players == []:
        return players or [], ''
    if players is None:
        audit(found.email, action, f'{group}/{name}', 'refused', reason='players unknown')
        return [], f'Who is online on {name} is unknown: type its name to {action} anyway.'
    audit(found.email, action, f'{group}/{name}', 'refused', players=players)
    return [], f'{len(players)} player(s) online on {name} ({", ".join(players[:10])}): type its name to {action} anyway.'


async def tell(group: str, name: str, command: str) -> str:
    try:
        return await core.soap_command(command, url=f'http://{name}.{group}:7878/')
    except core.SoapError as ex:
        # the shared helper's own words are the website's (French) when the server does not answer at all
        if 'injoignable' in str(ex):
            raise core.SoapError(f"{name} does not answer: it is stopped or still starting.") from ex
        raise


async def order(found: Session, action: str, group: str, name: str, command: str, done: str, to: str, **extra) -> RedirectResponse:
    """Gives a world server one of our own commands, audits it and says how it went."""
    target = f'{group}/{name}'
    try:
        await tell(group, name, command)
    except core.SoapError as ex:
        audit(found.email, action, target, 'failed', reason=str(ex), **extra)
        return back(found, to=to, error=f'Not done: {ex}')
    audit(found.email, action, target, **extra)
    return back(found, to=to, message=done)


@app.post('/realms/{group}/{name}/restart')
async def restart(request: Request, group: str, name: str, csrf: str = Form(''), confirm: str = Form(''),
                  minutes: int = Form(0), reason: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    to = realm_url(group, name)
    if minutes:
        try:
            command = orders.restart(minutes, reason)
        except orders.Refused as ex:
            return back(found, to=to, error=str(ex))
        answer = await order(found, 'restart', group, name, command, f'{name} restarts in {minutes} minutes: players see the countdown.',
                             to, minutes=minutes, text=reason.strip())
        if found.flash and found.flash[0] == 'ok':
            countdowns[(group, name)] = time.time() + minutes * 60
        return answer
    players, why_not = await players_allow(found, group, name, confirm, 'restart')
    if why_not:
        return back(found, to=to, error=why_not)
    stamp = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    return await patch_world(found, 'restart', group, name, players, f'{name} is restarting.',
                             {'spec': {'template': {'metadata': {'annotations': {'kubectl.kubernetes.io/restartedAt': stamp}}}}})


async def patch_world(found: Session, action: str, group: str, name: str, players: list[str], done: str, body: dict) -> RedirectResponse:
    to = realm_url(group, name)
    try:
        await admin.k8s('PATCH', f'/apis/apps/v1/namespaces/{group}/deployments/{name}', json=body)
    except admin.K8sError as ex:
        audit(found.email, action, f'{group}/{name}', 'failed', reason=str(ex))
        return back(found, to=to, error=f'Not done: {ex}')
    countdowns.pop((group, name), None)
    audit(found.email, action, f'{group}/{name}', players=players)
    return back(found, to=to, message=done)


@app.post('/realms/{group}/{name}/cancel-restart')
async def cancel_restart(request: Request, group: str, name: str, csrf: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    answer = await order(found, 'cancel restart', group, name, orders.CANCEL_RESTART, f'The restart of {name} is cancelled.', realm_url(group, name))
    if found.flash and found.flash[0] == 'ok':
        countdowns.pop((group, name), None)
    return answer


@app.post('/realms/{group}/{name}/stop')
async def stop(request: Request, group: str, name: str, csrf: str = Form(''), confirm: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    players, why_not = await players_allow(found, group, name, confirm, 'stop')
    if why_not:
        return back(found, to=realm_url(group, name), error=why_not)
    return await patch_world(found, 'stop', group, name, players, f'{name} is stopping. It stays off until you start it.', {'spec': {'replicas': 0}})


@app.post('/realms/{group}/{name}/start')
async def start(request: Request, group: str, name: str, csrf: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    return await patch_world(found, 'start', group, name, [], f'{name} is starting: it takes a few minutes.', {'spec': {'replicas': 1}})


@app.post('/realms/{group}/{name}/announce')
async def announce(request: Request, group: str, name: str, csrf: str = Form(''), text: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    try:
        command = orders.announce(text)
    except orders.Refused as ex:
        return back(found, to=realm_url(group, name), error=str(ex))
    return await order(found, 'announce', group, name, command, f'Announced on {name}.', realm_url(group, name), text=text.strip())


# ---------------- players ----------------

def players_url(q: str = '') -> str:
    return '/players' + (('?' + str(httpx.QueryParams({'q': q}))) if q else '')


@app.get('/players', response_class=HTMLResponse)
async def players_page(request: Request, q: str = ''):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    q = q.strip()[:accounts.MAX_QUERY]
    all_realms = await realms()
    characters, unknown = [], []
    for r in all_realms:
        try:
            rows = await asyncio.to_thread(orders.find_characters, r['characters_db'], q, not q)
        except (pymysql.MySQLError, orders.Refused) as ex:
            log.warning('characters of %s/%s: %s', r['group'], r['name'], ex.__class__.__name__)
            unknown.append(r['realm'])
            continue
        characters += [{**c, 'realm': r['realm'], 'key': f"{r['group']}/{r['name']}"} for c in rows]
    try:
        banned = await asyncio.to_thread(orders.bans)
    except pymysql.MySQLError as ex:
        log.warning('bans: %s', ex.__class__.__name__)
        banned = None
    running = [f"{r['group']}/{r['name']}" for r in all_realms if r['state'] == 'running']
    return view(request, 'players.html', 'players', found, q=q, characters=characters, unknown=unknown, banned=banned,
                durations=orders.DURATIONS, unban_on=running[0] if running else '')


async def player_target(realm: str, player: str) -> tuple[str, str, str, int, int]:
    """(group, world server, the character's exact name, Battle.net account, its level) of a form's realm and player."""
    group, _, name = realm.partition('/')
    if not valid_realm(group, name):
        raise orders.Refused('No such realm.')
    orders.character(player)
    world = next((r for r in await realms() if r['group'] == group and r['name'] == name), None)
    if not world:
        raise orders.Refused('No such realm.')
    try:
        owner = await asyncio.to_thread(orders.owner, world['characters_db'], player)
    except pymysql.MySQLError as ex:
        raise orders.Refused('The database cannot be reached.') from ex
    if not owner:
        raise orders.Refused(f'No character is called {player} on {world["realm"]}.')
    return (group, name, *owner)


@app.post('/players/kick')
async def kick(request: Request, csrf: str = Form(''), realm: str = Form(''), player: str = Form(''), reason: str = Form(''), to: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    try:
        group, name, exact, _, _ = await player_target(realm, player.strip())
        command = orders.kick(exact, reason)
    except orders.Refused as ex:
        return back(found, to='/players', error=str(ex))
    return await order(found, 'kick', group, name, command, f'{exact} was kicked.', realm_url(group, name) if to == 'realm' else '/players',
                       player=exact, text=reason.strip())


@app.post('/players/ban')
async def ban(request: Request, csrf: str = Form(''), realm: str = Form(''), player: str = Form(''), duration: str = Form(''),
              reason: str = Form(''), to: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    try:
        group, name, exact, bnet_id, level = await player_target(realm, player.strip())
        if bnet_id == found.bnet_id:
            raise orders.Refused('That is your own account.')
        if level >= admin.ADMIN_LEVEL:
            raise orders.Refused(f'{exact} is an administrator: take the level away first (Accounts).')
        command = orders.ban(exact, duration, reason)
    except orders.Refused as ex:
        return back(found, to='/players', error=str(ex))
    return await order(found, 'ban', group, name, command, f'The account of {exact} is banned ({orders.DURATIONS[duration].lower()}).',
                       realm_url(group, name) if to == 'realm' else '/players', player=exact, duration=duration, text=reason.strip())


@app.post('/players/unban')
async def unban(request: Request, csrf: str = Form(''), account: str = Form(''), realm: str = Form('')):
    """Bans are on the login's accounts, so any running world server lifts one."""
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    group, _, name = realm.partition('/')
    if not valid_realm(group, name):
        return back(found, to='/players', error='A ban is lifted by a world server, and none is running.')
    try:
        command = orders.unban(account)
    except orders.Refused as ex:
        return back(found, to='/players', error=str(ex))
    answer = await order(found, 'unban', group, name, command, f'{account} is no longer banned.', '/players', account=account)
    # the server answers a ban it could not lift as a success, with the reason as text
    try:
        if found.flash and found.flash[0] == 'ok' and any(b['account'] == account for b in await asyncio.to_thread(orders.bans)):
            found.flash = ('ko', f'{account} is still banned.')
    except pymysql.MySQLError:
        pass
    return answer


# ---------------- accounts ----------------

async def a_world() -> tuple[str, str]:
    """A running world server: accounts are the login's, and any of them has the commands."""
    for r in await realms():
        if r['state'] == 'running':
            return r['group'], r['name']
    raise orders.Refused('Accounts are changed by a world server, and none is running.')


def accounts_url(q: str = '') -> str:
    return '/accounts' + (('?' + str(httpx.QueryParams({'q': q}))) if q else '')


@app.get('/accounts', response_class=HTMLResponse)
async def accounts_page(request: Request, q: str = ''):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    q = q.strip()[:accounts.MAX_QUERY]
    try:
        (rows, more), known = await asyncio.gather(asyncio.to_thread(accounts.find_accounts, q), asyncio.to_thread(accounts.realms))
    except pymysql.MySQLError as ex:
        log.warning('accounts: %s', ex.__class__.__name__)
        rows, more, known = None, False, []
    names = {r['id']: r['name'] for r in known}
    for a in rows or []:
        for g in a['gameAccounts']:
            g['shown'] = [{'level': orders.LEVELS.get(lv['security'], str(lv['security'])), 'security': lv['security'],
                           'realm': 'all realms' if lv['realm'] == accounts.ALL_REALMS else names.get(lv['realm'], f"realm {lv['realm']}")}
                          for lv in g['levels'] if lv['security'] > 0]
    return view(request, 'accounts.html', 'accounts', found, q=q, accounts=rows, more=more, known=known, levels=orders.LEVELS)


@app.post('/accounts/create')
async def create_account(request: Request, csrf: str = Form(''), email: str = Form(''), password: str = Form(''), battletag: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    email, battletag = email.strip(), battletag.strip()
    try:
        if not core.EMAIL_RE.match(email):
            raise orders.Refused('That is not an e-mail address.')
        if not core.PASSWORD_RE.match(password):
            raise orders.Refused('A password is 8 to 64 letters, digits or signs, without spaces.')
        if battletag and not core.BATTLETAG_NAME_RE.match(battletag):
            raise orders.Refused('A name is 2 to 12 letters or digits and starts with a letter.')
        group, name = await a_world()
        result = await tell(group, name, f'bnetaccount create {email} {password}')
        if 'created' not in result.lower():
            raise orders.Refused(f'Not created: {result or "no answer"}')
    except orders.Refused as ex:
        audit(found.email, 'create account', email[:320], 'failed', reason=str(ex))
        return back(found, to='/accounts', error=str(ex))
    except core.SoapError as ex:
        audit(found.email, 'create account', email, 'failed', reason=str(ex))
        return back(found, to='/accounts', error=f'Not created: {ex}')
    audit(found.email, 'create account', email)
    message = f'{email} can log in now.'
    if battletag:
        try:
            await tell(group, name, f'bnetaccount set battletag {email} {battletag}')
        except core.SoapError as ex:
            message += f' Its name was not set: {ex}'
    return back(found, to=accounts_url(email), message=message)


@app.post('/accounts/level')
async def account_level(request: Request, csrf: str = Form(''), account: int = Form(0), security: int = Form(-1), realm: int = Form(-2),
                        confirm: str = Form(''), q: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    target = str(account)
    try:
        if security not in orders.LEVELS:
            raise orders.Refused('Choose a level.')
        try:
            known, row = await asyncio.gather(asyncio.to_thread(accounts.realms), asyncio.to_thread(accounts.game_account, account))
        except pymysql.MySQLError as ex:
            raise orders.Refused('The database cannot be reached.') from ex
        if realm != accounts.ALL_REALMS and realm not in {r['id'] for r in known}:
            raise orders.Refused('Choose the realms.')
        if not row:
            raise orders.Refused('No such account.')
        target = orders.game_account(row[0])
        if row[1] == found.bnet_id:
            raise orders.Refused('Your own level is not changed here: you could lock yourself out.')
        if security >= admin.ADMIN_LEVEL and confirm != orders.LEVELS[security].lower():
            raise orders.Refused(f'Type "{orders.LEVELS[security].lower()}" to give someone full control.')
        group, name = await a_world()
        await tell(group, name, f'account set gmlevel {target} {security} {realm}')
    except (orders.Refused, core.SoapError) as ex:
        audit(found.email, 'set level', target, 'failed', level=security, realm=realm, reason=str(ex))
        return back(found, to=accounts_url(q), error=str(ex))
    audit(found.email, 'set level', target, level=security, realm=realm)
    return back(found, to=accounts_url(q), message=f'{target} is now: {orders.LEVELS[security].lower()}.')


# ---------------- settings ----------------

async def realm_configmaps(group: str, world: str) -> tuple[dict, dict]:
    ruleset = world.removeprefix('world-')
    return (await admin.k8s('GET', f'/api/v1/namespaces/{group}/configmaps/forever-env-{ruleset}'),
            await admin.k8s('GET', f'/api/v1/namespaces/{group}/configmaps/overrides-{ruleset}'))


@app.get('/settings', response_class=HTMLResponse)
async def settings_page(request: Request, realm: str = ''):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    all_realms = [{**r, 'key': f"{r['group']}/{r['name']}"} for r in await realms()]
    chosen = next((r for r in all_realms if r['key'] == realm), all_realms[0] if all_realms else None)
    groups, error = [], ''
    await applications()    # the site repo is Argo CD's
    if chosen:
        try:
            groups = admin_settings.current(*await realm_configmaps(chosen['group'], chosen['name']))
        except admin.K8sError as ex:
            error = f'The settings cannot be read: {ex}'
    return view(request, 'settings.html', 'settings', found, realms=all_realms, realm=chosen, groups=groups, error=error,
                enabled=admin_settings.enabled(), repo=admin_settings.REPO,
                app_name=admin_settings.app_of(chosen['group'], chosen['name']) if chosen else '')


@app.post('/settings')
async def propose_settings(request: Request):
    form = dict(await request.form())
    found = await acting(request, str(form.get('csrf', '')))
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    realm = str(form.get('realm', ''))
    group, _, name = realm.partition('/')
    to = '/settings?' + str(httpx.QueryParams({'realm': realm}))
    if not valid_realm(group, name):
        return back(found, to='/settings', error='No such realm.')
    await applications()
    if not admin_settings.enabled():
        return back(found, to=to, error='Changing settings needs the forever-admin-github token and Argo CD: see the README.')
    world = next((r for r in await realms() if r['group'] == group and r['name'] == name), None)
    app_name = admin_settings.app_of(group, name)
    try:
        env_cm, overrides_cm = await realm_configmaps(group, name)
        changes = admin_settings.wanted({k: str(v) for k, v in form.items()}, admin_settings.current(env_cm, overrides_cm))
        if not changes:
            return back(found, to=to, error='Nothing was changed.')
        url = await admin_settings.propose(app_name, world['realm'] if world else name, found.email, changes,
                                           (overrides_cm.get('data') or {}).get(known_settings.OVERRIDES_KEY, ''))
    except known_settings.Invalid as ex:
        return back(found, to=to, error=f'{admin_settings.LABELS.get(ex.key, ex.key)}: {ex.reason.replace("_", " ")}.')
    except (admin.K8sError, admin_settings.Failed) as ex:
        audit(found.email, 'settings', app_name, 'failed', reason=str(ex))
        return back(found, to=to, error=str(ex))
    audit(found.email, 'settings', app_name, text=', '.join(f'{k}={v}' for k, v in changes.items()), pull_request=url)
    found.last_pr = url
    return back(found, to=to, message='Pull request opened. Merge it, sync the application, then restart the realm.')


@app.post('/releases/sync')
async def sync_application(request: Request, csrf: str = Form(''), application: str = Form('')):
    """Argo CD applies what is in git for one application: what its own Sync button does."""
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not NAME_RE.match(application):
        return back(found, to='/releases', error='No such application.')
    body = {'operation': {'initiatedBy': {'username': f'admin page: {found.email.lower()}'}, 'sync': {'prune': True}}}
    try:
        await admin.k8s('PATCH', f'/apis/argoproj.io/v1alpha1/namespaces/{ARGOCD_NAMESPACE}/applications/{application}', json=body)
    except admin.K8sError as ex:
        audit(found.email, 'sync', application, 'failed', reason=str(ex))
        return back(found, to='/releases', error=f'Not synced: {ex}')
    audit(found.email, 'sync', application)
    return back(found, to='/releases', message=f'{application} is syncing.')


# ---------------- console ----------------

@app.get('/console', response_class=HTMLResponse)
async def console_page(request: Request, realm: str = ''):
    found = await signed_in(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    all_realms = [{**r, 'key': f"{r['group']}/{r['name']}"} for r in await realms()]
    return view(request, 'console.html', 'console', found, realms=all_realms, chosen=realm, entries=list(found.console))


@app.post('/console')
async def console(request: Request, csrf: str = Form(''), realm: str = Form(''), command: str = Form('')):
    """Any command, as typed: the one place where that is allowed. Passwords in it are not logged or kept."""
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    group, _, name = realm.partition('/')
    to = '/console?' + str(httpx.QueryParams({'realm': realm}))
    if not valid_realm(group, name):
        return back(found, to='/console', error='No such realm.')
    command = command.strip()
    if not command or len(command) > CONSOLE_MAX or not command.isprintable():
        return back(found, to=to, error=f'A command is one line of up to {CONSOLE_MAX} characters.')
    shown = admin.redact(command)
    try:
        output, result = await tell(group, name, command), 'ok'
    except core.SoapError as ex:
        output, result = str(ex), 'failed'
    audit(found.email, 'console', realm, result, text=shown)
    found.console.append({'realm': realm, 'command': shown, 'output': output.replace('\r', ''), 'ok': result == 'ok'})
    return RedirectResponse(to, status_code=303)


@app.post('/promote')
async def promote(request: Request, csrf: str = Form(''), stage: str = Form(''), freight: str = Form(''), confirm: str = Form('')):
    found = await acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not NAME_RE.match(stage) or not re.fullmatch(r'[0-9a-f]{40}', freight):
        return back(found, to='/releases', error='Choose a stage and a release.')
    if stage == LIVE_STAGE and confirm != stage:
        live = [r for r in await realms() if not r['group'].endswith('-ptr')]
        online = [p for r in live for p in r['players']]
        if not live or not all(r['players_known'] for r in live):
            audit(found.email, 'promote', f'{stage}:{freight[:7]}', 'refused', reason='players unknown')
            return back(found, to='/releases', error=f'Who is online on live is unknown: type "{stage}" to promote anyway.')
        if online:
            audit(found.email, 'promote', f'{stage}:{freight[:7]}', 'refused', players=online)
            return back(found, to='/releases', error=f'{len(online)} player(s) online on live ({", ".join(online[:10])}): type "{stage}" to promote anyway.')
    body = {'apiVersion': 'kargo.akuity.io/v1alpha1', 'kind': 'Promotion',
            'metadata': {'generateName': f'{stage}-', 'namespace': KARGO_PROJECT,
                         'annotations': {'forever.game/requested-by': found.email}},
            'spec': {'stage': stage, 'freight': freight}}
    try:
        await admin.k8s('POST', f'/apis/kargo.akuity.io/v1alpha1/namespaces/{KARGO_PROJECT}/promotions', json=body)
    except admin.K8sError as ex:
        audit(found.email, 'promote', f'{stage}:{freight[:7]}', 'failed', reason=str(ex))
        return back(found, to='/releases', error=f'Not promoted: {ex}')
    audit(found.email, 'promote', f'{stage}:{freight[:7]}')
    return back(found, to='/releases', message=f'Promotion to {stage} started: Kargo commits it and Argo CD applies it.')

"""Forever Admin: the server administrators' web page, a second app in this image (`uvicorn app.admin_site:app`).

It runs as a Deployment of its own with a ServiceAccount of its own (k8s/admin); the public website (app.main) gets no
rights from it. What it does:

- **Sign-in** with the game login: bnetserver's own password step, then its authenticator step. An account without an
  authenticator is refused, and so is one without SecurityLevel 3 on all realms (RealmID -1). No launcher token is made.
- **Reads** the realm groups (ADMIN_GROUPS: their world servers, who is online), the Argo CD applications and the Kargo
  stages and freight.
- **Acts at run time only:** restart a world server, announce on a realm, promote a freight through Kargo (a Promotion
  object, which commits to git). It never applies manifests, so nothing it does is undone by Argo CD.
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

from . import admin
from . import main as core

log = logging.getLogger('forever-admin')
audit_log = logging.getLogger('forever-admin.audit')

BNET_REST_URL = os.environ.get('BNET_REST_URL', 'https://bnetserver:8081/bnetserver').rstrip('/')
GROUPS = [g.strip() for g in os.environ.get('ADMIN_GROUPS', '').split(',') if g.strip()]
ARGOCD_NAMESPACE = os.environ.get('ARGOCD_NAMESPACE', 'argocd')
KARGO_PROJECT = os.environ.get('KARGO_PROJECT', 'forever-releases')
# the stage whose promotions reach players: promoting to it checks who is online first
LIVE_STAGE = os.environ.get('KARGO_LIVE_STAGE', 'live')
# Secure cookies need HTTPS; through `kubectl port-forward` (http://localhost) set ADMIN_SECURE_COOKIES=0
SECURE_COOKIES = os.environ.get('ADMIN_SECURE_COOKIES', '1') != '0'
SESSION_HOURS = float(os.environ.get('ADMIN_SESSION_HOURS', '8'))
IDLE_MINUTES = float(os.environ.get('ADMIN_IDLE_MINUTES', '30'))
SIGN_IN_FAILURES_PER_HOUR = int(os.environ.get('ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR', '10'))
PENDING_SECONDS = 300
COOKIE, PENDING_COOKIE = 'forever_admin', 'forever_admin_pending'
NAME_RE = re.compile(r'^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\Z')
CODE_RE = re.compile(r'^\d{6}\Z')
ANNOUNCE_MAX = 255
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


@dataclass
class Pending:
    cookies: dict
    email: str
    created: float
    tries: int = 0


_sessions: dict[str, Session] = {}
_pending: dict[str, Pending] = {}
_failures: dict[str, deque] = {}
recent: deque = deque(maxlen=200)    # the audit lines this process wrote, newest last, shown on the page


def audit(who: str, action: str, target: str = '', result: str = 'ok', **extra) -> None:
    line = {'time': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'who': who, 'action': action,
            'target': target, 'result': result, **extra}
    recent.append(line)
    audit_log.info(json.dumps(line, ensure_ascii=False))


def session_of(request: Request) -> Session | None:
    sid = request.cookies.get(COOKIE, '')
    found = _sessions.get(sid)
    now = time.time()
    if not found or now - found.created > SESSION_HOURS * 3600 or now - found.seen > IDLE_MINUTES * 60:
        _sessions.pop(sid, None)
        return None
    found.seen = now
    return found


def blocked(ip: str) -> bool:
    window = _failures.setdefault(ip, deque())
    while window and time.time() - window[0] > 3600:
        window.popleft()
    return len(window) >= SIGN_IN_FAILURES_PER_HOUR


def failed(ip: str, email: str, reason: str) -> None:
    _failures.setdefault(ip, deque()).append(time.time())
    audit(email or '?', 'sign-in', result='refused', reason=reason, ip=ip)


def set_cookie(response: Response, name: str, value: str, max_age: int) -> None:
    response.set_cookie(name, value, max_age=max_age, httponly=True, secure=SECURE_COOKIES, samesite='strict', path='/')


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
    set_cookie(response, PENDING_COOKIE, pid, PENDING_SECONDS)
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
    set_cookie(response, COOKIE, sid, int(SESSION_HOURS * 3600))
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


@app.get('/', response_class=HTMLResponse)
async def realms_page(request: Request, realm: str = ''):
    found = session_of(request)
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
    return view(request, 'realms.html', 'realms', found, realms=all_realms, realm=chosen)


@app.get('/releases', response_class=HTMLResponse)
async def releases_page(request: Request):
    found = session_of(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    apps, kargo = await asyncio.gather(applications(), releases())
    return view(request, 'releases.html', 'releases', found, apps=apps, stages=kargo['stages'], live_stage=LIVE_STAGE)


@app.get('/activity', response_class=HTMLResponse)
async def activity_page(request: Request):
    found = session_of(request)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    return view(request, 'activity.html', 'activity', found, recent=list(reversed(recent)))


def acting(request: Request, csrf: str) -> Session | None:
    found = session_of(request)
    if not found or not secrets.compare_digest(csrf, found.csrf):
        return None
    return found


def valid_realm(group: str, name: str) -> bool:
    return group in GROUPS and bool(NAME_RE.match(name)) and name.startswith('world-')


async def realm_players(group: str, name: str) -> list[str] | None:
    """Real players online on one world server; None when that cannot be told."""
    for r in await realms():
        if r['group'] == group and r['name'] == name:
            return r['players'] if r['players_known'] else None
    return None


@app.post('/realms/{group}/{name}/restart')
async def restart(request: Request, group: str, name: str, csrf: str = Form(''), confirm: str = Form('')):
    found = acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    players = await realm_players(group, name)
    if players is None and confirm != name:
        return back(found, to=realm_url(group, name), error=f'Who is online on {name} is unknown: type its name to restart anyway.')
    if players and confirm != name:
        audit(found.email, 'restart', f'{group}/{name}', 'refused', players=players)
        return back(found, to=realm_url(group, name), error=f'{len(players)} player(s) online on {name} ({", ".join(players[:10])}): type its name to restart anyway.')
    stamp = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    try:
        await admin.k8s('PATCH', f'/apis/apps/v1/namespaces/{group}/deployments/{name}',
                        json={'spec': {'template': {'metadata': {'annotations': {'kubectl.kubernetes.io/restartedAt': stamp}}}}})
    except admin.K8sError as ex:
        audit(found.email, 'restart', f'{group}/{name}', 'failed', reason=str(ex))
        return back(found, to=realm_url(group, name), error=f'Restart failed: {ex}')
    audit(found.email, 'restart', f'{group}/{name}', players=players or [])
    return back(found, to=realm_url(group, name), message=f'{name} in {group} is restarting.')


@app.post('/realms/{group}/{name}/announce')
async def announce(request: Request, group: str, name: str, csrf: str = Form(''), text: str = Form('')):
    found = acting(request, csrf)
    if not found:
        return RedirectResponse('/sign-in', status_code=303)
    if not valid_realm(group, name):
        return back(found, error='No such realm.')
    text = ' '.join(text.split())
    if not text or len(text) > ANNOUNCE_MAX or any(c in text for c in '|<>&'):
        return back(found, to=realm_url(group, name), error=f'An announcement is 1 to {ANNOUNCE_MAX} characters, without | < > &.')
    try:
        await core.soap_command(f'announce {text}', url=f'http://{name}.{group}:7878/')
    except core.SoapError as ex:
        audit(found.email, 'announce', f'{group}/{name}', 'failed', text=text, reason=str(ex))
        return back(found, to=realm_url(group, name), error=f'Not announced: {ex}')
    audit(found.email, 'announce', f'{group}/{name}', text=text)
    return back(found, to=realm_url(group, name), message=f'Announced on {name}.')


@app.post('/promote')
async def promote(request: Request, csrf: str = Form(''), stage: str = Form(''), freight: str = Form(''), confirm: str = Form('')):
    found = acting(request, csrf)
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

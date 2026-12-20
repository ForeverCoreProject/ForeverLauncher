"""Forever - account creation website.

Accounts are created by the worldserver itself through SOAP (`bnetaccount create`), exactly like from its console.
SOAP is only reachable on the internal Docker network. The SOAP admin (a plain game account with GM level 3) is
created / updated by this service at startup, directly in the auth database, with the password from SOAP_PASSWORD.
"""
import asyncio
import hashlib
import hmac
import html
import logging
import os
import re
import secrets
import socket
import time
from collections import defaultdict, deque
from contextlib import asynccontextmanager
from pathlib import Path

import httpx
import pymysql
from fastapi import FastAPI, Form, Request
from fastapi.responses import FileResponse, HTMLResponse, JSONResponse, RedirectResponse, Response
from fastapi.staticfiles import StaticFiles
from fastapi.templating import Jinja2Templates

from . import addons, breakingnews, community, curseforge, games, i18n, launchernews, patchnotes, updates, wowup
from .logsafe import clean

log = logging.getLogger('forever-web')
logging.basicConfig(level=logging.INFO, format='%(asctime)s %(levelname)s %(message)s')

DB = dict(
    host=os.environ.get('DB_HOST', 'mysql'),
    port=int(os.environ.get('DB_PORT', '3306')),
    user=os.environ.get('DB_USER', 'trinity'),
    password=os.environ['DB_PASSWORD'],
    autocommit=True,
    connect_timeout=5,
)
SOAP_URL = os.environ.get('SOAP_URL', 'http://worldserver:7878/')
SOAP_USER = os.environ.get('SOAP_USER', 'FOREVERWEB').upper()
SOAP_PASSWORD = os.environ['SOAP_PASSWORD']
WORLD_HOST = os.environ.get('WORLD_HOST', 'worldserver')
WORLD_PORT = int(os.environ.get('WORLD_PORT', '8085'))
SERVER_NAME = os.environ.get('SERVER_NAME', 'Forever')
GAME_VERSION = os.environ.get('GAME_VERSION', '1.60.1')
PUBLIC_ADDRESS = os.environ.get('PUBLIC_ADDRESS', '')
CA_CERT = Path(os.environ.get('CA_CERT', '/certs/ca/forever_root_ca.crt'))
LAUNCHER_LINUX_URL = os.environ.get('LAUNCHER_LINUX_URL', '')
LAUNCHER_WINDOWS_URL = os.environ.get('LAUNCHER_WINDOWS_URL', '')
LAUNCHER_MAC_URL = os.environ.get('LAUNCHER_MAC_URL', '')
# launcher downloads: files dropped in DOWNLOADS_DIR, else the latest release of LAUNCHER_REPO (a private repo needs
# GITHUB_TOKEN, read-only on its contents), or its release tagged LAUNCHER_TAG when set; LAUNCHER_*_URL win over both
DOWNLOADS_DIR = Path(os.environ.get('DOWNLOADS_DIR', '/downloads'))
# the launcher's Addons tab: catalog.json and the addon zips (app/addons.py builds the catalog)
ADDONS_DIR = Path(os.environ.get('ADDONS_DIR', '/addons'))
# the game's Breaking News box: breaking_news.html or .txt (app/breakingnews.py); the News cards of the website and the
# launcher: launcher_news.json (app/launchernews.py)
NEWS_DIR = Path(os.environ.get('NEWS_DIR', '/news'))
# the games this server offers (app/games.py), at /api/games; no file: WoW Forever alone
GAMES_FILE = Path(os.environ.get('GAMES_FILE', '/games/games.json'))
# community addons from their authors' GitHub releases (app/community.py), listed in ADDONS_DIR/sources.json
COMMUNITY = community.Community(ADDONS_DIR, Path(os.environ.get('COMMUNITY_CACHE', '/tmp/forever-community.json')))
# WowUp Hub's WoW Forever addons (app/wowup.py); WOWUP_HUB=0 turns it off
WOWUP = wowup.Hub(Path(os.environ.get('WOWUP_CACHE', '/tmp/forever-wowup.json')))
WOWUP_ON = os.environ.get('WOWUP_HUB', '1') != '0'
LAUNCHER_REPO = os.environ.get('LAUNCHER_REPO', '')
# pins the launcher release offered (downloads, self-update, patch notes) to one tag, e.g. v1.5.0; unset: the latest
LAUNCHER_TAG = os.environ.get('LAUNCHER_TAG', '').strip()
GITHUB_TOKEN = os.environ.get('GITHUB_TOKEN', '')
# the launcher's Patch Notes tab: release notes of the server core (PATCH_NOTES_REPO) and of the launcher (LAUNCHER_REPO)
PATCH_NOTES = patchnotes.PatchNotes({'server': os.environ.get('PATCH_NOTES_REPO', ''), 'launcher': LAUNCHER_REPO}, GITHUB_TOKEN,
                                    pins={'launcher': LAUNCHER_TAG})
# the launcher's self-update manifest (app/updates.py): LAUNCHER_UPDATE_URL, DOWNLOADS_DIR or LAUNCHER_REPO
UPDATES = updates.from_env(DOWNLOADS_DIR)
# signups per client IP per hour (open registration)
RATE_PER_HOUR = int(os.environ.get('SIGNUPS_PER_IP_PER_HOUR', '3'))

EMAIL_RE = re.compile(r'^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}\.[A-Za-z]{2,24}\Z')
# TrinityCore splits console arguments on spaces; keep passwords to printable ASCII without spaces
PASSWORD_RE = re.compile(r'^[\x21-\x7E]{8,64}\Z')
# the name of the account's BattleTag, as the server takes it (Trinity::BattleTag::IsValidName): 2-12 ASCII letters and
# digits, starting with a letter; the server adds a free number (Name#1234)
BATTLETAG_NAME_RE = re.compile(r'^[A-Za-z][A-Za-z0-9]{1,11}\Z')

# GruntSRP6 (AccountMgr game accounts): v = g ^ SHA1(salt || SHA1(UPPER(user) ":" UPPER(pass))) mod N, little-endian
SRP_N = int('894B645E89E1535BBDAD5B8B290650530801B18EBFBF5E8FAB3C82872A3E9BB7', 16)
SRP_G = 7


def grunt_registration(username: str, password: str) -> tuple[bytes, bytes]:
    salt = secrets.token_bytes(32)
    inner = hashlib.sha1(f'{username.upper()}:{password.upper()}'.encode()).digest()
    x = int.from_bytes(hashlib.sha1(salt + inner).digest(), 'little')
    return salt, pow(SRP_G, x, SRP_N).to_bytes(32, 'little')


def db(**options):
    return pymysql.connect(**{**DB, **options})


def ensure_soap_admin() -> None:
    """Creates or refreshes the SOAP admin game account (GM level 3 on all realms)."""
    salt, verifier = grunt_registration(SOAP_USER, SOAP_PASSWORD)
    with db() as conn, conn.cursor() as cur:
        cur.execute('SELECT id FROM auth.account WHERE username = %s', (SOAP_USER,))
        row = cur.fetchone()
        if row:
            account_id = row[0]
            cur.execute('UPDATE auth.account SET salt = %s, verifier = %s WHERE id = %s', (salt, verifier, account_id))
        else:
            cur.execute('INSERT INTO auth.account (username, salt, verifier, email, reg_mail, joindate) '
                        'VALUES (%s, %s, %s, "", "", NOW())', (SOAP_USER, salt, verifier))
            account_id = cur.lastrowid
        cur.execute('DELETE FROM auth.account_access WHERE AccountID = %s', (account_id,))
        cur.execute('INSERT INTO auth.account_access (AccountID, SecurityLevel, RealmID) VALUES (%s, 3, -1)',
                    (account_id,))
    log.info('SOAP admin account %s ready (id %s)', SOAP_USER, account_id)


async def bootstrap() -> None:
    # the auth tables only exist once worldserver has finished its first start
    while True:
        try:
            await asyncio.to_thread(ensure_soap_admin)
            return
        except pymysql.MySQLError as ex:
            log.info('waiting for the auth database (%s)', ex.args[-1] if ex.args else ex)
            await asyncio.sleep(10)


@asynccontextmanager
async def lifespan(_app):
    task = asyncio.create_task(bootstrap())
    sync = asyncio.create_task(COMMUNITY.run_forever()) if community.load_sources(ADDONS_DIR) else None
    hub = asyncio.create_task(WOWUP.run_forever()) if WOWUP_ON else None
    yield
    task.cancel()
    for t in (sync, hub):
        if t:
            t.cancel()


app = FastAPI(lifespan=lifespan, docs_url=None, redoc_url=None, openapi_url=None)
BASE = Path(__file__).parent
app.mount('/static', StaticFiles(directory=BASE / 'static'), name='static')
templates = Jinja2Templates(directory=BASE / 'templates')
# appended to the stylesheet URL so browsers fetch the new one after an update
ASSET_VERSION = hashlib.sha1((BASE / 'static' / 'style.css').read_bytes()).hexdigest()[:10]

_signups: dict[str, deque] = defaultdict(deque)


# Behind a CDN that names the visitor in a header of its own (CloudFront: CLIENT_IP_HEADER=cloudfront-viewer-address,
# "ip:port"), X-Forwarded-For's last address is the CDN's, shared by every visitor. Set it only where that CDN is the
# way in: anyone reaching the server directly can write the header. Any other header names the visitor by address alone.
CLIENT_IP_HEADER = os.environ.get('CLIENT_IP_HEADER', '').strip().lower()
# Where the server is also reachable directly (the website's public ALB), CLIENT_IP_SECRET makes CLIENT_IP_HEADER count
# only on a request that carries it in ORIGIN_HEADER, which the CDN adds (a CloudFront custom origin header). Any other
# request is named by X-Forwarded-For, as without a CDN.
CLIENT_IP_SECRET = os.environ.get('CLIENT_IP_SECRET', '').strip()
ORIGIN_HEADER = 'x-forever-origin'


def _through_cdn(request: Request) -> bool:
    if not CLIENT_IP_HEADER:
        return False
    if not CLIENT_IP_SECRET:
        return True
    return hmac.compare_digest(request.headers.get(ORIGIN_HEADER, '').encode(), CLIENT_IP_SECRET.encode())


def client_ip(request: Request) -> str:
    named = request.headers.get(CLIENT_IP_HEADER, '').strip() if _through_cdn(request) else ''
    if named:
        # CloudFront's "ip:port", for IPv6 too ("2001:db8::1:46532"): the port is after the last colon
        if CLIENT_IP_HEADER == 'cloudfront-viewer-address' and ':' in named:
            return named.rsplit(':', 1)[0].strip('[]')
        return named
    # behind Dokploy's Traefik: it appends the real client address at the end of X-Forwarded-For
    forwarded = request.headers.get('x-forwarded-for', '')
    if forwarded:
        return forwarded.split(',')[-1].strip()
    return request.client.host if request.client else '?'


def rate_limited(ip: str) -> bool:
    now, window = time.time(), _signups[ip]
    while window and now - window[0] > 3600:
        window.popleft()
    return len(window) >= RATE_PER_HOUR


class SoapError(Exception):
    pass


async def soap_command(command: str, url: str | None = None) -> str:
    """Runs a console command over SOAP on the website's realm, or on the world server at `url` (the admin page's realms)."""
    body = (
        '<?xml version="1.0" encoding="utf-8"?>'
        '<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://schemas.xmlsoap.org/soap/envelope/" '
        'xmlns:ns1="urn:TC"><SOAP-ENV:Body><ns1:executeCommand>'
        f'<command>{html.escape(command, quote=False)}</command>'
        '</ns1:executeCommand></SOAP-ENV:Body></SOAP-ENV:Envelope>'
    )
    try:
        async with httpx.AsyncClient(timeout=15) as client:
            r = await client.post(url or SOAP_URL, content=body.encode(), auth=(SOAP_USER, SOAP_PASSWORD),
                                  headers={'Content-Type': 'text/xml; charset=utf-8'})
    except httpx.HTTPError as ex:
        raise SoapError(f'serveur injoignable ({ex.__class__.__name__})') from ex
    text = html.unescape(r.text)
    # a command that prints nothing (announce) answers with an empty <result/>
    result = re.search(r'<result\s*/>|<result>(.*?)</result>', text, re.S)
    if r.status_code == 200 and result:
        return (result.group(1) or '').strip()
    fault = re.search(r'<faultstring>(.*?)</faultstring>', text, re.S)
    detail = re.search(r'<detail>(.*?)</detail>', text, re.S)
    raise SoapError((detail or fault).group(1).strip() if (detail or fault) else f'HTTP {r.status_code}')


def port_open(host: str, port: int) -> bool:
    try:
        with socket.create_connection((host, port), timeout=1.5):
            return True
    except OSError:
        return False


def world_online() -> bool:
    return port_open(WORLD_HOST, WORLD_PORT)


# The home page and /api/status wait for the player count, so it gets less time than the database's other uses, and
# after a failure no visitor waits for it again until PLAYERS_RETRY seconds have passed.
PLAYERS_TIMEOUT = 1
PLAYERS_RETRY = 10
_players_retry_at = 0.0


def players_online() -> int | None:
    global _players_retry_at
    if time.monotonic() < _players_retry_at:
        return None
    try:
        with db(connect_timeout=PLAYERS_TIMEOUT, read_timeout=PLAYERS_TIMEOUT, write_timeout=PLAYERS_TIMEOUT) as conn, \
                conn.cursor() as cur:
            cur.execute('SELECT COUNT(*) FROM characters.characters WHERE online = 1')
            return int(cur.fetchone()[0])
    except pymysql.MySQLError:
        _players_retry_at = time.monotonic() + PLAYERS_RETRY
        return None


async def status() -> dict:
    online, players = await asyncio.gather(asyncio.to_thread(world_online), asyncio.to_thread(players_online))
    return {'online': online, 'players': players}


# platform -> (name shown, preferred file suffixes)
PLATFORMS = {
    'windows': ('Windows', ('-setup.exe', '.exe')),
    'linux': ('Linux', ('.appimage',)),
    'macos': ('macOS', ('.dmg',)),
}
URL_OVERRIDES = {'windows': LAUNCHER_WINDOWS_URL, 'linux': LAUNCHER_LINUX_URL, 'macos': LAUNCHER_MAC_URL}
_release = {'at': 0.0, 'assets': []}


def pick(names, suffixes):
    for suffix in suffixes:
        found = sorted(n for n in names if n.lower().endswith(suffix))
        if found:
            return found[-1]
    return None


def local_file(platform: str) -> Path | None:
    if not DOWNLOADS_DIR.is_dir():
        return None
    files = {f.name: f for f in DOWNLOADS_DIR.iterdir() if f.is_file()}
    name = pick(files, PLATFORMS[platform][1])
    return files[name] if name else None


async def release_assets() -> list:
    """Assets of the latest GitHub release (or the LAUNCHER_TAG one), cached 5 minutes."""
    if not LAUNCHER_REPO:
        return []
    if time.time() - _release['at'] < 300:
        return _release['assets']
    headers = {'Accept': 'application/vnd.github+json'}
    if GITHUB_TOKEN:
        headers['Authorization'] = f'Bearer {GITHUB_TOKEN}'
    try:
        async with httpx.AsyncClient(timeout=10) as client:
            res = await client.get(updates.release_url(LAUNCHER_REPO, LAUNCHER_TAG), headers=headers)
        assets = res.json().get('assets', []) if res.status_code == 200 else []
        if res.status_code != 200:
            log.warning('launcher release of %s: HTTP %s', LAUNCHER_REPO, res.status_code)
    except (httpx.HTTPError, ValueError) as ex:
        log.warning('launcher release of %s: %s', LAUNCHER_REPO, ex)
        assets = _release['assets']
    _release.update(at=time.time(), assets=assets)
    return assets


async def release_asset(platform: str) -> dict | None:
    assets = {a['name']: a for a in await release_assets()}
    name = pick(assets, PLATFORMS[platform][1])
    return assets[name] if name else None


async def downloads() -> list:
    """[{id, name, available}] for the download buttons."""
    result = []
    for platform, (name, _) in PLATFORMS.items():
        available = bool(URL_OVERRIDES[platform] or local_file(platform) or await release_asset(platform))
        result.append({'id': platform, 'name': name, 'available': available})
    return result


async def page(request: Request, status_code: int = 200, **ctx):
    query_lang = request.query_params.get('lang')
    lang = i18n.pick_language(query_lang, request.cookies.get('lang'), request.headers.get('accept-language'))
    response = templates.TemplateResponse(request, 'index.html', {
        'lang': lang,
        'languages': i18n.LANGUAGES,
        't': i18n.translator(lang),
        'js_texts': i18n.js_texts(lang),
        'server_name': SERVER_NAME,
        'game_version': GAME_VERSION,
        'public_address': PUBLIC_ADDRESS,
        'has_ca': CA_CERT.is_file(),
        'asset_version': ASSET_VERSION,
        'downloads': await downloads(),
        'news': launchernews.load(NEWS_DIR, lang),
        **ctx,
    }, status_code=status_code)
    if query_lang in i18n.TEXTS:
        response.set_cookie('lang', query_lang, max_age=365 * 24 * 3600, samesite='lax')
    return response


@app.get('/', response_class=HTMLResponse)
async def index(request: Request):
    return await page(request, status=await status())


@app.get('/api/status')
async def api_status():
    return JSONResponse(await status())


@app.get('/download/{platform}')
async def download(platform: str):
    if platform not in PLATFORMS:
        return JSONResponse({'error': 'unknown platform'}, status_code=404)
    if URL_OVERRIDES[platform]:
        return RedirectResponse(URL_OVERRIDES[platform])
    if f := local_file(platform):
        return FileResponse(f, media_type='application/octet-stream', filename=f.name)
    if asset := await release_asset(platform):
        # GitHub answers with a short-lived signed link to the file: send the browser there
        headers = {'Accept': 'application/octet-stream'}
        if GITHUB_TOKEN:
            headers['Authorization'] = f'Bearer {GITHUB_TOKEN}'
        try:
            async with httpx.AsyncClient(timeout=10) as client:
                res = await client.get(asset['url'], headers=headers)
            if res.status_code in (301, 302, 303, 307) and res.headers.get('location'):
                return RedirectResponse(res.headers['location'])
            log.warning('download %s: HTTP %s', asset['name'], res.status_code)
        except httpx.HTTPError as ex:
            log.warning('download %s: %s', asset['name'], ex)
    return JSONResponse({'error': 'launcher not available yet'}, status_code=404)


def public_base(request: Request) -> str:
    """This website's address as the launcher reached it. The proxy in front (Traefik, a load balancer) says in
    X-Forwarded-Proto whether that was https; the host is the one the launcher asked for."""
    proto = request.headers.get('x-forwarded-proto', request.url.scheme).split(',')[0].strip()
    host = request.headers.get('x-forwarded-host') or request.headers.get('host') or request.url.netloc
    return f"{'https' if proto == 'https' else 'http'}://{host.split(',')[0].strip()}"


@app.get('/api/launcher/update/{target}/{arch}/{current_version}')
async def launcher_update(request: Request, target: str, arch: str, current_version: str):
    """Tauri's updater asks here (src-tauri/src/update.rs): the newest launcher for this system, or 204 when there
    is none. The launcher compares the versions and checks the signature itself."""
    entry = await UPDATES.entry(target, arch, public_base(request))
    if not entry:
        return Response(status_code=204)
    return JSONResponse(entry, headers={'Cache-Control': 'no-store'})


@app.get('/api/launcher/files/{name}')
async def launcher_update_file(name: str):
    found = await UPDATES.file(name)
    if isinstance(found, Path):
        return FileResponse(found, media_type='application/octet-stream', filename=found.name)
    if found:
        return RedirectResponse(found)
    return JSONResponse({'error': 'not found'}, status_code=404)


@app.get('/forever_root_ca.crt')
async def ca_cert():
    if not CA_CERT.is_file():
        return JSONResponse({'error': 'no CA certificate'}, status_code=404)
    return FileResponse(CA_CERT, media_type='application/x-x509-ca-cert', filename='forever_root_ca.crt')


@app.get('/api/addons')
async def api_addons() -> JSONResponse:
    # the server's own first, then the curated GitHub list, then WowUp Hub; a folder already listed isn't repeated
    listed = community.merged(addons.load_catalog(ADDONS_DIR), COMMUNITY.entries)
    return JSONResponse(community.merged(listed, WOWUP.entries if WOWUP_ON else []))


@app.get('/api/news')
async def api_news(request: Request) -> JSONResponse:
    """The launcher's home page cards (src-tauri/src/api.rs `news`), from NEWS_DIR/launcher_news.json; [] when there
    is none, and the launcher shows its own built-in cards."""
    lang = i18n.pick_language(request.query_params.get('lang'), None, request.headers.get('accept-language'))
    return JSONResponse(launchernews.load(NEWS_DIR, lang) or [], headers={'Cache-Control': 'no-store'})


@app.get('/api/games')
async def api_games() -> JSONResponse:
    # read on every request, so an edit of the mounted file shows without a restart
    return JSONResponse(games.load(GAMES_FILE), headers={'Cache-Control': 'no-store'})


@app.get('/api/patchnotes')
async def api_patchnotes() -> JSONResponse:
    return JSONResponse(await PATCH_NOTES.get())


@app.get('/addons/{name}')
async def addon_file(name: str):
    path = ADDONS_DIR / name
    if not addons.safe_file(name) or not path.is_file():
        return JSONResponse({'error': 'not found'}, status_code=404)
    media = 'application/zip' if name.endswith('.zip') else None
    return FileResponse(path, media_type=media, filename=name)


# CurseForge as a second addon source (app/curseforge.py): the key stays on this server, which also proxies downloads.
CURSEFORGE = curseforge.Client()


async def _cf(call):
    if not curseforge.enabled():
        return JSONResponse({'error': 'CurseForge is not set up on this server'}, status_code=503)
    try:
        return JSONResponse(await call())
    except curseforge.CurseForgeError as ex:
        return JSONResponse({'error': str(ex)}, status_code=502)


@app.get('/api/curseforge/status')
async def cf_status() -> JSONResponse:
    return JSONResponse({'enabled': curseforge.enabled()})


@app.get('/api/curseforge/search')
async def cf_search(q: str = '', sort: str = 'popular', page: int = 0):
    return await _cf(lambda: CURSEFORGE.search(q, sort, page))


@app.get('/api/curseforge/featured')
async def cf_featured():
    return await _cf(CURSEFORGE.featured)


@app.get('/api/curseforge/mod/{mod_id}')
async def cf_mod(mod_id: int):
    return await _cf(lambda: CURSEFORGE.mod(mod_id))


@app.get('/api/curseforge/download/{mod_id}/{file_id}')
async def cf_download(mod_id: int, file_id: int):
    if not curseforge.enabled():
        return JSONResponse({'error': 'CurseForge is not set up on this server'}, status_code=503)
    try:
        data = await CURSEFORGE.download(mod_id, file_id)
    except curseforge.CurseForgeError as ex:
        return JSONResponse({'error': str(ex)}, status_code=502)
    return Response(data, media_type='application/zip')


# The game's Breaking News download (breaking-news.support.blizzard.com/service/<product>/<branch>/<region>/<locale>),
# when the player's PC points that name here. Plain HTTP: the client refuses our certificate. Never cached, so an
# edit shows the next time a player opens the login or character screen.
@app.get('/service/{_path:path}')
async def breaking_news(_path: str):
    return Response(breakingnews.render(NEWS_DIR), media_type='text/html; charset=UTF-8',
                    headers={'Cache-Control': 'no-store'})


@app.get('/healthz')
async def healthz():
    return {'ok': True}


@app.post('/register', response_class=HTMLResponse)
async def register(request: Request, email: str = Form(''), password: str = Form(''), confirm: str = Form(''),
                   battletag: str = Form(''), website: str = Form('')):
    email = email.strip()
    battletag = battletag.strip()
    form = {'email': email, 'battletag': battletag}

    async def fail(message, code=400):
        return await page(request, error=message, form=form, status_code=code, status=None)

    if website:                      # honeypot field, invisible to humans
        return await fail('err_refused')
    if not EMAIL_RE.match(email) or len(email) > 320:
        return await fail('err_email')
    if not BATTLETAG_NAME_RE.match(battletag):
        return await fail('err_battletag')
    if not PASSWORD_RE.match(password):
        return await fail('err_password')
    if password != confirm:
        return await fail('err_mismatch')
    ip = client_ip(request)
    if rate_limited(ip):
        return await fail('err_rate', 429)

    try:
        result = await soap_command(f'bnetaccount create {email} {password}')
    except SoapError as ex:
        message = str(ex)
        log.warning('signup %s from %s failed: %s', clean(email), clean(ip), clean(message))
        if 'already exist' in message.lower():
            return await fail('err_exists', 409)
        return await fail('err_server', 503)
    if 'created' not in result.lower():
        log.warning('signup %s from %s: unexpected answer %s', clean(email), clean(ip), clean(repr(result)))
        return await fail('err_server', 503)

    _signups[ip].append(time.time())
    log.info('account created: %s from %s', clean(email), clean(ip))
    tag, tag_error = await set_battletag(email, battletag)
    return await page(request, created=email, created_tag=tag, tag_error=tag_error, tag_name=battletag, status=None)


async def set_battletag(email: str, name: str) -> tuple[str, str]:
    """Names the new account (`bnetaccount set battletag`, which adds a free number): (its BattleTag, '') or ('', the
    error's text key). The account exists either way, so a failure here is reported, never a failed sign-up."""
    try:
        result = await soap_command(f'bnetaccount set battletag {email} {name}')
    except SoapError as ex:
        result = str(ex)
    done = re.search(r'is now (\S+?)\.?\s*$', result)
    if done and '#' in done.group(1):
        log.info('battletag of %s: %s', clean(email), clean(done.group(1)))
        return done.group(1), ''
    log.warning('battletag %s for %s not set: %s', clean(name), clean(email), clean(result))
    return '', 'tag_full' if 'no free numbers' in result.lower() else 'tag_failed'


# the launcher's admin API (/api/admin/...), see docs/ADMIN_API.md; imported last, it uses this module's helpers
from . import accounts, admin, settings  # noqa: E402

app.include_router(admin.router)
app.include_router(admin.account_router)
app.include_router(accounts.router)
app.include_router(settings.router)
app.include_router(settings.bots_model.router)
app.add_exception_handler(admin.ApiError, admin.api_error_handler)

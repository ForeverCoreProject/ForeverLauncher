"""The admin page (app.admin_site): sign-in through bnetserver with an authenticator, run-time actions, Kargo promotions."""
import asyncio
import base64
import json
import re

import httpx
import pytest
import yaml
from fastapi.testclient import TestClient

from app import admin
from app import admin_site as site
from app import main as core

ADMIN = 'ADMIN@EXAMPLE.COM'
TICKETS = {'TC-ADMIN': (1, ADMIN), 'TC-PLAYER': (7, 'PLAYER@EXAMPLE.COM')}
LEVELS = {1: [{'id': 2, 'name': 'WoW1', 'security': 3}], 7: [{'id': 9, 'name': 'WoW1', 'security': 0}]}
# bnetserver's accounts: e-mail -> (password, authenticator code or None, the ticket it issues)
ACCOUNTS = {ADMIN: ('right-password', '123456', 'TC-ADMIN'), 'PLAYER@EXAMPLE.COM': ('right-password', '654321', 'TC-PLAYER'),
            'NOAUTH@EXAMPLE.COM': ('right-password', None, 'TC-NOAUTH')}
FREIGHT = 'a' * 40


class Fakes:
    def __init__(self):
        self.k8s_calls, self.soap, self.players = [], [], {'characters': [], 'characters_ptr': []}
        self.sessions = {}    # bnetserver's JSESSIONID -> e-mail waiting for its code

    def bnet(self, request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content)
        inputs = {i['input_id']: i['value'] for i in body['inputs']}
        if request.url.path.endswith('/login/'):
            account = ACCOUNTS.get(inputs.get('account_name', '').upper())
            if not account or account[0] != inputs.get('password'):
                return httpx.Response(200, json={'authentication_state': 'LOGIN', 'error_code': 'UNABLE_TO_DECODE'})
            if account[1] is None:
                return httpx.Response(200, json={'authentication_state': 'DONE', 'login_ticket': account[2]})
            sid = f's{len(self.sessions)}'
            self.sessions[sid] = inputs['account_name'].upper()
            return httpx.Response(200, json={'authentication_state': 'AUTHENTICATOR'}, headers={'set-cookie': f'JSESSIONID={sid}; Path=/'})
        email = self.sessions.get(request.cookies.get('JSESSIONID', '') if hasattr(request, 'cookies') else
                                  dict(c.split('=', 1) for c in request.headers.get('cookie', '').split('; ') if '=' in c).get('JSESSIONID', ''))
        if not email:
            return httpx.Response(200, json={'authentication_state': 'DONE'})
        if inputs.get('authenticator_input') != ACCOUNTS[email][1]:
            return httpx.Response(200, json={'authentication_state': 'AUTHENTICATOR'})
        return httpx.Response(200, json={'authentication_state': 'DONE', 'login_ticket': ACCOUNTS[email][2]})

    def k8s(self, request: httpx.Request) -> httpx.Response:
        self.k8s_calls.append((request.method, request.url.path, request.content))
        path = request.url.path
        if request.method != 'GET':
            return httpx.Response(201 if request.method == 'POST' else 200, json={})
        if path.endswith('/deployments'):
            group = path.split('/')[5]
            name = 'world-normal'
            return httpx.Response(200, json={'items': [{
                'metadata': {'name': name}, 'spec': {'replicas': 1, 'selector': {'matchLabels': {'app': 'world'}},
                'template': {'spec': {'containers': [{'name': 'worldserver', 'image': f'r.example/forever-trinitycore:v1-{group}'}]}}},
                'status': {'readyReplicas': 1, 'updatedReplicas': 1}}]})
        if '/configmaps/forever-env-normal' in path:
            ptr = 'ptr' in path
            return httpx.Response(200, json={'data': {'REALM_NAME': 'PTR' if ptr else 'Forever', 'REALM_ID': '80' if ptr else '70',
                                                      'CHARACTERS_DB': 'characters_ptr' if ptr else 'characters'}})
        if path.endswith('/pods'):
            return httpx.Response(200, json={'items': []})
        if path.endswith('/applications'):
            return httpx.Response(200, json={'items': [{'metadata': {'name': 'login'}, 'status': {'sync': {'status': 'Synced'}, 'health': {'status': 'Healthy'}}}]})
        if path.endswith('/freights'):
            return httpx.Response(200, json={'items': [{'metadata': {'name': FREIGHT, 'creationTimestamp': '2026-12-16T00:00:00Z'}, 'alias': 'happy-fox',
                                                        'images': [{'tag': 'v0.1.43-rc.7'}, {'tag': 'v0.1.43-rc.7'}], 'status': {'verifiedIn': {'ptr': {}}}}]})
        if path.endswith('/stages'):
            return httpx.Response(200, json={'items': [
                {'metadata': {'name': 'ptr'}, 'spec': {'requestedFreight': [{'sources': {'direct': True}}]}, 'status': {}},
                {'metadata': {'name': 'live'}, 'spec': {'requestedFreight': [{'sources': {'stages': ['ptr']}}]}, 'status': {}}]})
        return httpx.Response(404, json={})


@pytest.fixture
def fakes(monkeypatch):
    f = Fakes()
    site._sessions.clear()
    site._pending.clear()
    site._failures.clear()
    site.recent.clear()
    monkeypatch.setattr(site, 'GROUPS', ['wow-forever-live', 'wow-forever-ptr'])
    monkeypatch.setattr(site, 'SECURE_COOKIES', '0')
    monkeypatch.setattr(site, 'bnet_transport', httpx.MockTransport(f.bnet))
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(f.k8s))
    monkeypatch.setattr(site, 'ticket_account', lambda t: TICKETS.get(t))
    monkeypatch.setattr(admin, 'game_accounts', lambda bnet_id: LEVELS.get(bnet_id, []))
    monkeypatch.setattr(site, 'players_on', lambda db: (list(f.players.get(db, [])), 3))

    f.real_soap = core.soap_command

    async def soap(command, url=None):
        f.soap.append((command, url))
        return 'ok'
    monkeypatch.setattr(core, 'soap_command', soap)
    return f


@pytest.fixture
def client(fakes):
    return TestClient(site.app)


def sign_in(client, email=ADMIN, password='right-password', code='123456'):
    r = client.post('/sign-in', data={'email': email, 'password': password}, follow_redirects=False)
    if r.status_code != 200 or 'one-time-code' not in r.text:
        return r
    return client.post('/sign-in/code', data={'code': code}, follow_redirects=False)


def csrf(client):
    return re.search(r'name="csrf" value="([^"]+)"', client.get('/').text).group(1)


def test_the_page_needs_a_session(client):
    r = client.get('/', follow_redirects=False)
    assert r.status_code == 303 and r.headers['location'] == '/sign-in'


def test_an_administrator_with_an_authenticator_signs_in(client, fakes):
    r = sign_in(client)
    assert r.status_code == 303 and r.headers['location'] == '/'
    page = client.get('/')
    assert 'Forever' in page.text and 'PTR' in page.text and 'v1-wow-forever-live' in page.text
    assert site.recent[-1]['action'] == 'sign-in' and site.recent[-1]['who'] == ADMIN
    assert page.headers['cache-control'] == 'no-store' and page.headers['x-frame-options'] == 'DENY'


def test_a_wrong_password_is_refused(client):
    r = sign_in(client, password='wrong')
    assert r.status_code == 401 and 'Wrong e-mail or password' in r.text
    assert site.recent[-1]['result'] == 'refused'


def test_an_account_without_an_authenticator_is_refused(client):
    r = sign_in(client, email='NOAUTH@EXAMPLE.COM')
    assert r.status_code == 401 and 'no authenticator' in r.text
    assert not site._sessions


def test_a_wrong_code_asks_again_and_no_session_is_made(client):
    r = sign_in(client, code='000000')
    assert r.status_code == 401 and 'Wrong code' in r.text
    assert not site._sessions


def test_a_player_is_refused_even_with_the_right_code(client):
    r = sign_in(client, email='PLAYER@EXAMPLE.COM', code='654321')
    assert r.status_code == 403 and 'not a server administrator' in r.text
    assert not site._sessions


def test_the_code_step_needs_the_password_step_first(client):
    r = client.post('/sign-in/code', data={'code': '123456'}, follow_redirects=False)
    assert r.status_code == 303 and r.headers['location'].startswith('/sign-in')


def test_sign_in_is_rate_limited(client, monkeypatch):
    monkeypatch.setattr(site, 'SIGN_IN_FAILURES_PER_HOUR', 2)
    sign_in(client, password='wrong')
    sign_in(client, password='wrong')
    assert sign_in(client).status_code == 429


def test_an_action_without_the_session_s_csrf_token_does_nothing(client, fakes):
    sign_in(client)
    r = client.post('/realms/wow-forever-live/world-normal/restart', data={'csrf': 'forged'}, follow_redirects=False)
    assert r.headers['location'] == '/sign-in'
    assert not [c for c in fakes.k8s_calls if c[0] == 'PATCH']


def test_a_restart_with_players_online_needs_the_realm_s_name(client, fakes):
    sign_in(client)
    fakes.players['characters'] = ['Arthas']
    token = csrf(client)
    r = client.post('/realms/wow-forever-live/world-normal/restart', data={'csrf': token})
    assert 'Arthas' in r.text and not [c for c in fakes.k8s_calls if c[0] == 'PATCH']
    r = client.post('/realms/wow-forever-live/world-normal/restart', data={'csrf': token, 'confirm': 'world-normal'})
    patches = [c for c in fakes.k8s_calls if c[0] == 'PATCH']
    assert len(patches) == 1 and patches[0][1] == '/apis/apps/v1/namespaces/wow-forever-live/deployments/world-normal'
    assert b'restartedAt' in patches[0][2]
    assert site.recent[-1]['action'] == 'restart' and site.recent[-1]['players'] == ['Arthas']


def test_only_the_configured_groups_world_servers_can_be_restarted(client, fakes):
    sign_in(client)
    token = csrf(client)
    for group, name in (('kube-system', 'world-normal'), ('wow-forever-live', 'bnetserver'), ('wow-forever-live', 'world-..')):
        client.post(f'/realms/{group}/{name}/restart', data={'csrf': token, 'confirm': name})
    assert not [c for c in fakes.k8s_calls if c[0] == 'PATCH']


def test_an_announcement_goes_to_that_realm_only(client, fakes):
    sign_in(client)
    token = csrf(client)
    client.post('/realms/wow-forever-ptr/world-normal/announce', data={'csrf': token, 'text': ' Restart   in 5 minutes '})
    assert fakes.soap == [('announce Restart in 5 minutes', 'http://world-normal.wow-forever-ptr:7878/')]
    client.post('/realms/wow-forever-ptr/world-normal/announce', data={'csrf': token, 'text': 'a|cff0000 colour'})
    assert len(fakes.soap) == 1


def test_promoting_to_live_with_players_online_needs_confirmation(client, fakes):
    sign_in(client)
    fakes.players['characters'] = ['Jaina']
    token = csrf(client)
    r = client.post('/promote', data={'csrf': token, 'stage': 'live', 'freight': FREIGHT})
    assert 'Jaina' in r.text and not [c for c in fakes.k8s_calls if c[0] == 'POST']
    client.post('/promote', data={'csrf': token, 'stage': 'live', 'freight': FREIGHT, 'confirm': 'live'})
    posts = [c for c in fakes.k8s_calls if c[0] == 'POST']
    assert len(posts) == 1 and posts[0][1] == '/apis/kargo.akuity.io/v1alpha1/namespaces/forever-releases/promotions'
    body = json.loads(posts[0][2])
    assert body['spec'] == {'stage': 'live', 'freight': FREIGHT}
    assert body['metadata']['annotations']['forever.game/requested-by'] == ADMIN


@pytest.mark.parametrize('broken', ['database', 'cluster'])
def test_promoting_to_live_needs_confirmation_when_who_is_online_is_unknown(client, fakes, monkeypatch, broken):
    sign_in(client)
    token = csrf(client)
    if broken == 'database':
        def down(_db):
            raise site.pymysql.err.OperationalError(2003, 'down')
        monkeypatch.setattr(site, 'players_on', down)
    else:
        async def nothing(path, params=None):
            return {}
        monkeypatch.setattr(site, 'k8s_get', nothing)
    r = client.post('/promote', data={'csrf': token, 'stage': 'live', 'freight': FREIGHT})
    assert 'unknown' in r.text and not [c for c in fakes.k8s_calls if c[0] == 'POST']
    client.post('/promote', data={'csrf': token, 'stage': 'live', 'freight': FREIGHT, 'confirm': 'live'})
    assert [c for c in fakes.k8s_calls if c[0] == 'POST']


def test_a_ptr_player_does_not_hold_a_live_promotion(client, fakes):
    sign_in(client)
    fakes.players['characters_ptr'] = ['Tester']
    client.post('/promote', data={'csrf': csrf(client), 'stage': 'live', 'freight': FREIGHT})
    assert [c for c in fakes.k8s_calls if c[0] == 'POST']


def test_the_page_offers_live_only_what_passed_the_ptr(client):
    sign_in(client)
    page = client.get('/releases').text
    assert 'Promote to live' in page and 'happy-fox' in page


def test_a_cluster_without_argo_cd_and_kargo_says_so(client, monkeypatch):
    sign_in(client)

    async def nothing(path, params=None):
        return {}
    monkeypatch.setattr(site, 'k8s_get', nothing)
    page = client.get('/releases').text
    assert 'No Kargo stages here' in page and 'No Argo CD applications here' in page


def test_a_command_that_prints_nothing_is_not_a_failure(fakes, monkeypatch):
    answers = {'announce hi': (200, '<result/>'), 'server info': (200, '<result>up&#xD;\n</result>'),
               'nosuch': (500, '<faultstring>does not exist</faultstring>')}

    def world(request):
        command = re.search(r'<command>(.*?)</command>', request.content.decode()).group(1)
        return httpx.Response(answers[command][0], text=answers[command][1])
    real = httpx.AsyncClient
    monkeypatch.setattr(core.httpx, 'AsyncClient', lambda **kw: real(transport=httpx.MockTransport(world), **kw))
    assert asyncio.run(fakes.real_soap('announce hi')) == ''
    assert asyncio.run(fakes.real_soap('server info')) == 'up'
    with pytest.raises(core.SoapError, match='does not exist'):
        asyncio.run(fakes.real_soap('nosuch'))


def test_each_realm_has_its_page_and_an_action_returns_to_it(client, fakes):
    sign_in(client)
    page = client.get('/', params={'realm': 'wow-forever-ptr/world-normal'}).text
    assert 'v1-wow-forever-ptr' in page and 'v1-wow-forever-live' not in page
    r = client.post('/realms/wow-forever-ptr/world-normal/announce', data={'csrf': csrf(client), 'text': 'hello'})
    assert 'Announced on' in r.text and 'v1-wow-forever-ptr' in r.text
    assert 'Announced on' not in client.get('/').text


def test_a_link_cannot_put_its_own_text_on_the_page(client):
    assert 'call me' not in client.get('/sign-in', params={'why': 'call me', 'error': 'call me'}).text
    sign_in(client)
    assert 'call me' not in client.get('/', params={'message': 'call me', 'error': 'call me', 'realm': 'call me'}).text


@pytest.mark.parametrize('path', ['/releases', '/activity'])
def test_every_tab_needs_a_session(client, path):
    r = client.get(path, follow_redirects=False)
    assert r.status_code == 303 and r.headers['location'] == '/sign-in'
    sign_in(client)
    assert client.get(path).status_code == 200


def test_the_pages_have_nothing_their_content_policy_would_block(client):
    sign_in(client)
    for path in ('/', '/releases', '/activity'):
        text = client.get(path).text
        assert ' style=' not in text and not re.search(r'<script(?![^>]*src=)', text) and not re.search(r' on[a-z]+=', text)


def test_sign_out_ends_the_session(client):
    sign_in(client)
    client.post('/sign-out', data={'csrf': csrf(client)})
    assert client.get('/', follow_redirects=False).status_code == 303
    assert not site._sessions


# ---------------- players, accounts, servers, console ----------------

@pytest.fixture
def world(fakes, monkeypatch):
    """Characters and bans in the database, and every command the world servers were given."""
    chars = {'Arthas': (5, 1, '5#1', 'ARTHAS@EXAMPLE.COM', 0), 'Boss': (1, 1, '1#1', ADMIN, 3), 'Gm': (9, 1, '9#1', 'GM@EXAMPLE.COM', 3)}
    monkeypatch.setattr(site.orders, 'find_characters', lambda db, q, online: [
        {'name': n, 'level': 60, 'online': bool(o), 'account': acc, 'email': e} for n, (_, o, acc, e, _) in chars.items() if q.lower() in n.lower()])
    monkeypatch.setattr(site.orders, 'owner', lambda db, p: (p, chars[p][0], chars[p][4]) if p in chars else None)
    fakes.banned = []
    monkeypatch.setattr(site.orders, 'bans', lambda: list(fakes.banned))
    return chars


def sent(fakes):
    return [c for c, _ in fakes.soap]


@pytest.mark.parametrize('form, command', [
    ({'player': 'Arthas', 'reason': 'stuck'}, 'kick Arthas stuck'),
])
def test_a_kick_is_the_servers_own_command(client, fakes, world, form, command):
    sign_in(client)
    r = client.post('/players/kick', data={'csrf': csrf(client), 'realm': 'wow-forever-live/world-normal', **form})
    assert sent(fakes) == [command] and 'was kicked' in r.text
    assert fakes.soap[0][1] == 'http://world-normal.wow-forever-live:7878/'


@pytest.mark.parametrize('player, reason', [('Arthas x', 'r'), ('Arthas', ''), ('Arthas', 'a\nserver shutdown 1'), ('Arthas', '|cffff0000red'), ('Nobody', 'r')])
def test_nothing_else_gets_into_a_kick(client, fakes, world, player, reason):
    sign_in(client)
    client.post('/players/kick', data={'csrf': csrf(client), 'realm': 'wow-forever-live/world-normal', 'player': player, 'reason': reason})
    assert sent(fakes) == []


def test_a_ban_names_its_duration_and_spares_administrators(client, fakes, world):
    sign_in(client)
    token = csrf(client)
    ban = lambda p, d='7d': client.post('/players/ban', data={'csrf': token, 'realm': 'wow-forever-live/world-normal', 'player': p, 'duration': d, 'reason': 'gold selling'})
    ban('Arthas')
    assert sent(fakes) == ['ban playeraccount Arthas 7d gold selling']
    assert 'your own account' in ban('Boss').text and 'is an administrator' in ban('Gm').text
    ban('Arthas', '0')
    ban('Arthas', '7d; server shutdown')
    assert len(sent(fakes)) == 1


def test_an_unban_that_did_not_lift_the_ban_says_so(client, fakes, world):
    sign_in(client)
    fakes.banned = [{'account': '5#1', 'email': 'A', 'reason': 'r', 'days': 3}]
    r = client.post('/players/unban', data={'csrf': csrf(client), 'account': '5#1', 'realm': 'wow-forever-live/world-normal'})
    assert sent(fakes) == ['unban account 5#1'] and 'still banned' in r.text
    client.post('/players/unban', data={'csrf': csrf(client), 'account': '5#1 x', 'realm': 'wow-forever-live/world-normal'})
    assert len(sent(fakes)) == 1


def test_a_countdown_restart_is_announced_and_can_be_cancelled(client, fakes):
    sign_in(client)
    fakes.players['characters'] = ['Arthas']
    token = csrf(client)
    r = client.post('/realms/wow-forever-live/world-normal/restart', data={'csrf': token, 'minutes': 5, 'reason': 'New version'})
    assert sent(fakes) == ['server restart 300 New version'] and 'Restarting in about 5 minutes' in r.text
    assert not [c for c in fakes.k8s_calls if c[0] == 'PATCH'], 'a countdown needs no typed name and no Kubernetes'
    r = client.post('/realms/wow-forever-live/world-normal/cancel-restart', data={'csrf': token})
    assert sent(fakes)[-1] == 'server restart cancel' and 'Restarting in about' not in r.text
    for bad in ({'minutes': 7, 'reason': 'x'}, {'minutes': 5, 'reason': '0 x'}, {'minutes': 5, 'reason': ''}):
        client.post('/realms/wow-forever-live/world-normal/restart', data={'csrf': token, **bad})
    assert len(sent(fakes)) == 2


def test_stop_needs_the_name_with_players_online_and_start_does_not(client, fakes):
    sign_in(client)
    fakes.players['characters'] = ['Arthas']
    token = csrf(client)
    client.post('/realms/wow-forever-live/world-normal/stop', data={'csrf': token})
    assert not [c for c in fakes.k8s_calls if c[0] == 'PATCH']
    client.post('/realms/wow-forever-live/world-normal/stop', data={'csrf': token, 'confirm': 'world-normal'})
    client.post('/realms/wow-forever-live/world-normal/start', data={'csrf': token})
    patches = [json.loads(c[2]) for c in fakes.k8s_calls if c[0] == 'PATCH']
    assert patches == [{'spec': {'replicas': 0}}, {'spec': {'replicas': 1}}]
    assert [a['action'] for a in site.recent][-2:] == ['stop', 'start']


def test_an_account_is_created_with_its_name_and_the_password_is_never_kept(client, fakes, monkeypatch):
    sign_in(client)

    async def soap(command, url=None):
        fakes.soap.append((command, url))
        return 'Battle.net account created: NEW@EXAMPLE.COM with game account 12#1' if 'create' in command else 'ok'
    monkeypatch.setattr(core, 'soap_command', soap)
    r = client.post('/accounts/create', data={'csrf': csrf(client), 'email': 'new@example.com', 'password': 'Secret-pass1', 'battletag': 'Newbie'})
    assert sent(fakes) == ['bnetaccount create new@example.com Secret-pass1', 'bnetaccount set battletag new@example.com Newbie']
    assert 'can log in now' in r.text and 'Secret-pass1' not in json.dumps(list(site.recent))
    client.post('/accounts/create', data={'csrf': csrf(client), 'email': 'x@example.com', 'password': 'two words!'})
    assert len(sent(fakes)) == 2


def test_levels_name_the_realm_need_typing_for_administrator_and_never_touch_your_own(client, fakes, monkeypatch):
    sign_in(client)
    monkeypatch.setattr(site.accounts, 'realms', lambda: [{'id': 70, 'name': 'Forever'}])
    monkeypatch.setattr(site.accounts, 'game_account', lambda i: {9: ('9#1', 9), 2: ('2#1', 1)}.get(i))
    token = csrf(client)
    level = lambda **f: client.post('/accounts/level', data={'csrf': token, **f})
    level(account=9, security=2, realm=70)
    assert sent(fakes) == ['account set gmlevel 9#1 2 70']
    assert 'Type &#34;administrator&#34;' in level(account=9, security=3, realm=-1).text
    level(account=9, security=3, realm=-1, confirm='administrator')
    assert sent(fakes)[-1] == 'account set gmlevel 9#1 3 -1'
    assert 'Your own level' in level(account=2, security=0, realm=-1).text
    level(account=9, security=4, realm=-1)
    level(account=9, security=1, realm=99)
    assert len(sent(fakes)) == 2


def test_the_console_runs_what_is_typed_and_hides_passwords(client, fakes):
    sign_in(client)
    token = csrf(client)
    r = client.post('/console', data={'csrf': token, 'realm': 'wow-forever-ptr/world-normal', 'command': 'server info'})
    assert fakes.soap == [('server info', 'http://world-normal.wow-forever-ptr:7878/')] and '<pre>ok</pre>' in r.text
    r = client.post('/console', data={'csrf': token, 'realm': 'wow-forever-ptr/world-normal', 'command': 'bnetacc cre a@b.c Hunter22x'})
    assert 'Hunter22x' not in r.text and 'Hunter22x' not in json.dumps(list(site.recent))
    client.post('/console', data={'csrf': token, 'realm': 'kube-system/world-normal', 'command': 'server info'})
    client.post('/console', data={'csrf': token, 'realm': 'wow-forever-ptr/world-normal', 'command': 'a\nb'})
    assert len(fakes.soap) == 2


def test_someone_who_lost_the_level_is_signed_out_before_acting(client, fakes, monkeypatch):
    sign_in(client)
    token = csrf(client)
    monkeypatch.setattr(admin, 'game_accounts', lambda bnet_id: [{'id': 2, 'name': 'WoW1', 'security': 0}])
    r = client.post('/console', data={'csrf': token, 'realm': 'wow-forever-ptr/world-normal', 'command': 'server info'}, follow_redirects=False)
    assert r.headers['location'] == '/sign-in' and fakes.soap == [] and not site._sessions


@pytest.mark.parametrize('path', ['/players', '/accounts', '/console'])
def test_the_new_tabs_need_a_session_and_render(client, world, monkeypatch, path):
    assert client.get(path, follow_redirects=False).headers['location'] == '/sign-in'
    sign_in(client)
    monkeypatch.setattr(site.accounts, 'find_accounts', lambda q: ([{'id': 7, 'email': 'P@X.COM', 'battleTag': 'P#1', 'gameAccounts': [{'id': 9, 'name': 'WoW1', 'levels': [{'realm': -1, 'security': 3}]}]}], False))
    monkeypatch.setattr(site.accounts, 'realms', lambda: [{'id': 70, 'name': 'Forever'}])
    text = client.get(path).text
    assert ' style=' not in text and not re.search(r' on[a-z]+=', text)


def test_a_server_that_does_not_answer_is_said_so_in_english(client, fakes, monkeypatch):
    sign_in(client)

    async def down(command, url=None):
        raise core.SoapError('serveur injoignable (ConnectError)')
    monkeypatch.setattr(core, 'soap_command', down)
    r = client.post('/realms/wow-forever-live/world-normal/announce', data={'csrf': csrf(client), 'text': 'hi'})
    assert 'does not answer' in r.text and 'injoignable' not in r.text


# ---------------- settings ----------------

class FakeGitHub:
    def __init__(self, files):
        self.files, self.calls, self.pulls = dict(files), [], []

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.calls.append((request.method, request.url.path))
        path = request.url.path.removeprefix('/repos/blairham/ForeverSite')
        if request.method == 'GET' and path.startswith('/contents/'):
            text = self.files.get(path.removeprefix('/contents/'))
            if text is None:
                return httpx.Response(404, json={'message': 'Not Found'})
            return httpx.Response(200, json={'content': base64.b64encode(text.encode()).decode(), 'sha': 'blob-' + path[-20:]})
        if path == '/git/ref/heads/main':
            return httpx.Response(200, json={'object': {'sha': 'abc'}})
        if path == '/git/refs':
            return httpx.Response(201, json={})
        if request.method == 'PUT':
            body = json.loads(request.content)
            self.files[path.removeprefix('/contents/')] = base64.b64decode(body['content']).decode()
            return httpx.Response(201, json={})
        if path == '/pulls':
            self.pulls.append(json.loads(request.content))
            return httpx.Response(201, json={'html_url': 'https://github.com/blairham/ForeverSite/pull/9'})
        return httpx.Response(404, json={'message': 'no'})


STUB = 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {n}\n  namespace: wow-forever-live\ndata: {{}}\n'


@pytest.fixture
def github(fakes, monkeypatch):
    hub = FakeGitHub({'settings/wow-forever-live-normal/forever-env.yaml': STUB.format(n='forever-env-normal'),
                      'settings/wow-forever-live-normal/overrides.yaml': STUB.format(n='overrides-normal')})
    monkeypatch.setattr(site.admin_settings, 'REPO', '')
    monkeypatch.setattr(site.admin_settings, 'TOKEN', 't')
    monkeypatch.setattr(site.admin_settings, 'transport', httpx.MockTransport(hub))
    real = fakes.k8s

    def k8s(request):
        if '/configmaps/overrides-normal' in request.url.path:
            return httpx.Response(200, json={'data': {'worldserver.conf': '# kept comment\nRate.XP.Kill = 2\nBots.Size = High\n'}})
        if request.url.path.endswith('/applications'):
            return httpx.Response(200, json={'items': [{'metadata': {'name': 'login'}, 'spec': {'source': {'repoURL': 'https://github.com/blairham/ForeverSite.git'}}}]})
        if '/configmaps/forever-env-normal' in request.url.path:
            return httpx.Response(200, json={'data': {'REALM_NAME': 'Forever', 'REALM_ID': '70', 'CHARACTERS_DB': 'characters',
                                                      'BOT_BRIDGE': '1', 'BOT_BRIDGE_MODEL': 'gemma4:12b'}})
        return real(request)
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(k8s))
    return hub


def test_settings_show_what_runs_now(client, github):
    sign_in(client)
    page = client.get('/settings', params={'realm': 'wow-forever-live/world-normal'}).text
    assert 'value="gemma4:12b"' in page and 'name="Rate.XP.Kill" value="2.0"' in page and 'wow-forever-live-normal' in page


def test_a_settings_change_is_a_pull_request_on_the_site_repo_and_nothing_in_the_cluster(client, fakes, github):
    sign_in(client)
    form = {'csrf': csrf(client), 'realm': 'wow-forever-live/world-normal', 'Rate.XP.Kill': '3', 'BOT_BRIDGE': 'on',
            'BOT_BRIDGE_MODEL': 'gemma4:27b', 'Playerbot.World.Enable': 'on', 'AuctionHouseBot.Seller.Enabled': 'on', 'MMAP_PATHFINDING': ''}
    r = client.post('/settings', data=form)
    assert 'Pull request opened' in r.text and 'pull/9' in r.text
    env = yaml.safe_load(github.files['settings/wow-forever-live-normal/forever-env.yaml'])
    assert env['metadata'] == {'name': 'forever-env-normal', 'namespace': 'wow-forever-live'}
    assert env['data'] == {'BOT_BRIDGE_MODEL': 'gemma4:27b'}
    conf = yaml.safe_load(github.files['settings/wow-forever-live-normal/overrides.yaml'])['data']['worldserver.conf']
    assert conf == '# kept comment\nRate.XP.Kill = 3\nBots.Size = High\n', 'the first change starts from what runs now'
    assert github.pulls[0]['base'] == 'main' and 'Experience from kills 3' in github.pulls[0]['title']
    assert not [c for c in fakes.k8s_calls if c[0] != 'GET'] and site.recent[-1]['action'] == 'settings'


def test_a_bad_setting_opens_nothing(client, github):
    sign_in(client)
    for bad in ({'Rate.XP.Kill': '999'}, {'Rate.XP.Kill': 'lots'}, {'BOT_BRIDGE_MODEL': 'a b'}, {}):
        client.post('/settings', data={'csrf': csrf(client), 'realm': 'wow-forever-live/world-normal', 'BOT_BRIDGE': 'on',
                                       'Playerbot.World.Enable': 'on', 'AuctionHouseBot.Seller.Enabled': 'on', **bad})
    assert not github.pulls


def test_without_a_token_settings_are_shown_and_never_changed(client, github, monkeypatch):
    monkeypatch.setattr(site.admin_settings, 'TOKEN', '')
    sign_in(client)
    assert 'not set up here' in client.get('/settings').text
    client.post('/settings', data={'csrf': csrf(client), 'realm': 'wow-forever-live/world-normal', 'Rate.XP.Kill': '3'})
    assert not github.calls


def test_sync_asks_argo_cd_for_one_application(client, fakes):
    sign_in(client)
    client.post('/releases/sync', data={'csrf': csrf(client), 'application': 'wow-forever-live-normal'})
    client.post('/releases/sync', data={'csrf': csrf(client), 'application': '../x'})
    patches = [(c[1], json.loads(c[2])) for c in fakes.k8s_calls if c[0] == 'PATCH']
    assert patches == [('/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/wow-forever-live-normal',
                        {'operation': {'initiatedBy': {'username': 'admin page: admin@example.com'}, 'sync': {'prune': True}}})]


def test_an_audit_record_is_one_line_whatever_was_typed(caplog):
    with caplog.at_level('INFO', logger=site.audit_log.name):
        site.audit('a@b', 'announce', text='one\ntwo\r three\u0085four')
    assert len(caplog.records) == 1 and not set('\r\n \u0085') & set(caplog.records[0].getMessage())
    assert json.loads(caplog.records[0].getMessage())['text'] == 'one\ntwo\r three\u0085four'


def test_behind_cloudfront_failures_count_per_visitor_not_per_cdn_address(client, fakes, monkeypatch):
    monkeypatch.setattr(site.core, 'CLIENT_IP_HEADER', 'cloudfront-viewer-address')
    edge = {'x-forwarded-for': '203.0.113.9, 10.0.0.5'}
    for _ in range(site.SIGN_IN_FAILURES_PER_HOUR):
        client.post('/sign-in', data={'email': 'x@y', 'password': 'wrong'}, headers={**edge, 'cloudfront-viewer-address': '198.51.100.7:5000'})
    assert site.blocked('198.51.100.7')
    assert not site.blocked('10.0.0.5') and not site.blocked('2001:db8::1'), 'another visitor through the same CDN is not locked out'
    client.post('/sign-in', data={'email': 'x@y', 'password': 'wrong'}, headers={**edge, 'cloudfront-viewer-address': '2001:db8::1:443'})
    assert len(site._failures['2001:db8::1']) == 1


def test_without_the_setting_a_visitor_cannot_choose_their_address(client, fakes):
    client.post('/sign-in', data={'email': 'x@y', 'password': 'wrong'}, headers={'cloudfront-viewer-address': '198.51.100.7:5000'})
    assert '198.51.100.7' not in site._failures


@pytest.mark.parametrize('headers, secure', [({}, False), ({'cloudfront-forwarded-proto': 'https'}, True),
                                             ({'x-forwarded-proto': 'https'}, True), ({'cloudfront-forwarded-proto': 'http'}, False)])
def test_auto_secure_cookies_follow_the_visitors_scheme(client, fakes, monkeypatch, headers, secure):
    monkeypatch.setattr(site, 'SECURE_COOKIES', 'auto')
    r = client.post('/sign-in', data={'email': ADMIN, 'password': 'right-password'}, headers=headers, follow_redirects=False)
    cookie = r.headers.get('set-cookie', '')
    assert cookie and (('secure' in cookie.lower().split('; ')) == secure)

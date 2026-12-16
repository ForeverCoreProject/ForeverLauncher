"""The admin page (app.admin_site): sign-in through bnetserver with an authenticator, run-time actions, Kargo promotions."""
import asyncio
import json
import re

import httpx
import pytest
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
    monkeypatch.setattr(site, 'SECURE_COOKIES', False)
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

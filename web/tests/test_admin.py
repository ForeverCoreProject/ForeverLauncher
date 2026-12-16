import hashlib
import json
import logging

import httpx
import pymysql
import pytest
from fastapi.testclient import TestClient

from app import admin
from app import main as core

ADMIN_TOKEN = 'A' * 64
PLAYER_TOKEN = 'B' * 64
EXPIRED_TOKEN = 'C' * 64


def hashed(token):
    return hashlib.sha256(token.encode()).hexdigest().upper()


# token hash -> (bnet id, email); EXPIRED_TOKEN is absent, as the expires > UNIX_TIMESTAMP() filter would make it
TOKENS = {hashed(ADMIN_TOKEN): (1, 'ADMIN@EXAMPLE.COM'), hashed(PLAYER_TOKEN): (7, 'PLAYER@EXAMPLE.COM')}
BATTLE_TAGS = {7: 'Arthas#4821'}
GAME_ACCOUNTS = {1: [{'id': 2, 'name': 'WoW1', 'security': 3}], 7: [{'id': 9, 'name': 'WoW1', 'security': 0}]}


@pytest.fixture(autouse=True)
def fakes(monkeypatch):
    admin._auth_failures.clear()
    monkeypatch.delenv('KUBERNETES_SERVICE_HOST', raising=False)
    monkeypatch.setattr(admin, 'lookup_token',
                        lambda h: (*TOKENS[h], h) if h in TOKENS else None)
    monkeypatch.setattr(admin, 'game_accounts', lambda bnet: GAME_ACCOUNTS.get(bnet, []))
    monkeypatch.setattr(admin, 'battle_tag', lambda bnet: BATTLE_TAGS.get(bnet, ''))
    monkeypatch.setattr(admin, 'online_players', lambda: ([], 0))
    monkeypatch.setattr(admin, 'realm_name', lambda: 'Forever')
    monkeypatch.setattr(core, 'world_online', lambda: True)
    monkeypatch.setattr(core, 'port_open', lambda host, port: True)
    monkeypatch.setattr(admin, 'k8s_transport', None)


@pytest.fixture
def client():
    return TestClient(core.app)


def auth(token=ADMIN_TOKEN):
    return {'Authorization': f'Bearer {token}'}


# ---------------- auth ----------------

@pytest.mark.parametrize('headers', [{}, {'Authorization': 'Bearer short'}, {'Authorization': 'Basic ' + 'A' * 64},
                                     {'Authorization': 'Bearer ' + 'G' * 64}, auth(EXPIRED_TOKEN)])
def test_bad_or_expired_token_is_401(client, headers):
    r = client.get('/api/admin/me', headers=headers)
    assert r.status_code == 401
    assert r.json() == {'error': 'unauthorized'}


def test_non_admin_is_403(client):
    r = client.get('/api/admin/me', headers=auth(PLAYER_TOKEN))
    assert r.status_code == 403
    assert r.json() == {'error': 'forbidden'}


def test_admin_me(client):
    r = client.get('/api/admin/me', headers=auth())
    assert r.status_code == 200
    assert r.json() == {'admin': True, 'accounts': [{'id': 2, 'name': 'WoW1', 'security': 3}]}


# ---------------- the player's own account ----------------

def test_any_player_reads_their_own_battle_tag(client):
    r = client.get('/api/account/me', headers=auth(PLAYER_TOKEN))
    assert r.status_code == 200
    assert r.json() == {'battleTag': 'Arthas#4821'}


def test_an_account_without_a_battle_tag_says_so(client):
    r = client.get('/api/account/me', headers=auth())
    assert r.json() == {'battleTag': ''}


@pytest.mark.parametrize('headers', [{}, {'Authorization': 'Bearer short'}, auth(EXPIRED_TOKEN)])
def test_account_me_needs_a_valid_launcher_token(client, headers):
    r = client.get('/api/account/me', headers=headers)
    assert r.status_code == 401
    assert r.json() == {'error': 'unauthorized'}


def test_account_me_failures_count_toward_the_same_block(client):
    for _ in range(admin.AUTH_FAILURES_PER_HOUR):
        client.get('/api/account/me', headers=auth(EXPIRED_TOKEN))
    assert client.get('/api/admin/me', headers=auth()).status_code == 429


def test_account_me_database_down_is_503(client, monkeypatch):
    def down(_):
        raise pymysql.err.OperationalError(2003, 'down')
    monkeypatch.setattr(admin, 'battle_tag', down)
    r = client.get('/api/account/me', headers=auth(PLAYER_TOKEN))
    assert r.status_code == 503
    assert r.json() == {'error': 'database_unavailable'}


def test_token_hash_is_uppercase_sha256_of_token_text(client, monkeypatch):
    seen = []
    monkeypatch.setattr(admin, 'lookup_token', lambda h: seen.append(h))
    client.get('/api/admin/me', headers=auth('ab' * 32))
    assert seen == [hashlib.sha256(('ab' * 32).encode()).hexdigest().upper()]


def test_token_never_logged(client, caplog):
    caplog.set_level(logging.DEBUG)
    client.get('/api/admin/me', headers=auth(EXPIRED_TOKEN))
    client.get('/api/admin/me', headers=auth(PLAYER_TOKEN))
    client.get('/api/admin/me', headers=auth())
    assert caplog.records, 'the refusals should have been logged'
    for token in (EXPIRED_TOKEN, PLAYER_TOKEN, ADMIN_TOKEN):
        assert token not in caplog.text


def test_auth_failures_rate_limited_per_ip(client, monkeypatch):
    monkeypatch.setattr(admin, 'AUTH_FAILURES_PER_HOUR', 3)
    for _ in range(3):
        assert client.get('/api/admin/me', headers=auth(EXPIRED_TOKEN)).status_code == 401
    r = client.get('/api/admin/me', headers=auth())       # even a good token, once blocked
    assert r.status_code == 429
    assert r.json() == {'error': 'rate_limited'}
    other_ip = {**auth(), 'X-Forwarded-For': '203.0.113.9'}
    assert client.get('/api/admin/me', headers=other_ip).status_code == 200


def test_database_down_is_503(client, monkeypatch):
    def down(_):
        raise pymysql.err.OperationalError(2003, 'down')
    monkeypatch.setattr(admin, 'lookup_token', down)
    r = client.get('/api/admin/me', headers=auth())
    assert r.status_code == 503


def test_display_name():
    assert admin.display_name('12#3') == 'WoW3'
    assert admin.display_name('FOREVERWEB') == 'FOREVERWEB'


# ---------------- server actions ----------------

def test_server_compose_is_501(client):
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'restart', 'component': 'all'})
    assert r.status_code == 501
    assert r.json() == {'error': 'not_supported'}


def test_server_needs_auth_before_anything(client):
    r = client.post('/api/admin/server', headers=auth(PLAYER_TOKEN), json={'action': 'stop', 'component': 'all'})
    assert r.status_code == 403


@pytest.mark.parametrize('body', [{'action': 'reboot', 'component': 'all'}, {'action': 'stop', 'component': 'mysql'},
                                  {'action': 'stop', 'component': 'all', 'force': 'yes'}, []])
def test_server_bad_request(client, body):
    r = client.post('/api/admin/server', headers=auth(), json=body)
    assert r.status_code == 400


class FakeK8s:
    """An httpx transport standing in for the Kubernetes API."""

    def __init__(self, replicas=1, ready=1):
        self.calls = []
        self.replicas, self.ready = replicas, ready

    def __call__(self, request: httpx.Request):
        body = json.loads(request.content) if request.content else None
        self.calls.append((request.method, request.url.path, request.headers.get('content-type'), body,
                           dict(request.url.params)))
        path = request.url.path
        if request.method == 'GET' and path.endswith('/pods'):
            app_name = request.url.params['labelSelector'].split('=')[1]
            return httpx.Response(200, json={'items': [{'metadata': {}, 'status': {'containerStatuses': [
                {'name': app_name, 'restartCount': 2,
                 'state': {'running': {'startedAt': '2026-12-12T10:00:00Z'}}},
                {'name': 'bot-bridge', 'restartCount': 5, 'state': {}}]}}]})
        if request.method == 'GET':
            name = path.rsplit('/', 1)[1]
            return httpx.Response(200, json={
                'spec': {'replicas': self.replicas, 'template': {'spec': {'containers': [
                    {'name': name, 'image': f'forever-trinitycore:{name}'}, {'name': 'bot-bridge', 'image': 'x'}]}}},
                'status': {'readyReplicas': self.ready, 'updatedReplicas': self.ready}})
        return httpx.Response(200, json={})


@pytest.fixture
def k8s(monkeypatch):
    fake = FakeK8s()
    monkeypatch.setenv('KUBERNETES_SERVICE_HOST', '10.96.0.1')
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(fake))
    monkeypatch.setattr(admin, 'k8s_namespace', lambda: 'forever')
    return fake


def patches(fake):
    return [(c[1], c[3]) for c in fake.calls if c[0] == 'PATCH']


def test_players_online_blocks_worldserver_actions(client, k8s, monkeypatch):
    monkeypatch.setattr(admin, 'online_players', lambda: (['Arthas', 'Jaina'], 40))
    for component in ('worldserver', 'all'):
        r = client.post('/api/admin/server', headers=auth(), json={'action': 'stop', 'component': component})
        assert r.status_code == 409
        assert r.json() == {'error': 'players_online', 'players': ['Arthas', 'Jaina']}
    assert patches(k8s) == []


def test_players_online_does_not_block_bnetserver(client, k8s, monkeypatch):
    monkeypatch.setattr(admin, 'online_players', lambda: (['Arthas'], 0))
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'stop', 'component': 'bnetserver'})
    assert r.status_code == 202
    assert patches(k8s) == [('/apis/apps/v1/namespaces/forever/deployments/bnetserver/scale',
                             {'spec': {'replicas': 0}})]


def test_force_overrides_players_online(client, k8s, monkeypatch):
    monkeypatch.setattr(admin, 'online_players', lambda: (['Arthas'], 0))
    r = client.post('/api/admin/server', headers=auth(),
                    json={'action': 'start', 'component': 'all', 'force': True})
    assert r.status_code == 202
    assert r.json() == {'ok': True}
    assert patches(k8s) == [
        ('/apis/apps/v1/namespaces/forever/deployments/worldserver/scale', {'spec': {'replicas': 1}}),
        ('/apis/apps/v1/namespaces/forever/deployments/bnetserver/scale', {'spec': {'replicas': 1}})]
    assert all(c[2] == 'application/merge-patch+json' for c in k8s.calls if c[0] == 'PATCH')


def test_restart_patches_restarted_at(client, k8s):
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'restart', 'component': 'worldserver'})
    assert r.status_code == 202
    [(path, body)] = patches(k8s)
    assert path == '/apis/apps/v1/namespaces/forever/deployments/worldserver'
    stamp = body['spec']['template']['metadata']['annotations']['kubectl.kubernetes.io/restartedAt']
    assert stamp.endswith('Z') and 'T' in stamp


def test_realm_in_its_own_namespace_under_another_name(client, k8s, monkeypatch):
    monkeypatch.setenv('REALM_NAMESPACE', 'realm-forever')
    monkeypatch.setattr(admin, 'WORLD_WORKLOAD', 'world-normal')
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'stop', 'component': 'all', 'force': True})
    assert r.status_code == 202
    assert patches(k8s) == [
        ('/apis/apps/v1/namespaces/realm-forever/deployments/world-normal/scale', {'spec': {'replicas': 0}}),
        ('/apis/apps/v1/namespaces/forever/deployments/bnetserver/scale', {'spec': {'replicas': 0}})]


def test_bots_in_their_own_namespace(monkeypatch):
    monkeypatch.setattr(admin, 'k8s_namespace', lambda: 'forever')
    monkeypatch.setenv('BOTS_NAMESPACE', 'bots')
    assert admin.workload_path('deployments', 'bot-chat', '/scale') == '/apis/apps/v1/namespaces/bots/deployments/bot-chat/scale'
    assert admin.pods_path('llama-gpu') == '/api/v1/namespaces/bots/pods'
    assert admin.namespace_of('bnetserver') == 'forever'


def test_k8s_failure_is_502(client, monkeypatch, k8s):
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(lambda r: httpx.Response(403, json={})))
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'restart', 'component': 'bnetserver'})
    assert r.status_code == 502


# ---------------- status ----------------

def test_status_kubernetes(client, k8s, monkeypatch):
    monkeypatch.setattr(admin, 'online_players', lambda: (['Arthas'], 40))
    r = client.get('/api/admin/status', headers=auth())
    assert r.status_code == 200
    body = r.json()
    assert body['orchestrator'] == 'kubernetes'
    assert body['players_online'] == 1 and body['players'] == ['Arthas'] and body['bots_online'] == 40
    assert body['realm'] == {'name': 'Forever', 'online': True}
    world = body['components'][0]
    assert world == {'name': 'worldserver', 'state': 'running', 'ready': True, 'replicas': 1,
                     'image': 'forever-trinitycore:worldserver', 'restarts': 2, 'since': '2026-12-12T10:00:00Z'}
    assert body['components'][1]['name'] == 'bnetserver'
    assert ('GET', '/api/v1/namespaces/forever/pods', None, None, {'labelSelector': 'app=worldserver'}) in k8s.calls


@pytest.mark.parametrize('replicas,ready,state', [(0, 0, 'stopped'), (1, 0, 'starting'), (1, 1, 'running')])
def test_status_states(client, k8s, replicas, ready, state):
    k8s.replicas, k8s.ready = replicas, ready
    body = client.get('/api/admin/status', headers=auth()).json()
    assert body['components'][0]['state'] == state
    assert body['components'][0]['ready'] is (state == 'running')


def test_status_k8s_unreachable_is_unknown(client, k8s, monkeypatch):
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(lambda r: httpx.Response(500)))
    body = client.get('/api/admin/status', headers=auth()).json()
    assert [c['state'] for c in body['components']] == ['unknown', 'unknown']


def test_status_compose(client, monkeypatch):
    monkeypatch.setattr(core, 'port_open', lambda host, port: host == 'worldserver')
    body = client.get('/api/admin/status', headers=auth()).json()
    assert body['orchestrator'] == 'none'
    assert [(c['name'], c['state']) for c in body['components']] == [('worldserver', 'running'),
                                                                      ('bnetserver', 'unknown')]


# ---------------- accounts ----------------

@pytest.fixture
def soap(monkeypatch):
    sent = []
    answers = {}

    async def fake(command):
        sent.append(command)
        for prefix, answer in answers.items():
            if command.startswith(prefix):
                if isinstance(answer, Exception):
                    raise answer
                return answer
        return ''
    monkeypatch.setattr(core, 'soap_command', fake)
    return sent, answers


def test_create_account_with_gm_level(client, soap, caplog):
    sent, answers = soap
    answers['bnetaccount create'] = 'Battle.net account created: NEW@EXAMPLE.COM with game account 42#1'
    caplog.set_level(logging.INFO)
    r = client.post('/api/admin/accounts', headers=auth(),
                    json={'email': 'new@example.com', 'password': 'Secret-pass1', 'security': 2})
    assert r.status_code == 200
    assert r.json() == {'ok': True, 'account': '42#1'}
    assert sent == ['bnetaccount create new@example.com Secret-pass1', 'account set gmlevel 42#1 2 -1']
    assert 'Secret-pass1' not in caplog.text
    assert 'ADMIN@EXAMPLE.COM' in caplog.text


def test_create_account_security_zero_skips_gmlevel(client, soap):
    sent, answers = soap
    answers['bnetaccount create'] = 'Battle.net account created: A@B.CO with game account 5#1'
    r = client.post('/api/admin/accounts', headers=auth(), json={'email': 'a@b.co', 'password': 'Secret-pass1'})
    assert r.json() == {'ok': True, 'account': '5#1'}
    assert len(sent) == 1


@pytest.mark.parametrize('body,code', [
    ({'email': 'nope', 'password': 'Secret-pass1'}, 'invalid_email'),
    ({'email': 'a@b.co', 'password': 'short'}, 'invalid_password'),
    ({'email': 'a@b.co', 'password': 'has space 123'}, 'invalid_password'),
    ({'email': 'a@b.co', 'password': 'Secret-pass1', 'security': 4}, 'invalid_security'),
    ({'email': 'a@b.co', 'password': 'Secret-pass1', 'security': True}, 'invalid_security'),
])
def test_create_account_validation(client, soap, body, code):
    r = client.post('/api/admin/accounts', headers=auth(), json=body)
    assert r.status_code == 400
    assert r.json() == {'error': code}
    assert soap[0] == []


def test_create_account_soap_error_is_400(client, soap):
    soap[1]['bnetaccount create'] = core.SoapError('Account with this name already exist!')
    r = client.post('/api/admin/accounts', headers=auth(), json={'email': 'a@b.co', 'password': 'Secret-pass1'})
    assert r.status_code == 400
    assert r.json() == {'error': 'Account with this name already exist!'}


# ---------------- console ----------------

def test_console_runs_command(client, soap):
    soap[1]['server info'] = 'Uptime: 1h'
    r = client.post('/api/admin/console', headers=auth(), json={'command': 'server info'})
    assert r.json() == {'ok': True, 'output': 'Uptime: 1h'}


def test_console_soap_error(client, soap):
    soap[1]['nonsense'] = core.SoapError('There is no such command')
    r = client.post('/api/admin/console', headers=auth(), json={'command': 'nonsense'})
    assert r.json() == {'ok': False, 'output': 'There is no such command'}


def test_console_logs_redacted(client, soap, caplog):
    caplog.set_level(logging.INFO)
    client.post('/api/admin/console', headers=auth(), json={'command': 'account set password 5#1 Hunter22 Hunter22'})
    assert 'Hunter22' not in caplog.text
    assert 'account set password 5#1 *** ***' in caplog.text
    assert soap[0] == ['account set password 5#1 Hunter22 Hunter22']


@pytest.mark.parametrize('command,logged', [
    ('bnetaccount create a@b.co Pw123456', 'bnetaccount create a@b.co ***'),
    ('.BNETACCOUNT  Create a@b.co Pw123456', '.BNETACCOUNT Create a@b.co ***'),
    ('bnetaccount set password a@b.co Pw1 Pw1', 'bnetaccount set password a@b.co *** ***'),
    ('account create bob Pw123456', 'account create bob ***'),
    ('account set password bob Pw1 Pw1', 'account set password bob *** ***'),
    ('account password old new new', 'account password *** *** ***'),
    ('account set gmlevel 5#1 3 -1', 'account set gmlevel 5#1 3 -1'),
    ('server info', 'server info'),
])
def test_redact(command, logged):
    assert admin.redact(command) == logged


# ---------------- kind-compose: StatefulSets ----------------

class FakeStatefulSets:
    """The Kubernetes API of a realm that kind-compose deployed: no Deployments, one OnDelete StatefulSet per service,
    pods labelled kind-compose/service=<name>."""

    def __init__(self, strategy='OnDelete'):
        self.calls, self.strategy = [], strategy

    def __call__(self, request: httpx.Request):
        body = json.loads(request.content) if request.content else None
        self.calls.append((request.method, request.url.path, body, dict(request.url.params)))
        path = request.url.path
        if '/deployments/' in path:
            return httpx.Response(404, json={})
        if request.method == 'GET' and path.endswith('/pods'):
            name = request.url.params['labelSelector'].split('kind-compose/service=')[1]
            return httpx.Response(200, json={'items': [{'metadata': {'name': f'{name}-1'}, 'status': {
                'containerStatuses': [{'name': name, 'restartCount': 1,
                                       'state': {'running': {'startedAt': '2026-12-14T20:00:00Z'}}}]}}]})
        if request.method == 'GET' and '/statefulsets/' in path:
            name = path.rsplit('/', 1)[1]
            return httpx.Response(200, json={
                'spec': {'replicas': 1, 'updateStrategy': {'type': self.strategy},
                         'selector': {'matchLabels': {'kind-compose/project': 'forever',
                                                      'kind-compose/service': name}},
                         'template': {'spec': {'containers': [{'name': name, 'image': f'img:{name}'}]}}},
                # OnDelete: updatedReplicas stays behind until the pod is recreated, the realm is still up
                'status': {'readyReplicas': 1, 'updatedReplicas': 0}})
        return httpx.Response(200, json={})


@pytest.fixture
def sts(monkeypatch):
    fake = FakeStatefulSets()
    monkeypatch.setenv('KUBERNETES_SERVICE_HOST', '10.96.0.1')
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(fake))
    monkeypatch.setattr(admin, 'k8s_namespace', lambda: 'forever')
    monkeypatch.setattr(admin, 'online_players', lambda: ([], 0))
    return fake


def test_status_reads_statefulsets_when_there_is_no_deployment(client, sts):
    body = client.get('/api/admin/status', headers=auth()).json()
    world = body['components'][0]
    assert world == {'name': 'worldserver', 'state': 'running', 'ready': True, 'replicas': 1,
                     'image': 'img:worldserver', 'restarts': 1, 'since': '2026-12-14T20:00:00Z'}
    assert body['components'][1]['state'] == 'running'
    # the pods are found with the StatefulSet's own selector, not app=<name>
    assert ('GET', '/api/v1/namespaces/forever/pods', None,
            {'labelSelector': 'kind-compose/project=forever,kind-compose/service=worldserver'}) in sts.calls


def test_stop_scales_the_statefulset(client, sts):
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'stop', 'component': 'bnetserver'})
    assert r.status_code == 202
    assert [(c[1], c[2]) for c in sts.calls if c[0] == 'PATCH'] == [
        ('/apis/apps/v1/namespaces/forever/statefulsets/bnetserver/scale', {'spec': {'replicas': 0}})]


def test_restart_of_an_ondelete_statefulset_deletes_its_pods(client, sts):
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'restart', 'component': 'worldserver'})
    assert r.status_code == 202
    assert [c[1] for c in sts.calls if c[0] == 'DELETE'] == ['/api/v1/namespaces/forever/pods/worldserver-1']
    assert not [c for c in sts.calls if c[0] == 'PATCH'], 'a template annotation would not restart OnDelete pods'


def test_restart_of_a_rolling_statefulset_patches_restarted_at(client, sts):
    sts.strategy = 'RollingUpdate'
    r = client.post('/api/admin/server', headers=auth(), json={'action': 'restart', 'component': 'worldserver'})
    assert r.status_code == 202
    [(path, body)] = [(c[1], c[2]) for c in sts.calls if c[0] == 'PATCH']
    assert path == '/apis/apps/v1/namespaces/forever/statefulsets/worldserver'
    assert 'kubectl.kubernetes.io/restartedAt' in body['spec']['template']['metadata']['annotations']
    assert not [c for c in sts.calls if c[0] == 'DELETE']

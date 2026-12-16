import re

import pymysql
import pytest

from app import accounts
from app import main as core

from .test_admin import PLAYER_TOKEN, auth, client, fakes  # noqa: F401

FOUND = [{'id': 7, 'email': 'PLAYER@EXAMPLE.COM', 'battleTag': 'Arthas#4821',
          'gameAccounts': [{'id': 9, 'name': 'WoW1', 'levels': [{'realm': -1, 'security': 2}]}]}]
REALMS = [{'id': 70, 'name': 'Forever'}, {'id': 74, 'name': 'PTR'}]


@pytest.fixture(autouse=True)
def server(fakes, monkeypatch):  # noqa: F811
    """The database and the worldserver console; returns the commands it was sent."""
    sent = []

    async def soap(command):
        sent.append(command)
        return 'ok'

    monkeypatch.setattr(accounts, 'find_accounts', lambda q: (FOUND, False))
    monkeypatch.setattr(accounts, 'realms', lambda: REALMS)
    monkeypatch.setattr(accounts, 'game_account', {2: ('1#1', 1), 9: ('7#1', 7), 5: ('LEGACY NAME', 0)}.get)
    monkeypatch.setattr(core, 'soap_command', soap)
    return sent


def put(client, body, account=9, headers=None):  # noqa: F811
    return client.put(f'/api/admin/accounts/{account}/level', json=body, headers=headers or auth())


def test_search(client, monkeypatch):  # noqa: F811
    asked = []
    monkeypatch.setattr(accounts, 'find_accounts', lambda q: (asked.append(q), (FOUND, True))[1])
    r = client.get('/api/admin/accounts', params={'q': ' arthas '}, headers=auth())
    assert r.status_code == 200
    assert r.json() == {'accounts': FOUND, 'more': True, 'realms': REALMS}
    assert asked == ['arthas']


def test_both_need_an_administrator(client, server):  # noqa: F811
    assert client.get('/api/admin/accounts', headers=auth(PLAYER_TOKEN)).status_code == 403
    assert put(client, {'security': 3, 'realm': -1}, headers=auth(PLAYER_TOKEN)).status_code == 403
    assert client.get('/api/admin/accounts').status_code == 401
    assert server == []


def test_a_long_query_is_refused(client):  # noqa: F811
    assert client.get('/api/admin/accounts', params={'q': 'a' * 101}, headers=auth()).status_code == 400


def test_database_down_is_503(client, monkeypatch):  # noqa: F811
    def down(*_):
        raise pymysql.err.OperationalError(2003, 'down')
    monkeypatch.setattr(accounts, 'realms', down)
    assert client.get('/api/admin/accounts', headers=auth()).status_code == 503
    assert put(client, {'security': 1, 'realm': -1}).status_code == 503


@pytest.mark.parametrize('realm', [-1, 74])
def test_set_level(client, server, realm):  # noqa: F811
    r = put(client, {'security': 2, 'realm': realm})
    assert (r.status_code, r.json()) == (200, {'ok': True})
    assert server == [f'account set gmlevel 7#1 2 {realm}']


@pytest.mark.parametrize('body, code', [
    ({'security': 4, 'realm': -1}, 'invalid_security'), ({'security': -1, 'realm': -1}, 'invalid_security'),
    ({'security': True, 'realm': -1}, 'invalid_security'), ({'realm': -1}, 'invalid_security'),
    ({'security': 1}, 'invalid_realm'), ({'security': 1, 'realm': 99}, 'invalid_realm'),
    ({'security': 1, 'realm': '-1'}, 'invalid_realm'), ({'security': 1, 'realm': False}, 'invalid_realm')])
def test_bad_levels_are_not_sent(client, server, body, code):  # noqa: F811
    r = put(client, body)
    assert (r.status_code, r.json()) == (400, {'error': code})
    assert server == []


def test_own_account_is_refused(client, server):  # noqa: F811
    r = put(client, {'security': 0, 'realm': -1}, account=2)
    assert (r.status_code, r.json()) == (409, {'error': 'own_account'})
    assert server == []


@pytest.mark.parametrize('account', [404, 5])
def test_unknown_or_odd_account_is_404(client, server, account):  # noqa: F811
    assert put(client, {'security': 1, 'realm': -1}, account=account).status_code == 404
    assert server == []


def test_the_servers_refusal_is_passed_on(client, monkeypatch):  # noqa: F811
    async def refuse(_):
        raise core.SoapError('Your security level is too low')
    monkeypatch.setattr(core, 'soap_command', refuse)
    r = put(client, {'security': 1, 'realm': -1})
    assert (r.status_code, r.json()) == (400, {'error': 'Your security level is too low'})


def test_like_takes_wildcards_literally():
    assert accounts.like('50%_a\\b') == '%50\\%\\_a\\\\b%'


class Cursor:
    """Answers the two queries of find_accounts; checks that every %s has its parameter."""

    def __init__(self, answers):
        self.answers = answers

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False

    cursor = __enter__

    def execute(self, sql, params):
        assert len(re.findall('%s', sql)) == len(params)
        self.rows = self.answers.pop(0)

    def fetchall(self):
        return self.rows


def test_rows_become_accounts(monkeypatch):
    monkeypatch.undo()
    answers = [[(7, 'P@E.COM', None, 2), (8, 'Q@E.COM', 'Jaina#1', 0)],
               [(7, 9, '7#1', -1, 2), (7, 10, '7#2', 70, 1), (7, 10, '7#2', 74, 3), (8, 11, '8#1', None, None)]]
    cursor = Cursor(answers)
    monkeypatch.setattr(core, 'db', lambda: type('Conn', (Cursor,), {'cursor': lambda self: cursor})([]))
    found, more = accounts.find_accounts('e')
    assert not more
    assert found[0]['battleTag'] == ''
    assert found[0]['gameAccounts'] == [
        {'id': 9, 'name': 'WoW1', 'levels': [{'realm': -1, 'security': 2}]},
        {'id': 10, 'name': 'WoW2', 'levels': [{'realm': 70, 'security': 1}, {'realm': 74, 'security': 3}]}]
    assert found[1]['gameAccounts'] == [{'id': 11, 'name': 'WoW1', 'levels': []}]

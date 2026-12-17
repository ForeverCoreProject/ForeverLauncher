"""The player count on the home page and at /api/status: a database that cannot be reached costs visitors a moment at
most, and is asked again soon after."""
import pymysql
import pytest
from fastapi.testclient import TestClient

from app import main as core


class Database:
    """Stands in for core.db: counts the connections, and fails while `down`."""

    def __init__(self):
        self.down, self.options = False, []

    def __call__(self, **options):
        self.options.append(options)
        if self.down:
            raise pymysql.err.OperationalError(2003, 'timed out')
        return self

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False

    def cursor(self):
        return self

    def execute(self, _sql):
        pass

    def fetchone(self):
        return (7,)


@pytest.fixture
def clock(monkeypatch):
    now = [1000.0]
    monkeypatch.setattr(core.time, 'monotonic', lambda: now[0])
    return now


@pytest.fixture
def database(monkeypatch):
    fake = Database()
    monkeypatch.setattr(core, 'db', fake)
    monkeypatch.setattr(core, '_players_retry_at', 0.0)
    return fake


def test_the_count_is_asked_for_with_a_short_limit(database, clock):
    assert core.players_online() == 7
    assert database.options == [{'connect_timeout': 1, 'read_timeout': 1, 'write_timeout': 1}]


def test_the_options_reach_the_connection(monkeypatch):
    seen = {}
    monkeypatch.setattr(core.pymysql, 'connect', lambda **options: seen.update(options))
    core.db(connect_timeout=1)
    assert (seen['connect_timeout'], seen['host']) == (1, core.DB['host'])
    core.db()
    assert seen['connect_timeout'] == core.DB['connect_timeout'] == 5


def test_a_failure_is_remembered_then_asked_again(database, clock):
    database.down = True
    assert [core.players_online() for _ in range(3)] == [None] * 3
    assert len(database.options) == 1

    database.down = False
    clock[0] += core.PLAYERS_RETRY - 0.1
    assert core.players_online() is None
    clock[0] += 0.2
    assert [core.players_online(), core.players_online()] == [7, 7]
    assert len(database.options) == 3


def test_status_answers_without_the_database(database, monkeypatch):
    monkeypatch.setattr(core, 'world_online', lambda: True)
    database.down = True
    r = TestClient(core.app).get('/api/status')
    assert (r.status_code, r.json()) == (200, {'online': True, 'players': None})

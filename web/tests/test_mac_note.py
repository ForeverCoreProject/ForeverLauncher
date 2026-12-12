"""The home page's macOS note: shown while the launcher is signed ad hoc, gone once it is notarized."""
import pytest
from fastapi.testclient import TestClient

from app import main


@pytest.fixture
def home(monkeypatch):
    async def status():
        return {'online': False, 'players': 0}

    async def downloads():
        return [{'id': 'macos', 'name': 'macOS', 'available': True}]

    monkeypatch.setattr(main, 'status', status)
    monkeypatch.setattr(main, 'downloads', downloads)

    def get(notarized: bool, lang: str = 'en') -> str:
        monkeypatch.setattr(main, 'LAUNCHER_MAC_NOTARIZED', notarized)
        res = TestClient(main.app).get('/', params={'lang': lang})  # no `with`: the lifespan (MySQL) does not run
        assert res.status_code == 200
        return res.text

    return get


def test_ad_hoc_build_explains_open_anyway(home):
    html = home(notarized=False)
    assert 'id="mac-note"' in html
    assert 'Open Anyway' in html
    assert 'xattr -cr' in html  # still offered for builds made before ad hoc signing


@pytest.mark.parametrize('lang', ['fr', 'en', 'es', 'pt'])
def test_every_language_has_the_note(home, lang):
    html = home(notarized=False, lang=lang)
    assert 'id="mac-note"' in html
    assert "mac_note" not in html and "mac_fallback" not in html  # a missing key renders as its name


def test_notarized_build_drops_the_note(home):
    html = home(notarized=True)
    assert 'id="mac-note"' not in html
    assert 'xattr' not in html
    assert 'Open Anyway' not in html

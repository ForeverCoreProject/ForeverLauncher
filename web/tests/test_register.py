"""Sign-up: the player names the account (its BattleTag) along with the e-mail and password. The worldserver creates
the account (`bnetaccount create`) and then names it (`bnetaccount set battletag`); naming can fail after the account
exists, which the page reports without calling the sign-up failed."""
import pytest
from fastapi.testclient import TestClient

from app import main as core

CREATED = 'Battle.net account created: PLAYER@EXAMPLE.COM'


@pytest.fixture
def soap(monkeypatch):
    """Records the SOAP commands; `replies` maps a command's first words to its reply (an exception is raised)."""
    sent, replies = [], {}

    async def fake(command):
        sent.append(command)
        for prefix, reply in replies.items():
            if command.startswith(prefix):
                if isinstance(reply, Exception):
                    raise reply
                return reply
        raise AssertionError(f'unexpected command {command}')

    core._signups.clear()
    monkeypatch.setattr(core, 'soap_command', fake)
    replies['bnetaccount create'] = CREATED
    replies['bnetaccount set battletag'] = 'BattleTag of player@example.com is now Arthas#4821.'
    return sent, replies


@pytest.fixture
def client():
    return TestClient(core.app)


def form(**over):
    data = {'email': 'player@example.com', 'password': 'correcthorse', 'confirm': 'correcthorse',
            'battletag': 'Arthas', 'website': ''}
    data.update(over)
    return data


def test_signup_names_the_account_after_creating_it(client, soap):
    sent, _ = soap
    r = client.post('/register', data=form(), headers={'accept-language': 'en'})
    assert r.status_code == 200
    assert sent == ['bnetaccount create player@example.com correcthorse',
                    'bnetaccount set battletag player@example.com Arthas']
    assert 'Your BattleTag is <strong>Arthas#4821</strong>.' in r.text
    assert 'role="alert"' not in r.text


@pytest.mark.parametrize('name', ['', 'A', '1abc', 'Abcdefghijklm', 'Ab cd', 'Ab#12', 'Ébc', 'Ab\nc', 'Ab;x'])
def test_a_name_the_server_would_refuse_is_refused_before_anything_is_created(client, soap, name):
    sent, _ = soap
    r = client.post('/register', data=form(battletag=name), headers={'accept-language': 'en'})
    assert r.status_code == 400
    assert 'The account name must be 2 to 12 letters or digits' in r.text
    assert sent == []


@pytest.mark.parametrize('name', ['Ab', 'Z9', 'abcdefghijkl', 'Thrall2'])
def test_names_the_server_takes_pass(client, soap, name):
    sent, _ = soap
    assert client.post('/register', data=form(battletag=f'  {name} ')).status_code == 200
    assert sent[1] == f'bnetaccount set battletag player@example.com {name}'


def test_a_full_name_still_creates_the_account_and_says_so(client, soap):
    sent, replies = soap
    replies['bnetaccount set battletag'] = core.SoapError('That name has no free numbers left, pick another one.')
    r = client.post('/register', data=form(), headers={'accept-language': 'en'})
    assert r.status_code == 200
    assert 'Account created' in r.text
    assert 'the name <strong>Arthas</strong> has no free numbers left' in r.text
    assert len(sent) == 2


@pytest.mark.parametrize('reply', [
    core.SoapError('There is no such subcommand'),               # a server without the command
    core.SoapError('serveur injoignable (ConnectError)'),
    'There is no Battle.net account player@example.com.',
    '',
])
def test_any_other_naming_failure_still_creates_the_account_and_says_so(client, soap, reply):
    _, replies = soap
    replies['bnetaccount set battletag'] = reply
    r = client.post('/register', data=form(), headers={'accept-language': 'en'})
    assert r.status_code == 200
    assert 'Account created' in r.text
    assert 'its name could not be saved' in r.text
    assert 'BattleTag is' not in r.text


def test_the_name_error_is_in_every_language(client, soap):
    for lang in core.i18n.TEXTS:
        r = client.post(f'/register?lang={lang}', data=form(battletag='x'))
        assert core.i18n.TEXTS[lang]['err_battletag'] in r.text


def test_the_form_asks_for_the_name_with_the_servers_rule():
    page = TestClient(core.app).get('/?lang=en').text
    assert 'name="battletag" required minlength="2" maxlength="12"' in page
    assert 'pattern="[A-Za-z][A-Za-z0-9]{1,11}"' in page

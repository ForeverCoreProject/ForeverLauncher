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


EDGE = {'x-forwarded-for': '203.0.113.9, 10.0.0.5'}    # the ALB appends CloudFront's own address


def through_cdn(monkeypatch, secret='s3cret'):
    """The website behind CloudFront, its ALB also public (ForeverDeploy edge.tf): a CloudFront Function names the
    visitor in x-forever-viewer, and a custom origin header carries the secret."""
    monkeypatch.setattr(core, 'CLIENT_IP_HEADER', 'x-forever-viewer')
    monkeypatch.setattr(core, 'CLIENT_IP_SECRET', secret)


def sign_up(client, n, headers):
    return [client.post('/register', data=form(email=f'p{n}-{i}@example.com'), headers=headers).status_code
            for i in range(core.RATE_PER_HOUR)]


def test_behind_cloudfront_the_sign_up_limit_counts_each_visitor_not_the_edge(client, soap, monkeypatch):
    through_cdn(monkeypatch)
    for n, visitor in enumerate(['198.51.100.7', '198.51.100.8']):
        assert sign_up(client, n, {**EDGE, 'x-forever-origin': 's3cret', 'x-forever-viewer': visitor}) == [200] * core.RATE_PER_HOUR
    assert set(core._signups) == {'198.51.100.7', '198.51.100.8'}, 'another visitor through the same edge is not refused'
    r = client.post('/register', data=form(), headers={**EDGE, 'x-forever-origin': 's3cret', 'x-forever-viewer': '198.51.100.7'})
    assert r.status_code == 429


@pytest.mark.parametrize('origin', [None, '', 'wrong', 's3cret '])
def test_without_the_cdn_secret_a_visitor_cannot_choose_their_bucket(client, soap, monkeypatch, origin):
    through_cdn(monkeypatch)
    headers = {**EDGE, 'x-forever-viewer': '198.51.100.7', **({'x-forever-origin': origin} if origin is not None else {})}
    client.post('/register', data=form(), headers=headers)
    assert set(core._signups) == {'10.0.0.5'}, 'a direct request is named by the address the ALB appended'


def test_a_bare_ipv6_viewer_address_is_kept_whole(client, soap, monkeypatch):
    through_cdn(monkeypatch)
    client.post('/register', data=form(), headers={**EDGE, 'x-forever-origin': 's3cret', 'x-forever-viewer': '2001:db8::1'})
    assert set(core._signups) == {'2001:db8::1'}


def test_without_a_secret_the_header_is_trusted_as_before(client, soap, monkeypatch):
    monkeypatch.setattr(core, 'CLIENT_IP_HEADER', 'cloudfront-viewer-address')
    client.post('/register', data=form(), headers={**EDGE, 'cloudfront-viewer-address': '2001:db8::1:46532'})
    assert set(core._signups) == {'2001:db8::1'}

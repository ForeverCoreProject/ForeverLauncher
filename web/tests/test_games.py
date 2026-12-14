"""The games list (app/games.py) and /api/games: the file's valid entries, or WoW Forever alone."""

import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from fastapi.testclient import TestClient

from app import games
from app import main as core

FOREVER = {
    'id': 'forever', 'name': 'WoW Forever', 'flavor': 'forever', 'enabled': True, 'realms': ['forever'],
    'client': {'products': ['wowf', 'wow_classic_beta'], 'gameDirs': ['_forever_', '_classic_beta_'],
               'exes': ['Wow.exe', 'Wow-ARM64.exe', 'WowB.exe'], 'portal': 'trinity.actual.battle.net'},
}
CATA = {
    'id': 'cata-classic', 'name': 'Cataclysm Classic', 'flavor': 'cata-classic', 'enabled': False,
    'realms': ['classic'],
    'client': {'products': ['wow_classic'], 'gameDirs': ['_classic_'], 'exes': ['WowClassic.exe'],
               'macApp': 'World of Warcraft Classic.app', 'build': 60895, 'portal': 'trinity.actual.battle.net'},
}


class LoadTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.path = Path(self._tmp.name) / 'games.json'

    def tearDown(self):
        self._tmp.cleanup()

    def write(self, data):
        self.path.write_text(data if isinstance(data, str) else json.dumps(data), encoding='utf-8')

    def test_the_built_in_list_is_the_deploy_repos_forever_entry(self):
        self.assertEqual(games.default(), [FOREVER])

    def test_no_file_gives_forever_alone(self):
        self.assertEqual(games.load(self.path), [FOREVER])

    def test_the_deploy_repos_file_comes_back_as_written(self):
        self.write([FOREVER, CATA])
        self.assertEqual(games.load(self.path), [FOREVER, CATA])

    def test_broken_json_or_not_a_list_gives_forever_alone(self):
        for text in ('[{', '{"id": "forever"}', '"forever"', ''):
            with self.subTest(text=text):
                self.write(text)
                self.assertEqual(games.load(self.path), [FOREVER])

    def test_malformed_entries_are_dropped_and_the_rest_kept(self):
        def broken(**changes):
            entry = json.loads(json.dumps(CATA))
            for key, value in changes.items():
                if key.startswith('client_'):
                    entry['client'][key[len('client_'):]] = value
                else:
                    entry[key] = value
            return entry

        bad = [
            'cata', None, [], {},
            broken(id=''), broken(id=7), broken(name=None), broken(client='x'), broken(enabled='yes'),
            broken(realms=[]), broken(realms='classic'),
            broken(client_products=[]), broken(client_products=['ok', '']), broken(client_gameDirs='_classic_'),
            broken(client_exes=[3]), broken(client_portal=''), broken(client_macApp=''), broken(client_build='60895'),
            broken(client_build=-1), broken(client_build=True),
            # names the launcher joins to a path must stay names
            broken(client_gameDirs=['../elsewhere']), broken(client_exes=['bin/Wow.exe']),
            broken(client_exes=['..\\Wow.exe']), broken(client_macApp='..'),
        ]
        self.write([*bad, CATA, FOREVER])
        self.assertEqual(games.load(self.path), [CATA, FOREVER])

    def test_a_file_with_no_valid_entry_gives_forever_alone(self):
        self.write([{'id': 'x'}])
        self.assertEqual(games.load(self.path), [FOREVER])
        self.write([])
        self.assertEqual(games.load(self.path), [FOREVER])

    def test_optional_keys_default_and_unknown_keys_are_dropped(self):
        entry = {'id': 'x', 'name': 'X', 'extra': 1,
                 'client': {'products': ['p'], 'gameDirs': ['_x_'], 'exes': ['X.exe'], 'portal': 'h', 'junk': 2}}
        self.write([entry])
        self.assertEqual(games.load(self.path), [{
            'id': 'x', 'name': 'X', 'flavor': 'x', 'enabled': False, 'realms': [],
            'client': {'products': ['p'], 'gameDirs': ['_x_'], 'exes': ['X.exe'], 'portal': 'h'},
        }])

    def test_a_repeated_id_keeps_the_first(self):
        second = dict(FOREVER, name='Another')
        self.write([FOREVER, second])
        self.assertEqual(games.load(self.path), [FOREVER])


class ApiTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.path = Path(self._tmp.name) / 'games.json'
        patcher = mock.patch.object(core, 'GAMES_FILE', self.path)
        patcher.start()
        self.addCleanup(patcher.stop)
        self.client = TestClient(core.app)

    def tearDown(self):
        self._tmp.cleanup()

    def test_without_the_file_the_api_serves_forever_alone(self):
        res = self.client.get('/api/games')
        self.assertEqual(res.status_code, 200)
        self.assertEqual(res.json(), [FOREVER])
        self.assertEqual(res.headers['cache-control'], 'no-store')

    def test_the_api_serves_the_files_valid_entries_and_follows_edits(self):
        self.path.write_text(json.dumps([FOREVER, CATA, {'id': 'broken'}]), encoding='utf-8')
        self.assertEqual(self.client.get('/api/games').json(), [FOREVER, CATA])
        self.path.write_text(json.dumps([CATA]), encoding='utf-8')
        self.assertEqual(self.client.get('/api/games').json(), [CATA])


if __name__ == '__main__':
    unittest.main()

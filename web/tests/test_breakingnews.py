"""The game's Breaking News box (app/breakingnews.py): the answer Blizzard's service gives, from NEWS_DIR."""

import tempfile
import unittest
from pathlib import Path

from fastapi.testclient import TestClient

from app import breakingnews
from app import main as core


class RenderTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self._tmp.name)

    def tearDown(self):
        self._tmp.cleanup()

    def write(self, name, text):
        (self.dir / name).write_text(text, encoding='utf-8')

    def test_no_files_means_no_box(self):
        self.assertEqual(breakingnews.render(self.dir), b'')

    def test_missing_directory_means_no_box(self):
        self.assertEqual(breakingnews.render(self.dir / 'absent'), b'')

    def test_blank_files_mean_no_box(self):
        self.write('breaking_news.html', '  \n')
        self.write('breaking_news.txt', '\n\n \n')
        self.assertEqual(breakingnews.render(self.dir), b'')

    def test_text_becomes_escaped_paragraphs(self):
        self.write('breaking_news.txt', 'Welcome <all>!\nLine two\n\n\nSecond & last\n')
        self.assertEqual(
            breakingnews.render(self.dir).decode(),
            'SERVERALERT:\n<html><body><p>Welcome &lt;all&gt;!<br>Line two</p><p>Second &amp; last</p></body></html>',
        )

    def test_windows_line_endings_and_bom(self):
        (self.dir / 'breaking_news.txt').write_bytes('﻿One\r\n\r\nTwo'.encode('utf-8'))
        self.assertEqual(breakingnews.render(self.dir).decode(),
                         'SERVERALERT:\n<html><body><p>One</p><p>Two</p></body></html>')

    def test_html_wins_and_is_sent_as_is(self):
        self.write('breaking_news.txt', 'plain')
        self.write('breaking_news.html', '<html><body><h1>|cffffd100Hi|r</h1></body></html>')
        self.assertEqual(breakingnews.render(self.dir).decode(),
                         'SERVERALERT:\n<html><body><h1>|cffffd100Hi|r</h1></body></html>')

    def test_html_fragment_is_wrapped(self):
        self.write('breaking_news.html', '<p>Hi</p>')
        self.assertEqual(breakingnews.render(self.dir).decode(), 'SERVERALERT:\n<html><body><p>Hi</p></body></html>')

    def test_blank_html_falls_back_to_text(self):
        self.write('breaking_news.html', '')
        self.write('breaking_news.txt', 'plain')
        self.assertEqual(breakingnews.render(self.dir).decode(), 'SERVERALERT:\n<html><body><p>plain</p></body></html>')

    def test_edits_show_without_restart(self):
        self.write('breaking_news.txt', 'first')
        self.assertIn(b'first', breakingnews.render(self.dir))
        self.write('breaking_news.txt', 'second')
        self.assertIn(b'second', breakingnews.render(self.dir))
        (self.dir / 'breaking_news.txt').unlink()
        self.assertEqual(breakingnews.render(self.dir), b'')


class RouteTest(unittest.TestCase):
    """The client's download path, answered from NEWS_DIR and never cached."""

    def test_service_path_serves_the_news(self):
        with tempfile.TemporaryDirectory() as tmp:
            old, core.NEWS_DIR = core.NEWS_DIR, Path(tmp)
            try:
                client = TestClient(core.app)
                url = '/service/wow_forever/public/us/enUS'
                empty = client.get(url)
                self.assertEqual((empty.status_code, empty.content), (200, b''))
                (Path(tmp) / 'breaking_news.txt').write_text('Up', encoding='utf-8')
                res = client.get(url)
                self.assertEqual(res.status_code, 200)
                self.assertEqual(res.content, b'SERVERALERT:\n<html><body><p>Up</p></body></html>')
                self.assertEqual(res.headers['cache-control'], 'no-store')
                self.assertTrue(res.headers['content-type'].startswith('text/html'))
            finally:
                core.NEWS_DIR = old


if __name__ == '__main__':
    unittest.main()

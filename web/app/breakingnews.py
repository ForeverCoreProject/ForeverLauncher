"""The game's Breaking News box (login and character screens).

The client downloads it from https://breaking-news.support.blizzard.com/service/<product>/<branch>/<region>/<locale>.
Pointed at this website, it gets the answer Blizzard's service gives: "SERVERALERT:" and the message as HTML, or an
empty body for no box. Same format as ForeverCore's contrib/support_site/support_server.py.

The message comes from NEWS_DIR (in EKS, the optional ConfigMap forever-breaking-news mounted there):
breaking_news.html is sent as it is and wins over breaking_news.txt, whose paragraphs (split on blank lines) are
escaped and wrapped. Both are read on every request, so changing the news needs no restart. No file, or an empty
one, means no box.

The box is the game's SimpleHTML frame, not a browser: h1 h2 h3 p br a and align= work, colours are |cffRRGGBB…|r,
icons |TInterface\\Icons\\<name>:<size>|t; img, b, font, CSS and scripts do not.
"""
import html
from pathlib import Path

HTML_FILE = 'breaking_news.html'
TEXT_FILE = 'breaking_news.txt'


def _read(path: Path) -> str:
    try:
        return path.read_text(encoding='utf-8-sig').strip()
    except (OSError, UnicodeDecodeError):
        return ''


def render(news_dir: Path) -> bytes:
    """The body to answer the client with: b'' for no box."""
    page = _read(news_dir / HTML_FILE)
    if page:
        if not page.lower().startswith('<html'):
            page = f'<html><body>{page}</body></html>'
        return ('SERVERALERT:\n' + page).encode('utf-8')
    text = _read(news_dir / TEXT_FILE)
    paragraphs = ''.join(
        '<p>%s</p>' % html.escape(p.strip(), quote=False).replace('\n', '<br>')
        for p in text.replace('\r\n', '\n').split('\n\n') if p.strip()
    )
    if not paragraphs:
        return b''
    return f'SERVERALERT:\n<html><body>{paragraphs}</body></html>'.encode('utf-8')

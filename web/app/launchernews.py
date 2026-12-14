"""The news cards of the website's News section and of the launcher's home page (`/api/news`).

They come from launcher_news.json in NEWS_DIR (in EKS the optional ConfigMap forever-breaking-news mounted there,
beside the game's Breaking News files): a list of posts, newest first.

    [
      {"tag": "Server", "title": "Welcome to the realm", "body": "Optional line under the title",
       "url": "https://play.example.com/blog/1", "image": "/static/img/post.png", "date": "2026-12-13",
       "locales": {"fr": {"tag": "Serveur", "title": "Bienvenue sur le royaume"}}}
    ]

`title` is required; `tag`, `body`, `url`, `image` and `date` are optional. `locales` maps a language (fr, en, es, pt)
to the fields that differ in it; the others are the item's own. Links are kept only when they are https://, http://
or a path on this website (/...). Texts are plain text, escaped when drawn.

The file is read on every request, so changing it needs no restart. No file, a file that is not a list of posts, or
one with no post that has a title means the built-in cards (`news1`... in app/i18n.py) on the website, and an empty
`/api/news`, on which the launcher shows its own built-in cards.
"""
import json
import logging
import re
from pathlib import Path

log = logging.getLogger('forever-web')

FILE = 'launcher_news.json'
MAX_ITEMS = 12
FIELDS = {'tag': 60, 'title': 200, 'body': 600, 'url': 500, 'image': 500, 'date': 40}
LINK = re.compile(r'^(https?://[^\s]+|/(?!/)[^\s]*)\Z')


def _post(item, lang: str) -> dict | None:
    if not isinstance(item, dict):
        return None
    merged = dict(item)
    locales = item.get('locales')
    if isinstance(locales, dict) and isinstance(locales.get(lang), dict):
        merged.update(locales[lang])
    post = {}
    for field, limit in FIELDS.items():
        value = merged.get(field)
        post[field] = value.strip()[:limit] if isinstance(value, str) else ''
    for field in ('url', 'image'):
        if post[field] and not LINK.match(post[field]):
            post[field] = ''
    return post if post['title'] else None


def load(news_dir: Path, lang: str) -> list[dict] | None:
    """The posts in `lang`, or None when the file is absent or holds none (the built-in cards are shown then)."""
    path = news_dir / FILE
    try:
        data = json.loads(path.read_text(encoding='utf-8-sig'))
    except FileNotFoundError:
        return None
    except (OSError, UnicodeDecodeError, ValueError) as ex:
        log.warning('%s: %s', path, ex)
        return None
    if not isinstance(data, list):
        log.warning('%s: not a list of posts', path)
        return None
    posts = [p for p in (_post(item, lang) for item in data) if p]
    return posts[:MAX_ITEMS] or None

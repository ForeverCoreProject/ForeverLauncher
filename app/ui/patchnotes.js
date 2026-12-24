// The Patch Notes tab and the home page's featured patch: the release notes of the server core and of the launcher,
// as the website serves them (/api/patchnotes, from their GitHub releases; Rust fetches it). A release's notes are
// Markdown, drawn here with DOM nodes and textContent only - never innerHTML - so notes cannot inject markup.

(() => {
  let notes = [];
  let loadedAt = 0;
  let loading = null;
  let kind = '';         // '' (all), server or launcher
  let query = '';
  const SCENES = ['art/scene-kingdom.svg', 'art/scene-runegate.svg', 'art/scene-winter.svg'];

  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  };

  // ---------------------------------------------------------------------------------------------- markdown
  // Inline: **bold**, *em* / _em_, `code`, [text](https://...), bare https:// links, and version numbers (0.1.42,
  // 1.60.1.71346) set in gold like the other launchers do.
  const INLINE = /(`[^`]+`)|(\*\*[^*]+\*\*|__[^_]+__)|(\*[^*\s][^*]*\*|_[^_\s][^_]*_)|(\[[^\]]+\]\([^)\s]+\))|(https?:\/\/[^\s)]+)|(\bv?\d+\.\d+(?:\.\d+){0,2}\b)/g;

  function safeUrl(url) {
    return /^https?:\/\//i.test(url) ? url : '';
  }

  function link(text, url) {
    const a = el('a', '', text);
    a.href = '#';
    a.addEventListener('click', (ev) => { ev.preventDefault(); if (url) window.__TAURI__.opener.openUrl(url); });
    return a;
  }

  function inline(parent, text) {
    let last = 0;
    for (const m of text.matchAll(INLINE)) {
      if (m.index > last) parent.append(text.slice(last, m.index));
      const [all, code, bold, em, md, bare, ver] = m;
      if (code) parent.append(el('code', '', code.slice(1, -1)));
      else if (bold) inline(parent.appendChild(el('strong')), bold.slice(2, -2));
      else if (em) inline(parent.appendChild(el('em')), em.slice(1, -1));
      else if (md) {
        const [, label, url] = md.match(/^\[([^\]]+)\]\(([^)\s]+)\)$/);
        const safe = safeUrl(url);
        parent.append(safe ? link(label, safe) : label);
      } else if (bare) parent.append(link(bare, bare));
      else if (ver) parent.append(el('span', 'ver', ver));
      else parent.append(all);
      last = m.index + all.length;
    }
    if (last < text.length) parent.append(text.slice(last));
    return parent;
  }

  /// Markdown blocks: # headings, - * + and 1. lists (nested by indent), ``` fences, > quotes, --- rules, paragraphs.
  function markdown(text) {
    const root = el('div', 'md');
    const lines = String(text || '').replace(/\r\n?/g, '\n').split('\n');
    let para = [];
    let lists = [];      // stack of {indent, node}
    const flushPara = () => {
      if (para.length) root.append(inline(el('p'), para.join(' ')));
      para = [];
    };
    const closeLists = () => { lists = []; };
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      if (/^\s*```/.test(line)) {
        flushPara(); closeLists();
        const code = [];
        while (++i < lines.length && !/^\s*```/.test(lines[i])) code.push(lines[i]);
        root.append(el('pre', '', code.join('\n')));
        continue;
      }
      if (!line.trim()) { flushPara(); closeLists(); continue; }
      const h = line.match(/^(#{1,6})\s+(.*)$/);
      if (h) {
        flushPara(); closeLists();
        root.append(inline(el(`h${Math.min(6, h[1].length + 2)}`), h[2].replace(/\s#+\s*$/, '')));
        continue;
      }
      if (/^\s*([-*_])(\s*\1){2,}\s*$/.test(line)) { flushPara(); closeLists(); root.append(el('hr')); continue; }
      const q = line.match(/^\s*>\s?(.*)$/);
      if (q) { flushPara(); closeLists(); root.append(inline(el('blockquote'), q[1])); continue; }
      const li = line.match(/^(\s*)([-*+]|\d+[.)])\s+(.*)$/);
      if (li) {
        flushPara();
        const indent = li[1].replace(/\t/g, '  ').length;
        const ordered = /\d/.test(li[2]);
        while (lists.length && lists[lists.length - 1].indent > indent) lists.pop();
        let top = lists[lists.length - 1];
        if (!top || top.indent < indent) {
          const list = el(ordered ? 'ol' : 'ul');
          if (top) (top.node.lastElementChild || top.node).append(list);
          else root.append(list);
          top = { indent, node: list };
          lists.push(top);
        }
        top.node.append(inline(el('li'), li[3]));
        continue;
      }
      // a line under a list item continues it
      if (lists.length && /^\s+\S/.test(line)) {
        const item = lists[lists.length - 1].node.lastElementChild;
        if (item) { item.append(' '); inline(item, line.trim()); continue; }
      }
      closeLists();
      para.push(line.trim());
    }
    flushPara();
    return root;
  }

  // ---------------------------------------------------------------------------------------------- data
  async function fetchNotes(force) {
    if (!force && notes.length && Date.now() - loadedAt < 5 * 60 * 1000) return notes;
    if (!loading) {
      loading = invoke('patch_notes')
        .then((list) => { notes = Array.isArray(list) ? list : []; loadedAt = Date.now(); })
        .catch((e) => console.debug('patch notes:', e))
        .finally(() => { loading = null; });
    }
    await loading;
    return notes;
  }

  const installed = () => String(state?.version || '');
  const cmp = (a, b) => {
    const pa = String(a).split(/[.-]/).map((n) => parseInt(n, 10) || 0);
    const pb = String(b).split(/[.-]/).map((n) => parseInt(n, 10) || 0);
    for (let i = 0; i < Math.max(pa.length, pb.length); i++) if ((pa[i] || 0) !== (pb[i] || 0)) return (pa[i] || 0) - (pb[i] || 0);
    return 0;
  };
  const fmtDate = (d) => {
    if (!d) return '';
    const date = new Date(`${d}T12:00:00`);
    return Number.isNaN(date.getTime()) ? d : date.toLocaleDateString(lang, { year: 'numeric', month: 'short', day: 'numeric' });
  };
  // A server's notes are its own: a test realm (PTR, LTR) runs release candidates, which ForeverCore publishes as GitHub
  // prereleases, and live runs only final releases. So a test realm shows the core's prereleases and live the others;
  // the launcher's notes are the same everywhere.
  const forRealm = (n) => {
    if (n.kind !== 'server') return true;
    const realm = typeof chosenRealm === 'function' ? chosenRealm() : null;
    return realm && isTest(realm) ? !!n.prerelease : !n.prerelease;
  };
  const kindLabel = (k) => t(k === 'launcher' ? 'patchLauncher' : 'patchServer');
  const noteId = (n, i) => `patch-${i}`;

  // the first words of a note's body, without Markdown marks, for the featured card
  function excerpt(body) {
    const text = String(body || '').split('\n')
      .map((l) => l.replace(/^\s*(#+|[-*+]|\d+[.)]|>)\s*/, '').replace(/[*_`]/g, '').replace(/\[([^\]]+)\]\([^)]*\)/g, '$1').trim())
      // a rule, or GitHub's "Full list of changes" / "Full Changelog" link line, says nothing in a teaser
      .filter((l) => l && !/^[-*_]{3,}$/.test(l) && !/^full (list of changes|changelog)\b/i.test(l));
    return text.join(' · ').slice(0, 220);
  }

  // ---------------------------------------------------------------------------------------------- featured
  function renderFeature() {
    const card = $('feature');
    const mine = notes.filter(forRealm);
    const n = mine.find((x) => x.kind === 'server') || mine[0];
    card.hidden = !n;
    if (!n) return;
    $('feature-art').style.backgroundImage = `url(${SCENES[(n.version.length + n.date.length) % SCENES.length]})`;
    $('feature-tag').textContent = `${t('patchLatest')} · ${kindLabel(n.kind)} · ${fmtDate(n.date)}`;
    $('feature-title').textContent = n.title;
    $('feature-text').textContent = excerpt(n.body);
    card.onclick = () => { showTab('patchnotes'); setTimeout(() => focusNote(notes.indexOf(n)), 0); };
  }

  // ---------------------------------------------------------------------------------------------- tab
  function matches(n) {
    if (!forRealm(n)) return false;
    if (kind && n.kind !== kind) return false;
    if (!query) return true;
    return `${n.title} ${n.version} ${n.body}`.toLowerCase().includes(query);
  }

  function badge(n) {
    if (n.kind !== 'launcher' || !installed()) return null;
    const c = cmp(n.version, installed());
    if (c === 0) return el('span', 'badge ok', t('patchInstalled'));
    if (c > 0) return el('span', 'badge new', t('patchNew'));
    return null;
  }

  function focusNote(i) {
    const node = $(`patch-${i}`);
    if (!node) return;
    node.scrollIntoView({ behavior: 'smooth', block: 'start' });
    document.querySelectorAll('.patch-index button').forEach((b) => b.classList.toggle('on', b.dataset.i === String(i)));
  }

  function empty(text) {
    const box = el('div', 'patch-empty');
    box.append(el('img'), el('p', 'muted', text));
    box.firstChild.src = 'art/card-patchnotes.svg';
    box.firstChild.alt = '';
    return box;
  }

  function render() {
    const list = $('patch-notes');
    const index = $('patch-index');
    if (!state?.settings?.server?.website) {
      index.replaceChildren();
      list.replaceChildren(empty(t('patchNoWebsite')));
      return;
    }
    if (loading && !notes.length) {
      index.replaceChildren();
      list.replaceChildren(empty(t('patchLoading')));
      return;
    }
    if (!notes.some(forRealm)) {
      index.replaceChildren();
      list.replaceChildren(empty(t('patchEmpty')));
      return;
    }
    const shown = notes.map((n, i) => [n, i]).filter(([n]) => matches(n));
    if (!shown.length) {
      index.replaceChildren();
      list.replaceChildren(empty(t('patchNone')));
      return;
    }
    index.replaceChildren(...shown.map(([n, i]) => {
      const b = el('button', `kind-${n.kind}`);
      b.type = 'button';
      b.dataset.i = i;
      b.append(el('strong', '', n.version || n.title), el('span', '', `${kindLabel(n.kind)} · ${fmtDate(n.date)}`));
      b.addEventListener('click', () => focusNote(i));
      return b;
    }));
    list.replaceChildren(...shown.map(([n, i]) => {
      const art = el('article', `patch-note kind-${n.kind}`);
      art.id = noteId(n, i);
      const head = el('header', 'patch-note-head');
      const title = el('div', 'patch-note-title');
      title.append(el('strong', '', n.title), el('span', 'date', fmtDate(n.date)));
      const side = el('div', 'patch-note-side');
      side.append(el('span', `src-pill ${n.kind}`, kindLabel(n.kind)));
      if (n.prerelease) side.append(el('span', 'badge', t('patchPre')));
      const b = badge(n);
      if (b) side.append(b);
      if (safeUrl(n.url)) side.append(link(t('patchOpen'), n.url));
      head.append(title, side);
      art.append(head, n.body.trim() ? markdown(n.body) : el('p', 'muted', t('patchNoText')));
      return art;
    }));
  }

  $('patch-kinds').addEventListener('click', (ev) => {
    const b = ev.target.closest('.subtab');
    if (!b) return;
    kind = b.dataset.kind;
    document.querySelectorAll('#patch-kinds .subtab').forEach((x) => x.classList.toggle('on', x === b));
    render();
  });
  $('patch-search').addEventListener('input', (ev) => { query = ev.target.value.trim().toLowerCase(); render(); });

  /// Loads (or reloads with force) the notes, then draws the tab and the featured card.
  window.loadPatchNotes = async (force = false) => {
    if (force) { notes = []; loadedAt = 0; }
    if (tab === 'patchnotes') render();   // "loading…" while the website answers
    await fetchNotes(force);
    renderFeature();
    if (tab === 'patchnotes') render();
  };
  /// Draws the notes again for the realm now chosen, without asking the website.
  window.redrawPatchNotes = () => {
    renderFeature();
    if (tab === 'patchnotes') render();
  };
  window.patchNotesMarkdown = markdown;   // for tests in a browser console
})();

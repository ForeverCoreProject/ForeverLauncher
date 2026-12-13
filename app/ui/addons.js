// The Addons tab: the server's addon catalog (website /api/addons) beside what is in the game's AddOns folder,
// drawn as a table (My Addons | Browse). Installing, updating and removing happen in Rust
// (src-tauri/src/addons.rs), which checks every download.

(() => {
  let catalog = [];
  let local = { gameFound: false, installed: [], managed: {} };
  let view = 'mine';             // mine (what is installed), discover (cards) or browse (the whole catalog)
  let sort = { key: 'name', dir: 1 };
  let busy = new Set();          // addon ids being installed or removed
  let armed = null;              // id whose Remove was clicked once
  let armTimer = 0;
  let loaded = false;
  let detail = null;             // id of the addon whose page is open
  let detailTab = 'overview';    // overview, gallery (when the addon has screenshots), changelog or versions

  // Versions are written "v1.2.3" whether or not the author's tag already starts with v.
  const bare = (v) => String(v || '').replace(/^v(?=\d)/i, '');
  const ver = (v) => (/^\d/.test(bare(v)) ? 'v' + bare(v) : String(v || ''));

  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  };

  function byFolder() {
    const m = {};
    for (const a of local.installed) m[a.folder.toLowerCase()] = a;
    return m;
  }

  // What a row shows for a catalog entry: available, current, update or linked, and the installed version.
  function status(entry, folders) {
    const here = folders[entry.folders[0].toLowerCase()];
    if (!here) return { kind: 'available' };
    if (here.linked) return { kind: 'linked', version: here.version };
    // An addon from a GitHub repository is versioned by its release tag, which its TOC may not carry (a pack's
    // addons keep their own numbers): what the launcher installed from it is the version to compare.
    const version = (entry.repo && local.managed[entry.id]) || here.version || local.managed[entry.id] || '';
    return { kind: version === entry.version ? 'current' : 'update', version };
  }

  function matches(text, ...fields) {
    if (!text) return true;
    const hay = fields.join(' ').toLowerCase();
    return text.toLowerCase().split(/\s+/).every((w) => hay.includes(w));
  }

  function icon(name, src) {
    const letter = () => el('div', 'addon-icon letter', (name || '?')[0].toUpperCase());
    if (!src) return letter();
    const img = el('img', 'addon-icon');
    img.src = src;
    img.alt = '';
    img.onerror = () => img.replaceWith(letter());
    return img;
  }

  async function act(entry, kind, quiet = false) {
    busy.add(entry.id);
    render();
    try {
      if (kind === 'remove') {
        await invoke('addon_remove', { id: entry.id });
        if (!quiet) toast(t('addonRemoved', { name: entry.name }));
      } else {
        const version = await invoke('addon_install', { id: entry.id });
        if (!quiet) toast(t('addonDone', { name: entry.name, version: ver(version) }));
      }
      return true;
    } catch (e) {
      toast(t('failed', { e }));
      return false;
    } finally {
      busy.delete(entry.id);
      await loadLocal();
      render();
    }
  }

  async function updateAll() {
    const folders = byFolder();
    const todo = catalog.filter((e) => status(e, folders).kind === 'update');
    let done = 0;
    for (const e of todo) if (await act(e, 'install', true)) done++;
    if (todo.length) toast(t('addonUpdatedAll', { n: done }));
  }

  // The Action column: the main button or a status.
  function actionCell(entry, st) {
    const cell = el('div', 'cell action');
    if (busy.has(entry.id)) {
      cell.append(el('span', 'badge', t('addonWorking')));
    } else if (st.kind === 'linked') {
      const b = el('span', 'badge linked', t('addonLinked'));
      b.title = t('addonLinkedHint');
      cell.append(b);
    } else if (st.kind === 'available') {
      const b = el('button', 'act-btn', t('addonInstall'));
      b.type = 'button';
      b.disabled = !local.gameFound;
      b.onclick = () => act(entry, 'install');
      cell.append(b);
    } else if (st.kind === 'update') {
      const b = el('button', 'act-btn update', t('addonUpdateShort'));
      b.type = 'button';
      b.onclick = () => act(entry, 'install');
      cell.append(b);
    } else {
      cell.append(el('span', 'badge ok', t('addonUpToDate')));
    }
    return cell;
  }

  // The last column: remove (two clicks), only for what the launcher may remove.
  function moreCell(entry, st) {
    const cell = el('div', 'cell more');
    if (busy.has(entry.id) || st.kind === 'available' || st.kind === 'linked') return cell;
    const r = el('button', 'row-remove' + (armed === entry.id ? ' armed' : ''), armed === entry.id ? t('addonConfirmRemove') : '');
    r.type = 'button';
    r.title = t('addonRemove');
    r.setAttribute('aria-label', t('addonRemove'));
    if (armed !== entry.id) r.innerHTML = '<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true"><path fill="currentColor" d="M9 3h6l1 2h4v2H4V5h4l1-2zm-3 6h12l-1 12H7L6 9zm4 2v8h2v-8h-2zm4 0v8h-2v-8h2z"/></svg>';
    r.onclick = () => {
      if (armed === entry.id) {
        armed = null;
        act(entry, 'remove');
      } else {
        armed = entry.id;
        clearTimeout(armTimer);
        armTimer = setTimeout(() => { armed = null; render(); }, 4000);
        render();
      }
    };
    cell.append(r);
    return cell;
  }

  // Where an addon comes from: the server's own catalog, an author's GitHub releases, or CurseForge.
  function sourceBadge(source) {
    const key = { github: 'addonSourceCommunity', wowup: 'addonSourceWowUp', curseforge: 'addonSourceCurseForge' }[source];
    if (!key) return null;
    const b = el('span', 'src-badge ' + (source === 'wowup' ? 'github' : source), t(key));
    b.title = t(key + 'Hint');
    return b;
  }

  function nameCell(name, sub, src, source) {
    const cell = el('div', 'cell name');
    const text = el('div', 'name-text');
    const strong = el('strong', '', name);
    const badge = sourceBadge(source);
    if (badge) strong.append(badge);
    text.append(strong);
    if (sub) text.append(el('span', 'sub', sub));
    cell.append(text);
    return [icon(name, src), cell];
  }

  function catalogRow(entry, st) {
    const row = el('div', 'addon-row');
    const sub = st.kind === 'available' ? entry.summary
      : st.version ? t('addonInstalledVersion', { version: ver(st.version) }) : entry.summary;
    row.append(...nameCell(entry.name, sub, entry.icon, entry.source));
    row.append(actionCell(entry, st));
    const latest = el('div', 'cell latest', ver(entry.version));
    if (st.kind === 'update') latest.classList.add('newer');
    row.append(latest);
    row.append(el('div', 'cell author', entry.author || '—'));
    row.append(moreCell(entry, st));
    row.classList.add('clickable');
    row.onclick = (ev) => { if (!ev.target.closest('button')) openDetail(entry.id); };
    return row;
  }

  // An addon in the folder that the catalog doesn't list: shown in My Addons, not managed here.
  function otherRow(a) {
    const row = el('div', 'addon-row other');
    row.append(...nameCell(a.title, a.version ? t('addonInstalledVersion', { version: ver(a.version) }) : a.folder, ''));
    const action = el('div', 'cell action');
    action.append(el('span', 'badge' + (a.linked ? ' linked' : ''), a.linked ? t('addonLinked') : t('addonOther')));
    row.append(action);
    row.append(el('div', 'cell latest', '—'));
    row.append(el('div', 'cell author', a.author || '—'));
    row.append(el('div', 'cell more'));
    if (a.notes) row.title = a.notes;
    return row;
  }

  // Discover: a card per addon, featured first, then by name.
  function discoverCard(entry, st) {
    const card = el('div', 'discover-card' + (entry.featured ? ' featured' : ''));
    const top = el('div', 'discover-top');
    top.append(icon(entry.name, entry.icon));
    const head = el('div', 'name-text');
    const cardName = el('strong', '', entry.name);
    const cardBadge = sourceBadge(entry.source);
    if (cardBadge) cardName.append(cardBadge);
    head.append(cardName);
    head.append(el('span', 'sub', entry.author ? t('addonBy', { name: entry.author }) : ver(entry.version)));
    top.append(head);
    if (entry.featured) top.append(el('span', 'badge featured', t('addonFeatured')));
    card.append(top);
    card.append(el('p', 'discover-summary', entry.summary || entry.description || ''));
    const foot = el('div', 'discover-foot');
    foot.append(el('span', 'muted small', ver(entry.version) + ((entry.tags || []).length ? ' · ' + entry.tags.join(', ') : '')));
    foot.append(actionCell(entry, st));
    card.append(foot);
    card.classList.add('clickable');
    card.onclick = (ev) => { if (!ev.target.closest('button')) openDetail(entry.id); };
    return card;
  }

  function sorted(items) {
    const key = (it) => {
      const v = sort.key === 'name' ? it.name : sort.key === 'latest' ? it.latest : it.author;
      return (v || '').toString().toLowerCase();
    };
    // Addons with an update waiting come first, whatever the column sort; the sort orders each group.
    return items.sort((a, b) => (!!b.outdated - !!a.outdated)
      || key(a).localeCompare(key(b), undefined, { numeric: true }) * sort.dir);
  }

  // Plain text as safe blocks: blank lines split paragraphs, "# " starts a heading, "- " a bullet. Never HTML.
  function textBlocks(text) {
    const out = [];
    let list = null;
    for (const raw of (text || '').replace(/\r/g, '').split('\n')) {
      const line = raw.trim();
      if (!line) { list = null; continue; }
      if (/^#{1,3} /.test(line)) { list = null; out.push(el('h3', '', line.replace(/^#+ /, ''))); continue; }
      if (/^[-*] /.test(line)) {
        if (!list) { list = el('ul'); out.push(list); }
        list.append(el('li', '', line.slice(2)));
        continue;
      }
      list = null;
      const last = out[out.length - 1];
      if (last && last.tagName === 'P' && !raw.startsWith(' ')) last.textContent += ' ' + line;
      else out.push(el('p', '', line));
    }
    return out;
  }

  function sizeText(n) {
    if (!n) return '';
    return n >= 1048576 ? (n / 1048576).toFixed(1) + ' MB' : Math.max(1, Math.round(n / 1024)) + ' KB';
  }

  // ---------------------------------------------------------------------------------------------- gallery
  // An addon's screenshots: thumbnails that open a full-size viewer (previous/next, arrow keys, Esc). Images are
  // only ever <img> elements; one that fails to load just disappears.
  function thumb(shot, onOpen) {
    const b = el('button', 'shot');
    b.type = 'button';
    b.title = shot.title || '';
    const img = el('img');
    img.loading = 'lazy';
    img.alt = shot.title || '';
    img.src = shot.thumb || shot.url;
    img.onerror = () => b.remove();
    b.append(img);
    b.onclick = onOpen;
    return b;
  }

  function viewer(shots, start) {
    let i = start;
    const box = el('div', 'shot-viewer');
    box.tabIndex = -1;
    const img = el('img', 'shot-full');
    const caption = el('div', 'shot-caption');
    const close = el('button', 'shot-close', '✕');
    close.type = 'button';
    close.title = t('close');
    const prev = el('button', 'shot-nav prev', '‹');
    prev.type = 'button';
    prev.title = t('galleryPrev');
    const next = el('button', 'shot-nav next', '›');
    next.type = 'button';
    next.title = t('galleryNext');
    const show = () => {
      img.src = shots[i].url;
      img.alt = shots[i].title || '';
      caption.textContent = [shots[i].title, `${i + 1} / ${shots.length}`].filter(Boolean).join('  ·  ');
      prev.hidden = next.hidden = shots.length < 2;
    };
    const go = (d) => { i = (i + d + shots.length) % shots.length; show(); };
    const done = () => { box.remove(); document.removeEventListener('keydown', keys, true); };
    const keys = (ev) => {
      if (ev.key === 'Escape') { ev.stopPropagation(); done(); }
      else if (ev.key === 'ArrowLeft') go(-1);
      else if (ev.key === 'ArrowRight') go(1);
    };
    prev.onclick = (ev) => { ev.stopPropagation(); go(-1); };
    next.onclick = (ev) => { ev.stopPropagation(); go(1); };
    close.onclick = done;
    box.onclick = (ev) => { if (ev.target === box) done(); };
    img.onerror = () => { caption.textContent = t('galleryLoadFailed'); };
    box.append(img, caption, prev, next, close);
    document.body.append(box);
    document.addEventListener('keydown', keys, true);
    show();
    box.focus();
  }

  function galleryGrid(shots, limit) {
    const grid = el('div', limit ? 'shot-strip' : 'shot-grid');
    shots.slice(0, limit || shots.length).forEach((shot, n) => grid.append(thumb(shot, () => viewer(shots, n))));
    return grid;
  }

  function openDetail(id) {
    detail = id;
    detailTab = 'overview';
    render();
  }

  // A date the website sends as YYYY-MM-DD, written the player's way.
  function dateText(iso) {
    const d = iso && new Date(iso + 'T00:00:00');
    return d && !isNaN(d) ? d.toLocaleDateString(lang, { dateStyle: 'medium' }) : iso || '';
  }

  const countText = (n) => new Intl.NumberFormat(lang, { notation: 'compact', maximumFractionDigits: 1 }).format(n);

  // owner/name of the addon's GitHub repository, from the catalog or its homepage.
  function repoOf(entry) {
    if (entry.repo) return entry.repo;
    const m = /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+?)(?:\.git)?\/?$/.exec(entry.homepage || '');
    return m ? m[1] : '';
  }

  function sourceName(entry) {
    if (entry.source === 'curseforge') return 'CurseForge';
    if (entry.source === 'github' || entry.source === 'wowup') return 'GitHub';
    return t('addonSourceServer');
  }

  // A titled box in the page's side column.
  function sideBox(title, ...children) {
    const box = el('section', 'side-box');
    box.append(el('h4', '', title), ...children);
    return box;
  }

  function linkButton(label, url) {
    const b = el('button', 'side-link', label);
    b.type = 'button';
    b.title = url;
    b.onclick = () => openLink(url);
    return b;
  }

  // The side column, as on a CurseForge project page: About, Categories, Author, Links.
  function sidebar(entry, st) {
    const side = el('aside', 'detail-side');
    const facts = el('dl', 'side-facts');
    const fact = (label, value) => { if (value) facts.append(el('dt', '', label), el('dd', '', value)); };
    fact(t('colLatest'), ver(entry.version));
    if (st.version) fact(t('addonInstalled'), ver(st.version));
    fact(t('addonUpdated'), dateText(entry.updated));
    fact(t('addonSize'), sizeText(entry.size));
    if (entry.downloads) fact(t('addonDownloads'), countText(entry.downloads));
    fact(t('addonSource'), sourceName(entry));
    fact(t('addonFolders'), (entry.folders || []).join(', '));
    side.append(sideBox(t('addonAbout'), facts));

    if ((entry.tags || []).length) {
      const tags = el('div', 'detail-tags');
      for (const tag of entry.tags) tags.append(el('span', 'tag', tag));
      side.append(sideBox(t('addonCategories'), tags));
    }

    if (entry.author) {
      const who = el('div', 'side-author');
      who.append(el('div', 'addon-icon letter', entry.author[0].toUpperCase()), el('span', '', entry.author));
      side.append(sideBox(t('addonAuthor'), who));
    }

    const links = [];
    const repo = repoOf(entry);
    if (entry.homepage) links.push(linkButton(repo ? t('addonOnGitHub') : t('addonPage'), entry.homepage));
    if (repo) {
      links.push(linkButton(t('addonReleases'), `https://github.com/${repo}/releases`));
      links.push(linkButton(t('addonIssues'), `https://github.com/${repo}/issues`));
    }
    if (links.length) side.append(sideBox(t('addonLinks'), ...links));
    return side;
  }

  // The addon's page, laid out like a CurseForge project: header (icon, name, author, stats, action), tabs, then
  // the tab's content beside a side column of facts, categories, author and links.
  function renderDetail(folders) {
    const entry = catalog.find((e) => e.id === detail);
    const box = $('addon-detail');
    if (!entry) { detail = null; return false; }
    const st = status(entry, folders);
    const back = el('button', 'detail-back', '← ' + t('addonBack'));
    back.type = 'button';
    back.onclick = () => { detail = null; render(); };

    const head = el('div', 'detail-head');
    const top = el('div', 'detail-top');
    top.append(icon(entry.name, entry.icon));
    const title = el('div', 'name-text');
    const detailName = el('strong', 'detail-name', entry.name);
    const detailBadge = sourceBadge(entry.source);
    if (detailBadge) detailName.append(detailBadge);
    title.append(detailName);
    if (entry.author) title.append(el('span', 'sub', t('addonBy', { name: entry.author })));
    const stats = el('div', 'detail-stats');
    if (entry.downloads) stats.append(el('span', '', t('addonDownloadsCount', { n: countText(entry.downloads) })));
    if (entry.updated) stats.append(el('span', '', t('addonUpdatedOn', { date: dateText(entry.updated) })));
    if (entry.version) stats.append(el('span', '', ver(entry.version)));
    if (stats.childNodes.length) title.append(stats);
    top.append(title);
    const actions = el('div', 'detail-actions');
    const remove = moreCell(entry, st);
    remove.querySelector('.row-remove')?.classList.add('visible');
    actions.append(remove, actionCell(entry, st));
    top.append(actions);
    head.append(top);
    if (entry.summary && entry.summary !== entry.description) head.append(el('p', 'detail-summary', entry.summary));

    const tabs = el('nav', 'subtabs detail-tabs');
    const shots = entry.screenshots || [];
    if (detailTab === 'gallery' && !shots.length) detailTab = 'overview';
    const tabList = [['overview', t('addonOverview')]];
    if (shots.length) tabList.push(['gallery', t('addonGallery') + ` (${shots.length})`]);
    tabList.push(['changelog', t('addonChangelog')], ['versions', t('addonVersions')]);
    for (const [key, label] of tabList) {
      const b = el('button', 'subtab' + (detailTab === key ? ' on' : ''), label);
      b.type = 'button';
      b.onclick = () => { detailTab = key; render(); };
      tabs.append(b);
    }
    const body = el('div', 'detail-body');
    if (detailTab === 'overview') {
      const blocks = textBlocks(entry.description || entry.summary);
      body.append(...(blocks.length ? blocks : [el('p', 'muted', t('addonNoDescription'))]));
      if (shots.length) {
        const heading = el('div', 'detail-section-head');
        heading.append(el('h3', '', t('addonScreenshots')));
        if (shots.length > 3) {
          const all = el('button', 'side-link inline', t('addonSeeAll', { n: shots.length }));
          all.type = 'button';
          all.onclick = () => { detailTab = 'gallery'; render(); };
          heading.append(all);
        }
        body.append(heading, galleryGrid(shots, 3));
      }
    } else if (detailTab === 'gallery') {
      body.append(galleryGrid(shots));
    } else if (detailTab === 'changelog') {
      const blocks = textBlocks(entry.changelog);
      body.append(...(blocks.length ? blocks : [el('p', 'muted', t('addonNoChangelog'))]));
    } else {
      const table = el('div', 'versions');
      const row = (a, b, c) => { const r = el('div', 'version-row'); r.append(el('span', '', a), el('span', '', b), el('span', '', c)); return r; };
      table.append(row(t('addonVersion'), t('addonUpdated'), t('addonSize')));
      table.lastChild.classList.add('head');
      table.append(row(ver(entry.version), dateText(entry.updated) || '—', sizeText(entry.size) || '—'));
      if (st.version && st.version !== entry.version) table.append(row(ver(st.version) + '  (' + t('addonYours') + ')', '—', '—'));
      body.append(table);
    }
    const layout = el('div', 'detail-layout');
    layout.append(body, sidebar(entry, st));
    box.replaceChildren(back, head, tabs, layout);
    return true;
  }

  function render() {
    const folders0 = byFolder();
    const showDetail = detail !== null && renderDetail(folders0);
    $('addon-detail').hidden = !showDetail;
    $('addon-toolbar').hidden = showDetail;
    $('addon-table').hidden = showDetail;
    $('addon-note').hidden = showDetail;
    if (showDetail) {
      for (const b of document.querySelectorAll('#addon-tabs .subtab')) b.classList.toggle('on', b.dataset.view === view);
      return;
    }
    const folders = byFolder();
    const q = $('addon-search').value.trim();
    const listed = new Set();
    const items = [];
    for (const entry of catalog) {
      for (const f of entry.folders) listed.add(f.toLowerCase());
      const st = status(entry, folders);
      if (view === 'mine' && st.kind === 'available') continue;
      if (!matches(q, entry.name, entry.author, entry.summary, (entry.tags || []).join(' '))) continue;
      items.push({ name: entry.name, latest: entry.version, author: entry.author, outdated: st.kind === 'update', row: () => catalogRow(entry, st) });
    }
    if (view === 'mine') {
      for (const a of local.installed) {
        if (listed.has(a.folder.toLowerCase()) || !matches(q, a.title, a.author, a.notes, a.folder)) continue;
        items.push({ name: a.title, latest: '', author: a.author, row: () => otherRow(a) });
      }
    }
    const discover = view === 'discover';
    $('addon-header').hidden = discover;
    $('addon-list').classList.toggle('grid', discover);
    if (discover) {
      const cards = catalog
        .filter((e) => matches(q, e.name, e.author, e.summary, (e.tags || []).join(' ')))
        .sort((a, b) => (b.featured - a.featured) || a.name.localeCompare(b.name))
        .map((e) => discoverCard(e, status(e, folders)));
      if (!cards.length) cards.push(el('p', 'muted addon-empty', t('addonEmpty')));
      $('addon-list').replaceChildren(...cards);
    }
    const rows = discover ? null : sorted(items).map((it) => it.row());
    if (discover) return finish(folders);
    if (!rows.length) rows.push(el('p', 'muted addon-empty', t(view === 'mine' ? 'addonNoneInstalled' : 'addonEmpty')));
    $('addon-list').replaceChildren(...rows);
    finish(folders);
  }

  // The header arrows, the tabs and Update all, after either kind of list.
  function finish(folders) {
    for (const h of document.querySelectorAll('#addon-header .sortable')) {
      const on = h.dataset.sort === sort.key;
      h.classList.toggle('on', on);
      h.querySelector('i').textContent = on ? (sort.dir > 0 ? '▲' : '▼') : '';
    }
    for (const b of document.querySelectorAll('#addon-tabs .subtab')) b.classList.toggle('on', b.dataset.view === view);
    const updates = catalog.filter((e) => status(e, folders).kind === 'update').length;
    $('addon-update-count').textContent = updates;
    $('addon-update-count').hidden = !updates;
    $('addon-update-all').disabled = !updates || busy.size > 0;
  }

  async function loadLocal() {
    try {
      local = await invoke('addons_installed');
    } catch (e) {
      console.debug('addons_installed:', e);
    }
  }

  async function load(force = false) {
    if (loaded && !force) return render();
    loaded = true;
    const note = $('addon-note');
    note.textContent = t('addonLoading');
    await loadLocal();
    const website = state && state.settings.server.website;
    if (!website) {
      catalog = [];
      note.textContent = t('addonNoWebsite');
    } else {
      try {
        catalog = await invoke('addons_catalog');
        note.textContent = local.gameFound ? t('addonFrom', { site: website }) : t('addonNoGame');
      } catch (e) {
        catalog = [];
        note.textContent = t('addonNoCatalog', { e });
      }
    }
    // Nothing installed yet: start on Browse so the list isn't empty.
    if (view === 'mine' && !catalog.some((e) => status(e, byFolder()).kind !== 'available') && catalog.length) view = 'discover';
    render();
  }

  $('addon-search').addEventListener('input', render);
  $('addon-refresh').addEventListener('click', () => load(true));
  $('addon-update-all').addEventListener('click', updateAll);
  document.querySelectorAll('#addon-tabs .subtab').forEach((b) => b.addEventListener('click', () => { view = b.dataset.view; detail = null; render(); }));
  document.querySelectorAll('#addon-header .sortable').forEach((h) => h.addEventListener('click', () => {
    sort = sort.key === h.dataset.sort ? { key: sort.key, dir: -sort.dir } : { key: h.dataset.sort, dir: 1 };
    render();
  }));
  window.loadAddons = load;
})();

import { h, setChildren, api, send, fmtDate, fmtShort, relTime, facets, icon, pill } from './lib.js';
import { rulesView } from './rules.js';
import { llmView } from './llm.js';
import { accountsView } from './accounts.js';

const view = document.getElementById('view');
const detail = document.getElementById('detail');

/* ---------- libellés et couleurs ---------- */

const STATUS = {
  applied: ['green', 'Appliqué'], simulated: ['gray', 'Simulé'], suggested: ['purple', 'Suggéré'], pending: ['amber', 'En attente'],
  failed: ['red', 'Échec'], not_required: ['gray', 'Sans action'], skipped: ['gray', 'Ignoré'], undone: ['pink', 'Annulé'],
};
const DECISION = { none: ['gray', 'Aucune'], move: ['blue', 'Déplacer'], review: ['amber', 'À vérifier'] };
const SOURCE = { rule: ['teal', 'Règle'], rules: ['gray', 'Règles'], llm: ['purple', 'LLM'], undo: ['pink', 'Annulation'] };
const LEVEL = { INFO: ['gray', 'INFO'], WARN: ['amber', 'WARN'], ERROR: ['red', 'ERROR'] };
const KINDS = { status: STATUS, decision: DECISION, source: SOURCE, level: LEVEL };

const label = (kind, v) => (v || '').split(',').map((x) => KINDS[kind]?.[x]?.[1] ?? x).join(' + ');
const badge = (kind, v, opts) => {
  const [color, text] = KINDS[kind]?.[v] ?? ['gray', v || '—'];
  return pill(color, text, opts);
};
const muted = (t, attrs = {}) => h('span', { class: 'sub', ...attrs }, t);
const pct = (c) => (c == null ? '' : `${Math.round(c * 100)} %`);
const plural = (n, one, many) => `${n} ${n > 1 ? many : one}`;

/* ---------- paramètres d'API ---------- */

const DAY = /^\d{4}-\d{2}-\d{2}$/;

// Les dates saisies sont des jours locaux ; l'API attend des instants.
function apiParams(p) {
  const out = new URLSearchParams();
  for (const [k, v] of p) {
    if (v === '') continue;
    if ((k === 'since' || k === 'until') && DAY.test(v)) {
      const d = new Date(`${v}T${k === 'since' ? '00:00:00' : '23:59:59'}`);
      out.set(k, d.toISOString().replace(/\.\d+Z$/, 'Z'));
    } else out.append(k, v);
  }
  return out;
}

/* ---------- routage par fragment : l'URL conserve filtres et pagination ---------- */

function route() {
  const raw = location.hash.slice(1) || '/decisions';
  const i = raw.indexOf('?');
  return { path: i < 0 ? raw : raw.slice(0, i), params: new URLSearchParams(i < 0 ? '' : raw.slice(i + 1)) };
}

function go(path, params) {
  const qs = params.toString();
  location.hash = `#${path}${qs ? `?${qs}` : ''}`;
}

const without = (params, ...keys) => {
  const p = new URLSearchParams(params);
  for (const k of keys) p.delete(k);
  p.delete('page');
  return p;
};

/* ---------- barre d'outils : vues, filtres, recherche, pastilles de filtres actifs ---------- */

const LAYOUT_KEYS = ['page', 'size', 'sort', 'dir'];

function field(f, params) {
  const current = params.get(f.name) || '';
  let control;
  if (f.type === 'select') {
    const values = [...(f.options ?? [])];
    if (current && !values.includes(current)) values.unshift(current);
    control = h('select', { name: f.name }, h('option', { value: '' }, 'Tous'),
      values.map((v) => h('option', { value: v }, f.kind ? label(f.kind, v) : v)));
    control.value = current;
  } else {
    control = h('input', { ...(f.attrs ?? {}), type: f.type, name: f.name, value: current });
  }
  return h('label', { class: 'fld' }, h('span', {}, f.label), control);
}

function filterBar({ path, params, fields, presets, placeholder, exportHref }) {
  const active = fields.filter((f) => params.get(f.name));
  const q = params.get('q') || '';
  const same = (preset) => {
    const keys = new Set([...Object.keys(preset.params), ...[...params.keys()].filter((k) => !LAYOUT_KEYS.includes(k))]);
    return [...keys].every((k) => (params.get(k) || '') === (preset.params[k] || ''));
  };

  const wrap = h('div', { class: 'filter-wrap' });
  const search = h('input', { type: 'search', name: 'q', value: q, maxlength: 200, placeholder, 'aria-label': 'Rechercher' });
  const form = h('form', { class: 'toolbar', onsubmit: (e) => {
    e.preventDefault();
    const p = new URLSearchParams();
    for (const [k, v] of new FormData(form)) if (String(v).trim() !== '') p.set(k, String(v).trim());
    for (const k of ['sort', 'dir', 'size']) if (params.get(k)) p.set(k, params.get(k));
    go(path, p);
  } },
  wrap,
  h('div', { class: 'search' }, icon('search', 14), search),
  h('span', { class: 'spacer' }),
  exportHref && h('a', { class: 'button', href: exportHref, download: '', title: 'Exporter le résultat filtré' }, icon('download', 14), 'CSV'));

  const trigger = h('button', { type: 'button', class: active.length ? 'on' : '', 'aria-haspopup': 'dialog',
    onclick: () => wrap.classList.toggle('open') }, icon('filter', 14), 'Filtrer', active.length > 0 && h('span', { class: 'count' }, active.length));
  const pop = h('div', { class: 'popover', role: 'dialog', 'aria-label': 'Filtres' },
    h('div', { class: 'pop-grid' }, fields.map((f) => field(f, params))),
    h('div', { class: 'pop-foot' },
      h('button', { type: 'button', onclick: () => go(path, new URLSearchParams([...params].filter(([k]) => LAYOUT_KEYS.includes(k) && k !== 'page'))) }, 'Réinitialiser'),
      h('button', { type: 'submit', class: 'primary' }, 'Appliquer')));
  setChildren(wrap, trigger, pop);

  const chips = [
    ...active.map((f) => h('span', { class: 'fchip' }, h('b', {}, f.label), ' ', f.kind ? label(f.kind, params.get(f.name)) : params.get(f.name),
      h('button', { type: 'button', title: 'Retirer ce filtre', 'aria-label': `Retirer le filtre ${f.label}`, onclick: () => go(path, without(params, f.name)) }, icon('x', 11)))),
    q && h('span', { class: 'fchip' }, h('b', {}, 'Recherche'), ` ${q}`,
      h('button', { type: 'button', title: 'Retirer', 'aria-label': 'Retirer la recherche', onclick: () => go(path, without(params, 'q')) }, icon('x', 11))),
  ].filter(Boolean);

  return [
    h('div', { class: 'tabs', role: 'tablist' }, presets.map((p) => h('button', { type: 'button', role: 'tab', class: same(p) ? 'on' : '',
      'aria-selected': same(p), onclick: () => go(path, new URLSearchParams(p.params)) }, p.label))),
    form,
    chips.length > 0 && h('div', { class: 'chips-row' }, chips),
  ];
}

// Ferme la fenêtre de filtres au clic extérieur ou sur Échap.
document.addEventListener('mousedown', (e) => {
  for (const w of document.querySelectorAll('.filter-wrap.open')) if (!w.contains(e.target)) w.classList.remove('open');
});
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') for (const w of document.querySelectorAll('.filter-wrap.open')) w.classList.remove('open');
});

/* ---------- tableau, tri, pagination ---------- */

function sortTh(col, text, ico, params, path, fallbackSort) {
  if (!col) return h('th', { class: text === '#' ? 'c-num' : '' }, text);
  const sorted = (params.get('sort') || fallbackSort) === col;
  const desc = (params.get('dir') || 'desc') === 'desc';
  const click = () => {
    const p = new URLSearchParams(params);
    p.set('sort', col);
    p.set('dir', sorted && desc ? 'asc' : 'desc');
    p.set('page', 1);
    go(path, p);
  };
  return h('th', { class: `sortable${sorted ? ' sorted' : ''}`, onclick: click, title: 'Trier', 'aria-sort': sorted ? (desc ? 'descending' : 'ascending') : 'none' },
    ico && icon(ico, 13), text, sorted && icon(desc ? 'sortDown' : 'sortUp', 13));
}

function pager(data, params, path) {
  const goto = (page) => { const p = new URLSearchParams(params); p.set('page', page); go(path, p); };
  const first = (data.page - 1) * data.size + 1;
  const last = Math.min(data.total, data.page * data.size);
  const sizes = ['25', '50', '100', '200'];
  const cur = String(data.size);
  if (!sizes.includes(cur)) sizes.push(cur);
  const size = h('select', { 'aria-label': 'Lignes par page', onchange: (e) => { const p = new URLSearchParams(params); p.set('size', e.target.value); p.set('page', 1); go(path, p); } },
    sizes.map((v) => h('option', { value: v }, `${v} / page`)));
  size.value = cur;
  const nav = (ico, title, disabled, page) => h('button', { class: 'icon', title, 'aria-label': title, disabled, onclick: () => goto(page) }, icon(ico, 14));
  return h('footer', { class: 'pager' },
    h('span', { class: 'info' }, data.total ? `${first}–${last} sur ${data.total}` : 'Aucun résultat'),
    size,
    nav('chevsL', 'Première page', data.page <= 1, 1),
    nav('chevL', 'Page précédente', data.page <= 1, data.page - 1),
    h('span', { class: 'page-of' }, `${data.page} / ${data.pages}`),
    nav('chevR', 'Page suivante', data.page >= data.pages, data.page + 1),
    nav('chevsR', 'Dernière page', data.page >= data.pages, data.pages));
}

const pageHead = (title, count, ...actions) => h('div', { class: 'page-head' }, h('h1', {}, title),
  count != null && h('span', { class: 'count-badge' }, count), h('span', { class: 'spacer' }), ...actions);

/* ---------- vue Décisions ---------- */

const DECISION_PRESETS = [
  { label: 'Tout', params: {} },
  { label: 'À traiter', params: { status: 'failed,pending' } },
  { label: 'Suggestions du LLM', params: { status: 'suggested' } },
  { label: 'Déplacés', params: { status: 'applied' } },
  { label: 'Sans règle', params: { decision: 'none' } },
  { label: 'Décidés par le LLM', params: { source: 'llm' } },
];

async function decisionsView(params, token) {
  const [f, data] = await Promise.all([facets().catch(() => ({})), api('/api/decisions', apiParams(params))]);
  const path = '/decisions';
  const exportParams = apiParams(params);
  for (const k of ['page', 'size']) exportParams.delete(k);

  const fields = [
    { name: 'account', label: 'Compte', type: 'select', options: f.accounts },
    { name: 'mailbox', label: 'Boîte', type: 'select', options: f.mailboxes },
    { name: 'decision', label: 'Décision', type: 'select', options: f.decisions, kind: 'decision' },
    { name: 'source', label: 'Origine', type: 'select', options: f.sources, kind: 'source' },
    { name: 'status', label: 'Statut', type: 'select', options: f.statuses, kind: 'status' },
    { name: 'rule', label: 'Règle', type: 'select', options: f.rules },
    { name: 'folder', label: 'Dossier', type: 'select', options: f.folders },
    { name: 'min_conf', label: 'Confiance min.', type: 'number', attrs: { min: 0, max: 1, step: 0.05, placeholder: '0 – 1' } },
    { name: 'since', label: 'Du', type: 'date' },
    { name: 'until', label: 'Au', type: 'date' },
  ];

  const offset = (data.page - 1) * data.size;
  const head = h('tr', {},
    sortTh(null, '#', null, params, path),
    sortTh('processed_at', 'Traité le', 'clock', params, path, 'processed_at'),
    sortTh('account', 'Compte', 'user', params, path, 'processed_at'),
    sortTh('from', 'Expéditeur', 'mail', params, path, 'processed_at'),
    sortTh('subject', 'Sujet', 'text', params, path, 'processed_at'),
    sortTh('decision', 'Décision', 'route', params, path, 'processed_at'),
    sortTh('rule', 'Origine', 'tag', params, path, 'processed_at'),
    sortTh('status', 'Statut', 'check', params, path, 'processed_at'));

  const rows = data.items.map((d, i) => h('tr', { class: 'clickable', tabindex: 0, onclick: () => openDetail(d.id),
    onkeydown: (e) => { if (e.key === 'Enter') openDetail(d.id); } },
  h('td', { class: 'c-num' }, offset + i + 1),
  h('td', { title: fmtDate(d.processed_at) }, fmtShort(d.processed_at)),
  h('td', { title: `${d.account} / ${d.mailbox} (UID ${d.uid})` }, d.account),
  h('td', { title: [d.from, d.to && `à ${d.to}`].filter(Boolean).join('\n') }, d.from || muted('—')),
  h('td', { title: [d.subject, d.reason && `Raison : ${d.reason}`].filter(Boolean).join('\n') }, d.subject || muted('—')),
  h('td', {}, badge('decision', d.decision), d.folder && h('span', { class: 'folder', title: d.folder }, icon('folder', 12), d.folder)),
  h('td', { title: d.advisories.length ? `Règles indicatives : ${d.advisories.join(', ')}` : undefined }, badge('source', d.source),
    d.rule && h('span', { class: 'mono' }, d.rule.replace(/^llm:/, '')), d.confidence != null && muted(pct(d.confidence)),
    d.advisories.length > 0 && muted(`+${d.advisories.length}`)),
  h('td', { title: d.status === 'failed' ? d.action_message : undefined }, badge('status', d.status, { dot: true }))));

  show(token,
    pageHead('Décisions', data.total),
    ...filterBar({ path, params, fields, presets: DECISION_PRESETS, placeholder: 'Rechercher un sujet, un expéditeur, un Message-ID…', exportHref: `/api/decisions.csv?${exportParams}` }),
    data.items.length
      ? h('div', { class: 'table-wrap' }, h('table', { class: 'grid-table decisions' }, h('thead', {}, head), h('tbody', {}, rows)))
      : h('div', { class: 'empty' }, icon('mailbox', 28), h('div', {}, 'Aucune décision ne correspond à ces filtres.')),
    pager(data, params, path));
}

/* ---------- fiche détaillée (panneau latéral) ---------- */

function rows(pairs) {
  return h('dl', { class: 'dl' }, pairs.filter(([, v]) => v !== '' && v != null && v !== false)
    .map(([k, v]) => [h('dt', {}, k), h('dd', {}, v)]));
}

const closeBtn = () => h('button', { class: 'icon close', title: 'Fermer', 'aria-label': 'Fermer', onclick: () => detail.close() }, icon('x', 15));

async function openDetail(id) {
  setChildren(detail, closeBtn(), h('p', { class: 'sub' }, 'Chargement…'));
  if (!detail.open) detail.showModal();
  try {
    const { decision: d, logs, llm, history, undone_at: undone } = await api(`/api/decisions/${id}`);
    setChildren(detail,
      closeBtn(),
      h('h2', {}, d.subject || '(sujet non enregistré)'),
      h('div', { class: 'pills' }, badge('status', d.status, { dot: true }), badge('decision', d.decision), badge('source', d.source),
        d.rule && h('span', { class: 'mono' }, d.rule)),
      rows([
        ['Expéditeur', d.from], ['Destinataire', d.to], ['Date du message', d.date],
        ['Compte', `${d.account} / ${d.mailbox} (UID ${d.uid})`],
        ['Message-ID', h('span', { class: 'mono' }, d.message_id)],
        ['Dossier cible', d.folder], ['Confiance', pct(d.confidence)], ['Raison', d.reason],
        ['Règles indicatives', d.advisories.join(', ')], ['Résultat de l’action', d.action_message],
        ['Annulé le', undone ? fmtDate(undone) : ''],
        ['Traité le', fmtDate(d.processed_at)], ['Version des règles', h('span', { class: 'mono' }, d.rules_version)],
      ]),
      llm.length > 0 && [h('h3', {}, 'Classification LLM'), h('table', { class: 'simple' }, h('thead', {}, h('tr', {},
        ['Modèle', 'Catégorie', 'Confiance', 'Raison', 'Jetons', 'Date'].map((t) => h('th', {}, t)))),
      h('tbody', {}, llm.map((e) => h('tr', {}, h('td', {}, e.model), h('td', {}, e.category || '(aucune)'),
        h('td', {}, pct(e.confidence)), h('td', {}, e.reason), h('td', {}, `${e.tokens_in} / ${e.tokens_out}`),
        h('td', { class: 'nowrap' }, fmtShort(e.created_at))))))],
      h('h3', {}, `Journal du message (${logs.length})`),
      logs.length ? h('table', { class: 'simple' }, h('tbody', {}, logs.map((l) => h('tr', {},
        h('td', { class: 'nowrap' }, fmtShort(l.created_at)), h('td', {}, badge('level', l.level)),
        h('td', {}, l.event), h('td', { class: 'wrap' }, l.details))))) : h('p', { class: 'sub' }, 'Aucune entrée.'),
      history.length > 0 && [h('h3', {}, 'Autres traitements du même message'), h('table', { class: 'simple' }, h('tbody', {},
        history.map((x) => h('tr', { class: 'clickable', onclick: () => openDetail(x.id) },
          h('td', { class: 'nowrap' }, fmtShort(x.processed_at)), h('td', {}, x.mailbox), h('td', {}, badge('decision', x.decision)),
          h('td', {}, badge('status', x.status)), h('td', {}, x.rule)))))]);
  } catch (e) {
    setChildren(detail, closeBtn(), h('div', { class: 'error' }, e.message));
  }
}

/* ---------- vue Journal ---------- */

const LOG_PRESETS = [
  { label: 'Tout', params: {} },
  { label: 'Erreurs', params: { level: 'ERROR' } },
  { label: 'Avertissements et erreurs', params: { level: 'WARN,ERROR' } },
];

async function logsView(params, token) {
  const [f, data] = await Promise.all([facets().catch(() => ({})), api('/api/logs', apiParams(params))]);
  const path = '/logs';
  const fields = [
    { name: 'level', label: 'Niveau', type: 'select', options: f.levels, kind: 'level' },
    { name: 'event', label: 'Événement', type: 'select', options: f.events },
    { name: 'account', label: 'Compte', type: 'select', options: f.accounts },
    { name: 'uid', label: 'UID', type: 'number', attrs: { min: 0 } },
    { name: 'since', label: 'Du', type: 'date' },
    { name: 'until', label: 'Au', type: 'date' },
  ];
  const offset = (data.page - 1) * data.size;
  const head = h('tr', {}, sortTh(null, '#', null, params, path),
    sortTh('created_at', 'Date', 'clock', params, path, 'created_at'),
    h('th', {}, 'Niveau'), h('th', {}, 'Compte'), h('th', {}, 'UID'), h('th', {}, 'Événement'), h('th', {}, 'Détails'));
  const body = data.items.map((l, i) => h('tr', {},
    h('td', { class: 'c-num' }, offset + i + 1),
    h('td', { title: fmtDate(l.created_at) }, fmtShort(l.created_at)), h('td', {}, badge('level', l.level, { dot: true })),
    h('td', { title: l.mailbox }, l.account), h('td', { class: 'mono' }, l.uid ?? ''), h('td', { class: 'mono' }, l.event),
    h('td', { title: l.details }, l.details)));

  show(token,
    pageHead('Journal', data.total),
    ...filterBar({ path, params, fields, presets: LOG_PRESETS, placeholder: 'Rechercher dans les détails…' }),
    data.items.length
      ? h('div', { class: 'table-wrap' }, h('table', { class: 'grid-table logs' }, h('thead', {}, head), h('tbody', {}, body)))
      : h('div', { class: 'empty' }, icon('scroll', 28), h('div', {}, 'Aucune entrée.')),
    pager(data, params, path));
}

/* ---------- vue Synthèse ---------- */

const STATUS_COLOR = { applied: 'green', failed: 'red', pending: 'amber', suggested: 'purple', undone: 'pink', ERROR: 'red', WARN: 'amber', llm: 'purple', rule: 'teal' };

function barList(items, hrefFor) {
  const max = Math.max(1, ...items.map((i) => i.count));
  if (!items.length) return h('div', { class: 'sub' }, 'Aucune donnée.');
  return h('ul', { class: 'bars' }, items.map((i) => {
    const fill = h('div', { class: `fill c-${STATUS_COLOR[i.key] ?? 'blue'}` });
    fill.style.width = `${(i.count / max) * 100}%`;
    const key = h('span', { class: 'key', title: i.key }, i.key || '—');
    return h('li', {}, hrefFor ? h('a', { href: hrefFor(i.key) }, key) : key, h('div', { class: 'track' }, fill), h('span', { class: 'n' }, i.count));
  }));
}

function dayChart(days) {
  if (!days.length) return h('div', { class: 'sub' }, 'Pas d’activité sur la période.');
  const max = Math.max(1, ...days.map((d) => d.total));
  const cols = days.map((d) => {
    const col = h('div', { class: 'col', title: `${d.day} : ${d.total} message(s), ${d.applied} déplacé(s), ${d.failed} en échec` });
    const fail = h('div', { class: 'bar failed' });
    fail.style.height = `${(d.failed / max) * 100}%`;
    const rest = h('div', { class: 'bar' });
    rest.style.height = `${((d.total - d.failed) / max) * 100}%`;
    col.append(fail, rest);
    return col;
  });
  return [h('div', { class: 'days' }, cols), h('div', { class: 'legend' }, `${days[0].day} → ${days[days.length - 1].day} · en rouge : actions en échec`)];
}

async function summaryView(params, token) {
  const days = params.get('days') || '30';
  const s = await api('/api/summary', new URLSearchParams({ days }));
  const count = (list, key) => list.find((c) => c.key === key)?.count ?? 0;
  const failed = count(s.statuses, 'failed');
  const toReview = count(s.statuses, 'suggested');
  const pending = count(s.statuses, 'pending');
  const link = (q) => `#/decisions?${q}`;
  const stat = (n, text, color, href) => h(href ? 'a' : 'div', { class: `stat${n && color ? ` c-${color}` : ''}`, href },
    h('div', { class: 'n' }, n), h('div', { class: 'l' }, text));

  const period = h('select', { 'aria-label': 'Période', onchange: (e) => go('/summary', new URLSearchParams({ days: e.target.value })) },
    [['7', '7 jours'], ['30', '30 jours'], ['90', '90 jours'], ['365', '12 mois']].map(([v, t]) => h('option', { value: v }, t)));
  period.value = days;

  const run = s.last_run;
  const runText = run ? `Dernier cycle ${relTime(run.at)} — ${plural(run.ok, 'compte réussi', 'comptes réussis')}, ${run.failed} en échec, ${run.paused} en pause` : 'Dernier cycle : inconnu';

  const box = (title, ...content) => h('section', { class: 'box' }, h('h3', {}, title), ...content);

  show(token,
    pageHead('Synthèse', null, h('span', { class: 'sub' }, runText), period),
    h('div', { class: 'stats' },
      stat(s.total, 'décisions'),
      stat(count(s.statuses, 'applied'), 'messages déplacés', 'green', link('status=applied')),
      stat(failed, 'actions en échec', 'red', link('status=failed')),
      stat(pending, 'actions en attente', 'amber', link('status=pending')),
      stat(toReview, 'suggestions LLM à relire', 'purple', link('status=suggested')),
      stat(count(s.decisions, 'none'), 'sans classement', null, link('decision=none'))),
    box('Activité par jour (UTC)', dayChart(s.days)),
    h('div', { class: 'columns' },
      box('Statuts', barList(s.statuses, (k) => link(`status=${encodeURIComponent(k)}`))),
      box('Décisions', barList(s.decisions, (k) => link(`decision=${encodeURIComponent(k)}`))),
      box('Origines', barList(s.sources, (k) => link(`source=${encodeURIComponent(k)}`))),
      box('Règles les plus actives', barList(s.rules, (k) => link(`rule=${encodeURIComponent(k)}`))),
      box('Comptes', barList(s.accounts, (k) => link(`account=${encodeURIComponent(k)}`))),
      box('Journal', barList(s.logs, (k) => `#/logs?level=${encodeURIComponent(k)}`))),
    box('État des comptes',
      s.account_state.length ? h('table', { class: 'simple' }, h('thead', {}, h('tr', {}, ['Compte', 'Échecs', 'Prochaine tentative', 'Dernier succès', 'Dernière erreur'].map((t) => h('th', {}, t)))),
        h('tbody', {}, s.account_state.map((a) => h('tr', {},
          h('td', {}, a.account), h('td', {}, pill(a.failures ? 'red' : 'green', a.failures, { dot: true })),
          h('td', {}, a.failures ? fmtShort(a.next_retry_at) : '—'), h('td', {}, a.last_success_at ? fmtShort(a.last_success_at) : '—'), h('td', { class: 'wrap' }, a.last_error)))))
        : h('div', { class: 'sub' }, 'Aucun compte enregistré.')),
    s.llm.length > 0 && box('Classifications LLM conservées',
      h('table', { class: 'simple' }, h('thead', {}, h('tr', {}, ['Modèle', 'Classifications', 'Jetons envoyés', 'Jetons reçus'].map((t) => h('th', {}, t)))),
        h('tbody', {}, s.llm.map((u) => h('tr', {}, h('td', {}, u.model || '—'), h('td', {}, u.calls), h('td', {}, u.tokens_in), h('td', {}, u.tokens_out)))))));
}

/* ---------- coque de l'application ---------- */

const VIEWS = {
  '/decisions': { fn: decisionsView, title: 'Décisions', layout: 'fill', readonly: true },
  '/logs': { fn: logsView, title: 'Journal', layout: 'fill', readonly: true },
  '/summary': { fn: summaryView, title: 'Synthèse', layout: 'scroll', readonly: true },
  '/rules': { fn: rulesView, title: 'Règles', layout: 'scroll', readonly: false },
  '/llm': { fn: llmView, title: 'Configuration LLM', layout: 'scroll', readonly: false },
  '/accounts': { fn: accountsView, title: 'Comptes', layout: 'scroll', readonly: false },
};

const NAV = [
  ['Données', [['/decisions', 'Décisions', 'list'], ['/logs', 'Journal', 'scroll'], ['/summary', 'Synthèse', 'chart']]],
  ['Configuration', [['/rules', 'Règles', 'sliders'], ['/llm', 'Configuration LLM', 'llm'], ['/accounts', 'Comptes', 'user']]],
];

function buildShell() {
  setChildren(document.getElementById('brand'), h('span', { class: 'logo' }, icon('logo', 14)), h('span', {}, 'IF-XT UI'));
  setChildren(document.getElementById('tabs'), NAV.map(([section, items]) => [
    h('div', { class: 'nav-section' }, section),
    items.map(([path, text, ico]) => h('a', { href: `#${path}`, 'data-path': path }, icon(ico, 15), text)),
  ]));
}

async function refreshEngineStatus() {
  const box = document.getElementById('engine-status');
  try {
    const s = await api('/api/summary', new URLSearchParams({ days: '1' }));
    const run = s.last_run;
    const failing = s.account_state.filter((a) => a.failures > 0).length;
    const stale = run && Date.now() - new Date(run.at).getTime() > 6 * 3600 * 1000;
    const state = !run ? ['gray', 'Moteur : état inconnu'] : failing || run.failed ? ['amber', 'Moteur actif, comptes en échec'] : stale ? ['amber', 'Dernier cycle ancien'] : ['green', 'Moteur actif'];
    setChildren(box, h('div', { class: 'status-line' }, h('span', { class: `dot c-${state[0]}` }), state[1]),
      run && h('div', { class: 'sub' }, `Cycle ${relTime(run.at)} · ${run.ok} compte(s) OK${failing ? ` · ${failing} en échec` : ''}`));
  } catch {
    setChildren(box, h('div', { class: 'status-line' }, h('span', { class: 'dot c-gray' }), 'Moteur : état inconnu'));
  }
}

async function buildUserBox() {
  const box = document.getElementById('user-box');
  try {
    const s = await api('/api/session');
    setChildren(box,
      h('span', { class: 'avatar' }, (s.user || '?').slice(0, 1).toUpperCase()),
      h('span', { class: 'uname', title: s.user }, s.user),
      s.can_logout && h('button', { class: 'icon', title: 'Se déconnecter', 'aria-label': 'Se déconnecter', onclick: async () => {
        try { await send('POST', '/auth/logout', {}); } catch { /* la session sera de toute façon refusée */ }
        location.assign(s.mode === 'oidc' ? '/auth/logged-out' : '/login.html');
      } }, icon('logout', 15)));
  } catch {
    box.hidden = true;
  }
}

/* ---------- rendu ---------- */

let renderToken = 0;

// Une vue lente ne doit pas écraser une navigation plus récente.
function show(token, ...nodes) {
  if (token === renderToken) setChildren(view, ...nodes);
}

async function render() {
  const { path, params } = route();
  const key = VIEWS[path] ? path : '/decisions';
  const meta = VIEWS[key];
  for (const a of document.querySelectorAll('#tabs a')) a.classList.toggle('active', a.dataset.path === key);
  setChildren(document.getElementById('crumbs'), 'IF-XT UI', h('span', { class: 'sep' }, '›'), h('b', {}, meta.title));
  setChildren(document.getElementById('top-actions'), meta.readonly && h('span', { class: 'ro', title: 'Cette page ne modifie jamais la base' }, 'Lecture seule'));
  view.className = meta.layout;
  const token = ++renderToken;
  try {
    await meta.fn(params, token, show);
  } catch (e) {
    if (token === renderToken) setChildren(view, h('div', { class: 'error' }, `Impossible de charger les données : ${e.message}`));
  }
}

buildShell();
// Après une reconnexion, on revient à la page qui était affichée.
const savedHash = sessionStorage.getItem('ifxt-hash');
sessionStorage.removeItem('ifxt-hash');
if (savedHash && !location.hash) location.hash = savedHash;
window.addEventListener('hashchange', render);
render();
buildUserBox();
refreshEngineStatus();
setInterval(refreshEngineStatus, 60000);

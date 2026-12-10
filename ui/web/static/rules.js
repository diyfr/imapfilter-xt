// Éditeur de règles : édition par formulaires contextuels ; le YAML n'est qu'un résultat, validé par le serveur.
import { h, setChildren, api, send, fmtDate, facets, deepCopy, ApiError, icon, pill } from './lib.js';

const CRITERIA = [
  { key: 'from', label: 'L’expéditeur est', kind: 'list', hint: 'adresse exacte, ex. factures@exemple.fr' },
  { key: 'from_domain', label: 'Le domaine de l’expéditeur est', kind: 'list', hint: 'ex. newsletter.exemple.fr' },
  { key: 'to', label: 'Le destinataire contient', kind: 'list', hint: 'texte' },
  { key: 'subject_contains', label: 'Le sujet contient', kind: 'list', hint: 'texte (sans tenir compte de la casse ni des accents)' },
  { key: 'body_contains', label: 'Le texte du message contient', kind: 'list', hint: 'texte (sans tenir compte de la casse ni des accents)' },
  { key: 'headers', label: 'Un en-tête contient', kind: 'headers' },
  { key: 'has_attachment', label: 'Pièce jointe', kind: 'bool', yes: 'Il y a une pièce jointe', no: 'Il n’y a pas de pièce jointe' },
  { key: 'reply_to_differs_from', label: 'Adresse de réponse (Reply-To)', kind: 'bool', yes: 'Différente de l’expéditeur', no: 'Identique à l’expéditeur' },
];

const GROUPS = [
  { key: 'all', label: 'Toutes les conditions suivantes (ET)', multi: true },
  { key: 'any', label: 'Au moins une des conditions suivantes (OU)', multi: true },
  { key: 'not', label: 'Aucune de ces conditions (NON)', multi: false },
  { key: 'except', label: 'Sauf si (exclusion)', multi: false },
];

const ACTIONS = {
  move: 'Déplacer vers un dossier',
  review: 'Déplacer vers un dossier de vérification',
  none: 'Ne rien faire',
};

const state = {
  loaded: false,
  info: null,
  doc: null,
  base: '',
  revision: '',
  issues: [],
  warnings: [],
  yaml: '',
  folders: [],
  accounts: [],
  message: null,
  conflict: false,
  broken: false,
  saving: false,
  draw: () => {},
};

/* ---------- données ---------- */

const toList = (v) => (Array.isArray(v) ? v : [v]).map((x) => String(x));

// Forme de travail : valeurs de critères toujours en listes de textes, comme le YAML produit par le serveur.
function normalizeMatch(m) {
  for (const c of CRITERIA) {
    if (!(c.key in m)) continue;
    if (c.kind === 'list') m[c.key] = toList(m[c.key]);
    else if (c.kind === 'headers' && m.headers && typeof m.headers === 'object') {
      for (const name of Object.keys(m.headers)) m.headers[name] = toList(m.headers[name]);
    }
  }
  for (const g of GROUPS) {
    if (Array.isArray(m[g.key])) m[g.key].forEach((child) => child && typeof child === 'object' && normalizeMatch(child));
    else if (m[g.key] && typeof m[g.key] === 'object') normalizeMatch(m[g.key]);
  }
}

function normalizeDoc(doc) {
  const d = deepCopy(doc);
  for (const r of d.rules ?? []) if (r.match && typeof r.match === 'object') normalizeMatch(r.match);
  return d;
}

const isDirty = () => state.doc != null && JSON.stringify(state.doc) !== state.base;
const hasIssues = () => state.issues.length > 0;

function setLoaded(info) {
  state.info = info;
  state.revision = info.revision;
  state.broken = !!info.parse_error;
  state.doc = normalizeDoc(info.doc ?? { version: 1, rules: [] });
  state.base = JSON.stringify(state.doc);
  state.issues = info.issues ?? [];
  state.warnings = info.warnings ?? [];
  state.yaml = info.parse_error || state.issues.length ? '' : info.yaml;
  state.conflict = false;
  state.loaded = true;
}

async function load() {
  const info = await api('/api/rules');
  try {
    const f = await facets();
    state.accounts = f.accounts ?? [];
    state.folders = f.folders ?? [];
  } catch { /* les listes de suggestions sont facultatives */ }
  setLoaded(info);
}

/* ---------- validation par le serveur (anti-rebond) ---------- */

let validateTimer;
let validateSeq = 0;

function validateSoon() {
  clearTimeout(validateTimer);
  validateTimer = setTimeout(async () => {
    const seq = ++validateSeq;
    try {
      const res = await send('POST', '/api/rules/validate', { doc: cleanDoc(state.doc) });
      if (seq !== validateSeq) return;
      state.issues = res.issues;
      state.warnings = res.warnings;
      state.yaml = res.ok ? res.yaml : '';
    } catch (e) {
      if (seq !== validateSeq) return;
      state.message = { kind: 'error', text: `Validation impossible : ${e.message}` };
    }
    state.draw();
  }, 250);
}

function changed() {
  state.message = null;
  validateSoon();
  state.draw();
}

/* ---------- nettoyage avant envoi : on n'écrit que ce qui a un sens ---------- */

function cleanRule(r) {
  const out = deepCopy(r);
  if (!out.comment) delete out.comment;
  if (out.enabled !== false) delete out.enabled;
  if (out.priority === '' || out.priority == null || Number.isNaN(out.priority)) delete out.priority;
  if (out.mode !== 'advisory') delete out.mode;
  if (out.action?.type === 'none') delete out.action.folder;
  return out;
}

const cleanDoc = (doc) => ({ version: 1, rules: doc.rules.map(cleanRule) });

/* ---------- ordre d'évaluation ---------- */

const prio = (r) => (typeof r.priority === 'number' ? r.priority : 0);
const evalOrder = (rules) => rules.map((_, i) => i).sort((a, b) => prio(rules[b]) - prio(rules[a]) || a - b);

// Déplace une règle d'un cran dans l'ordre d'évaluation (priorité décroissante, puis ordre du fichier).
// Les valeurs de priorité existantes sont redistribuées et le fichier est réordonné : l'ordre obtenu est exact,
// même en présence d'égalités.
function move(index, delta) {
  const rules = state.doc.rules;
  const order = evalOrder(rules);
  const pos = order.indexOf(index);
  const target = pos + delta;
  if (target < 0 || target >= order.length) return;
  const prios = order.map((i) => prio(rules[i]));
  [order[pos], order[target]] = [order[target], order[pos]];
  const reordered = order.map((i) => rules[i]);
  reordered.forEach((r, k) => {
    if (prios[k] === prio(r)) return;
    if (prios[k] === 0) delete r.priority;
    else r.priority = prios[k];
  });
  state.doc.rules = reordered;
  changed();
}

function uniqueId(base) {
  const taken = new Set(state.doc.rules.map((r) => r.id));
  if (!taken.has(base)) return base;
  for (let n = 2; ; n++) if (!taken.has(`${base}_${n}`)) return `${base}_${n}`;
}

/* ---------- description lisible d'une règle ---------- */

const quote = (v) => `« ${v} »`;
const orJoin = (values) => values.map(quote).join(' ou ');

function clauses(node) {
  const out = [];
  for (const c of CRITERIA) {
    if (!(c.key in node)) continue;
    const v = node[c.key];
    if (c.kind === 'list') out.push(h('li', {}, `${c.label} ${orJoin(toList(v))}`));
    else if (c.kind === 'bool') out.push(h('li', {}, `${c.label} : ${v ? c.yes : c.no}`));
    else for (const [name, values] of Object.entries(v ?? {})) out.push(h('li', {}, `L’en-tête ${name || '?'} contient ${orJoin(toList(values))}`));
  }
  for (const g of GROUPS) {
    if (!(g.key in node)) continue;
    const children = g.multi ? node[g.key] ?? [] : [node[g.key] ?? {}];
    // Un enfant à une seule condition s'affiche à plat ; sinon ses conditions sont regroupées (ET).
    const items = children.map((child) => {
      const inner = clauses(child || {});
      return inner.length === 1 ? inner[0] : h('li', {}, 'Toutes ces conditions :', h('ul', { class: 'clauses' }, inner));
    });
    out.push(h('li', {}, g.label.replace(/ \(.*\)$/, ' :'), h('ul', { class: 'clauses' }, items)));
  }
  return out;
}

function describeAction(a, rule) {
  if (!a) return '—';
  if (a.type === 'none') return rule.mode === 'advisory' ? 'Aucune action : simple indication dans le journal.' : 'Ne rien faire (les règles suivantes ne sont pas évaluées).';
  const verb = a.type === 'review' ? 'Déplacer pour vérification vers' : 'Déplacer vers';
  return `${verb} ${quote(a.folder ?? '?')}`;
}

/* ---------- éditeur d'une règle (boîte de dialogue) ---------- */

const editor = () => document.getElementById('editor');
let lastAdded = null;

function selectEl(options, current, onchange) {
  const sel = h('select', { onchange: (e) => onchange(e.target.value) }, options.map(([value, text]) => h('option', { value }, text)));
  sel.value = current;
  return sel;
}

// Liste de valeurs sous forme de pastilles ; gère son propre affichage pour ne pas perdre le focus pendant la saisie.
function chipsEditor(values, onChange, hint) {
  const box = h('div', { class: 'chips' });
  const input = h('input', { class: 'chips-input', type: 'text', placeholder: hint ? `${hint} — Entrée pour ajouter` : 'Entrée pour ajouter', maxlength: 500 });
  const draw = () => {
    setChildren(box, values.map((v, i) => h('span', { class: 'chip-tag' }, v,
      h('button', { type: 'button', title: 'Retirer', 'aria-label': `Retirer ${v}`, onclick: () => { values.splice(i, 1); draw(); onChange(); } }, '×'))), input);
  };
  const add = () => {
    const v = input.value.trim();
    if (!v) return;
    values.push(v);
    input.value = '';
    draw();
    onChange();
    input.focus();
  };
  input.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); add(); }
    else if (e.key === 'Backspace' && input.value === '' && values.length) { values.pop(); draw(); onChange(); input.focus(); }
  });
  input.addEventListener('blur', add);
  draw();
  if (values === lastAdded) { lastAdded = null; setTimeout(() => input.focus(), 0); }
  return box;
}

function headersEditor(obj, onChange) {
  const wrap = h('div', { class: 'headers-editor' });
  const rows = Object.entries(obj).map(([name, values]) => ({ name, values: toList(values) }));
  const sync = () => {
    for (const k of Object.keys(obj)) delete obj[k];
    for (const r of rows) obj[r.name] = r.values;
    onChange();
  };
  const draw = () => {
    setChildren(wrap, rows.map((row, i) => h('div', { class: 'header-row' },
      h('input', { type: 'text', value: row.name, placeholder: 'Nom, ex. List-Id', maxlength: 100, 'aria-label': 'Nom de l’en-tête',
        oninput: (e) => { row.name = e.target.value.trim(); sync(); } }),
      h('span', {}, 'contient'),
      chipsEditor(row.values, sync, 'valeur'),
      h('button', { type: 'button', class: 'danger-link', onclick: () => { rows.splice(i, 1); draw(); sync(); } }, 'Retirer'))),
    h('button', { type: 'button', onclick: () => { rows.push({ name: '', values: [] }); draw(); sync(); } }, '+ Ajouter un en-tête'));
  };
  draw();
  return wrap;
}

// Un « nœud » est un objet de critères (ET entre critères) pouvant contenir des groupes.
function nodeEditor(node, rebuild, onChange, isRoot) {
  const box = h('div', { class: `node${isRoot ? ' root' : ''}` });
  const rows = [];

  for (const c of CRITERIA) {
    if (!(c.key in node)) continue;
    const remove = h('button', { type: 'button', class: 'danger-link', onclick: () => { delete node[c.key]; rebuild(); onChange(); } }, 'Retirer');
    let control;
    if (c.kind === 'list') control = chipsEditor(node[c.key], onChange, c.hint);
    else if (c.kind === 'headers') control = headersEditor(node.headers, onChange);
    else control = selectEl([['true', c.yes], ['false', c.no]], String(node[c.key]), (v) => { node[c.key] = v === 'true'; onChange(); });
    rows.push(h('div', { class: 'crit-row' }, h('div', { class: 'crit-label' }, c.label), h('div', { class: 'crit-control' }, control), remove));
  }

  for (const g of GROUPS) {
    if (!(g.key in node)) continue;
    const title = h('div', { class: 'group-title' }, g.label,
      h('button', { type: 'button', class: 'danger-link', onclick: () => { delete node[g.key]; rebuild(); onChange(); } }, 'Retirer le groupe'));
    const body = h('div', { class: 'group-body' });
    if (g.multi) {
      node[g.key].forEach((child, i) => body.append(h('div', { class: 'child' },
        nodeEditor(child, rebuild, onChange, false),
        h('button', { type: 'button', class: 'danger-link', onclick: () => { node[g.key].splice(i, 1); if (!node[g.key].length) delete node[g.key]; rebuild(); onChange(); } }, 'Retirer cette condition'))));
      body.append(h('button', { type: 'button', onclick: () => { node[g.key].push({}); rebuild(); onChange(); } }, '+ Ajouter une condition à ce groupe'));
    } else {
      body.append(nodeEditor(node[g.key], rebuild, onChange, false));
    }
    rows.push(h('div', { class: 'group' }, title, body));
  }

  if (!rows.length) rows.push(h('div', { class: 'sub' }, 'Aucune condition : ajoutez-en une ci-dessous.'));
  box.append(...rows);

  const available = [
    ['Critères', CRITERIA.filter((c) => !(c.key in node)).map((c) => [c.key, c.label])],
    ['Groupes de conditions', GROUPS.filter((g) => !(g.key in node)).map((g) => [g.key, g.label])],
  ].filter(([, items]) => items.length);
  if (available.length) {
    const add = h('select', { class: 'add-cond', 'aria-label': 'Ajouter une condition', onchange: (e) => {
      const key = e.target.value;
      if (!key) return;
      const c = CRITERIA.find((x) => x.key === key);
      const g = GROUPS.find((x) => x.key === key);
      if (c?.kind === 'list') { node[key] = []; lastAdded = node[key]; }
      else if (c?.kind === 'headers') { node[key] = { '': [] }; }
      else if (c) node[key] = true;
      else if (g.multi) node[key] = [{}];
      else node[key] = {};
      rebuild();
      onChange();
    } }, h('option', { value: '' }, '+ Ajouter une condition…'),
    available.map(([group, items]) => h('optgroup', { label: group }, items.map(([value, text]) => h('option', { value }, text)))));
    box.append(add);
  }
  return box;
}

function openEditor(index) {
  const isNew = index == null;
  const draft = isNew ? { id: uniqueId('nouvelle_regle'), match: {}, action: { type: 'move', folder: '' } } : deepCopy(state.doc.rules[index]);
  const dlg = editor();
  const slot = isNew ? state.doc.rules.length : index;
  const prefix = `rules[${slot + 1}]`;
  let seq = 0;
  let timer;
  const issuesBox = h('div', { class: 'editor-issues', role: 'alert' });
  const ok = h('button', { type: 'button', class: 'primary', disabled: true }, isNew ? 'Ajouter la règle' : 'Valider la règle');

  const check = () => {
    clearTimeout(timer);
    ok.disabled = true;
    timer = setTimeout(async () => {
      const mine = ++seq;
      const candidate = deepCopy(state.doc);
      candidate.rules[slot] = draft;
      try {
        const res = await send('POST', '/api/rules/validate', { doc: cleanDoc(candidate) });
        if (mine !== seq) return;
        const own = res.issues.filter((i) => i.path === prefix || i.path.startsWith(`${prefix}.`) || i.path.startsWith(`${prefix}[`));
        const warn = res.warnings.filter((i) => i.path.startsWith(prefix));
        setChildren(issuesBox,
          own.map((i) => h('div', { class: 'issue' }, h('code', {}, i.path.replace(`${prefix}.`, '')), ' ', i.message)),
          warn.map((i) => h('div', { class: 'warning' }, '⚠ ', i.message)));
        // Seules les erreurs de cette règle bloquent sa validation ; celles des autres règles sont signalées dans la liste.
        ok.disabled = own.length > 0;
      } catch (e) {
        setChildren(issuesBox, h('div', { class: 'issue' }, `Validation impossible : ${e.message}`));
      }
    }, 200);
  };

  const rebuild = () => {
    const top = dlg.scrollTop;
    setChildren(dlg, form());
    dlg.scrollTop = top;
  };

  const field = (label, control, help) => h('label', { class: 'field' }, h('span', { class: 'field-label' }, label), control, help && h('span', { class: 'sub' }, help));

  const accountBlock = () => {
    const all = !Array.isArray(draft.accounts);
    const known = [...new Set([...state.accounts, ...(draft.accounts ?? [])])];
    return h('div', { class: 'field' }, h('span', { class: 'field-label' }, 'Comptes concernés'),
      h('label', { class: 'inline' }, h('input', { type: 'radio', name: 'acc', checked: all, onchange: () => { delete draft.accounts; rebuild(); check(); } }), 'Tous les comptes'),
      h('label', { class: 'inline' }, h('input', { type: 'radio', name: 'acc', checked: !all, onchange: () => { draft.accounts = []; rebuild(); check(); } }), 'Seulement :'),
      !all && h('div', { class: 'acc-list' }, known.map((a) => h('label', { class: 'inline' }, h('input', { type: 'checkbox', checked: draft.accounts.includes(a),
        onchange: (e) => { draft.accounts = e.target.checked ? [...draft.accounts, a] : draft.accounts.filter((x) => x !== a); check(); } }), a))));
  };

  const form = () => {
    const folders = [...new Set([...state.folders, ...state.doc.rules.map((r) => r.action?.folder).filter(Boolean)])];
    return h('form', { class: 'editor-form', method: 'dialog', onsubmit: (e) => e.preventDefault() },
      h('h2', {}, isNew ? 'Nouvelle règle' : `Règle « ${state.doc.rules[index].id} »`),
      h('div', { class: 'editor-grid' },
        field('Identifiant', h('input', { type: 'text', value: draft.id, maxlength: 64, pattern: '[A-Za-z0-9_\\-]+', oninput: (e) => { draft.id = e.target.value.trim(); check(); } }), 'Lettres, chiffres, _ et -. Visible dans les décisions.'),
        field('Priorité', h('input', { type: 'number', step: 1, value: draft.priority ?? '', placeholder: '0', oninput: (e) => { draft.priority = e.target.value === '' ? undefined : Number(e.target.value); check(); } }), 'Les plus grandes valeurs sont évaluées en premier.'),
        field('Type', selectEl([['decisive', 'Décisive : si elle correspond, elle décide'], ['advisory', 'Indicative : simple indication, l’évaluation continue']], draft.mode === 'advisory' ? 'advisory' : 'decisive', (v) => { draft.mode = v; check(); })),
        h('label', { class: 'field inline-field' }, h('input', { type: 'checkbox', checked: draft.enabled !== false, onchange: (e) => { draft.enabled = e.target.checked; check(); } }), 'Règle active'),
        accountBlock()),
      field('Commentaire', h('textarea', { rows: 2, maxlength: 2000, placeholder: 'Pourquoi cette règle existe (facultatif)', oninput: (e) => { draft.comment = e.target.value; check(); } }, draft.comment ?? '')),
      h('h3', {}, 'Conditions'),
      h('p', { class: 'sub' }, 'Toutes les conditions listées doivent être vraies (ET). Plusieurs valeurs dans une même condition : l’une OU l’autre.'),
      nodeEditor(draft.match, rebuild, check, true),
      h('h3', {}, 'Action'),
      h('div', { class: 'editor-grid' },
        field('Que faire ?', selectEl(Object.entries(ACTIONS), draft.action.type, (v) => { draft.action.type = v; rebuild(); check(); })),
        draft.action.type !== 'none' && field('Dossier cible', h('input', { type: 'text', list: 'folder-options', value: draft.action.folder ?? '', maxlength: 500, placeholder: 'Nom du dossier IMAP',
          oninput: (e) => { draft.action.folder = e.target.value; check(); } }), 'Le dossier doit exister sur le serveur, sauf si la création automatique est activée.'),
        h('datalist', { id: 'folder-options' }, folders.map((f) => h('option', { value: f })))),
      issuesBox,
      h('div', { class: 'editor-actions' },
        h('button', { type: 'button', onclick: () => dlg.close() }, 'Annuler'), ok));
  };

  ok.addEventListener('click', () => {
    const rule = deepCopy(draft);
    if (isNew) state.doc.rules.push(rule);
    else state.doc.rules[index] = rule;
    dlg.close();
    changed();
  });

  setChildren(dlg, form());
  dlg.showModal();
  check();
}

/* ---------- historique ---------- */

async function openHistory() {
  const dlg = document.getElementById('detail');
  setChildren(dlg, h('p', {}, 'Chargement…'));
  dlg.showModal();
  const close = h('button', { class: 'icon close', title: 'Fermer', 'aria-label': 'Fermer', onclick: () => dlg.close() }, icon('x', 15));
  try {
    const { items } = await api('/api/rules/history');
    setChildren(dlg, close, h('h2', {}, 'Versions précédentes'),
      h('p', { class: 'sub' }, 'Une version est conservée à chaque enregistrement (les 30 dernières). Charger une version la place dans l’éditeur : rien n’est écrit tant que vous n’enregistrez pas.'),
      items.length ? h('table', {}, h('tbody', {}, items.map((it) => h('tr', {},
        h('td', { class: 'nowrap' }, fmtDate(it.at)), h('td', {}, `${it.size} octets`),
        h('td', {}, h('button', { onclick: () => loadVersion(it.name, dlg) }, 'Charger dans l’éditeur'))))))
        : h('div', { class: 'empty' }, 'Aucune version précédente.'));
  } catch (e) {
    setChildren(dlg, close, h('div', { class: 'error' }, e.message));
  }
}

async function loadVersion(name, dlg) {
  try {
    const v = await api(`/api/rules/history/${encodeURIComponent(name)}`);
    if (v.parse_error) throw new Error(`cette version n’est pas lisible : ${v.parse_error}`);
    state.doc = normalizeDoc(v.doc);
    dlg.close();
    state.message = { kind: 'info', text: 'Version précédente chargée dans l’éditeur. Enregistrez pour la rétablir.' };
    validateSoon();
    state.draw();
  } catch (e) {
    state.message = { kind: 'error', text: e.message };
    dlg.close();
    state.draw();
  }
}

/* ---------- enregistrement ---------- */

async function save() {
  state.saving = true;
  state.message = null;
  state.draw();
  try {
    const doc = cleanDoc(state.doc);
    const res = await send('PUT', '/api/rules', { doc, revision: state.revision });
    state.revision = res.revision;
    state.doc = normalizeDoc(doc);
    state.base = JSON.stringify(state.doc);
    state.yaml = res.yaml;
    state.issues = [];
    state.broken = false;
    state.info.has_yaml_comments = false;
    const when = new Date(res.saved_at).toLocaleTimeString('fr-FR');
    state.message = res.unchanged
      ? { kind: 'info', text: 'Le fichier est déjà identique : rien n’a été écrit.' }
      : { kind: 'ok', text: `Enregistré à ${when}. Le moteur applique ces règles à son prochain cycle.${res.backup ? ` Ancienne version conservée : ${res.backup}.` : ''}` };
    validateSoon();
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      state.conflict = true;
      state.message = { kind: 'error', text: 'Le fichier de règles a été modifié ailleurs depuis son chargement. Rien n’a été écrit.' };
    } else if (e instanceof ApiError && e.status === 422 && e.body?.issues) {
      state.issues = e.body.issues;
      state.message = { kind: 'error', text: 'Les règles sont invalides : corrigez-les avant d’enregistrer.' };
    } else {
      state.message = { kind: 'error', text: `Enregistrement impossible : ${e.message}` };
    }
  } finally {
    state.saving = false;
    state.draw();
  }
}

async function reload(confirmLoss) {
  if (confirmLoss && isDirty() && !confirm('Abandonner les modifications non enregistrées et recharger le fichier ?')) return;
  try {
    setLoaded(await api('/api/rules'));
    state.message = { kind: 'info', text: 'Fichier rechargé.' };
  } catch (e) {
    state.message = { kind: 'error', text: e.message };
  }
  state.draw();
}

function discard() {
  state.doc = JSON.parse(state.base);
  state.message = null;
  state.issues = [];
  validateSoon();
  state.draw();
}

/* ---------- vue ---------- */

function issueRule(path) {
  const m = /^rules\[(\d+)\]/.exec(path);
  return m ? Number(m[1]) - 1 : null;
}

function ruleCard(index, position, total) {
  const r = state.doc.rules[index];
  const enabled = r.enabled !== false;
  const mine = state.issues.filter((i) => issueRule(i.path) === index);
  const warns = state.warnings.filter((i) => issueRule(i.path) === index);
  const accounts = Array.isArray(r.accounts) ? `comptes : ${r.accounts.join(', ')}` : 'tous les comptes';
  const list = clauses(r.match ?? {});
  return h('article', { class: `rule-card${enabled ? '' : ' off'}${mine.length ? ' invalid' : ''}` },
    h('div', { class: 'rule-head' },
      h('span', { class: 'rank', title: 'Ordre d’évaluation' }, position + 1),
      h('strong', {}, r.id || '(sans identifiant)'),
      r.mode === 'advisory' ? pill('gray', 'Indicative', { title: 'Simple indication : l’évaluation continue' }) : pill('blue', 'Décisive'),
      !enabled && pill('red', 'Désactivée'),
      h('span', { class: 'sub' }, `${accounts} · priorité ${prio(r)}`),
      h('span', { class: 'spacer' }),
      h('label', { class: 'switch', title: enabled ? 'Désactiver la règle' : 'Activer la règle' },
        h('input', { type: 'checkbox', checked: enabled, onchange: () => { if (enabled) r.enabled = false; else delete r.enabled; changed(); } }),
        h('span', { class: 'slider' })),
      h('button', { class: 'icon', disabled: position === 0, title: 'Évaluer plus tôt', 'aria-label': 'Évaluer plus tôt', onclick: () => move(index, -1) }, icon('up', 14)),
      h('button', { class: 'icon', disabled: position === total - 1, title: 'Évaluer plus tard', 'aria-label': 'Évaluer plus tard', onclick: () => move(index, 1) }, icon('down', 14)),
      h('button', { class: 'icon', title: 'Dupliquer', 'aria-label': 'Dupliquer', onclick: () => {
        const copy = deepCopy(r);
        copy.id = uniqueId(`${r.id}_copie`);
        state.doc.rules.splice(index + 1, 0, copy);
        changed();
      } }, icon('copy', 14)),
      h('button', { class: 'icon danger', title: 'Supprimer', 'aria-label': 'Supprimer', onclick: () => {
        if (!confirm(`Supprimer la règle « ${r.id} » ?`)) return;
        state.doc.rules.splice(index, 1);
        changed();
      } }, icon('trash', 14)),
      h('button', { class: 'primary', onclick: () => openEditor(index) }, icon('pencil', 13), 'Modifier')),
    r.comment && h('div', { class: 'comment' }, r.comment),
    h('div', { class: 'rule-body' },
      h('div', {}, h('div', { class: 'sub' }, list.length > 1 ? 'Si toutes ces conditions sont vraies :' : 'Si :'),
        list.length ? h('ul', { class: 'clauses' }, list) : h('span', { class: 'sub' }, '(aucune condition)')),
      h('div', { class: 'rule-action' }, h('div', { class: 'sub' }, 'Alors :'), describeAction(r.action, r))),
    mine.map((i) => h('div', { class: 'issue' }, h('code', {}, i.path.replace(/^rules\[\d+\]\.?/, '') || 'règle'), ' ', i.message)),
    warns.map((i) => h('div', { class: 'warning' }, '⚠ ', i.message)));
}

function banner(kind, ...content) {
  return h('div', { class: `banner ${kind}`, role: kind === 'error' ? 'alert' : 'status' }, ...content);
}

function build() {
  const info = state.info;
  if (!info.available) return [banner('error', info.reason || 'Éditeur indisponible.')];

  const dirty = isDirty();
  const rules = state.doc.rules;
  const order = evalOrder(rules);
  const globalIssues = state.issues.filter((i) => issueRule(i.path) == null);
  const canSave = dirty && !hasIssues() && !state.saving && info.writable;
  const out = [];

  out.push(h('div', { class: 'page-head' },
    h('h1', {}, 'Règles'),
    h('span', { class: 'count-badge' }, rules.length),
    dirty ? pill('amber', 'Modifications non enregistrées', { dot: true }) : pill('green', 'À jour', { dot: true }),
    hasIssues() && pill('red', `${state.issues.length} erreur(s)`, { dot: true }),
    h('span', { class: 'spacer' }),
    h('button', { onclick: openHistory }, icon('history', 14), 'Historique'),
    h('button', { onclick: () => reload(true) }, icon('refresh', 14), 'Recharger'),
    h('button', { disabled: !dirty || state.saving, onclick: discard }, icon('undo', 14), 'Annuler'),
    h('button', { onclick: () => openEditor(null) }, icon('plus', 14), 'Nouvelle règle'),
    h('button', { class: 'primary', disabled: !canSave, onclick: save }, icon('save', 14), state.saving ? 'Enregistrement…' : 'Enregistrer')));

  if (!info.writable) out.push(banner('error', 'Le dossier de configuration n’est pas accessible en écriture : l’enregistrement échouera. Vérifiez le volume monté.'));
  if (state.broken) out.push(banner('error', `Le fichier actuel n’est pas lisible (${info.parse_error}). Enregistrer le remplacera ; l’ancienne version est conservée dans l’historique.`));
  if (info.has_yaml_comments) out.push(banner('info', 'Le fichier contient des commentaires « # » : ils ne sont pas conservés à l’enregistrement (l’ancienne version reste dans l’historique). Utilisez le champ « Commentaire » de chaque règle.'));
  if (state.message) out.push(banner(state.message.kind, state.message.text, state.conflict && h('button', { onclick: () => reload(false) }, 'Recharger (abandonne mes modifications)')));
  if (globalIssues.length) out.push(banner('error', globalIssues.map((i) => h('div', {}, h('code', {}, i.path), ' ', i.message))));

  out.push(rules.length
    ? h('div', { class: 'rules' }, order.map((index, position) => ruleCard(index, position, order.length)))
    : h('div', { class: 'panel empty' }, 'Aucune règle. Les messages ne seront classés que par le LLM, s’il est configuré.'));

  out.push(h('details', { class: 'panel yaml', open: state.yamlOpen, ontoggle: (e) => { state.yamlOpen = e.target.open; } }, h('summary', {}, 'YAML qui sera écrit'),
    state.yaml ? h('pre', {}, state.yaml) : h('p', { class: 'sub' }, 'Disponible dès que les règles sont valides.')));
  return out;
}

export async function rulesView(params, token, show) {
  if (!state.loaded) await load();
  state.draw = () => show(token, ...build());
  state.draw();
}

window.addEventListener('beforeunload', (e) => {
  if (isDirty()) { e.preventDefault(); e.returnValue = ''; }
});

// Éditeur de configuration LLM. La validation et la persistance sont assurées par l'API du serveur.
import { h, api, send, ApiError, icon, pill, deepCopy } from './lib.js';

const state = {
  loaded: false,
  info: null,
  doc: null,
  base: '',
  revision: '',
  issues: [],
  warnings: [],
  yaml: '',
  message: null,
  conflict: false,
  saving: false,
  validating: false,
  apiUnavailable: false,
  draw: () => {},
};

const isDirty = () => state.doc != null && JSON.stringify(state.doc) !== state.base;
const hasIssues = () => state.issues.length > 0;

function normalizeDoc(input) {
  const doc = deepCopy(input ?? { version: 1 });
  doc.version = 1;
  if (doc.enabled === undefined) doc.enabled = input ? true : false;
  if (doc.models === undefined && doc.model !== undefined) doc.models = doc.model;
  delete doc.model;
  if (typeof doc.models === 'string') doc.models = doc.models.split(',').map((v) => v.trim()).filter(Boolean);
  else if (!Array.isArray(doc.models)) doc.models = [];
  if (!Array.isArray(doc.categories)) doc.categories = [];
  if (!doc.truncation || typeof doc.truncation !== 'object') doc.truncation = {};
  return doc;
}

function cleanDoc(input) {
  const doc = deepCopy(input);
  doc.version = 1;
  doc.models = (doc.models ?? []).map((model) => String(model).trim()).filter(Boolean);
  if (doc.api_key_env === '') delete doc.api_key_env;
  if (doc.system_prompt === '') delete doc.system_prompt;
  if (doc.temperature === undefined) delete doc.temperature;
  if (doc.truncation && Object.keys(doc.truncation).length === 0) delete doc.truncation;
  return doc;
}

function setLoaded(info) {
  state.info = info;
  state.apiUnavailable = false;
  state.revision = info.revision;
  state.doc = normalizeDoc(info.doc);
  state.base = JSON.stringify(state.doc);
  state.issues = info.issues ?? [];
  state.warnings = info.warnings ?? [];
  state.yaml = info.parse_error || state.issues.length ? '' : (info.yaml ?? '');
  state.conflict = false;
  state.message = null;
  state.loaded = true;
}

function setLocalDraft() {
  state.info = { available: true, writable: true, revision: 'absent' };
  state.apiUnavailable = true;
  state.revision = 'absent';
  state.doc = normalizeDoc({
    version: 1,
    enabled: false,
    apply: false,
    min_confidence: 0.7,
    max_calls_per_run: 100,
    timeout_seconds: 60,
    response_format: 'json_object',
    truncation: { from: 300, subject: 500, body: 4000 },
  });
  state.base = JSON.stringify(state.doc);
  state.issues = [];
  state.warnings = [];
  state.yaml = '';
  state.message = null;
  state.conflict = false;
  state.loaded = true;
}

async function load(confirmLoss = false) {
  if (confirmLoss && isDirty() && !confirm('Abandonner les modifications non enregistrées et recharger le fichier ?')) return;
  try {
    setLoaded(await api('/api/llm'));
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) {
      setLocalDraft();
      state.draw();
      return;
    }
    state.message = { kind: 'error', text: `Chargement impossible : ${e.message}` };
    if (!state.loaded) throw e;
  }
  state.draw();
}

let validateTimer;
let validateSeq = 0;

function validateSoon() {
  clearTimeout(validateTimer);
  if (state.apiUnavailable) {
    state.issues = [];
    state.warnings = [];
    state.yaml = '';
    state.validating = false;
    state.draw();
    return;
  }
  state.validating = true;
  state.draw();
  validateTimer = setTimeout(async () => {
    const seq = ++validateSeq;
    try {
      const res = await send('POST', '/api/llm/validate', { doc: cleanDoc(state.doc) });
      if (seq !== validateSeq) return;
      state.issues = res.issues ?? [];
      state.warnings = res.warnings ?? [];
      state.yaml = res.ok ? (res.yaml ?? '') : '';
      state.message = null;
    } catch (e) {
      if (seq !== validateSeq) return;
      state.issues = [{ path: 'configuration', message: `Validation impossible : ${e.message}` }];
      state.yaml = '';
    } finally {
      if (seq === validateSeq) {
        state.validating = false;
        state.draw();
      }
    }
  }, 250);
}

function changed() {
  state.message = null;
  validateSoon();
}

function setRoot(key, value, omitEmpty = false) {
  if (omitEmpty && value === '') delete state.doc[key];
  else state.doc[key] = value;
  changed();
}

function setNested(parent, key, value) {
  state.doc[parent] ??= {};
  state.doc[parent][key] = value;
  changed();
}

function field(label, control, hint) {
  return h('label', { class: 'fld' },
    h('span', {}, label),
    control,
    hint && h('span', { class: 'sub' }, hint));
}

function textField(label, key, hint, attrs = {}) {
  const { optional = false, ...inputAttrs } = attrs;
  return field(label, h('input', {
    type: 'text',
    value: state.doc[key] ?? '',
    ...inputAttrs,
    disabled: !state.info.writable,
    onchange: (e) => setRoot(key, e.target.value, optional),
  }), hint);
}

function numberField(label, key, fallback, { min, max, step = 1, hint } = {}) {
  return field(label, h('input', {
    type: 'number',
    min,
    max,
    step,
    value: state.doc[key] ?? fallback,
    disabled: !state.info.writable,
    onchange: (e) => {
      if (e.target.value === '') {
        delete state.doc[key];
        changed();
        return;
      }
      const value = Number(e.target.value);
      if (Number.isFinite(value)) setRoot(key, value);
    },
  }), hint);
}

function toggle(label, key, hint, warning = false) {
  const enabled = state.doc[key] === true;
  return h('div', { class: 'box' },
    h('label', { class: 'switch', title: label },
      h('input', {
        type: 'checkbox',
        checked: enabled,
        disabled: !state.info.writable,
        onchange: (e) => setRoot(key, e.target.checked),
      }),
      h('span', { class: 'slider' })),
    h('strong', { style: 'margin-left:8px' }, label),
    hint && h('div', { class: `sub${warning ? ' err-text' : ''}`, style: 'margin-top:5px' }, hint));
}

function moveItem(list, index, offset) {
  const next = index + offset;
  if (next < 0 || next >= list.length) return;
  [list[index], list[next]] = [list[next], list[index]];
  changed();
}

function modelList() {
  const models = state.doc.models;
  return h('section', { class: 'box' },
    h('h3', {}, 'Modèles'),
    h('p', { class: 'sub' }, 'Ils sont essayés dans l’ordre ; le suivant est utilisé si le précédent échoue.'),
    models.length ? models.map((model, index) => h('div', { class: 'rule-head', style: 'margin:6px 0' },
      h('span', { class: 'rank' }, index + 1),
      h('input', {
        type: 'text',
        value: model,
        placeholder: 'Nom du modèle',
        disabled: !state.info.writable,
        style: 'flex:1',
        onchange: (e) => { models[index] = e.target.value; changed(); },
      }),
      h('button', {
        class: 'icon',
        title: 'Monter',
        'aria-label': 'Monter le modèle',
        disabled: !state.info.writable || index === 0,
        onclick: () => moveItem(models, index, -1),
      }, icon('up', 14)),
      h('button', {
        class: 'icon',
        title: 'Descendre',
        'aria-label': 'Descendre le modèle',
        disabled: !state.info.writable || index === models.length - 1,
        onclick: () => moveItem(models, index, 1),
      }, icon('down', 14)),
      h('button', {
        class: 'icon danger',
        title: 'Supprimer',
        'aria-label': 'Supprimer le modèle',
        disabled: !state.info.writable,
        onclick: () => { models.splice(index, 1); changed(); },
      }, icon('trash', 14)))
    ) : h('p', { class: 'sub' }, 'Aucun modèle configuré.'),
    h('button', {
      disabled: !state.info.writable,
      onclick: () => { models.push(''); changed(); },
    }, icon('plus', 14), 'Ajouter un modèle'));
}

function categoryCard(category, index) {
  const categories = state.doc.categories;
  const update = (key, value, omitEmpty = false) => {
    if (omitEmpty && value === '') delete category[key];
    else category[key] = value;
    changed();
  };
  const select = h('select', {
    disabled: !state.info.writable,
    onchange: (e) => update('action', e.target.value),
  },
  h('option', { value: 'move', selected: (category.action ?? 'move') === 'move' }, 'Déplacer'),
  h('option', { value: 'review', selected: category.action === 'review' }, 'À vérifier'));
  return h('article', { class: 'rule-card' },
    h('div', { class: 'rule-head' },
      h('strong', {}, `Catégorie ${index + 1}`),
      h('span', { class: 'spacer' }),
      h('button', {
        class: 'icon',
        title: 'Monter',
        'aria-label': 'Monter la catégorie',
        disabled: !state.info.writable || index === 0,
        onclick: () => moveItem(categories, index, -1),
      }, icon('up', 14)),
      h('button', {
        class: 'icon',
        title: 'Descendre',
        'aria-label': 'Descendre la catégorie',
        disabled: !state.info.writable || index === categories.length - 1,
        onclick: () => moveItem(categories, index, 1),
      }, icon('down', 14)),
      h('button', {
        class: 'icon danger',
        title: 'Supprimer',
        'aria-label': 'Supprimer la catégorie',
        disabled: !state.info.writable,
        onclick: () => {
          if (!confirm(`Supprimer la catégorie « ${category.name || index + 1} » ?`)) return;
          categories.splice(index, 1);
          changed();
        },
      }, icon('trash', 14))),
    h('div', { class: 'pop-grid', style: 'margin-top:8px' },
      field('Identifiant', h('input', {
        type: 'text',
        value: category.name ?? '',
        placeholder: 'ex. newsletters',
        disabled: !state.info.writable,
        onchange: (e) => update('name', e.target.value),
      }), 'Lettres, chiffres, _ et - uniquement.'),
      field('Dossier cible', h('input', {
        type: 'text',
        value: category.folder ?? '',
        placeholder: 'ex. Newsletters',
        disabled: !state.info.writable,
        onchange: (e) => update('folder', e.target.value),
      })),
      field('Action', select),
      field('Description envoyée au modèle', h('input', {
        type: 'text',
        value: category.description ?? '',
        placeholder: category.name || 'Description de la catégorie',
        disabled: !state.info.writable,
        onchange: (e) => update('description', e.target.value, true),
      }))));
}

function banner(kind, ...content) {
  return h('div', { class: `banner ${kind}`, role: kind === 'error' ? 'alert' : 'status' }, ...content);
}

async function save() {
  if (state.doc.enabled === true && state.doc.apply === true &&
      !confirm('L’option « Appliquer » peut déplacer automatiquement les messages classés par le LLM. Enregistrer quand même ?')) return;
  state.saving = true;
  state.message = null;
  state.draw();
  try {
    const doc = cleanDoc(state.doc);
    const res = await send('PUT', '/api/llm', { doc, revision: state.revision });
    state.revision = res.revision;
    state.doc = normalizeDoc(doc);
    state.base = JSON.stringify(state.doc);
    state.yaml = res.yaml ?? state.yaml;
    state.issues = [];
    const when = res.saved_at ? new Date(res.saved_at).toLocaleTimeString('fr-FR') : '';
    state.message = res.unchanged
      ? { kind: 'info', text: 'Le fichier est déjà identique : rien n’a été écrit.' }
      : { kind: 'ok', text: `Configuration enregistrée${when ? ` à ${when}` : ''}. Le moteur la prendra en compte à son prochain cycle.${res.backup ? ` Ancienne version conservée : ${res.backup}.` : ''}` };
    validateSoon();
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      state.conflict = true;
      state.message = { kind: 'error', text: 'Le fichier a été modifié ailleurs depuis son chargement. Rien n’a été écrit.' };
    } else if (e instanceof ApiError && e.status === 422 && e.body?.issues) {
      state.issues = e.body.issues;
      state.message = { kind: 'error', text: 'La configuration est invalide : corrigez-la avant d’enregistrer.' };
    } else {
      state.message = { kind: 'error', text: `Enregistrement impossible : ${e.message}` };
    }
  } finally {
    state.saving = false;
    state.draw();
  }
}

function discard() {
  state.doc = JSON.parse(state.base);
  state.message = null;
  state.issues = [];
  validateSoon();
}

function build() {
  const info = state.info;
  if (!info.available) return [banner('error', info.reason || 'Éditeur indisponible.')];

  const dirty = isDirty();
  const canSave = dirty && !hasIssues() && !state.validating && !state.saving && info.writable && !state.apiUnavailable;
  const out = [h('div', { class: 'page-head' },
    h('h1', {}, 'Configuration LLM'),
    dirty ? pill('amber', 'Modifications non enregistrées', { dot: true }) : pill('green', 'À jour', { dot: true }),
    hasIssues() && pill('red', `${state.issues.length} erreur(s)`, { dot: true }),
    h('span', { class: 'spacer' }),
    h('button', { onclick: () => load(true) }, icon('refresh', 14), 'Recharger'),
    h('button', { disabled: !dirty || state.saving, onclick: discard }, icon('undo', 14), 'Annuler'),
    h('button', { class: 'primary', disabled: !canSave, onclick: save }, icon('save', 14), state.saving ? 'Enregistrement…' : 'Enregistrer'))];

  if (!info.writable) out.push(banner('error', 'Le dossier de configuration n’est pas accessible en écriture.'));
  if (state.apiUnavailable) out.push(banner('info',
    'Mode brouillon : l’API de configuration LLM n’est pas encore disponible. Les changements restent dans cette page ; validation et enregistrement seront activés avec l’API.'));
  if (info.parse_error) out.push(banner('error', `Le fichier actuel est illisible (${info.parse_error}). Enregistrer le remplacera ; l’ancienne version devrait être conservée par le serveur.`));
  if (info.has_yaml_comments) out.push(banner('info',
    'Les commentaires YAML ne seront pas conservés à l’enregistrement ; la version précédente reste sauvegardée dans l’historique.'));
  if (state.message) out.push(banner(state.message.kind, state.message.text,
    state.conflict && h('button', { onclick: () => load(false) }, 'Recharger (abandonne mes modifications)')));
  if (state.doc.enabled === true) out.push(banner('info',
    'Le classement LLM est activé. Selon les réglages ci-dessous, le contenu de messages peut être transmis au service configuré.'));
  if (state.doc.enabled === true && state.doc.apply === true) out.push(banner('error',
    'L’application automatique est activée : les propositions du LLM pourront entraîner des déplacements de messages, sous réserve des garde-fous du moteur.'));

  out.push(h('div', { class: 'columns' },
    h('section', { class: 'box' },
      h('h3', {}, 'Service'),
      h('div', { class: 'pop-grid' },
        textField('URL de l’API chat/completions', 'url', 'Le contenu de messages peut être envoyé à cette adresse.', { placeholder: 'https://…/v1/chat/completions' }),
        textField('Variable contenant la clé API', 'api_key_env', 'Saisir le nom de la variable uniquement, jamais la clé elle-même.', { optional: true, placeholder: 'OPENAI_API_KEY' })),
      toggle('Activer le classement LLM', 'enabled', 'Quand cette option est désactivée, le moteur ne classe pas les messages avec le LLM.'),
      h('p', { class: 'warning' }, 'CONFIDENTIALITÉ : l\'expéditeur, le destinataire, le sujet et le début du corps (tronqué) des messages sans règles sont envoyés à `url`.'),
      h('p', {}, 'Un compte peut être exclu avec `llm: false` dans accounts.yaml.')),
    h('section', { class: 'box' },
      h('h3', {}, 'Comportement'),
      toggle('Appliquer les décisions', 'apply', 'Sinon, les décisions sont seulement proposées et journalisées.', true),
      h('div', { class: 'pop-grid' },
        numberField('Confiance minimale', 'min_confidence', 0.7, { min: 0, max: 1, step: 0.05, hint: 'Entre 0 et 1.' }),
        numberField('Appels maximum par cycle', 'max_calls_per_run', 100, { min: 1, step: 1 }),
        numberField('Délai maximum (secondes)', 'timeout_seconds', 60, { min: 1, step: 1 }),
        numberField('Relances après limite de débit', 'rate_limit_max_retries', 2, { min: 0, max: 10, step: 1 }),
        numberField('Délai initial entre relances (secondes)', 'rate_limit_initial_delay', 5, { min: 0, max: 300, step: 1 }),
        field('Format de réponse', h('select', {
          disabled: !state.info.writable,
          onchange: (e) => setRoot('response_format', e.target.value),
        },
        ['json_object', 'json_schema', 'none'].map((value) =>
          h('option', { value, selected: (state.doc.response_format ?? 'json_object') === value }, value)))),
        field('Paramètre temperature', h('select', {
          disabled: !state.info.writable,
          onchange: (e) => {
            if (e.target.value === 'unset') delete state.doc.temperature;
            else if (e.target.value === 'false') state.doc.temperature = false;
            else state.doc.temperature = Number(state.doc.temperature) || 0.7;
            changed();
          },
        },
        h('option', { value: 'unset', selected: state.doc.temperature === undefined }, 'Défaut du moteur (0)'),
        h('option', { value: 'false', selected: state.doc.temperature === false }, 'Ne pas envoyer'),
        h('option', { value: 'number', selected: typeof state.doc.temperature === 'number' }, 'Valeur numérique'))),
        typeof state.doc.temperature === 'number' && numberField('Valeur temperature', 'temperature', 0.7, { min: 0, max: 2, step: 0.1 }))),
    modelList()));

  out.push(h('section', { class: 'box' },
    h('h3', {}, 'Limites du contenu transmis (caractères)'),
    h('div', { class: 'pop-grid' },
      ...['from', 'subject', 'body'].map((key) => field(
        { from: 'Expéditeur et destinataire', subject: 'Sujet', body: 'Corps du message' }[key],
        h('input', {
          type: 'number',
          min: 0,
          step: 1,
          value: state.doc.truncation[key] ?? { from: 300, subject: 500, body: 4000 }[key],
          disabled: !info.writable,
          onchange: (e) => {
            const value = Number(e.target.value);
            if (e.target.value !== '' && Number.isInteger(value) && value >= 0) setNested('truncation', key, value);
          },
        }))))));

  out.push(h('section', { class: 'box' },
    h('h3', {}, 'Instruction système (facultative)'),
    h('textarea', {
      rows: 4,
      style: 'width:100%; min-height:90px',
      value: state.doc.system_prompt ?? '',
      placeholder: 'Instructions complémentaires données au modèle…',
      disabled: !info.writable,
      onchange: (e) => setRoot('system_prompt', e.target.value, true),
    }),
    h('p', { class: 'sub' }, 'Ce texte participe à la configuration de prompt et peut invalider les classifications conservées en cache.')));

  out.push(h('section', { class: 'box' },
    h('div', { class: 'rule-head' },
      h('h3', { style: 'margin:0' }, 'Catégories'),
      h('span', { class: 'spacer' }),
      h('button', {
        disabled: !info.writable,
        onclick: () => { state.doc.categories.push({ name: '', folder: '', action: 'move', description: '' }); changed(); },
      }, icon('plus', 14), 'Ajouter une catégorie')),
    h('p', { class: 'sub' }, 'Le modèle ne peut choisir que parmi ces catégories. Chaque catégorie correspond à une action et à un dossier.'),
    state.doc.categories.length
      ? h('div', { class: 'rules' }, state.doc.categories.map(categoryCard))
      : h('p', { class: 'sub' }, 'Aucune catégorie configurée.')));

  if (state.issues.length) out.push(h('section', { class: 'box' },
    h('h3', {}, state.validating ? 'Validation en cours…' : 'Erreurs de validation'),
    state.issues.map((issue) => h('div', { class: 'issue' },
      issue.path && h('code', {}, issue.path), ' ', issue.message))));
  if (state.warnings.length) out.push(h('section', { class: 'box' },
    h('h3', {}, 'Avertissements'),
    state.warnings.map((warning) => h('div', { class: 'warning' },
      warning.path && h('code', {}, warning.path), ' ', warning.message))));

  out.push(h('details', { class: 'panel yaml' },
    h('summary', {}, 'YAML qui sera écrit'),
    state.yaml ? h('pre', {}, state.yaml) : h('p', { class: 'sub' }, 'Disponible dès que la configuration est valide.')));
  return out;
}

export async function llmView(params, token, show) {
  if (!state.loaded) await load();
  state.draw = () => show(token, ...build());
  state.draw();
}

window.addEventListener('beforeunload', (e) => {
  if (isDirty()) { e.preventDefault(); e.returnValue = ''; }
});

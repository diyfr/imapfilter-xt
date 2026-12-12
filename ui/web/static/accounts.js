// Éditeur de accounts.yaml. Les secrets IMAP restent dans l'environnement du moteur.
import { h, api, send, ApiError, icon, pill, deepCopy } from './lib.js';

const state = {
  info: null,
  accounts: [],
  editing: null,
  revision: '',
  base: '',
  issues: [],
  warnings: [],
  yaml: '',
  message: null,
  conflict: false,
  saving: false,
  validating: false,
  loaded: false,
  draw: () => {},
};

const doc = () => ({ version: 1, accounts: state.accounts });
const isDirty = () => state.loaded && JSON.stringify(doc()) !== state.base;
const canEdit = () => state.info?.available && state.info?.writable;

const newAccount = () => ({
  id: '',
  server: '',
  username: '',
  mailbox: 'INBOX',
  secret_env: '',
  ssl: true,
  tls_verify: true,
  expunge: true,
});

function banner(kind, text) {
  return h('div', { class: `banner ${kind}`, role: kind === 'error' ? 'alert' : 'status' }, text);
}

function issueList(kind, heading, issues) {
  if (!issues.length) return null;
  return h('div', { class: `banner ${kind}` },
    h('strong', {}, heading),
    h('ul', {}, issues.map((issue) => h('li', {}, `${issue.path}: ${issue.message}`))));
}

function setLoaded(info) {
  state.info = info;
  state.revision = info.revision ?? 'absent';
  state.accounts = Array.isArray(info.doc?.accounts) ? deepCopy(info.doc.accounts) : [];
  state.base = JSON.stringify(doc());
  state.issues = info.issues ?? [];
  state.warnings = info.warnings ?? [];
  state.yaml = info.parse_error || state.issues.length ? '' : (info.yaml ?? '');
  state.conflict = false;
  state.message = null;
  state.loaded = true;
}

async function load(confirmLoss = false) {
  if (confirmLoss && isDirty() && !confirm('Abandonner les modifications non enregistrées et recharger accounts.yaml ?')) return;
  try {
    setLoaded(await api('/api/accounts'));
  } catch (e) {
    state.message = { kind: 'error', text: `Chargement impossible : ${e.message}` };
    if (!state.loaded) throw e;
  }
  state.draw();
}

let validateTimer;
let validateSeq = 0;

function validateSoon() {
  clearTimeout(validateTimer);
  state.validating = true;
  state.draw();
  validateTimer = setTimeout(async () => {
    const seq = ++validateSeq;
    try {
      const res = await send('POST', '/api/accounts/validate', { doc: doc() });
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

function editAccount(index = -1, value = newAccount()) {
  if (!canEdit()) return;
  state.editing = { index, value: deepCopy(value) };
  state.message = null;
  state.draw();
}

function saveAccount(form) {
  if (!form.reportValidity()) return;
  const account = state.editing.value;
  const duplicate = state.accounts.some((item, index) => index !== state.editing.index && item.id === account.id);
  if (duplicate) {
    state.message = { kind: 'error', text: `Un compte nommé « ${account.id} » existe déjà.` };
    state.draw();
    return;
  }
  if (state.editing.index < 0) state.accounts.push(account);
  else state.accounts[state.editing.index] = account;
  state.editing = null;
  state.message = null;
  validateSoon();
}

function inputField(label, key, { type = 'text', hint, optional = false, ...attrs } = {}) {
  const account = state.editing.value;
  return h('label', { class: 'fld' },
    h('span', {}, label),
    h('input', {
      type,
      value: account[key] ?? '',
      disabled: !canEdit(),
      ...attrs,
      oninput: (e) => {
        if (optional && e.target.value === '') delete account[key];
        else account[key] = type === 'number' && e.target.value !== '' ? Number(e.target.value) : e.target.value;
      },
    }),
    hint && h('span', { class: 'sub' }, hint));
}

function toggleField(label, key, hint, inverted = false) {
  const account = state.editing.value;
  const checked = inverted ? account[key] === false : account[key] !== false;
  return h('label', { class: 'fld' },
    h('span', {}, label),
    h('span', { class: 'switch' },
      h('input', {
        type: 'checkbox',
        checked,
        disabled: !canEdit(),
        onchange: (e) => {
          if (inverted) {
            if (e.target.checked) account[key] = false;
            else delete account[key];
          } else account[key] = e.target.checked;
        },
      }),
      h('span', { class: 'slider' })),
    hint && h('span', { class: 'sub' }, hint));
}

function editor() {
  const account = state.editing.value;
  const form = h('form', {
    onsubmit: (e) => {
      e.preventDefault();
      saveAccount(form);
    },
  },
  h('div', { class: 'pop-grid' },
    inputField('Identifiant', 'id', {
      required: true,
      pattern: '[A-Za-z0-9_-]+',
      maxlength: 64,
      placeholder: 'ex. personnel',
      hint: 'Lettres, chiffres, _ et -.',
    }),
    inputField('Serveur IMAP', 'server', {
      required: true,
      maxlength: 253,
      placeholder: 'imap.exemple.fr',
    }),
    inputField('Utilisateur', 'username', {
      required: true,
      maxlength: 500,
      placeholder: 'adresse ou identifiant IMAP',
    }),
    inputField('Boîte à traiter', 'mailbox', {
      required: true,
      maxlength: 500,
      placeholder: 'INBOX',
    }),
    inputField('Port', 'port', { type: 'number', optional: true, min: 1, max: 65535, step: 1, hint: 'Par défaut : 993 avec SSL, 143 sans SSL.' }),
    inputField('UIDVALIDITY de repli', 'uidvalidity', {
      type: 'number',
      optional: true,
      min: 1,
      max: 4294967295,
      step: 1,
      hint: 'Normalement détectée automatiquement.',
    }),
    inputField('Variable contenant le secret', 'secret_env', {
      required: true,
      pattern: '[A-Za-z_][A-Za-z0-9_]*',
      maxlength: 128,
      placeholder: 'MAILFILTER_IMAP_PERSONNEL',
      hint: 'Seul le nom de la variable est stocké, jamais le mot de passe.',
    })),
  h('div', { class: 'pop-grid', style: 'margin-top:10px' },
    toggleField('Utiliser SSL/TLS', 'ssl', 'Désactivez seulement si le serveur impose une connexion sans SSL.'),
    toggleField('Vérifier le certificat TLS', 'tls_verify', 'À désactiver uniquement pour un certificat auto-signé.'),
    toggleField('Créer les dossiers cibles manquants', 'create_folders', 'Autorise le moteur à créer les dossiers de destination.'),
    toggleField('Purger les messages marqués \\Deleted après déplacement', 'expunge', 'La purge supprime aussi les autres messages déjà marqués \\Deleted. Désactivez pour les laisser dans la boîte source.'),
    toggleField('Exclure ce compte du classement LLM', 'llm', 'Les règles continuent de s’appliquer.', true)),
  h('div', { class: 'pop-foot' },
    h('button', { type: 'button', onclick: () => { state.editing = null; state.draw(); } }, 'Annuler'),
    h('button', { type: 'submit', class: 'primary' }, 'Ajouter au brouillon')));

  if (state.editing.index >= 0) {
    const submit = form.querySelector('button[type="submit"]');
    submit.textContent = 'Appliquer au brouillon';
  }
  return h('section', { class: 'box' },
    h('h3', {}, state.editing.index < 0 ? 'Nouveau compte' : `Modifier « ${account.id || 'compte'} »`),
    form);
}

function accountCard(account, index) {
  const details = [
    `${account.username} · ${account.server}${account.port ? `:${account.port}` : ''}`,
    `Boîte : ${account.mailbox || 'INBOX'}`,
    `Variable secrète : ${account.secret_env || 'non définie'}`,
  ];
  return h('article', { class: 'rule-card' },
    h('div', { class: 'rule-head' },
      h('span', { class: 'rank' }, index + 1),
      h('strong', {}, account.id || 'Compte sans identifiant'),
      pill(account.ssl === false ? 'amber' : 'green', account.ssl === false ? 'Sans SSL' : 'SSL/TLS'),
      account.llm === false && pill('gray', 'LLM exclu'),
      account.create_folders === true && pill('blue', 'Création de dossiers'),
      account.expunge === false && pill('amber', 'Purge désactivée'),
      h('span', { class: 'spacer' }),
      h('button', { disabled: !canEdit(), onclick: () => editAccount(index, account) }, icon('pencil', 13), 'Modifier'),
      h('button', {
        disabled: !canEdit(),
        onclick: () => {
          if (!confirm(`Supprimer le compte « ${account.id} » du brouillon ?`)) return;
          state.accounts.splice(index, 1);
          state.message = null;
          validateSoon();
        },
      }, icon('trash', 14), 'Supprimer')),
    h('div', { class: 'rule-body' },
      h('div', {}, details.map((detail) => h('div', { class: 'sub' }, detail))),
      h('div', { class: 'rule-action' },
        h('div', { class: 'sub' }, account.tls_verify === false ? 'Certificat TLS non vérifié' : 'Certificat TLS vérifié'),
        h('div', { class: 'sub' }, account.uidvalidity ? `UIDVALIDITY de repli : ${account.uidvalidity}` : 'UIDVALIDITY détectée automatiquement'))));
}

async function save() {
  if (state.saving || state.validating || state.issues.length || !isDirty() || !canEdit()) return;
  state.saving = true;
  state.message = null;
  state.draw();
  try {
    const result = await send('PUT', '/api/accounts', { doc: doc(), revision: state.revision });
    state.revision = result.revision;
    state.base = JSON.stringify(doc());
    state.yaml = result.yaml ?? state.yaml;
    state.info = { ...state.info, exists: true, has_yaml_comments: false };
    state.conflict = false;
    state.message = {
      kind: 'ok',
      text: result.backup ? `Configuration enregistrée. Ancienne version sauvegardée : ${result.backup}` :
        result.unchanged ? 'La configuration est déjà à jour.' : 'Configuration enregistrée.',
    };
  } catch (e) {
    if (e instanceof ApiError && e.status === 409) {
      state.conflict = true;
      state.message = { kind: 'error', text: `${e.message}. Rechargez pour obtenir la dernière version.` };
    } else {
      state.message = { kind: 'error', text: `Enregistrement impossible : ${e.message}` };
    }
  } finally {
    state.saving = false;
    state.draw();
  }
}

function build() {
  if (!state.loaded) return [banner('info', 'Chargement de accounts.yaml…')];
  const out = [h('div', { class: 'page-head' },
    h('h1', {}, 'Comptes'),
    h('span', { class: 'count-badge' }, state.accounts.length),
    isDirty() ? pill('amber', 'Modifications non enregistrées', { dot: true }) : pill('green', 'À jour'),
    h('span', { class: 'spacer' }),
    h('button', {
      disabled: !canEdit() || state.editing != null,
      onclick: () => editAccount(),
    }, icon('plus', 14), 'Ajouter un compte'),
    h('button', {
      disabled: !canEdit() || !isDirty() || state.validating || state.issues.length > 0 || state.saving,
      onclick: save,
    }, icon('save', 14), state.saving ? 'Enregistrement…' : 'Enregistrer'),
    h('button', {
      disabled: state.saving,
      onclick: () => load(true),
    }, icon('refresh', 14), 'Recharger'))];

  if (state.info?.reason) out.push(banner('error', state.info.reason));
  if (state.info?.parse_error) out.push(banner('error', `YAML illisible : ${state.info.parse_error}. Vous pouvez remplacer le fichier en préparant une configuration valide.`));
  if (!state.info?.writable && state.info?.available) out.push(banner('error', 'Le dossier de configuration ne permet pas l’écriture.'));
  if (state.info?.has_yaml_comments) out.push(banner('warning', 'Les commentaires YAML ne seront pas conservés lors de l’enregistrement ; la version remplacée est sauvegardée dans l’historique.'));
  if (state.message) out.push(banner(state.message.kind, state.message.text));
  if (state.conflict) out.push(h('button', { onclick: () => load(true) }, 'Recharger la version actuelle'));
  if (state.validating) out.push(banner('info', 'Validation de la configuration…'));
  out.push(issueList('error', 'Erreurs de validation', state.issues));
  out.push(issueList('warning', 'Avertissements', state.warnings));
  if (state.editing) out.push(editor());
  out.push(state.accounts.length
    ? h('div', { class: 'rules' }, state.accounts.map(accountCard))
    : h('div', { class: 'panel empty' }, 'Aucun compte configuré. Ajoutez-en un pour pouvoir enregistrer accounts.yaml.'));
  if (state.yaml) out.push(h('details', { class: 'box' },
    h('summary', {}, 'Aperçu YAML généré'),
    h('pre', {}, state.yaml)));
  return out;
}

export async function accountsView(params, token, show) {
  state.draw = () => show(token, ...build());
  if (!state.loaded) await load();
  else state.draw();
}

window.addEventListener('beforeunload', (e) => {
  if (isDirty() || state.editing) { e.preventDefault(); e.returnValue = ''; }
});

// Utilitaires partagés par les vues. Tout le contenu passe par des nœuds texte, jamais par innerHTML.

export function h(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
    if (k === 'class') e.className = v;
    else if (k === 'value') e.value = v;
    else if (k === 'checked') e.checked = !!v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat(Infinity)) {
    if (kid == null || kid === false) continue;
    e.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
  }
  return e;
}

// Comme h() : ignore null/false (utile pour les blocs conditionnels) et transforme le reste en nœuds.
export function setChildren(el, ...kids) {
  el.replaceChildren(...kids.flat(Infinity)
    .filter((k) => k != null && k !== false)
    .map((k) => (k.nodeType ? k : document.createTextNode(String(k)))));
}

export function fmtDate(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleString('fr-FR', { dateStyle: 'short', timeStyle: 'medium' });
}

export class ApiError extends Error {
  constructor(message, status, body) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

async function request(url, init) {
  const resp = await fetch(url, { credentials: 'include', ...init });
  // Session expirée (modes password / oidc) : on retourne à la connexion en gardant la page visée.
  if (resp.status === 401 && resp.headers.get('X-Auth-Mode')) {
    sessionStorage.setItem('ifxt-hash', location.hash);
    location.assign('/auth/login');
    return new Promise(() => {});
  }
  let body = null;
  try { body = await resp.json(); } catch { /* corps non JSON */ }
  if (!resp.ok) throw new ApiError(body?.error || `${resp.status} ${resp.statusText}`, resp.status, body);
  return body;
}

export function api(path, params) {
  const url = new URL(path, location.href);
  for (const [k, v] of params ?? []) if (v !== '') url.searchParams.append(k, v);
  return request(url, { headers: { Accept: 'application/json' } });
}

// Écriture JSON ; l'en-tête personnalisé est exigé par le serveur (protection contre les requêtes inter-sites).
export function send(method, path, payload) {
  return request(new URL(path, location.href), {
    method,
    headers: { Accept: 'application/json', 'Content-Type': 'application/json', 'X-Requested-With': 'mailfilter-ui' },
    body: JSON.stringify(payload),
  });
}

let facetsPromise;
export function facets() {
  facetsPromise ??= api('/api/facets').catch((e) => { facetsPromise = undefined; throw e; });
  return facetsPromise;
}

export const deepCopy = (x) => JSON.parse(JSON.stringify(x));

/* ---------- icônes (SVG en ligne, tracés simples) ---------- */

const SVG_NS = 'http://www.w3.org/2000/svg';
const P = (d) => ['path', { d }];
const ICONS = {
  list: [P('M4 6h16M4 12h16M4 18h10')],
  scroll: [P('M6 4h12v16H6z'), P('M9 9h6M9 13h6M9 17h3')],
  chart: [P('M5 20V11M12 20V4M19 20v-6')],
  sliders: [P('M4 7h8M18 7h2M4 17h2M12 17h8'), ['circle', { cx: 15, cy: 7, r: 2.5 }], ['circle', { cx: 9, cy: 17, r: 2.5 }]],
  filter: [P('M4 5h16l-6 8v5l-4 2v-7z')],
  search: [['circle', { cx: 11, cy: 11, r: 6 }], P('M20 20l-4.2-4.2')],
  download: [P('M12 4v11M7.5 11 12 15.5 16.5 11M5 20h14')],
  plus: [P('M12 5v14M5 12h14')],
  x: [P('M6 6l12 12M18 6 6 18')],
  chevL: [P('M15 6l-6 6 6 6')],
  chevR: [P('M9 6l6 6-6 6')],
  chevsL: [P('M17 6l-6 6 6 6M11 6l-6 6 6 6')],
  chevsR: [P('M7 6l6 6-6 6M13 6l6 6-6 6')],
  up: [P('M12 19V6M6.5 11.5 12 6l5.5 5.5')],
  down: [P('M12 5v13M6.5 12.5 12 18l5.5-5.5')],
  sortUp: [P('M7 14l5-5 5 5')],
  sortDown: [P('M7 10l5 5 5-5')],
  clock: [['circle', { cx: 12, cy: 12, r: 8 }], P('M12 8v4.5l3 1.5')],
  user: [['circle', { cx: 12, cy: 8, r: 3.5 }], P('M5 20c.8-3.6 3.6-5.5 7-5.5s6.2 1.9 7 5.5')],
  mail: [['rect', { x: 3.5, y: 5.5, width: 17, height: 13, rx: 2 }], P('M4 7.5l8 6 8-6')],
  text: [P('M5 7h14M5 12h14M5 17h9')],
  route: [['circle', { cx: 6, cy: 6, r: 2 }], ['circle', { cx: 18, cy: 18, r: 2 }], P('M8 6h6a3 3 0 0 1 0 6h-4a3 3 0 0 0 0 6h6')],
  tag: [P('M3.5 12.5V4.5h8l9 9-8 8z'), ['circle', { cx: 8, cy: 9, r: 1.2 }]],
  check: [['circle', { cx: 12, cy: 12, r: 8 }], P('M8.5 12.2l2.5 2.5 4.5-5')],
  folder: [P('M3.5 7.5h6l2 2h9v9h-17z')],
  history: [P('M4 12a8 8 0 1 0 2.6-5.9M4 5v4h4'), P('M12 8v4l2.5 1.5')],
  refresh: [P('M19 8a8 8 0 0 0-14 1M5 4v5h5M5 16a8 8 0 0 0 14-1M19 20v-5h-5')],
  copy: [['rect', { x: 8.5, y: 8.5, width: 11, height: 11, rx: 2 }], P('M15.5 8.5v-2a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2')],
  trash: [P('M5 7h14M10 7V5h4v2M7 7l1 12h8l1-12M10.5 11v5M13.5 11v5')],
  pencil: [P('M5 19l1-4L16.5 4.5l3 3L9 18z M14.5 6.5l3 3')],
  save: [P('M5 4h11l3 3v13H5z'), P('M8 4v5h7V4M8 20v-6h8v6')],
  undo: [P('M9 7 4.5 11.5 9 16M5 11.5h9a5 5 0 0 1 0 10')],
  alert: [P('M12 4 3 19h18z M12 10v4M12 16.5v.1')],
  mailbox: [P('M4 8a4 4 0 0 1 4-4h8a4 4 0 0 1 4 4v10H4z'), P('M4 13h5l1.5 2h3L15 13h5')],
  logo: [P('M4 7a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2z'), P('M4 8l8 5 8-5')],
  logout: [P('M10 5H6.5A2.5 2.5 0 0 0 4 7.5v9A2.5 2.5 0 0 0 6.5 19H10'), P('M15 8l4 4-4 4M19 12H9')],
  llm: [P('M12 2a10 10 0 1 0 10 10A10 10 0 0 0 12 2zm1.5 14.5h-3v-3h3zm0-4.5h-3V7h3z')],
};

export function   icon(name, size = 15) {
  const svg = document.createElementNS(SVG_NS, 'svg');
  for (const [k, v] of Object.entries({ viewBox: '0 0 24 24', width: size, height: size, fill: 'none', stroke: 'currentColor',
    'stroke-width': 1.7, 'stroke-linecap': 'round', 'stroke-linejoin': 'round', 'aria-hidden': 'true', class: 'icon' })) svg.setAttribute(k, v);
  for (const [tag, attrs] of ICONS[name] ?? []) {
    const el = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
    svg.append(el);
  }
  return svg;
}

// Pastille colorée : color ∈ gray, green, blue, purple, amber, red, teal, pink.
export function pill(color, text, { dot = false, title } = {}) {
  return h('span', { class: `pill c-${color}${dot ? ' pdot' : ''}`, title }, text);
}

export function relTime(iso, now = Date.now()) {
  const t = new Date(iso).getTime();
  if (!iso || Number.isNaN(t)) return '';
  const s = Math.max(0, Math.round((now - t) / 1000));
  if (s < 60) return 'à l’instant';
  if (s < 3600) return `il y a ${Math.round(s / 60)} min`;
  if (s < 86400) return `il y a ${Math.round(s / 3600)} h`;
  return `il y a ${Math.round(s / 86400)} j`;
}

// Date courte pour les tableaux : « 10/12 07:57 » (avec l'année si ce n'est pas l'année en cours).
export function fmtShort(iso) {
  const d = new Date(iso);
  if (!iso || Number.isNaN(d.getTime())) return '—';
  const opts = { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' };
  if (d.getFullYear() !== new Date().getFullYear()) opts.year = '2-digit';
  return d.toLocaleString('fr-FR', opts).replace(',', '');
}

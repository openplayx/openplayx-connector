// Shared runtime of the platform manager pages: API, state, routing and the
// few widgets every page uses. Pages register themselves with page().
export const t = (key, vars) => opxI18n.t(key, vars);

/* ---- DOM ---- */
const SVG = 'http://www.w3.org/2000/svg';
// h('div.card', {onclick, data: {x: 1}}, 'text', child, [children], null)
export function h(tag, props, ...children) {
  if (props instanceof Node || typeof props !== 'object' || props === null || Array.isArray(props)) {
    children.unshift(props);
    props = {};
  }
  const [name, ...classes] = tag.split('.');
  const el = document.createElement(name || 'div');
  if (classes.length) el.className = classes.join(' ');
  for (const [key, value] of Object.entries(props)) {
    if (value === undefined || value === null || value === false) continue;
    if (key.startsWith('on')) el.addEventListener(key.slice(2), value);
    else if (key === 'data') Object.assign(el.dataset, value);
    else if (key === 'class') el.className += ' ' + value;
    else if (key in el && typeof el[key] !== 'object') el[key] = value;
    else el.setAttribute(key, value === true ? '' : value);
  }
  append(el, children);
  return el;
}
function append(el, children) {
  for (const child of children.flat(Infinity)) if (child !== null && child !== undefined && child !== false) el.append(child);
}
export function icon(name) {
  const svg = document.createElementNS(SVG, 'svg'), use = document.createElementNS(SVG, 'use');
  svg.setAttribute('class', 'opx-icon');
  svg.setAttribute('aria-hidden', 'true');
  use.setAttribute('href', '#i-' + name);
  svg.append(use);
  return svg;
}

/* ---- API ---- */
let csrf = '', activity = true;
for (const event of ['pointerdown', 'keydown', 'input', 'wheel']) document.addEventListener(event, () => { activity = true; }, {passive: true});
export class ApiError extends Error {
  constructor(message, code, status) { super(message); this.code = code; this.status = status; }
}
// api('platform') reads; api('platform/x', {...}) writes. Errors carry .code.
export async function api(path, body) {
  const write = body !== undefined, headers = {'Accept-Language': opxI18n.locale()};
  // Only real interaction renews the session; background polling stays idle.
  if (activity || write) headers['X-OPX-Session-Activity'] = '1';
  activity = false;
  if (write) {
    headers['Content-Type'] = 'application/json';
    headers['X-CSRF-Token'] = csrf;
    if (path.startsWith('platform')) headers['X-OPX-Platform-Environment'] = store.platform?.environment || 'production';
  }
  let response, data;
  try {
    response = await fetch('/api/' + path, {method: write ? 'POST' : 'GET', credentials: 'same-origin', redirect: 'error', headers, body: write ? JSON.stringify(body) : undefined});
    data = await response.json();
  } catch { throw new ApiError(t('shell.unreachable'), 'unreachable', 0); }
  if (!response.ok) {
    if (response.status === 401 && path !== 'login') signedOut();
    throw new ApiError(data.error && opxI18n.has('codes.' + data.error) ? t('codes.' + data.error) : data.message || t('shell.failed'), data.error, response.status);
  }
  return data;
}

/* ---- State ---- */
// store.platform is GET /api/platform, refreshed every 5 s and after writes.
export const store = {platform: null, needsPassword: false, signedIn: false};
let epoch = 0;
const watchers = new Set();
export function setPlatform(view) {
  epoch++;
  store.platform = view;
  for (const watcher of [...watchers]) watcher();
  document.dispatchEvent(new Event('opx:state'));
}
export async function refresh() {
  const started = epoch, view = await api('platform');
  if (started === epoch) setPlatform(view);
}
// write posts to a platform endpoint that answers with the whole view.
export async function write(path, body = {}) {
  epoch++;
  const view = await api('platform/' + path, body);
  setPlatform(view);
  return view;
}
export const services = () => (store.platform?.services || []).filter(s => !s.deleted);
export const service = id => services().find(s => s.id === id);

/* ---- Session ---- */
export async function login(password) {
  const data = await api('login', {password});
  await begin(data);
}
export async function logout() { await api('logout', {}); signedOut(); }
export async function begin(session) {
  csrf = session.csrfToken;
  store.needsPassword = session.needsPassword;
  store.signedIn = true;
  await refresh();
  document.dispatchEvent(new Event('opx:session'));
  open();
}
export function signedOut() {
  csrf = '';
  store.signedIn = false;
  store.platform = null;
  document.dispatchEvent(new Event('opx:session'));
  open();
}

/* ---- Routing ---- */
// page('#/services/:id', {nav: 'services', title: 'services.title', wizard: false, render(ctx) {...}})
// render returns a node. ctx = {params, query, live, cleanup}:
//   live(fn): a node that is rebuilt by fn() when the platform state changes and
//             fn's data differs; use it for status parts, never around inputs.
//   cleanup(fn): runs when the user leaves the page (timers, polling).
const pages = [];
export function page(pattern, definition) {
  const names = [];
  const expression = new RegExp('^' + pattern.replace(/:(\w+)/g, (_, name) => { names.push(name); return '([^/]+)'; }) + '$');
  pages.push({...definition, expression, names});
}
let leave = [];
let guard = null;
// setGuard lets the shell redirect (sign-in, first-run wizard).
export function setGuard(fn) { guard = fn; }
export function go(hash, replace = false) {
  if (location.hash === hash) return open();
  if (replace) { history.replaceState(null, '', hash); open(); } else location.hash = hash;
}
export function open() {
  const redirect = guard?.(location.hash);
  if (redirect && redirect !== location.hash) { history.replaceState(null, '', redirect); }
  const [path, search = ''] = (location.hash || '#/overview').split('?');
  let match = null, current = null;
  for (const candidate of pages) if ((match = candidate.expression.exec(path))) { current = candidate; break; }
  if (!current) return go('#/overview', true);
  for (const fn of leave) fn();
  leave = [];
  const cleanup = fn => leave.push(fn);
  const ctx = {params: Object.fromEntries(current.names.map((name, i) => [name, decodeURIComponent(match[i + 1])])), query: new URLSearchParams(search), cleanup, live: fn => live(fn, cleanup)};
  notice('');
  const root = document.getElementById('page');
  root.replaceChildren(current.render(ctx));
  document.title = t(current.title) + ' · OpenPlayX Connector';
  document.dispatchEvent(new CustomEvent('opx:page', {detail: current}));
  window.scrollTo(0, 0);
  root.querySelector('h1')?.focus({preventScroll: true});
}
function live(fn, cleanup) {
  const holder = h('div.mgr-live');
  let last = null;
  const update = () => {
    if (!store.platform) return;
    const scratch = document.createElement('div');
    append(scratch, [fn()]);
    // Rebuild only on a visible change, so focus and hover survive polling.
    if (scratch.innerHTML === last) return;
    last = scratch.innerHTML;
    holder.replaceChildren(...scratch.childNodes);
  };
  watchers.add(update);
  cleanup(() => watchers.delete(update));
  update();
  return holder;
}
window.addEventListener('hashchange', () => open());
document.addEventListener('opx:langchange', () => open());

/* ---- Widgets ---- */
// Text for the notice bar; kind: info | success | warning | destructive.
export function notice(text, kind = 'info') {
  const bar = document.getElementById('notice');
  bar.textContent = text;
  bar.dataset.variant = kind;
  bar.hidden = !text;
  if (text) bar.scrollIntoView({block: 'nearest'});
}
// act runs a handler with its button disabled and shows failures in the notice bar.
export function act(fn) {
  return async event => {
    event?.preventDefault?.();
    const button = event?.submitter || event?.currentTarget;
    if (button?.dataset?.busy) return;
    if (button?.tagName === 'BUTTON') { button.dataset.busy = '1'; button.disabled = true; }
    try { await fn(event); } catch (error) { notice(error.message, 'destructive'); } finally {
      if (button?.tagName === 'BUTTON') {
        delete button.dataset.busy;
        button.disabled = false;
        // Disabling dropped the keyboard focus; give it back unless it moved on.
        if (button.isConnected && document.activeElement === document.body) button.focus({preventScroll: true});
      }
    }
  };
}
// variant: '' primary | outline | ghost; tone: danger
// copyText returns false when the browser refuses; the text in shown, which has
// a tabIndex, is then selected so that the user can copy it by keyboard. Inside
// a dialog, holder must be the dialog: everything else is inert.
export async function copyText(text, holder, shown) {
  try { await navigator.clipboard.writeText(text); return true; } catch { /* plain http on the LAN has no clipboard API */ }
  const area = h('textarea.sr-only', {value: text, readOnly: true, tabIndex: -1, 'aria-hidden': 'true'}), focused = document.activeElement;
  holder.append(area);
  area.select();
  let copied = false;
  try { copied = document.execCommand('copy'); } catch { /* select it for the user instead */ }
  area.remove();
  if (copied) focused?.focus(); else { shown.focus(); getSelection().selectAllChildren(shown); }
  return copied;
}
export function button(label, onclick, {variant = '', tone, size, type = 'button', disabled, iconName} = {}) {
  return h('button.btn', {type, disabled, onclick: onclick && act(onclick), data: {...(variant && {variant}), ...(tone && {tone}), ...(size && {size})}}, iconName && icon(iconName), label);
}
export function linkButton(label, href, {variant = 'outline', size} = {}) {
  return h('a.btn', {href, data: {...(variant && {variant}), ...(size && {size})}}, label);
}
// kind: success | warning | destructive | secondary | info
export const badge = (text, kind = 'secondary') => h('span.badge', {data: {variant: kind}}, text);
export function pageHead(title, hint, ...actions) {
  return h('div.opx-page-head', h('div', h('h1', {tabIndex: -1}, title), hint && h('p', hint)), actions.length ? h('div.opx-actions', actions) : null);
}
export function card(title, hint, ...children) {
  return h('section.card', title && h('header', h('h2', title), hint && h('p', hint)), h('section.opx-stack', children));
}
// field returns {node, input}; options: [[value, label]] makes a select.
export function field(label, {type = 'text', value = '', hint, options, ...props} = {}) {
  const id = 'f' + Math.random().toString(36).slice(2);
  const input = options ? h('select', {id, ...props}, options.map(([v, text]) => h('option', {value: v}, text))) : h('input', {id, type, ...props});
  input.value = value;
  return {node: h('div.field', h('label', {htmlFor: id}, label), input, hint && h('p.opx-small', hint)), input};
}
export function checkbox(label, checked = false, props = {}) {
  const input = h('input', {type: 'checkbox', checked, ...props});
  return {node: h('label.opx-check', input, h('span', label)), input};
}
// One line of a check: number or none, title, detail, state badge.
const stepKinds = {passed: 'success', failed: 'destructive', pending: 'warning', running: 'info', skipped: 'secondary', waiting: 'secondary'};
export function stepRow({number, title, detail, state, label}) {
  return h('div.mgr-step', {data: {state}}, number && h('span.mgr-step-number', number), h('div.mgr-step-text', h('strong', title), detail && h('p', detail)), badge(label || t('shell.step.' + state), stepKinds[state] || 'secondary'));
}
// confirmDialog resolves true or false.
export function confirmDialog({title, body, warning, confirm, cancel = t('shell.cancel'), danger = false}) {
  return new Promise(resolve => {
    const done = value => { dialog.close(); dialog.remove(); resolve(value); };
    const dialog = h('dialog.mgr-dialog', {oncancel: event => { event.preventDefault(); done(false); }},
      h('h2', title), [].concat(body || []).map(text => h('p', text)), warning && h('p.mgr-dialog-warning', warning),
      h('div.opx-actions.end', button(cancel, () => done(false), {variant: 'outline'}), button(confirm, () => done(true), danger ? {variant: 'destructive'} : {})));
    document.body.append(dialog);
    dialog.showModal();
  });
}
export function timeAgo(value) {
  if (!value) return '';
  const seconds = Math.max(0, (Date.now() - new Date(value)) / 1000);
  if (seconds < 60) return t('shell.justNow');
  const format = new Intl.RelativeTimeFormat(opxI18n.locale(), {numeric: 'auto'});
  if (seconds < 3600) return format.format(-Math.round(seconds / 60), 'minute');
  if (seconds < 86400) return format.format(-Math.round(seconds / 3600), 'hour');
  return format.format(-Math.round(seconds / 86400), 'day');
}
// text of a check or error code: codes.<code>, or the code itself.
export function codeText(code, vars) { return opxI18n.has('codes.' + code) ? t('codes.' + code, vars) : code; }

/* ---- Service status, the same words on every page ---- */
// Local, sharing and remote state are three separate facts. Never merge them.
export function localBadge(s) {
  if (s.disabled) return badge(t('state.disabled'));
  const check = s.check;
  if (!check) return badge(t('state.unchecked'));
  if (check.state === 'passed') return badge(t('state.available'), 'success');
  const code = check.steps?.find(step => step.state === 'failed')?.code;
  const key = ['auth_failed', 'password_missing', 'access_denied'].includes(code) ? 'authFailed' : ['connect_failed', 'timeout'].includes(code) ? 'unreachable' : 'checkFailed';
  return badge(t('state.' + key), 'destructive');
}
export function shareBadge(s) {
  if (!s.shared) return badge(t('state.localOnly'));
  if (!store.platform.bound) return badge(t('state.waitingBind'), 'warning');
  return s.synced ? badge(t('state.shared'), 'success') : badge(t('state.syncing'), 'warning');
}
export function remoteBadge(s) {
  if (!s.shared || s.disabled) return badge(t('state.notShared'));
  return s.remote ? badge(t('state.verified'), 'success') : badge(t('state.pending'), 'warning');
}
export const address = s => s.host + ':' + s.port;

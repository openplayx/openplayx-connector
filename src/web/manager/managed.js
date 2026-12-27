// Services this Connector installed: their state in the platform view, and the
// words and badges for it. The pages are service-install.js and service-managed.js.
import {api, badge, codeText, confirmDialog, h, linkButton, button, notice, services, setPlatform, store, t} from './core.js';

export const managed = () => store.platform?.managed || {services: [], bundle: []};
export const managedById = id => managed().services.find(item => item.id === id);
export const managedOf = s => s?.managed ? managedById(s.managed) : null;
// The entry in the service list; it appears shortly after the installation.
export const entryOf = id => services().find(s => s.managed === id);
export const job = () => managed().job;
export const kindName = item => t('install.kind.' + item.kind);

export function setManaged(view) { setPlatform({...store.platform, managed: view}); }
// change posts to a managed endpoint, which answers with the managed view.
export async function change(path, body = {}) { setManaged(await api('platform/managed/' + path, body)); }

// Follows an installation or another operation more closely than the shell does.
export function follow(cleanup, busy) {
  let closed = false, timer = 0;
  const poll = async () => {
    if (busy()) try { const view = await api('platform/managed'); if (!closed) setManaged(view); } catch {}
    if (!closed) timer = setTimeout(poll, 1000);
  };
  timer = setTimeout(poll, 500);
  cleanup(() => { closed = true; clearTimeout(timer); });
}

const phases = {running: 'success', starting: 'info', stopping: 'info', updating: 'info', uninstalling: 'info', degraded: 'warning', failed: 'destructive', stopped: 'secondary'};
export const phaseBadge = item => badge(t('install.phase.' + item.phase), phases[item.phase] || 'secondary');
export const working = item => ['starting', 'stopping', 'updating', 'uninstalling'].includes(item?.phase);

/* ---- Problems ---- */
const debian = {'libfontconfig.so.1': 'libfontconfig1', 'libstdc++.so.6': 'libstdc++6', ffmpeg: 'ffmpeg'};
const alpine = {'libfontconfig.so.1': 'fontconfig', 'libstdc++.so.6': 'libstdc++', ffmpeg: 'ffmpeg'};
// What the user can do about a code: a text, or '' when there is no advice.
export function advice(code, detail) {
  if (code === 'library_missing') {
    const musl = managed().platform?.startsWith('linux-musl'), names = musl ? alpine : debian;
    return t('install.help.library_missing', {command: (musl ? 'sudo apk add ' : 'sudo apt install ') + detail.split(', ').map(name => names[name] || name).join(' ')});
  }
  return opxI18n.has('install.help.' + code) ? t('install.help.' + code) : '';
}
export const problemText = (code, detail) => codeText(code) + (detail ? t('install.about', {detail}) : '');

/* ---- Opening the web page of a service ---- */
const here = () => ['localhost', '127.0.0.1', '[::1]'].includes(location.hostname);
export const pageURL = item => 'http://' + location.hostname + ':' + item.port;
export function openButton(item, variant = 'outline') {
  if (!item.page || item.phase !== 'running') return null;
  const label = t('install.manage.open');
  if (here() && !managed().container || item.lan) return h('a.btn', {href: pageURL(item), target: '_blank', rel: 'noopener noreferrer', data: {...(variant && {variant})}}, label);
  return button(label, async () => {
    if (await askLAN(item, true)) notice(t('install.lan.opened', {name: item.name}), 'success');
  }, {variant});
}
export async function askLAN(item, lan) {
  if (lan && !await confirmDialog({title: t('install.lan.title', {name: item.name}), body: [t('install.lan.body'), managed().container ? t('install.lan.container', {port: item.port}) : ''].filter(Boolean), confirm: t('install.lan.confirm')})) return false;
  await change('lan', {id: item.id, lan});
  return true;
}

/* ---- Which services work together by themselves ---- */
export const inside = (folder, parent) => !!folder && !!parent && (folder === parent || folder.startsWith(parent.replace(/[\\/]+$/, '') + (parent.includes('\\') ? '\\' : '/')));
// The installed library that shows the downloads of this service.
export function playsIn(s) {
  const item = managedOf(s), library = managedById('jellyfin');
  return item?.kind === 'download' && library?.installed && inside(item.folder, library.folder) ? entryOf('jellyfin') : null;
}

export function tabs(current) {
  const tab = (id, href) => h('a', {href, 'aria-current': id === current ? 'page' : null}, t('install.tab.' + id));
  return h('nav.ins-tabs', {'aria-label': t('install.tab.label')}, tab('discover', '#/services/install'), tab('installed', '#/services?tab=installed'), tab('external', '#/services/discover'));
}
export const connectButton = (options = {}) => linkButton(t('install.connect'), '#/services/discover', options);

// The software this page knows: which fields a form needs and what they start with.
import {api, go, h, notice, services, store, t, write} from './core.js';

// auth: account (username + password), apiKey (required), token (Plex), bearer (optional), none
// adapter: this Connector translates the software's own API, so its key stays here.
export const catalog = [
  {id: 'jackett', name: 'Jackett', mark: 'JK', category: 'search', type: 'mcp', port: 9117, path: '', auth: 'apiKey', adapter: true},
  {id: 'prowlarr', name: 'Prowlarr', mark: 'PR', category: 'search', type: 'mcp', port: 9696, path: '', auth: 'apiKey', adapter: true},
  {id: 'qbittorrent', name: 'qBittorrent', mark: 'QB', category: 'download', type: 'mcp', port: 18780, path: '/api/mcp', auth: 'bearer'},
  {id: 'yt-dlp', name: 'yt-dlp', mark: 'YT', category: 'download', type: 'mcp', port: 18800, path: '/mcp', auth: 'bearer'},
  {id: 'jellyfin', name: 'Jellyfin', mark: 'JF', category: 'watch', type: 'jellyfin', port: 8096, path: '', auth: 'account'},
  {id: 'emby', name: 'Emby', mark: 'EM', category: 'watch', type: 'emby', port: 8096, path: '', auth: 'account'},
  {id: 'plex', name: 'Plex', mark: 'PX', category: 'watch', type: 'plex', port: 32400, path: '', auth: 'token'},
  {id: 'smb', name: 'SMB', mark: 'SMB', category: 'watch', type: 'smb', port: 445, auth: 'account'},
  {id: 'webdav', name: 'WebDAV', mark: 'WD', category: 'watch', type: 'webdav', port: 80, path: '', auth: 'account'},
  {id: 'sftp', name: 'SFTP', mark: 'SSH', category: 'watch', type: 'sftp', port: 22, auth: 'account'},
  {id: 'custom-mcp', label: 'services.catalog.customMcp', mark: 'MCP', category: 'other', type: 'mcp', port: '', path: '/mcp', auth: 'bearer'},
  {id: 'other-tcp', label: 'services.catalog.otherTcp', mark: 'TCP', category: 'other', type: 'other_tcp', port: '', auth: 'none'},
];
export const softwareById = id => catalog.find(item => item.id === id);
// A service saved before the catalogue existed has no software, only a type.
export const softwareOf = s => softwareById(s.software) || catalog.find(item => item.type === s.type && item.type !== 'mcp') || softwareById(s.type === 'mcp' ? 'custom-mcp' : 'other-tcp');
export const softwareName = item => item.label ? t(item.label) : item.name;
export const softwareMark = item => h('span.svc-mark', {'aria-hidden': 'true'}, item?.mark || '?');
export const usesHTTP = type => !['smb', 'sftp', 'other_tcp'].includes(type);
export const isFiles = type => ['smb', 'webdav', 'sftp'].includes(type);
export const categoryName = id => t('services.category.' + id);
export const categoryNames = s => (s.categories || []).map(categoryName).join(' / ') || t('services.category.unknown');
// Until an MCP server was asked, its software says what it is for.
export const has = (s, category) => (s.categories?.length ? s.categories : [softwareOf(s).category]).includes(category);
export const application = s => s.sourceDescriptor?.application || {};
export function serviceURL(s) {
  const host = s.host.includes(':') ? '[' + s.host + ']' : s.host;
  if (s.type === 'other_tcp') return host + ':' + s.port;
  return (usesHTTP(s.type) ? application(s).scheme || 'http' : s.type) + '://' + host + ':' + s.port + (application(s).basePath || '');
}

// The whole saved service as an update request; the server replaces everything
// except a password that is left out.
export function serviceBody(s, changes = {}) {
  return {id: s.id, name: s.name, type: s.type, host: s.host, port: s.port, username: s.username || '', domain: s.domain || '', sourceDescriptor: s.sourceDescriptor || null, software: s.software || '', hostKey: s.hostKey || '',
    disabled: !!s.disabled, categories: s.customCategories || [], watchTargetId: s.watchTargetId || '', watchPath: s.watchPath || '', ...changes};
}
export const failedStep = check => check?.state === 'failed' ? check.steps?.find(step => step.state === 'failed') : null;
export const helpText = code => opxI18n.has('services.help.' + code) ? t('services.help.' + code) : '';
export const bound = () => !!store.platform?.bound;

const local = host => host === 'localhost' || host === '::1' || /^127\./.test(host);
// The saved service a scan entry is about, if there is one.
export function addedService(entry) {
  const here = entry.device === '127.0.0.1' || local(entry.host);
  return services().find(s => s.port === entry.port && (s.host === entry.host || here && local(s.host)));
}
export const warningNote = text => h('p.svc-note', {data: {tone: 'warning'}}, text);
export const infoNote = text => h('p.svc-note', text);
// Leaves for another page and says there what was done.
export function goWith(hash, text) {
  document.addEventListener('opx:page', () => notice(text, 'success'), {once: true});
  go(hash);
}
// Used by the settings and diagnosis pages; core.js already words the errors.
export const call = api, send = write, errorText = error => error.message;

/* 全端总控 · farm console
   无框架、单文件。所有数据来自 /api/*，渲染一律走 DOM 节点。 */
'use strict';

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

const VIEW_TITLES = { fleet: '概览', hubs: 'Hub', jobs: '任务', audit: '记录', mcp: 'MCP', settings: '设置' };
const VIEW_SUBS = {
  fleet: '所有设备的在线状态、负载与磁盘余量',
  hubs: '当前 Hub、证书与运行指标',
  jobs: '按设备、命令与时间筛选；点行看实时输出',
  audit: '谁在什么时候对哪台设备做了什么',
  mcp: '外部 AI 接入授权、工作区目录与调用审计',
  settings: '本机控制台、服务与外观设置',
};

const state = {
  view: 'fleet',
  overview: null,
  overviewError: '',
  jobs: [],
  jobFilter: 'all',
  jobsPage: 1,
  jobsHasMore: false,
  jobsTotal: 0,
  metrics: null,
  service: null,
  serviceBusy: false,
  audit: { rows: [], nextBefore: 0, loaded: false, loading: false, pending: false },
  auditTimer: null,
  editNode: '',
  editStrength: 'default',
  readOnly: false,
  fleetFilter: 'all',
  fleetAnimated: false,
  q: '',
  timer: null,
  pollDelay: 8000,
  pollFailures: 0,
  session: null,
  themeMode: 'system',
  jobNode: '',
  jobQ: '',
  jobRange: 'all',
  jobFilterMeta: '',
  selectedJobs: new Set(),
  watchES: null,
  drawerJob: null,
  drawerBytes: 0,
  drawerHasOutput: false,
  drawerTrigger: null,
  drawerKind: '',
  addNode: { step: 1, os: 'windows', strength: 'default', result: null },
  versionCheck: null,
  confirm: null,
  hubChangeOs: 'linux',
  fleetUpdate: null,
  fuTimer: null,
  fuHideTimer: null,
};

/* ------------------------------------------------------------------ 基础件 */

function el(tag, props, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k === 'class') n.className = v;
    else if (k === 'text') n.textContent = v;
    else if (k === 'dataset') Object.assign(n.dataset, v);
    else if (k === 'style') n.style.cssText = v;
    else if (k.startsWith('on')) n.addEventListener(k.slice(2).toLowerCase(), v);
    else n.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    n.append(kid.nodeType ? kid : document.createTextNode(String(kid)));
  }
  return n;
}

function icon(name, cls = 'ic') {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('class', cls);
  svg.setAttribute('aria-hidden', 'true');
  const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
  use.setAttribute('href', '#i-' + name);
  svg.append(use);
  return svg;
}

async function api(method, path, body) {
  const opt = { method, headers: {} };
  if (body !== undefined) {
    opt.headers['Content-Type'] = 'application/json';
    opt.body = JSON.stringify(body);
  }
  const res = await fetch(path, opt);
  if (res.status === 401) {
    const next = location.pathname + location.search + location.hash;
    location.replace('/login?next=' + encodeURIComponent(next));
    throw new Error('登录已过期，请重新登录');
  }
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* 非 JSON */ }
  if (!res.ok) {
    const err = new Error((data && data.error) || text || `HTTP ${res.status}`);
    if (data && data.needs_confirm) err.needsConfirm = true;
    throw err;
  }
  return data;
}

function toast(msg, kind = 'ok', ms = 3200) {
  const box = $('#toasts');
  const node = el('div', { class: 'toast ' + kind },
    icon(kind === 'err' ? 'alert' : 'check'),
    el('span', { text: msg }));
  box.append(node);
  setTimeout(() => {
    node.style.transition = 'opacity .2s, transform .2s';
    node.style.opacity = '0';
    node.style.transform = 'translateY(-6px)';
    setTimeout(() => node.remove(), 220);
  }, ms);
}

function openConfirm(opts) {
  return new Promise((resolve) => {
    if (state.confirm) settleConfirm(false);
    state.confirm = { resolve, requireText: opts.requireText || '', resolveOk: false };
    const dlg = $('#confirm-dialog');
    const tone = opts.tone || (opts.danger ? 'danger' : 'info');
    dlg.dataset.tone = tone;
    const iconUse = $('#cf-icon-svg use');
    if (iconUse) iconUse.setAttribute('href', tone === 'info' ? '#i-shield-check' : '#i-alert');
    $('#cf-title').textContent = opts.title || '确认操作';
    const subEl = $('#cf-sub');
    subEl.textContent = opts.sub || '';
    subEl.hidden = !opts.sub;
    const textEl = $('#cf-text');
    textEl.textContent = opts.text || '';
    textEl.hidden = !opts.text;
    const calloutEl = $('#cf-callout');
    if (calloutEl) {
      const hasCallout = !!opts.callout;
      calloutEl.hidden = !hasCallout;
      if (hasCallout) {
        const cObj = typeof opts.callout === 'string' ? { text: opts.callout } : opts.callout;
        const ct = $('#cf-callout-title');
        ct.textContent = cObj.title || '';
        ct.hidden = !cObj.title;
        $('#cf-callout-text').textContent = cObj.text || '';
      }
    }
    const items = opts.items || [];
    const listEl = $('#cf-list');
    listEl.replaceChildren(...items.map(t => el('li', { text: t })));
    listEl.hidden = items.length === 0;
    $('#cf-label').textContent = opts.inputLabel || '输入 ' + (opts.requireText || '') + ' 确认';
    $('#cf-input').value = '';
    $('#cf-input').placeholder = opts.inputPlaceholder || (opts.requireText ? '请输入 ' + opts.requireText : '');
    $('#cf-field').hidden = !opts.requireText;
    $('#cf-cancel').textContent = opts.cancelLabel || '取消';
    $('#cf-ok').textContent = opts.confirmLabel || '确认';
    $('#cf-ok').className = 'btn ' + (opts.danger ? 'danger' : 'primary');
    $('#cf-ok').disabled = !!opts.requireText;
    dlg.showModal();
    setTimeout(() => (opts.requireText ? $('#cf-input') : $('#cf-ok')).focus(), 40);
  });
}

function settleConfirm(ok) {
  const c = state.confirm;
  if (!c) return;
  state.confirm = null;
  $('#confirm-dialog').close();
  c.resolve(ok);
}

function fmtTime(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d)) return '—';
  return d.toLocaleTimeString('zh-CN', { hour12: false });
}

function fmtDur(a, b) {
  if (!a) return '—';
  const start = new Date(a).getTime();
  const end = b ? new Date(b).getTime() : Date.now();
  const s = Math.max(0, (end - start) / 1000);
  if (s < 1) return Math.round(s * 1000) + 'ms';
  if (s < 60) return s.toFixed(1) + 's';
  const m = Math.floor(s / 60);
  return m + 'm' + Math.round(s - m * 60) + 's';
}

function fmtGB(mb) {
  if (!mb && mb !== 0) return '—';
  return mb >= 1024 ? (mb / 1024).toFixed(1) + 'G' : Math.round(mb) + 'M';
}

function fmtUptime(sec) {
  if (!sec && sec !== 0) return '—';
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return d + 'd' + h + 'h';
  if (h > 0) return h + 'h' + m + 'm';
  return m + 'm' + Math.floor(sec % 60) + 's';
}

function fmtBytes(n) {
  if (!n && n !== 0) return '—';
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(2) + ' GB';
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + ' MB';
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(1) + ' KB';
  return n + ' B';
}

function fmtDateTime(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d)) return '—';
  const p = (x) => String(x).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function fmtCount(n) {
  return (n || 0).toLocaleString('zh-CN');
}

function fmtPct(n, total) {
  if (!total || !n) return total ? '0%' : '—';
  const p = Math.round((n / total) * 100);
  return (p === 0 ? '<1' : String(p)) + '%';
}

function fmtRelative(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d)) return '—';
  const s = Math.max(0, (Date.now() - d.getTime()) / 1000);
  if (s < 45) return '刚刚';
  if (s < 3600) return Math.round(s / 60) + ' 分钟前';
  if (s < 86400) return Math.round(s / 3600) + ' 小时前';
  if (s < 86400 * 30) return Math.round(s / 86400) + ' 天前';
  return fmtDateTime(iso).slice(0, 10);
}

function fmtOfflineFor(iso) {
  if (!iso) return '';
  const d = new Date(iso);
  if (isNaN(d)) return '';
  const days = Math.floor((Date.now() - d.getTime()) / 86400000);
  if (days >= 1) return '离线 ' + days + ' 天';
  const hours = Math.floor((Date.now() - d.getTime()) / 3600000);
  if (hours >= 1) return '离线 ' + hours + ' 小时';
  return '刚离线';
}

function versionParts(v) {
  return String(v || '').replace(/^v/i, '').split(/[^0-9]+/).filter(Boolean).map(Number);
}

function cmpVersion(a, b) {
  const pa = versionParts(a), pb = versionParts(b);
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    const x = pa[i] || 0, y = pb[i] || 0;
    if (x !== y) return x - y;
  }
  return 0;
}

function nodeName(id) {
  const n = (state.overview?.nodes || []).find(x => x.node_id === id);
  return n ? (n.alias || n.node_id) : (id || '—');
}

function jobRangeSince(range) {
  if (range === 'today') {
    const d = new Date();
    d.setHours(0, 0, 0, 0);
    return d.toISOString();
  }
  if (range === '7d') return new Date(Date.now() - 7 * 86400000).toISOString();
  return '';
}

function csvEscape(v) {
  let s = String(v === undefined || v === null ? '' : v);
  // 防止 Excel 把任务命令当成公式执行。
  if (/^[=+\-@\t\r]/.test(s)) s = "'" + s;
  return /[",\n\r]/.test(s) ? '"' + s.replace(/"/g, '""') + '"' : s;
}

function downloadCSV(filename, rows) {
  const text = '\ufeff' + rows.map(r => r.map(csvEscape).join(',')).join('\r\n');
  const blob = new Blob([text], { type: 'text/csv;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const a = el('a', { href: url, download: filename });
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function selectSeg(container, attr, value) {
  $$(container + ' button').forEach(b => b.setAttribute('aria-selected', String(b.dataset[attr] === value)));
}

function osLabel(os) {
  if (os === 'linux') return 'Linux';
  if (os === 'windows') return 'Windows';
  return os || '—';
}

function vipLabel(vip) {
  return Number.isInteger(Number(vip)) && Number(vip) > 0 ? '10.144.0.' + Number(vip) : '—';
}

function capsLabel(n) {
  const caps = n.capabilities || n.caps;
  if (Array.isArray(caps)) return caps.length ? caps.join('、') : '—';
  if (typeof caps === 'string') return caps.trim() || '—';
  return '—';
}

function kitHref(id, os) {
  return `/api/node/${encodeURIComponent(id)}/kit?os=${encodeURIComponent(os)}`;
}

function kitActions(id, os, primary) {
  const dirLabel = el('span', { text: '生成文件夹 · ' + osLabel(os) });
  const dirBtn = el('button', {
    class: 'btn sm',
    type: 'button',
    'data-exec-only': true,
    title: '在本机桌面展开成文件夹',
    onclick: async () => {
      if (dirBtn.disabled) return;
      dirBtn.disabled = true;
      dirLabel.textContent = '生成中…';
      try {
        const r = await api('POST', `/api/node/${encodeURIComponent(id)}/kit/dir?os=${encodeURIComponent(os)}`);
        toast('已生成到桌面：' + r.path, 'ok', 8000);
      } catch (e) {
        toast('生成文件夹失败：' + e.message, 'err', 7000);
      } finally {
        dirBtn.disabled = false;
        dirLabel.textContent = '生成文件夹 · ' + osLabel(os);
      }
    },
  }, icon('folder'), dirLabel);
  return [
    el('a', {
      class: 'btn sm' + (primary ? ' primary' : ''),
      href: kitHref(id, os),
      download: true,
      'data-exec-only': true,
      title: '直接下载压缩包',
    }, icon('download'), '压缩包 · ' + osLabel(os)),
    dirBtn,
  ];
}

function errorText(err) {
  return err && err.message ? err.message : String(err || '未知错误');
}

const STATUS = {
  ONLINE: { cls: 'ok', text: '在线' },
  OFFLINE: { cls: 'mute', text: '离线' },
};

// pending_since 非零 = 身份已登记、但那台机器一次都没连上来（装 agent 之前的状态）。
function isPendingNode(n) {
  if (!n || !n.pending_since) return false;
  const t = Date.parse(n.pending_since);
  return !isNaN(t) && new Date(t).getFullYear() > 2000;
}

function nodeStatus(n) {
  if (isPendingNode(n)) return { cls: 'info', text: '待接入', state: 'pending' };
  if (n.conn_status !== 'ONLINE') return { cls: 'mute', text: '离线', state: 'idle' };
  if (n.stale) return { cls: 'warn', text: '心跳过期', state: 'err' };
  return { cls: 'ok', text: '在线', state: 'ok' };
}

function statusTip(st) {
  if (st.text === '在线') return '在线：心跳正常，可以接收任务。';
  if (st.text === '心跳过期') return '心跳过期：hub 在窗口内没收到上报，任务可能排到超时。';
  if (st.state === 'pending') return '待接入：设备已登记、安装了 agent 之后才会连上来。12 小时内未接入会自动删除。';
  return '离线：连接已断开，可能是关机、断网或 agent 未启动。';
}

const POOL_TIPS = {
  build: '构建池：任务带 --pool build 时只会分到这些设备，通常跑编译、打包和产物构建。',
  light: '轻量池：任务带 --pool light 时只分到这些设备，适合巡检、脚本、小工具等轻量活。',
  'win-build': 'Windows 构建池：--pool win-build 的编译 / 打包任务专用。',
  'ops-only': '仅运维池：只接 --pool ops-only 的运维任务，不参与普通派发。',
};
const POOL_LABELS = {
  build: '构建', light: '轻量', 'win-build': 'Windows 构建', 'ops-only': '仅运维',
};

function poolTip(name) {
  return POOL_TIPS[name] || `自定义任务池「${name}」：任务带 --pool ${name} 时只会分到带这个池的设备。`;
}

function poolLabel(name) {
  return POOL_LABELS[name] || '自定义';
}

// 任务池是 nodes.yaml 里的自由字符串，不是系统枚举；这里把常见池和当前舰队
// 实际出现的池合并，供设备设置里的多选和「全部任务池」使用。
function fleetPools() {
  const names = new Set(['build', 'light', 'win-build', 'ops-only']);
  (state.overview?.nodes || []).forEach(n => (n.pools || []).forEach(p => names.add(p)));
  return [...names];
}

function hasAllPools(n) {
  const all = fleetPools();
  return all.length > 0 && all.every(p => (n.pools || []).includes(p));
}

function chip(text, tip, cls) {
  return el('span', { class: 'chip' + (cls ? ' ' + cls : ''), text, 'data-tip': tip });
}

const JOB_STATUS_FILTER = { all: '', queued: 'queued', running: 'running', abnormal: 'failed,unknown', failed: 'failed', unknown: 'unknown' };

function jobStatus(s) {
  switch (s) {
    case 'done': return { cls: 'ok', text: '完成' };
    case 'failed': return { cls: 'err', text: '失败' };
    case 'unknown': return { cls: 'warn', text: '未知' };
    case 'running': return { cls: 'info', text: '运行中' };
    case 'queued': return { cls: 'mute', text: '排队' };
    default: return { cls: 'mute', text: s || '—' };
  }
}

function priorityLabel(p) {
  return ({ 5: '紧急', 4: '高', 3: '普通', 2: '低', 1: '很低' })[p] || '普通';
}

function priorityClass(p) {
  return p >= 4 ? 'info' : p <= 2 ? 'mute' : '';
}

/* ------------------------------------------------------------------ 视图切换 */

function setView(view, opts = {}) {
  if (!VIEW_TITLES[view]) view = 'fleet';
  state.view = view;
  $$('.nav-item').forEach(b => {
    if (b.dataset.view === view) b.setAttribute('aria-current', 'page');
    else b.removeAttribute('aria-current');
  });
  $$('.view').forEach(s => { s.hidden = s.id !== 'view-' + view; });
  $('#view-title').textContent = VIEW_TITLES[view] || view;
  const sub = $('#view-sub');
  if (sub) sub.textContent = VIEW_SUBS[view] || '';
  if (view === 'fleet') { state.fleetAnimated = false; loadOverview(); loadMetrics(); }
  if (view === 'hubs') { loadOverview(); loadMetrics(); }
  if (view === 'jobs') {
    if (opts.jobFilter) {
      state.jobFilter = opts.jobFilter;
      selectSeg('#job-filter', 'f', state.jobFilter);
    }
    state.jobsPage = 1;
    fillJobFilters();
    loadMetrics();
    loadJobs(1);
  }
  if (view === 'audit') { fillAuditFilters(); loadAudit(true); }
  if (view === 'mcp') { loadMCP(); }
  if (view === 'settings') { renderSettings(); loadService(); }
  if (location.hash !== '#' + view) {
    history.replaceState(null, '', location.pathname + location.search + '#' + view);
  }
  const content = $('#content');
  if (content) content.scrollTop = 0;
}

/* ------------------------------------------------------------------ 概览 */

async function loadOverview(silent = false) {
  const btn = $('#refresh');
  if (!silent) btn.classList.add('spin');
  try {
    const ov = await api('GET', '/api/overview');
    state.overview = ov;
    state.overviewError = '';
    state.readOnly = ov.allow_exec !== undefined ? !ov.allow_exec : !!ov.read_only;
    applyReadOnly();
    clearFleetOffline();
    renderHero();
    renderHubMini();
    renderFleet();
    renderDispatch();
    renderHubPage();
    renderSettings();
    $('#sync').textContent = '同步 ' + fmtTime(ov.at);
    if (ov.version) {
      const vt = $('#ver-text');
      if (vt) vt.textContent = 'farm ' + ov.version;
    }
    return true;
  } catch (e) {
    const msg = errorText(e);
    state.overviewError = msg;
    $('#sync').textContent = '未连接';
    renderHubFailure(msg);
    renderSettings();
    if (!state.overview) renderFleetOffline(msg);
    return false;
  } finally {
    if (!silent) setTimeout(() => btn.classList.remove('spin'), 400);
  }
}

function applyReadOnly() {
  document.body.dataset.readonly = String(state.readOnly);
  const badge = $('#ro-badge');
  if (badge) badge.hidden = !state.readOnly;
  $$('[data-exec-only]').forEach(n => { n.hidden = state.readOnly; });
  if (state.readOnly && state.view === 'jobs' && state.jobs.some(j => j.status === 'queued' || j.status === 'running')) {
    /* 任务仍然可以看，只是不能撤销 */
  }
}

function renderHubFailure(msg) {
  const badge = $('#hero-badge');
  if (badge) {
    badge.dataset.state = 'err';
    badge.replaceChildren(el('i'), el('span', { text: 'Hub 未连接' }));
  }
  const mini = $('#hub-mini');
  if (mini) mini.replaceChildren(el('div', { class: 'hub-mini-row down' },
    el('span', { class: 'dot', dataset: { state: 'err' } }),
    el('span', { class: 'lbl', text: 'hub 未连接' }),
    el('span', { class: 'ms', text: '—' })));
  const dot = $('#nav-hub-dot');
  if (dot) dot.dataset.state = 'err';
  const online = $('#nav-online');
  if (online) online.textContent = '—';
  const meta = $('#fleet-meta');
  if (meta) meta.textContent = '未连接';
  const heroSub = $('#hero-sub');
  if (heroSub) heroSub.textContent = msg || '连不上 hub';
  const navBadge = $('#nav-jobs-badge');
  if (navBadge) navBadge.hidden = true;
}

function renderFleetOffline(msg) {
  const box = $('#fleet-offline');
  box.hidden = false;
  $('#fleet-toolbar').hidden = true;
  $('#node-grid').hidden = true;
  const err = $('#fleet-offline-error');
  if (msg) { err.hidden = false; err.textContent = msg; }
  else { err.hidden = true; err.textContent = ''; }
}

function showFirstRunState() {
  const box = $('#fleet-offline');
  if (!box) return;
  box.hidden = false;
  $('#fleet-toolbar').hidden = true;
  $('#node-grid').hidden = true;
  $('#fleet-offline-title').textContent = '本机还没配置 hub';
  $('#fleet-offline-text').textContent = '在终端运行 farm login 写入 hub 地址、管理员令牌和证书指纹，然后重启 farm ui。';
  $('#fleet-offline-error').hidden = true;
  $('#fleet-offline-cmds').hidden = false;
  $('#fleet-retry').hidden = true;
}

function clearFleetOffline() {
  $('#fleet-offline').hidden = true;
  $('#fleet-toolbar').hidden = false;
  $('#node-grid').hidden = false;
  $('#fleet-offline-title').textContent = '还没连上 hub';
  $('#fleet-offline-text').textContent = '本机没有可用的 hub 连接。先确认 hub 正在运行、这台机器能进组网。';
  $('#fleet-offline-cmds').hidden = false;
  $('#fleet-retry').hidden = false;
}

function fleetVersionStats() {
  // 版本漂移也要覆盖长期离线的机器：它们一上线仍会用旧 agent 接任务。
  const nodes = (state.overview?.nodes || []).filter(n => n.agent_version);
  const map = new Map();
  for (const n of nodes) {
    const v = String(n.agent_version).replace(/^v/i, '');
    map.set(v, (map.get(v) || 0) + 1);
  }
  const rows = [...map.entries()].sort((a, b) => cmpVersion(b[0], a[0]) || b[1] - a[1]);
  const latest = rows.length ? rows[0][0] : '';
  const stale = rows.filter(([v]) => cmpVersion(v, latest) < 0);
  return { rows, latest, stale, online: nodes.length, total: (state.overview?.nodes || []).length };
}

async function loadVersionCheck() {
  try {
    state.versionCheck = await api('GET', '/api/version/check');
  } catch (e) {
    state.versionCheck = { error: errorText(e) };
  }
  renderVersionIndicator();
}

function renderVersionIndicator() {
  const box = $('#ver');
  const dot = $('#ver-drift');
  const text = $('#ver-text');
  const cur = state.overview?.version || state.session?.version || state.versionCheck?.current || '';
  if (text && cur) text.textContent = 'farm ' + cur;
  if (!box || !dot) return;
  const c = state.versionCheck;
  const hasUpdate = !!(c && c.update_available);
  dot.hidden = !hasUpdate;
  box.classList.toggle('can-update', hasUpdate);
  if (hasUpdate) {
    dot.title = '有新版本 v' + c.latest + ' 可更新';
    box.title = '当前 v' + cur + '，最新 v' + c.latest + '（点击查看 GitHub Release）';
  } else if (c && c.error) {
    box.title = '检查更新失败：' + c.error;
  } else if (c) {
    box.title = '当前已是最新版本 v' + cur;
  } else {
    box.title = '当前版本 v' + cur;
  }
}

/* 舰队滚动更新：POST 起任务，GET 轮询进度；
   面板重启后状态清零，但磁盘上的升级锁仍会挡住重复开跑。 */
function fleetUpdateTarget() {
  const vs = fleetVersionStats();
  const ui = state.overview?.version || '';
  if (!ui) return '';
  if (!vs.latest) return ui;
  return cmpVersion(ui, vs.latest) >= 0 ? ui : vs.latest;
}

// 只看在线设备：离线机版本旧不该让「更新舰队」一直亮着——
// 面板本来就跳过离线，点了也只会空跑一轮。
function staleOnlineCount() {
  const ver = state.overview?.version || '';
  if (!ver) return 0;
  return (state.overview?.nodes || []).filter(n =>
    nodeStatus(n).state === 'ok' && n.agent_version && cmpVersion(ver, n.agent_version) > 0).length;
}

function fleetUpdatePending() {
  return staleOnlineCount() > 0;
}

function renderFleetUpdateButton() {
  const btn = $('#fleet-update-btn');
  if (!btn) return;
  const st = state.fleetUpdate;
  const running = !!st?.running;
  btn.disabled = running || !fleetUpdatePending();
  const label = $('#fleet-update-label');
  if (label) label.textContent = running ? '更新中 ' + st.done + '/' + (st.total || '…') : '更新 farm';
  btn.title = running
    ? '正在滚动更新，完成后自动刷新'
    : fleetUpdatePending() ? '把在线设备逐台滚到当前控制台版本' : '在线设备都已是当前版本';
  const vbtn = $('#version-update-btn');
  if (vbtn) {
    vbtn.disabled = running || !fleetUpdatePending();
    const hint = $('#version-update-hint');
    if (hint) {
      const stale = staleOnlineCount();
      hint.textContent = running ? '正在更新中…' : stale ? stale + ' 台在线设备待更新' : '在线设备已全部一致';
    }
  }
}

function renderFleetUpdate(st) {
  const bar = $('#fleet-update-bar');
  if (!bar) return;
  const results = st?.results || [];
  // 结束态只在 10 分钟内展示，避免第二天打开还挂着上次的“更新完成”。
  if (st && !st.running && st.finished_at && Date.now() - new Date(st.finished_at).getTime() > 10 * 60 * 1000) {
    bar.hidden = true;
    return;
  }
  if (!st || (!st.running && !results.length && !st.error)) {
    bar.hidden = true;
    return;
  }
  clearTimeout(state.fuHideTimer);
  bar.hidden = false;
  const failed = results.filter(r => r.status === 'failed').length;
  const ok = results.filter(r => r.status === 'done').length;
  bar.dataset.state = st.running ? 'run' : (failed || st.error ? 'failed' : 'done');
  const pct = st.total ? Math.round((st.done / st.total) * 100) : (st.running ? 4 : 100);
  $('#fu-fill').style.width = Math.max(st.running ? 4 : 0, Math.min(100, pct)) + '%';
  if (st.running) {
    $('#fu-title').textContent = '正在更新 farm 到 v' + st.target;
    $('#fu-sub').textContent = st.total
      ? st.done + '/' + st.total + ' 台完成' + (st.current ? ' · 正在处理 ' + st.current : '')
      : '正在准备…';
  } else if (st.error) {
    $('#fu-title').textContent = '更新中断';
    $('#fu-sub').textContent = st.error + (ok ? ' · 已完成 ' + ok + ' 台' : '');
  } else {
    $('#fu-title').textContent = '舰队更新完成';
    const parts = [ok + ' 台已更新'];
    if (failed) parts.push(failed + ' 台失败');
    const rest = st.total ? st.total - st.done : 0;
    if (rest > 0) parts.push(rest + ' 台未处理');
    $('#fu-sub').textContent = parts.join(' · ');
  }
  if (!st.running) {
    state.fuHideTimer = setTimeout(() => { bar.hidden = true; }, 12000);
  }
}

async function loadFleetUpdate() {
  try {
    const wasRunning = !!state.fleetUpdate?.running;
    const st = await api('GET', '/api/fleet/update');
    state.fleetUpdate = st;
    renderFleetUpdate(st);
    renderFleetUpdateButton();
    if (st.running) {
      scheduleFleetUpdatePoll();
    } else if (wasRunning) {
      const bad = (st.results || []).filter(r => r.status === 'failed').length;
      toast(bad ? '更新结束：' + bad + ' 台失败' : '舰队更新完成', bad ? 'err' : 'ok', 6000);
      loadOverview();
    }
  } catch { /* 进度读不到不打断主轮询 */ }
}

function scheduleFleetUpdatePoll() {
  clearTimeout(state.fuTimer);
  state.fuTimer = setTimeout(loadFleetUpdate, 2500);
}

async function startFleetUpdate() {
  const ver = fleetUpdateTarget();
  if (!ver) return toast('读不到当前版本', 'err');
  if (state.fleetUpdate?.running) return toast('已经有一个更新在跑', 'err');
  const ok = await openConfirm({
    title: '更新全部设备到 v' + ver,
    sub: '在线且版本落后的设备逐台滚动，其余自动跳过。',
    items: [
      '每台短暂断线约 10 秒，期间任务转排队，不丢任务',
      '一台失败就停，后面的设备保持原样',
      '按设备 ID 顺序逐台滚动；离线设备不碰，回连后再更新',
    ],
    confirmLabel: '开始更新',
    danger: true,
  });
  if (!ok) return;
  try {
    const st = await api('POST', '/api/fleet/update', {});
    state.fleetUpdate = st;
    renderFleetUpdate(st);
    renderFleetUpdateButton();
    $('#version-dialog').close();
    scheduleFleetUpdatePoll();
    toast('已开始滚动更新，进度显示在概览顶部', 'ok', 5000);
  } catch (e) {
    toast(e.message, 'err', 6000);
  }
}

function openVersionDialog() {
  const vs = fleetVersionStats();
  const list = $('#version-list');
  if (!list) return;
  if (!vs.rows.length) {
    list.replaceChildren(el('p', { class: 'hint', text: '还没有在线 agent 上报版本。' }));
  } else {
    list.replaceChildren(...vs.rows.map(([v, n]) => el('div', { class: 'version-row' },
      el('div', {}, el('b', { text: 'v' + v }), el('br'), el('span', { text: n + ' 台设备' })),
      el('span', { class: 'badge ' + (v === vs.latest ? 'ok' : 'warn'), text: v === vs.latest ? '主流版本' : '落后 ' + n + ' 台' }))));
  }
  const target = fleetUpdateTarget() || '<版本>';
  const cmd = 'farm update --target ' + target + ' --max 1';
  $('#version-update-cmd').textContent = cmd;
  const tEl = $('#version-target');
  if (tEl) tEl.textContent = target === '<版本>' ? target : 'v' + target;
  renderFleetUpdateButton();
  $('#version-dialog').showModal();
}

function renderHero() {
  const ov = state.overview;
  if (!ov) return;
  const online = ov.nodes.filter(n => nodeStatus(n).state === 'ok').length;
  const pending = ov.nodes.filter(n => nodeStatus(n).state === 'pending').length;
  const running = ov.nodes.reduce((s, n) => s + (n.active_jobs || 0), 0);
  const queued = ov.nodes.reduce((s, n) => s + (n.queued_jobs || 0), 0);
  const hub = (ov.hubs || []).find(h => h.ok) || (ov.hubs || [])[0] || null;
  const latency = hub && hub.ok ? hub.latency_ms : null;

  $('#hero-online').textContent = online;
  $('#hero-total').textContent = ov.nodes.length;
  $('#hero-running').textContent = running;
  $('#hero-queued').textContent = queued;
  const runNote = $('#hero-run-note');
  if (runNote) runNote.textContent = `${ov.nodes.length} 台设备汇总`;

  const latencyEl = $('#hero-latency');
  latencyEl.textContent = latency === null ? '—' : latency + ' ms';
  latencyEl.dataset.tone = latency !== null && latency > 300 ? 'warn' : '';
  const latencyNote = $('#hero-latency-note');
  if (latencyNote) latencyNote.textContent = hub && hub.hub ? hub.hub.replace('https://', '') : (hub?.ok ? '已连接' : 'Hub 未连接');

  const jobs = state.metrics?.jobs || {};
  const failed = jobs.failed || 0;
  const unknown = jobs.unknown || 0;
  const anomaly = failed + unknown;
  const anomalyEl = $('#hero-anomaly');
  if (!state.metrics) {
    anomalyEl.textContent = '—';
    anomalyEl.dataset.tone = '';
    $('#hero-anomaly-note').textContent = '正在读取…';
  } else {
    anomalyEl.textContent = fmtCount(anomaly);
    anomalyEl.dataset.tone = unknown > 0 ? 'warn' : failed > 0 ? 'err' : '';
    $('#hero-anomaly-note').textContent = anomaly
      ? `${unknown} 未知 · ${failed} 失败`
      : '没有异常任务';
  }
  $('#hero-anomaly-card').classList.toggle('is-clear', !!state.metrics && anomaly === 0);

  const vs = fleetVersionStats();
  const versionEl = $('#hero-version');
  if (versionEl) {
    if (vs.rows.length) {
      versionEl.textContent = 'v' + vs.latest + ' (' + (vs.rows.find(([v]) => v === vs.latest)?.[1] || 0) + ')';
      const staleTotal = vs.stale.reduce((s, [, n]) => s + n, 0);
      const staleOffline = Math.max(0, staleTotal - staleOnlineCount());
      const note = vs.stale.length
        ? `${staleTotal} 台旧版 (${vs.stale.map(([v]) => v).join(', ')})` + (staleOffline ? `，${staleOffline} 台离线` : '')
        : '全部设备版本一致';
      $('#hero-version-note').textContent = note;
      $('#hero-version-note').title = note;
    } else {
      versionEl.textContent = '—';
      $('#hero-version-note').textContent = '暂无 agent 版本';
    }
  }
  renderVersionIndicator();

  const stale = ov.nodes.filter(n => n.stale).length;
  const offline = ov.nodes.length - online - pending;
  let sub = `${online} 台在线 · ${ov.nodes.length} 台在册`;
  if (pending > 0) {
    const pendingNames = ov.nodes.filter(n => nodeStatus(n).state === 'pending').map(n => n.alias || n.node_id);
    sub += ` · ${pending} 台待接入` + (pendingNames.length <= 3 ? ` (${pendingNames.join('、')})` : '');
  }
  if (offline > 0) {
    const off = ov.nodes.filter(n => {
      const st = nodeStatus(n).state;
      return st !== 'ok' && st !== 'pending';
    }).map(n => n.alias || n.node_id);
    sub += ` · ${offline} 台离线` + (off.length <= 3 ? ` (${off.join('、')})` : '');
  }
  if (stale > 0) sub += ` · ${stale} 台心跳过期`;
  $('#hero-sub').textContent = sub;

  const badge = $('#hero-badge');
  const anyHubOk = (ov.hubs || []).some(h => h.ok);
  const stateName = anyHubOk ? (offline > 0 || pending > 0 ? 'warn' : 'ok') : 'err';
  const label = anyHubOk
    ? (offline > 0 ? '部分离线' : pending > 0 ? '有待接入' : '运行正常')
    : 'Hub 未连接';
  badge.dataset.state = stateName;
  badge.replaceChildren(el('i'), el('span', { text: label }));

  $('#nav-online').textContent = online + '/' + ov.nodes.length;
  const dot = $('#nav-hub-dot');
  if (dot) dot.dataset.state = anyHubOk ? 'ok' : 'err';

  const navBadge = $('#nav-jobs-badge');
  if (navBadge) {
    const count = unknown || failed;
    navBadge.hidden = !count;
    navBadge.textContent = count ? String(count) : '';
    navBadge.dataset.kind = unknown ? 'warn' : 'err';
    navBadge.title = unknown ? `${unknown} 条未知任务、${failed} 条失败任务，点击查看异常` : `${failed} 条失败任务，点击查看`;
  }
}

function renderHubMini() {
  const ov = state.overview;
  if (!ov) return;
  const mini = $('#hub-mini');
  const rows = (ov.hubs || []).map(h => {
    const host = (h.hub || '').replace(/^https?:\/\//, '').replace(/\/.*$/, '');
    const name = host.split(':')[0] || host;
    const m = /(\d+)\.(\d+)\.(\d+)\.(\d+)/.exec(h.hub || '');
    const short = m ? '10.144.0.' + m[4] : name;
    return el('div', { class: 'hub-mini-row' + (h.ok ? '' : ' down') },
      el('span', { class: 'dot', dataset: { state: h.ok ? 'ok' : 'err' } }),
      el('span', { class: 'lbl', text: 'Hub ' + short, title: h.hub || '' }),
      el('span', { class: 'ms', text: h.ok ? h.latency_ms + 'ms' : '挂' }));
  });
  mini.replaceChildren(...rows);
}

function nodeMatchesFilter(n) {
  const st = nodeStatus(n).state;
  if (state.fleetFilter === 'online' && st !== 'ok') return false;
  if (state.fleetFilter === 'pending' && st !== 'pending') return false;
  if (state.fleetFilter === 'offline' && (st === 'ok' || st === 'pending')) return false;
  if (state.fleetFilter === 'pool' && !(n.pools || []).length) return false;
  if (!state.q) return true;
  const hay = ((n.alias || '') + ' ' + n.node_id + ' ' + (n.hostname || '') + ' ' + (n.pools || []).join(' ')).toLowerCase();
  return hay.includes(state.q.toLowerCase());
}

function renderFleet() {
  const ov = state.overview;
  if (!ov) return;
  renderFleetUpdateButton();
  const nodes = ov.nodes.slice()
    .sort((a, b) => {
      const rank = (n) => { const st = nodeStatus(n).state; return st === 'ok' ? 0 : st === 'pending' ? 1 : 2; };
      return rank(a) - rank(b) || a.node_id.localeCompare(b.node_id);
    })
    .filter(nodeMatchesFilter);

  const online = ov.nodes.filter(n => nodeStatus(n).state === 'ok').length;
  const warnNote = $('#fleet-warn-note');
  if (warnNote) {
    const vs = fleetVersionStats();
    const warnNodes = ov.nodes.filter(n => nodeWarn(n, vs.latest));
    warnNote.hidden = warnNodes.length === 0;
    if (warnNodes.length) {
      const names = warnNodes.map(n => n.alias || n.node_id);
      const shown = names.slice(0, 4).join('、') + (names.length > 4 ? ' 等' : '');
      const sig = warnNodes.map(n => n.node_id + ':' + (n.alias || '')).join(',');
      if (warnNote.dataset.sig !== sig) {
        warnNote.dataset.sig = sig;
        warnNote.title = names.join('、');
        warnNote.replaceChildren(
          el('span', { class: 'fleet-warn-icon' }, icon('alert')),
          el('div', { class: 'fleet-warn-copy' },
            el('div', { class: 'fleet-warn-title' },
              el('b', { text: `${warnNodes.length} 台设备需关注` }),
              el('span', { text: '磁盘低于 15 GB 或 agent 版本落后' })),
            el('div', { class: 'fleet-warn-list', text: shown })));
      }
    }
  }
  const meta = $('#fleet-meta');
  if (meta) {
    const filtered = nodes.length !== ov.nodes.length;
    meta.textContent = filtered ? `显示 ${nodes.length} / ${ov.nodes.length} 台` : '';
  }

  const grid = $('#node-grid');
  if (!nodes.length) {
    grid.replaceChildren(el('div', { class: 'note' },
      el('div', { class: 'note-title', text: '没有匹配的设备' }),
      el('p', { text: state.q ? '换个关键词试试。' : '检查本机 hub 连接，或用右上角「添加设备」登记一台。' })));
    return;
  }

  const cards = $$('.node-card', grid);
  const byId = new Map(cards.map(c => [c.dataset.nodeId, c]));
  const sameSet = cards.length === nodes.length && nodes.every(n => byId.has(n.node_id));
  if (sameSet) {
    nodes.forEach((n, i) => {
      const card = byId.get(n.node_id);
      updateNodeCard(card, n);
      const at = grid.children[i];
      if (at !== card) grid.insertBefore(card, at || null);
    });
    return;
  }

  const animate = !state.fleetAnimated;
  state.fleetAnimated = true;
  grid.replaceChildren(...nodes.map((n, idx) => nodeCard(n, idx, animate)));
}

function nodeBadge(n) {
  if (n.admin_state === 'DISABLED') return { cls: 'err', text: '已停用', tip: '调度已停用：不接任何新任务。' };
  if (n.admin_state === 'DRAINING') return { cls: 'warn', text: '暂停接单', tip: '暂停接单：不接新任务，正在跑的任务继续。' };
  const st = nodeStatus(n);
  if (st.state === 'pending') return { cls: 'info', text: '待接入', tip: statusTip(st) };
  if (st.state === 'err' && n.stale) return { cls: 'warn', text: '心跳过期', tip: statusTip(st) };
  if (st.state !== 'ok') {
    const off = fmtOfflineFor(n.last_seen_at);
    return { cls: 'mute', text: off || '离线', tip: statusTip(st) };
  }
  return { cls: 'ok', text: '在线', tip: statusTip(st) };
}

function nodeWarnReasons(n, latestVersion) {
  const reasons = [];
  if (n.conn_status !== 'ONLINE') return reasons;
  if (n.disk_avail_mb > 0 && n.disk_avail_mb < 15 * 1024) reasons.push('磁盘剩余不足 15 GB');
  if (latestVersion && n.agent_version && cmpVersion(n.agent_version, latestVersion) < 0) {
    reasons.push('agent 版本落后 v' + latestVersion);
  }
  return reasons;
}

function nodeWarn(n, latestVersion) {
  return nodeWarnReasons(n, latestVersion).length > 0;
}

function nodeChipSignature(n, latestVersion) {
  return JSON.stringify([
    Math.round(n.disk_avail_mb || 0),
    n.active_jobs || 0,
    n.max_slots || 0,
    n.queued_jobs || 0,
    n.pools || [],
    fleetPools().join(','),
    n.metered ? 1 : 0,
    latestVersion && n.agent_version ? (cmpVersion(n.agent_version, latestVersion) < 0 ? n.agent_version : '') : '',
    n.dispatch_strength || '',
    n.effective_weight || n.weight || 1,
    n.pending_since || '',
  ]);
}

function updateNodeCard(card, n) {
  const st = nodeStatus(n);
  const vs = fleetVersionStats();
  const cpu = Math.max(0, Math.min(100, n.cpu_pct || 0));
  const ramUsed = n.ram_total_mb ? Math.max(0, 100 - (n.ram_avail_mb / n.ram_total_mb) * 100) : 0;
  const cpuCls = cpu > 85 ? 'err' : cpu > 60 ? 'warn' : '';
  const ramCls = ramUsed > 85 ? 'err' : ramUsed > 70 ? 'warn' : '';
  const offline = st.state !== 'ok';
  const pending = st.state === 'pending';
  const badge = nodeBadge(n);
  const warnReasons = nodeWarnReasons(n, vs.latest);

  card.dataset.warn = String(warnReasons.length > 0);
  card.classList.toggle('offline', offline && !pending);
  card.classList.toggle('pending', pending);
  const warnFlag = $('.node-warn', card);
  if (warnFlag) {
    warnFlag.hidden = warnReasons.length === 0;
    warnFlag.title = warnReasons.join('；');
    warnFlag.setAttribute('aria-label', warnReasons.length ? '需关注：' + warnReasons.join('；') : '');
  }
  card.dataset.tip = warnReasons.length
    ? statusTip(st) + ' 需关注：' + warnReasons.join('；') + '；点击打开设备设置'
    : statusTip(st) + '；点击打开设备设置';
  card.setAttribute('aria-label', `打开 ${n.alias || n.node_id} 的设备设置`);
  card.style.setProperty('--i', '');

  const orb = $('.node-orb', card);
  if (orb) orb.dataset.state = st.state;
  const alias = $('.node-alias', card);
  if (alias) alias.textContent = n.alias || n.node_id;
  const idEl = $('.node-id', card);
  if (idEl) idEl.textContent = n.node_id;
  const badgeEl = $('.node-badge', card);
  if (badgeEl) {
    badgeEl.className = 'badge ' + badge.cls + ' node-badge';
    badgeEl.textContent = badge.text;
    badgeEl.title = badge.tip;
  }
  const meta = $('.node-meta', card);
  if (meta) {
    if (pending) {
      meta.replaceChildren(
        el('span', { text: '已登记 · 还没安装' }),
        el('span', { class: 'sep', text: '·' }),
        el('span', { text: vipLabel(n.vip) }),
        el('span', { class: 'sep', text: '·' }),
        el('span', { text: fmtRelative(n.pending_since) }));
    } else {
      meta.replaceChildren(
        el('span', { text: osLabel(n.os) }),
        el('span', { class: 'sep', text: '·' }),
        el('span', { text: vipLabel(n.vip) }),
        n.hostname ? el('span', { class: 'sep', text: '·' }) : null,
        n.hostname ? el('span', { text: n.hostname, title: n.hostname }) : null);
    }
  }
  const meters = $$('.meter', card);
  if (meters[0]) {
    meters[0].dataset.offline = String(offline);
    const fill = $('.meter-fill', meters[0]);
    fill.className = 'meter-fill ' + (offline ? '' : cpuCls);
    fill.style.width = offline ? '0%' : cpu.toFixed(1) + '%';
    $('.meter-val', meters[0]).textContent = offline ? '—' : cpu.toFixed(0) + '%';
  }
  if (meters[1]) {
    meters[1].dataset.offline = String(offline);
    const fill = $('.meter-fill', meters[1]);
    fill.className = 'meter-fill ' + (offline ? '' : ramCls);
    fill.style.width = offline ? '0%' : ramUsed.toFixed(1) + '%';
    $('.meter-val', meters[1]).textContent = offline ? '—' : '剩 ' + fmtGB(n.ram_avail_mb);
  }

  const chips = $('.node-foot', card);
  const sig = nodeChipSignature(n, vs.latest);
  if (chips && chips.dataset.sig !== sig) {
    chips.dataset.sig = sig;
    if (pending) {
      chips.replaceChildren(
        chip('已登记 ' + fmtRelative(n.pending_since), '设备身份已登记，安装包还没在这台机器上安装。'),
        chip('12 小时未接入自动回收', '超过 12 小时还没接入会被自动从配置删除；连上过一次的离线设备不受影响。', 'warn'));
      return;
    }
    const diskWarn = n.disk_avail_mb > 0 && n.disk_avail_mb < 15 * 1024;
    const items = [
      chip('磁盘 ' + fmtGB(n.disk_avail_mb),
        diskWarn ? '磁盘剩余不足 15 GB，任务产物可能写满；先清理这台机器。' : '剩余磁盘空间：任务产物写到受管目录，空间不足会先在这里体现。',
        diskWarn ? 'warn' : ''),
    ];
    if (n.max_slots) items.push(chip('任务 ' + (n.active_jobs || 0) + '/' + n.max_slots,
      '正在运行的任务数 / 同时上限；满了以后新任务排队。'));
    if (n.queued_jobs > 0) items.push(chip('排队 ' + n.queued_jobs, '已经分到这台设备、等待空闲任务数的任务。'));
    const pools = n.pools || [];
    if (hasAllPools(n)) {
      items.push(chip('全部任务池', '已加入全部任务池：' + pools.join('、'), 'on'));
    } else if (pools.length) {
      const names = pools.length > 3
        ? pools.slice(0, 3).join('·') + ' +' + (pools.length - 3)
        : pools.join('·');
      items.push(chip('池 ' + names, pools.map(poolTip).join(' '), 'on'));
    }
    if (n.metered) items.push(chip('手机流量', '这台设备走手机流量，不自动接任务；派大文件前先算流量。', 'warn'));
    if (n.dispatch_strength) {
      const eq = n.dispatch_strength === 'default' && n.effective_weight ? '·' + n.effective_weight : '';
      const tip = n.dispatch_strength === 'low'
        ? '任务派发强度低：池任务少分到这台设备。'
        : n.dispatch_strength === 'high'
          ? '任务派发强度高：这台机器性能好，池任务会多分到这里。'
          : '任务派发强度默认：按设备性能自动调整' + (n.effective_weight ? '（当前权重 ' + n.effective_weight + '）' : '') + '。';
      items.push(chip('派发 ' + (STRENGTH_LABEL[n.dispatch_strength] || n.dispatch_strength) + eq, tip));
    } else if (n.weight > 1) {
      items.push(chip('权重' + n.weight, '任务权重 ' + n.weight + '：越高分到的池任务越多。'));
    }
    if (n.agent_version && vs.latest && cmpVersion(n.agent_version, vs.latest) < 0) {
      items.push(chip('v' + n.agent_version, 'agent 版本落后于舰队主流 ' + vs.latest + '，建议执行 farm update。', 'warn'));
    }
    chips.replaceChildren(...items);
  }
}

function nodeCard(n, idx, animate) {
  const card = el('button', {
    class: 'node-card' + (animate ? ' animate' : ''),
    type: 'button',
    style: animate ? '--i:' + Math.min(idx, 14) : null,
    'data-node-id': n.node_id,
    onclick: () => openNodeEditor(n.node_id),
  },
    el('div', { class: 'node-top' },
      el('span', { class: 'node-orb' }),
      el('div', { class: 'node-identity' },
        el('div', { class: 'node-alias' }),
        el('div', { class: 'node-id' })),
      el('span', { class: 'node-warn', hidden: true }, icon('alert')),
      el('span', { class: 'badge node-badge' })),
    el('div', { class: 'node-meta' }),
    el('div', { class: 'node-meters' },
      el('div', { class: 'meter' },
        el('span', { class: 'meter-label', text: 'CPU' }),
        el('span', { class: 'meter-track' }, el('i', { class: 'meter-fill' })),
        el('span', { class: 'meter-val' })),
      el('div', { class: 'meter' },
        el('span', { class: 'meter-label', text: '内存' }),
        el('span', { class: 'meter-track' }, el('i', { class: 'meter-fill' })),
        el('span', { class: 'meter-val' }))),
    el('div', { class: 'node-foot' }),
    el('span', { class: 'node-arrow', 'aria-hidden': 'true' }, icon('chevron')));
  updateNodeCard(card, n);
  // 首屏卡片保留入场动画的延迟；轮询更新时不会再重置。
  if (animate) card.style.setProperty('--i', String(Math.min(idx, 14)));
  return card;
}

function renderDispatch() {
  const d = state.overview?.dispatch;
  const btn = $('#dispatch-toggle');
  const label = $('#dispatch-label');
  if (!btn || !label) return;
  const st = d?.state || 'unknown';
  const n = (d?.queued || 0) + (d?.running || 0);
  if (st === 'on') {
    label.textContent = '分摊：开';
    btn.title = '点击关闭：不再接新的池任务，存量池任务跑完后自动关闭';
  } else if (st === 'draining') {
    label.textContent = '关闭中 · 剩 ' + n;
    btn.title = '正在等存量池任务跑完；跑完自动关闭，定点任务不受影响';
  } else if (st === 'off') {
    label.textContent = '分摊：关';
    btn.title = '点击开启任务分摊';
  } else {
    label.textContent = '分摊：—';
    btn.title = '读不到分摊状态';
  }
  btn.dataset.state = st;
  btn.disabled = state.readOnly || st === 'draining' || st === 'unknown';
}

/* ------------------------------------------------------------------ 设备设置 */

function findNode(id) {
  return (state.overview?.nodes || []).find(n => n.node_id === id);
}

function adminStateLabel(s) {
  if (s === 'DRAINING') return '暂停接单';
  if (s === 'DISABLED') return '已停用';
  return '正常接单';
}

function renderPoolPicker() {
  const picker = $('#nd-pool-picker');
  const input = $('#nd-pools');
  if (!picker || !input) return;
  const selected = new Set(splitList(input.value, ','));
  const known = fleetPools();
  const extra = [...selected].filter(p => !known.includes(p));
  picker.replaceChildren(...[...known, ...extra].map(p => {
    const btn = el('button', {
      type: 'button',
      class: 'pool-chip' + (selected.has(p) ? ' on' : ''),
      'aria-pressed': String(selected.has(p)),
      'data-tip': poolTip(p),
    },
      el('span', { text: p }),
      el('span', { class: 'pool-chip-desc', text: poolLabel(p) }));
    btn.addEventListener('click', () => {
      const next = new Set(splitList(input.value, ','));
      if (next.has(p)) next.delete(p); else next.add(p);
      input.value = [...next].join(', ');
      renderPoolPicker();
    });
    return btn;
  }));
}

function setEditorPools(pools) {
  const input = $('#nd-pools');
  if (!input) return;
  input.value = [...new Set(pools)].join(', ');
  renderPoolPicker();
}

const STRENGTH_LABEL = { low: '低', default: '默认', high: '高' };

function setNodeStrength(value) {
  if (!STRENGTH_LABEL[value]) value = 'default';
  state.editStrength = value;
  $$('#nd-strength button').forEach(b => {
    b.setAttribute('aria-selected', String(b.dataset.strength === value));
  });
  const hint = $('#nd-strength-hint');
  if (!hint) return;
  const n = findNode(state.editNode);
  if (value === 'default') {
    const eff = n && n.dispatch_strength === 'default' && n.effective_weight ? n.effective_weight : 0;
    hint.textContent = eff > 0
      ? `默认 = 按设备性能自动调整任务派发强度（当前自动权重 ${eff}）；不了解这个设置就选默认。`
      : '默认 = 按设备性能自动调整任务派发强度；不了解这个设置就选默认。';
  } else if (value === 'high') {
    hint.textContent = '高 = 这台机器性能好，会多派任务。';
  } else {
    hint.textContent = '低 = 少派任务。';
  }
}

function openNodeEditor(id) {
  const n = findNode(id);
  if (!n) return toast('找不到设备 ' + id, 'err', 5000);
  state.editNode = id;
  const st = nodeStatus(n);
  state.editStrength = n.dispatch_strength || 'default';

  $('#nd-title').textContent = n.alias || n.node_id;
  $('#nd-sub').textContent = `${n.node_id} · ${osLabel(n.os)} · ${vipLabel(n.vip)}`;
  $('#nd-orb').dataset.state = st.state;

  const slots = n.max_slots
    ? `${n.active_jobs || 0} / ${n.max_slots}`
    : `${n.active_jobs || 0}`;
  $('#nd-info').replaceChildren(
    el('div', { class: 'summary-cell' }, el('span', { text: '状态' }), el('b', { text: st.text + (n.stale ? ' · 心跳过期' : '') })),
    el('div', { class: 'summary-cell' }, el('span', { text: '运行任务' }), el('b', { text: slots + (n.queued_jobs ? ' · 排队 ' + n.queued_jobs : '') })),
    el('div', { class: 'summary-cell' }, el('span', { text: '磁盘剩余' }), el('b', { text: fmtGB(n.disk_avail_mb) })),
    el('div', { class: 'summary-cell' }, el('span', { text: 'Agent' }), el('b', { text: n.agent_version || '—' })));

  $('#nd-alias').value = n.alias || '';
  $('#nd-pools').value = (n.pools || []).join(', ');
  renderPoolPicker();
  $('#nd-slots').value = n.max_slots || '';
  setNodeStrength(state.editStrength);
  $('#nd-overflow').value = typeof n.allow_overflow === 'boolean' ? String(n.allow_overflow) : '';
  $('#nd-metered').value = typeof n.metered === 'boolean' ? String(n.metered) : '';
  $('#nd-note').value = n.note || '';
  $('#nd-dirs').value = (n.allowed_dirs || []).join('; ');
  const advanced = $('#node-dialog .advanced');
  if (advanced) advanced.open = false;

  $('#nd-actions').replaceChildren(...nodeActionButtons(n));
  const dlg = $('#node-dialog');
  if (!dlg.open) dlg.showModal();
  setTimeout(() => $('#nd-alias').focus(), 40);
}

function nodeActionButtons(n) {
  if (state.readOnly) {
    return [el('span', { class: 'hint', text: '当前没有设备操作权限。' })];
  }
  const out = [];
  if (n.admin_state === 'ENABLED' || !n.admin_state) {
    out.push(nodeActionButton(n.node_id, 'drain', '暂停接单', '已暂停接单'));
    out.push(nodeActionButton(n.node_id, 'disable', '停用', '已停用'));
  } else if (n.admin_state === 'DRAINING') {
    out.push(nodeActionButton(n.node_id, 'undrain', '恢复接单', '已恢复接单'));
    out.push(nodeActionButton(n.node_id, 'disable', '停用', '已停用'));
  } else {
    out.push(nodeActionButton(n.node_id, 'enable', '启用', '已启用'));
  }
  const primaryOS = n.os === 'linux' ? 'linux' : 'windows';
  out.push(...kitActions(n.node_id, primaryOS, false));
  out.push(el('button', {
    class: 'btn sm', type: 'button',
    onclick: () => rotateNodeToken(n.node_id),
  }, icon('key'), '更换令牌'));
  out.push(el('button', {
    class: 'btn sm danger', type: 'button',
    onclick: () => deleteNode(n.node_id),
  }, icon('trash'), '删除设备'));
  return out;
}

async function saveNodeEditor(ev) {
  ev.preventDefault();
  const id = state.editNode;
  if (!id) return;
  const body = {
    alias: $('#nd-alias').value.trim(),
    pools: [...new Set(splitList($('#nd-pools').value, ','))],
    dispatch_strength: state.editStrength,
  };
  const slots = $('#nd-slots').value.trim();
  if (slots) {
    const n = Number(slots);
    if (!Number.isInteger(n) || n < 1) return toast('任务数必须是正整数', 'err');
    body.max_slots = n;
  }
  if ($('#nd-overflow').value !== '') body.allow_overflow = $('#nd-overflow').value === 'true';
  if ($('#nd-metered').value !== '') body.metered = $('#nd-metered').value === 'true';
  const note = $('#nd-note').value.trim();
  if (note) body.note = note;
  const dirs = splitList($('#nd-dirs').value, ';');
  if (dirs.length) body.allowed_dirs = dirs;

  const btn = $('#nd-save');
  btn.disabled = true;
  try {
    await api('POST', `/api/node/${encodeURIComponent(id)}`, body);
    $('#node-dialog').close();
    toast(`${id} 配置已更新`, 'ok');
    await loadOverview();
  } catch (e) {
    toast(e.message, 'err', 5000);
  } finally {
    btn.disabled = false;
  }
}

function splitList(s, sep) {
  return String(s || '').split(sep).map(x => x.trim()).filter(Boolean);
}

function nodeActionButton(id, action, label, doneText) {
  return el('button', {
    class: 'btn sm' + (action === 'disable' ? ' danger' : ''), type: 'button',
    onclick: async () => {
      if (state.readOnly) return toast('当前没有执行权限', 'err');
      if (action === 'drain') {
        const ok = await openConfirm({
          title: '暂停接单', sub: id,
          text: '这台设备会停止领取任何新任务，正在跑的任务继续跑完。',
          items: ['池任务不会再分到这台设备', '定点 --node 任务也会被拒绝', '随时可以在设备设置里恢复接单'],
          confirmLabel: '暂停接单',
        });
        if (!ok) return;
      }
      if (action === 'disable') {
        const ok = await openConfirm({
          title: '停用设备', sub: id,
          text: '停用后，即使任务点名这台设备也不会派发。',
          items: ['调度完全停止，正在跑的任务继续', '设备仍保持连接，可随时启用', '不会删除设备或令牌'],
          confirmLabel: '停用', danger: true,
        });
        if (!ok) return;
      }
      try {
        await api('POST', `/api/node/${encodeURIComponent(id)}/${action}`);
        toast(`${id} ${doneText}`, 'ok');
        await loadOverview();
        if (findNode(id)) openNodeEditor(id); else $('#node-dialog').close();
      } catch (e) {
        toast(errorText(e), 'err', 5000);
      }
    },
  }, label);
}

async function deleteNode(id) {
  const n = findNode(id);
  if (!n) return toast('找不到设备 ' + id, 'err', 5000);
  const ok = await openConfirm({
    title: '删除设备 ' + id,
    sub: (n.alias || '未命名') + ' · ' + vipLabel(n.vip),
    text: '这个操作不能撤销。删除后：',
    items: [
      '该设备的令牌立即失效，机器上的 agent 重连会被拒绝',
      '机器上已安装的 farm agent 需要手动卸载',
      '历史任务与操作记录保留，不会跟着消失',
      'VIP 会释放，可以分配给新设备',
    ],
    requireText: id,
    inputLabel: '输入设备 ID「' + id + '」确认',
    confirmLabel: '永久删除',
    danger: true,
  });
  if (!ok) return;
  try {
    await api('DELETE', '/api/node/' + encodeURIComponent(id));
    toast(id + ' 已从配置删除', 'ok', 4000);
    $('#node-dialog').close();
    await loadOverview();
  } catch (e) {
    toast(errorText(e), 'err', 6000);
  }
}

async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    toast('已复制', 'ok');
    return;
  } catch { /* 非安全上下文或权限拒绝，走旧接口 */ }
  const ta = el('textarea', { class: 'copy-fallback', 'aria-hidden': 'true' });
  ta.value = text;
  document.body.append(ta);
  ta.select();
  try {
    document.execCommand('copy');
    toast('已复制', 'ok');
  } catch {
    toast('复制失败，请手动选择文本', 'err');
  } finally {
    ta.remove();
  }
}

function showRotatedToken(id, token) {
  const box = $('#d-token');
  box.hidden = false;
  box.replaceChildren(
    el('div', { class: 'token-reveal-head' }, icon('key'), el('span', { text: '新令牌（只显示一次）' })),
    el('div', { class: 'token-row' },
      el('code', { text: token }),
      el('button', { class: 'btn sm', type: 'button', onclick: () => copyText(token) }, icon('copy'), '复制')),
    el('p', { text: '旧令牌已立即失效。把这台机器上的 agent 用新安装包重装后，它才会重新上线。' }));
  box.scrollIntoView({ block: 'nearest' });
}

function showRotatedTokenUnavailable(id) {
  const box = $('#d-token');
  const cmd = `farm token rotate --node ${id}`;
  box.hidden = false;
  box.replaceChildren(
    el('div', { class: 'token-reveal-head' }, icon('alert'), el('span', { text: '令牌已轮换，但接口没有回传明文' })),
    el('p', { text: '面板不会把设备令牌发到浏览器。请在命令行执行下面的命令重新生成并显示新令牌：' }),
    el('div', { class: 'token-row' },
      el('code', { text: cmd }),
      el('button', { class: 'btn sm', type: 'button', onclick: () => copyText(cmd) }, icon('copy'), '复制命令')),
    el('p', { text: '拿到新令牌后，那台机器必须用新安装包重装 agent，旧令牌已经失效。' }));
  box.scrollIntoView({ block: 'nearest' });
}

async function rotateNodeToken(id) {
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  const ok = await openConfirm({
    title: '轮换节点令牌', sub: id,
    text: '这是不可逆的高危操作，令牌一旦轮换，旧令牌立即失效。',
    items: [
      '这台设备会立刻从舰队失联，直到用新安装包重装 agent',
      '正在跑的任务可能中断，结果可能不完整',
      '旧令牌无法恢复，只能重新生成',
    ],
    requireText: id,
    inputLabel: `输入设备 ID「${id}」确认轮换`,
    confirmLabel: '轮换令牌',
    danger: true,
  });
  if (!ok) return;
  try {
    const r = await api('POST', `/api/node/${encodeURIComponent(id)}`, { rotate_token: true });
    const token = r && typeof r.token === 'string' ? r.token : '';
    $('#node-dialog').close();
    closeWatch();
    $('#drawer').hidden = false;
    $('#scrim').hidden = false;
    $('#d-title').textContent = id;
    $('#d-sub').textContent = '设备令牌';
    $('#d-kv').replaceChildren();
    $('#d-output-head').hidden = true;
    $('#d-out').hidden = true;
    $('#d-out').textContent = '';
    $('#d-callout').hidden = true;
    $('#d-callout').replaceChildren();
    $('#d-actions').replaceChildren();
    if (token) showRotatedToken(id, token);
    else showRotatedTokenUnavailable(id);
    toast('令牌已轮换，旧令牌立即失效', 'ok', 5000);
    await loadOverview();
  } catch (e) {
    toast(errorText(e), 'err', 6000);
  }
}

/* ------------------------------------------------------------------ 添加设备 */

const ADD_NODE_OS = {
  windows: { label: 'Windows', slots: 2, dir: 'D:\\farm-work' },
  linux: { label: 'Linux', slots: 1, dir: '/var/lib/farm/work' },
};

function setAddNodeError(msg) {
  const box = $('#an-error');
  box.hidden = !msg;
  box.textContent = msg || '';
}

function setAddNodeStep(step) {
  state.addNode.step = step;
  $$('.wizard-step').forEach(s => { s.hidden = Number(s.dataset.step) !== step; });
  $$('#an-steps li').forEach(li => {
    const n = Number(li.dataset.step);
    li.classList.toggle('active', n === step);
    li.classList.toggle('done', n < step);
    if (n === step) li.setAttribute('aria-current', 'step');
    else li.removeAttribute('aria-current');
    const num = li.querySelector('span');
    if (num) num.textContent = n < step ? '✓' : String(n);
  });
  $('#an-next').hidden = step === 2;
  $('#an-cancel').textContent = step === 2 ? '关闭' : '取消';
  $('#an-done').hidden = step !== 2;
  $('#an-next').textContent = '登记并获取安装包';
  if (step === 2) $('#an-done').focus();
}

function chooseAddNodeOS(osName) {
  if (!ADD_NODE_OS[osName]) return;
  const prev = ADD_NODE_OS[state.addNode.os];
  const spec = ADD_NODE_OS[osName];
  state.addNode.os = osName;
  $$('#an-os button').forEach(b => {
    b.setAttribute('aria-selected', String(b.dataset.os === osName));
  });
  const slots = $('#an-slots');
  if (slots) {
    const cur = slots.value.trim();
    if (!cur || (prev && Number(cur) === prev.slots)) slots.value = String(spec.slots);
  }
  const dirs = $('#an-dirs');
  if (dirs) {
    const cur = dirs.value.trim();
    if (!cur || (prev && cur === prev.dir)) dirs.value = spec.dir;
  }
  setAddNodeError('');
}

function chooseAddNodeStrength(strength) {
  if (!STRENGTH_LABEL[strength]) return;
  state.addNode.strength = strength;
  $$('#an-strength button').forEach(b => {
    b.setAttribute('aria-selected', String(b.dataset.strength === strength));
  });
  setAddNodeError('');
}

function resetAddNodeWizard() {
  state.addNode = { step: 1, os: 'windows', strength: 'default', result: null };
  $('#add-node-form').reset();
  $('#an-vip').value = '';
  $('#an-result-id').textContent = '—';
  $('#an-result-alias').textContent = '—';
  $('#an-result-vip').textContent = '—';
  $('#an-result-os').textContent = '—';
  $('#an-result-slots').textContent = '—';
  $('#an-result-strength').textContent = '—';
  $('#an-kits').replaceChildren();
  $('#an-other-kit-link').replaceChildren();
  $('#an-other-kit').hidden = true;
  $('#an-done').hidden = true;
  $('#an-next').disabled = false;
  $('#an-next').hidden = false;
  $('#an-cancel').textContent = '取消';
  setAddNodeError('');
  chooseAddNodeOS('windows');
  chooseAddNodeStrength('default');
  setAddNodeStep(1);
}

function openAddNodeWizard() {
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  resetAddNodeWizard();
  $('#add-node-dialog').showModal();
  $('#an-close').focus();
}

function renderAddNodeResult(r) {
  const os = r.os === 'linux' ? 'linux' : 'windows';
  const other = os === 'linux' ? 'windows' : 'linux';
  $('#an-result-id').textContent = r.id || '—';
  $('#an-result-alias').textContent = r.alias || $('#an-alias').value.trim() || '—';
  $('#an-result-vip').textContent = vipLabel(r.vip);
  $('#an-result-os').textContent = osLabel(os);
  $('#an-result-slots').textContent = $('#an-slots').value.trim() || String(ADD_NODE_OS[os].slots);
  $('#an-result-strength').textContent = STRENGTH_LABEL[state.addNode.strength] || state.addNode.strength;
  $('#an-kits').replaceChildren(...kitActions(r.id, os, true));
  $('#an-other-kit-link').replaceChildren(...kitActions(r.id, other, false));
  $('#an-other-kit').hidden = false;
  setAddNodeStep(2);
}

async function submitAddNode(ev) {
  if (ev) ev.preventDefault();
  if (state.addNode.step !== 1) return;

  const alias = $('#an-alias').value.trim();
  const vipRaw = $('#an-vip').value.trim();
  const slotsRaw = $('#an-slots').value.trim();
  const body = {
    os: state.addNode.os,
    dispatch_strength: state.addNode.strength,
    pools: splitList($('#an-pools').value, ','),
  };
  if (slotsRaw) {
    const slots = Number(slotsRaw);
    if (!Number.isInteger(slots) || slots < 1) {
      setAddNodeError('任务位必须是正整数');
      $('#an-slots').focus();
      return;
    }
    body.max_slots = slots;
  }
  const id = $('#an-id').value.trim();
  if (id) body.id = id;
  if (alias) body.alias = alias;
  const dirs = splitList($('#an-dirs').value, ';');
  if (dirs.length) body.dirs = dirs;
  if (vipRaw) {
    const vip = Number(vipRaw);
    if (!Number.isInteger(vip) || vip < 2 || vip > 254) {
      setAddNodeError('组网地址末段必须是 2–254 之间的整数');
      $('#an-vip').focus();
      return;
    }
    body.vip = vip;
  }

  const btn = $('#an-next');
  btn.disabled = true;
  btn.textContent = '登记中…';
  setAddNodeError('');
  try {
    const r = await api('POST', '/api/nodes', body);
    state.addNode.result = r;
    renderAddNodeResult(r);
    toast('已登记，下载安装包拷到新机器', 'ok', 5000);
    await loadOverview();
  } catch (e) {
    setAddNodeError(errorText(e));
  } finally {
    btn.disabled = false;
    if (state.addNode.step === 1) btn.textContent = '登记并获取安装包';
  }
}

/* ------------------------------------------------------------------ 设置 */

function renderSettings() {
  const ov = state.overview;
  const hub = (ov?.hubs || [])[0];
  const failed = !!state.overviewError;
  const loading = !ov && !failed;
  const hubURL = hub?.url || hub?.hub || ov?.active || '—';
  const status = $('#st-hub-status');
  if (!status) return;
  status.className = 'badge ' + (failed || (hub && hub.ok === false) ? 'err' : loading ? 'mute' : 'ok');
  status.textContent = failed ? '未连接' : hub && hub.ok === false ? '未连接' : loading ? '读取中' : '已连接';
  $('#st-hub').textContent = hubURL || '—';
  $('#st-active').textContent = ov?.active || '—';
  const mode = $('#st-mode');
  if (failed || loading) {
    mode.textContent = loading ? '读取中…' : '未知';
  } else {
    mode.replaceChildren(el('span', {
      class: 'badge ' + (state.readOnly ? 'mute' : 'ok'),
      text: state.readOnly ? '无权限' : '可执行',
    }));
  }
  $('#st-version').textContent = ov?.version || state.session?.version || '—';
}

async function loadSession() {
  try {
    const s = await api('GET', '/api/session');
    state.session = s;
    renderSessionInfo();
  } catch (e) { /* 未登录时 api() 已跳去登录页 */ }
}

function renderSessionInfo() {
  const s = state.session;
  if (!s) return;
  // 没连上 hub 时 overview 拿不到 version；面板自己的版本仍应从 session 显示出来。
  if (s.version) {
    const vt = $('#ver-text');
    if (vt) vt.textContent = 'farm ' + s.version;
  }
  const banner = $('#pw-weak-banner');
  if (banner) {
    banner.hidden = !s.password_weak;
    if (s.password_weak) {
      const len = s.password_len ? `当前密码只有 ${s.password_len} 位` : '当前密码为空';
      $('#pw-weak-text').textContent = `${len}，少于 6 位；请设置至少 6 个字符的密码。`;
    }
  }
}

function updatePasswordStrength() {
  const bars = $('#pw-strength-bars');
  const text = $('#pw-strength-text');
  if (!bars || !text) return;
  const pw = $('#pw-new')?.value || '';
  if (!pw) {
    bars.dataset.level = '0';
    text.textContent = '公网反代部署请避免弱口令';
    return;
  }
  let score = 0;
  if (pw.length >= 6) score++;
  if (pw.length >= 10) score++;
  if (/[a-z]/.test(pw) && /[A-Z0-9]/.test(pw)) score++;
  if (/[^a-zA-Z0-9]/.test(pw) || pw.length >= 14) score++;
  const labels = ['', '偏弱：建议至少 8 位并混用字母和数字', '一般：可增加长度或加入符号', '较强：满足日常公网使用', '很强：高强度登录口令'];
  bars.dataset.level = String(Math.max(1, score));
  text.textContent = pw.length < 6 ? '不足 6 位，无法保存' : (labels[score] || labels[1]);
}

async function changePassword(e) {
  e.preventDefault();
  const oldPw = $('#pw-old').value;
  const newPw = $('#pw-new').value;
  const confirmPw = $('#pw-confirm').value;
  if (!oldPw) return toast('先输入当前密码', 'err');
  if (newPw.length < 6) return toast('新密码至少 6 个字符', 'err');
  if (newPw !== confirmPw) return toast('两次输入的新密码不一样', 'err');
  if (newPw === oldPw) return toast('新密码不能和当前密码一样', 'err');
  const btn = $('#pw-save');
  btn.disabled = true;
  btn.textContent = '保存中…';
  try {
    await api('POST', '/api/password', { old_password: oldPw, new_password: newPw });
    $('#pw-form').reset();
    toast('密码已更新，其他已登录窗口已退出', 'ok', 5000);
    await loadSession();
  } catch (err) {
    toast(errorText(err), 'err', 6000);
  } finally {
    btn.disabled = false;
    btn.textContent = '保存新密码';
  }
}

async function reloadHubConfig() {
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  const ok = await openConfirm({
    title: '重读设备配置',
    sub: 'hub 会从磁盘重新读取 nodes.yaml',
    text: '配置会立即生效，正在运行的任务不受影响。',
    items: ['设备增删、任务池与权重变更立即生效', '不会重启 hub 或 agent', '如果配置文件写错，可能影响后续派发'],
    confirmLabel: '重读配置',
  });
  if (!ok) return;
  const btn = $('#st-reload');
  btn.disabled = true;
  try {
    const r = await api('POST', '/api/reload', {});
    toast('配置已重读：' + (r.nodes ?? '?') + ' 台在册', 'ok');
    await loadOverview();
  } catch (e) {
    toast(errorText(e), 'err', 6000);
  } finally {
    btn.disabled = false;
  }
}

/* ------------------------------------------------------------------ 控制台服务 */

async function loadService() {
  try {
    const s = await api('GET', '/api/service');
    state.service = s;
    renderService();
  } catch (e) {
    const badge = $('#svc-badge');
    if (badge) { badge.className = 'badge err'; badge.textContent = '读取失败'; }
  }
}

function renderService() {
  const s = state.service;
  if (!s) return;
  const badge = $('#svc-badge');
  const orb = $('#svc-orb');
  const name = $('#svc-state');
  const note = $('#svc-note');
  const auto = $('#svc-auto');

  const installed = !!s.installed;
  const running = !!s.running;
  const interactive = !!s.interactive;
  const active = running || interactive;
  const starting = s.state === 'starting' || s.state === 'stopping';
  let label = '未安装';
  let stateName = 'idle';
  if (starting) { label = s.state === 'starting' ? '正在启动…' : '正在停止…'; stateName = 'busy'; }
  else if (active) { label = '运行中'; stateName = 'ok'; }
  else if (installed) { label = '已停止'; stateName = 'err'; }

  if (badge) {
    badge.className = 'badge ' + (active ? 'ok' : installed ? 'err' : 'mute');
    badge.textContent = label;
  }
  if (orb) orb.dataset.state = stateName;
  if (name) name.textContent = installed ? 'farm 控制台服务' : '当前以命令行运行';
  if (note) {
    note.textContent = interactive
      ? '前台进程 · PID ' + (s.pid || '—') + ' · 打开「开机自启」会注册为系统服务'
      : running
        ? '后台常驻 · ' + (location.origin || 'http://127.0.0.1:8787')
        : installed
          ? '服务已停止，面板会短暂不可用。'
          : (s.hint || '安装桌面端后可在这里启停与设置开机自启。');
  }
  const st = $('#svc-start-type');
  if (st) {
    st.textContent = s.start_type === 'auto' ? '自动（开机自启）' : s.start_type === 'manual' ? '手动' : s.start_type === 'disabled' ? '已禁用' : '—';
  }
  if (auto) {
    auto.checked = s.start_type === 'auto';
    auto.disabled = state.readOnly || state.serviceBusy;
  }
  const canService = installed && !state.readOnly && !state.serviceBusy;
  const canStop = active && !state.readOnly && !state.serviceBusy;
  [['#svc-start', canService], ['#svc-stop', canStop], ['#svc-restart', canService]].forEach(([id, can]) => {
    const b = $(id);
    if (b) b.disabled = !can;
  });
}

async function serviceAction(action) {
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  const installed = !!state.service?.installed;
  const interactive = !!state.service?.interactive;
  if ((action === 'start' || action === 'restart') && !installed) return toast('服务未安装', 'err');
  if (action === 'stop' && !installed && !interactive) return toast('没有可停止的面板进程', 'err');
  if (action === 'stop') {
    const ok = await openConfirm({
      title: '停止控制台',
      sub: installed ? '农场控制台服务' : '当前前台进程',
      text: '停止后这个页面会立即断开，设备与任务本身不受影响。',
      items: installed
        ? ['后台服务会停止，开机自启仍然保留', '重新启动：farm ui start 或系统服务管理器']
        : ['需要重新运行 farm ui 才能打开面板', '设备、agent 和 hub 都不受影响'],
      confirmLabel: '停止控制台',
      danger: true,
    });
    if (!ok) return;
  }
  if (action === 'restart') {
    const ok = await openConfirm({
      title: '重启控制台',
      sub: installed ? '农场控制台服务' : '当前进程',
      text: '页面会断开几秒，服务重启后自动恢复。',
      confirmLabel: '重启',
    });
    if (!ok) return;
  }
  state.serviceBusy = true;
  renderService();
  try {
    await api('POST', '/api/service', { action });
    if (action === 'stop') {
      showStoppedScreen();
      return;
    }
    toast(action === 'start' ? '正在启动服务…' : '正在重启服务…', 'ok');
    setTimeout(loadService, 1500);
    setTimeout(loadService, 4500);
  } catch (e) {
    toast(errorText(e), 'err', 5000);
  } finally {
    state.serviceBusy = false;
    setTimeout(renderService, 250);
  }
}

function showStoppedScreen() {
  stopTimer();
  closeWatch();
  const screen = $('#stopped-screen');
  if (screen) screen.hidden = false;
  $('#scrim').hidden = true;
  setTimeout(() => {
    const retry = $('#stopped-retry');
    if (retry) retry.focus();
  }, 50);
}

async function toggleAutostart(ev) {
  const on = ev.target.checked;
  if (state.readOnly) { ev.target.checked = !on; return toast('当前没有执行权限', 'err'); }
  if (on && state.service && !state.service.installed) {
    const ok = await openConfirm({
      title: '开启开机自启',
      sub: '当前面板以命令行运行，还没有注册控制台服务',
      text: '开机自启要先把控制台注册为系统服务（Windows 需要管理员权限）。',
      items: ['注册 farm-ui 系统服务并设为自动启动', '当前页面不会中断；下次开机由服务接管'],
      confirmLabel: '注册并开启',
    });
    if (!ok) { ev.target.checked = false; return; }
    state.serviceBusy = true;
    renderService();
    try {
      await api('POST', '/api/service', { action: 'install' });
      toast('已注册控制台服务并开启开机自启', 'ok', 5000);
      await loadService();
    } catch (e) {
      ev.target.checked = false;
      toast(errorText(e), 'err', 7000);
    } finally {
      state.serviceBusy = false;
      renderService();
    }
    return;
  }
  state.serviceBusy = true;
  renderService();
  try {
    await api('POST', '/api/service', { action: 'autostart', enabled: on });
    toast(on ? '已开启开机自启' : '已关闭开机自启', 'ok');
    await loadService();
  } catch (e) {
    ev.target.checked = !on;
    toast(errorText(e), 'err', 5000);
  } finally {
    state.serviceBusy = false;
    renderService();
  }
}

/* ------------------------------------------------------------------ Hub 页 */

function renderHubPage() {
  const ov = state.overview;
  const box = $('#hub-cards');
  if (!box) return;
  if (!ov) { box.replaceChildren(); return; }
  const primary = (ov.active || '').replace(/\/+$/, '');
  const eps = ov.hubs || [];
  box.replaceChildren(...eps.map(h => {
    const base = (h.hub || '').replace(/\/+$/, '');
    const down = !h.ok;
    const isPrimary = base === primary;
    const actions = el('div', { class: 'hub-actions' });
    if (h.fp) {
      actions.append(el('button', {
        class: 'btn sm', type: 'button', text: '复制指纹',
        onclick: (ev) => { ev.stopPropagation(); copyText(h.fp); },
      }));
    }
    return el('div', { class: 'hub-card' + (down ? ' down' : '') + (isPrimary ? ' primary' : '') },
      el('div', { class: 'hub-card-top' },
        el('span', { class: 'dot', dataset: { state: down ? 'err' : 'ok' } }),
        el('span', { class: 'hub-host', text: base.replace('https://', '') }),
        el('span', { class: 'spacer' }),
        isPrimary ? el('span', { class: 'badge info', text: '当前' }) : null,
        el('span', { class: 'badge ' + (down ? 'err' : 'ok'), text: down ? '挂' : '正常' })),
      el('div', { class: 'hub-sub' },
        down ? el('span', { text: h.error || '连不上' })
          : el('span', {}, el('b', { text: (h.nodes_online || 0) }), ' 在线 / ', el('b', { text: (h.nodes_total || 0) }), ' 在册'),
        !down && el('span', { text: h.latency_ms + 'ms' }),
        !down && h.nodes_stale ? el('span', { text: (h.nodes_stale || 0) + ' 假在线' }) : null,
        !down ? el('span', { text: h.fp_match ? '证书匹配' : '证书不符' }) : null,
        isPrimary && state.metrics ? el('span', { text: '运行 ' + fmtUptime(state.metrics.uptime_sec) }) : null),
      h.fp ? el('div', { class: 'hub-fp' },
        el('span', { text: 'SHA-256 ' + h.fp, title: h.fp })) : null,
      actions);
  }));
}

const HUB_INSTALL = {
  linux: {
    cmd: 'curl -fsSL https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh | sudo bash',
    url: 'https://github.com/Spengdada/farm/releases/latest/download/install-hub.sh',
    label: 'install-hub.sh',
  },
  windows: {
    cmd: 'irm https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1 | iex',
    url: 'https://github.com/Spengdada/farm/releases/latest/download/install-hub.ps1',
    label: 'install-hub.ps1',
  },
};

function renderHubChange() {
  const c = HUB_INSTALL[state.hubChangeOs] || HUB_INSTALL.linux;
  const ic = $('#hc-install-cmd');
  if (ic) ic.textContent = c.cmd;
  const lg = $('#hc-login-cmd');
  if (lg) lg.textContent = 'farm login https://<新地址>:8710 --token <管理员令牌>';
  const dl = $('#hc-download');
  if (dl) {
    dl.href = c.url;
    const lbl = $('#hc-download-label');
    if (lbl) lbl.textContent = c.label;
  }
  selectSeg('#hc-os', 'os', state.hubChangeOs);
}

function openHubChange() {
  renderHubChange();
  $('#hub-change-dialog').showModal();
}

/* ------------------------------------------------------------------ 指标 */

async function loadMetrics() {
  try {
    state.metrics = await api('GET', '/api/metrics');
    renderMetrics();
    if (state.view === 'audit') renderAudit();
  } catch (e) {
    if (state.view === 'hubs') $('#sync').textContent = '指标读取失败';
  }
}

function renderMetrics() {
  const m = state.metrics;
  if (!m) return;
  const set = (id, text) => { const n = $(id); if (n) n.textContent = text; };
  set('#m-nodes', `${m.nodes_online || 0} / ${m.nodes_total || 0}`);
  set('#m-nodes-note', `在线 ${m.nodes_online || 0} · 在册 ${m.nodes_total || 0}`);
  set('#m-uptime', fmtUptime(m.uptime_sec));
  set('#m-goroutines', `${m.goroutines || 0} 个协程`);
  const healthOrb = $('#hub-health-orb');
  if (healthOrb) {
    const low = (m.disk_free_mb || 0) > 0 && m.disk_free_mb < 5 * 1024;
    healthOrb.dataset.state = low ? 'busy' : 'ok';
    healthOrb.title = low ? 'hub 磁盘剩余不足 5 GB' : 'hub 存储正常';
  }

  const jobs = m.jobs || {};
  const order = [
    ['done', '完成', 'ok'],
    ['running', '运行中', 'info'],
    ['queued', '排队', ''],
    ['failed', '失败', 'err'],
    ['unknown', '未知', 'warn'],
  ];
  const total = order.reduce((sum, [k]) => sum + (jobs[k] || 0), 0);
  set('#m-jobs', fmtCount(total));
  set('#m-jobs-note', `排队 ${jobs.queued || 0} · 运行 ${jobs.running || 0}`);
  set('#m-jobs-total', `共 ${fmtCount(total)} 条`);

  const max = Math.max(1, ...order.map(([k]) => jobs[k] || 0));
  const bars = $('#m-job-bars');
  if (bars) {
    bars.replaceChildren(...order.map(([k, label, cls]) => {
      const n = jobs[k] || 0;
      const clickable = k === 'failed' || k === 'unknown';
      return el(clickable ? 'button' : 'div', {
        class: 'bar-row' + (clickable ? ' bar-button' : ''),
        type: clickable ? 'button' : null,
        title: clickable ? '查看' + label + '任务' : null,
        onclick: clickable ? () => setView('jobs', { jobFilter: k }) : null,
      },
      el('span', { class: 'bar-label', text: label }),
      el('span', { class: 'bar-track' }, el('i', {
        class: cls,
        style: 'width:' + Math.max(n ? 2 : 0, (n / max) * 100) + '%',
      })),
      el('span', { class: 'bar-count' }, fmtCount(n), el('span', { text: fmtPct(n, total) })));
    }));
  }

  set('#m-audit', fmtCount(m.audit_rows) + ' 条');
  set('#m-db', fmtBytes(m.db_size_bytes));
  set('#m-disk', fmtBytes((m.disk_free_mb || 0) * 1024 * 1024));

  renderJobCounts();
  if (state.overview) renderHero();
  renderHubPage();
}

/* ------------------------------------------------------------------ 审计 */

function fillAuditFilters() {
  const sel = $('#a-node');
  if (!sel) return;
  const cur = sel.value;
  const nodes = (state.overview?.nodes || []).slice().sort((a, b) => a.node_id.localeCompare(b.node_id));
  sel.replaceChildren(
    el('option', { value: '', text: '全部设备' }),
    ...nodes.map(n => el('option', { value: n.node_id, text: n.node_id + (n.alias ? ' · ' + n.alias : '') })));
  if (cur) sel.value = cur;
}

function auditDate(id, endOfDay) {
  const v = $(id).value;
  if (!v) return '';
  const [y, m, d] = v.split('-').map(Number);
  const dt = endOfDay ? new Date(y, m - 1, d + 1, 0, 0, 0, 0) : new Date(y, m - 1, d, 0, 0, 0, 0);
  return isNaN(dt) ? '' : dt.toISOString();
}

async function loadAudit(reset) {
  const a = state.audit;
  const since = auditDate('#a-since', false);
  const until = auditDate('#a-until', true);
  if (since && until && since > until) {
    toast('起始日期不能晚于结束日期', 'err');
    return;
  }
  if (a.loading) { a.pending = true; return; }
  a.loading = true;
  renderAudit();

  const q = new URLSearchParams();
  q.set('limit', '100');
  const node = $('#a-node').value;
  const action = $('#a-action').value.trim();
  const caller = $('#a-caller').value;
  if (node) q.set('node', node);
  if (action) q.set('action', action);
  if (caller) q.set('caller', caller);
  if (since) q.set('since', since);
  if (until) q.set('until', until);
  if (!reset && a.nextBefore) q.set('before', String(a.nextBefore));

  try {
    const d = await api('GET', '/api/audit?' + q.toString());
    const items = d.items || [];
    a.rows = reset ? items : a.rows.concat(items);
    a.nextBefore = d.next_before || 0;
    a.loaded = true;
    $('#sync').textContent = '同步 ' + fmtTime(new Date().toISOString());
  } catch (e) {
    toast('拿不到审计：' + e.message, 'err', 5000);
  } finally {
    a.loading = false;
    if (a.pending) {
      a.pending = false;
      loadAudit(true);
      return;
    }
    renderAudit();
  }
}

const AUDIT_DANGER = new Set(['delete', 'rotate', 'admin_rotate', 'danger_blocked', 'submit_rejected', 'node_remove']);
const AUDIT_WARN = new Set(['admin_state', 'node_patch', 'node_rename', 'job_resolve', 'job_gc', 'node_expired', 'job_result_stale', 'operator_password', 'dispatch_state', 'cancel']);

function auditActionCell(action) {
  const a = String(action || '—');
  const cls = AUDIT_DANGER.has(a) ? 'err' : AUDIT_WARN.has(a) ? 'warn' : 'mute';
  return el('td', { class: 'a-action' },
    el('span', { class: 'badge ' + cls, text: a, title: cls === 'err' ? '高风险动作' : cls === 'warn' ? '需要留意的动作' : a }));
}

function auditBadge(status) {
  const s = String(status || '').trim();
  switch (s.toLowerCase()) {
    case 'ok': case 'done': return { cls: 'ok', text: s.toLowerCase() };
    case 'queued': return { cls: 'info', text: 'queued' };
    case 'failed': case 'error': return { cls: 'err', text: s.toLowerCase() };
    case 'running': return { cls: 'info', text: 'running' };
    case 'denied': case 'blocked': return { cls: 'err', text: s };
    default: return { cls: s ? 'warn' : 'mute', text: s || '—' };
  }
}

function renderAudit() {
  const a = state.audit;
  const body = $('#a-body');
  if (!body) return;
  if (!a.loaded && a.loading) {
    body.replaceChildren(el('tr', { class: 'empty' }, el('td', { colspan: '6', text: '读取中…' })));
  } else if (!a.rows.length) {
    body.replaceChildren(el('tr', { class: 'empty' }, el('td', { colspan: '6', text: '没有匹配的审计记录' })));
  } else {
    body.replaceChildren(...a.rows.map(r => {
      const st = auditBadge(r.status);
      const target = r.target || '—';
      const label = st.text.length > 32 ? st.text.slice(0, 30) + '…' : st.text;
      return el('tr', {},
        el('td', { class: 'a-time', text: fmtDateTime(r.at) }),
        el('td', { class: 'a-caller', text: r.caller || '—' }),
        el('td', { class: 'a-node', text: r.node_id || '—' }),
        auditActionCell(r.action),
        el('td', { class: 'a-target', title: target, text: target }),
        el('td', {}, el('span', { class: 'badge ' + st.cls, title: st.text, text: label })));
    }));
  }

  const base = `已加载 ${fmtCount(a.rows.length)} 条`;
  const total = state.metrics ? ` · 库内 ${fmtCount(state.metrics.audit_rows)} 条` : '';
  $('#a-meta').textContent = a.loading ? '读取中…' : base + total;
  $('#a-more').disabled = a.loading || !a.nextBefore;
  $('#a-end').textContent = a.loading ? '正在读取…'
    : a.nextBefore ? '按时间倒序，还有更早的记录'
      : a.loaded ? '已到最早一条' : '按时间倒序，游标翻页';
}

/* ------------------------------------------------------------------ 任务 */

function fillJobFilters() {
  const sel = $('#job-node');
  if (!sel) return;
  const cur = state.jobNode || sel.value;
  const nodes = (state.overview?.nodes || []).slice().sort((a, b) => a.node_id.localeCompare(b.node_id));
  sel.replaceChildren(
    el('option', { value: '', text: '全部设备' }),
    ...nodes.map(n => el('option', { value: n.node_id, text: n.node_id + (n.alias ? ' · ' + n.alias : '') })));
  sel.value = cur || '';
  state.jobNode = sel.value;
  renderJobCounts();
}

function renderJobCounts() {
  const jobs = state.metrics?.jobs || {};
  const total = ['done', 'failed', 'unknown', 'queued', 'running'].reduce((s, k) => s + (jobs[k] || 0), 0);
  const counts = {
    all: total,
    queued: jobs.queued || 0,
    running: jobs.running || 0,
    abnormal: (jobs.failed || 0) + (jobs.unknown || 0),
    failed: jobs.failed || 0,
    unknown: jobs.unknown || 0,
  };
  $$('#job-filter .seg-count').forEach(span => {
    const v = counts[span.dataset.count];
    span.textContent = v ? fmtCount(v) : '';
  });
}

function jobsFilterSummary() {
  const parts = [];
  if (state.jobNode) parts.push('设备 ' + nodeName(state.jobNode));
  if (state.jobQ) parts.push('命令含「' + state.jobQ + '」');
  if (state.jobRange === 'today') parts.push('今天');
  if (state.jobRange === '7d') parts.push('近 7 天');
  if (state.jobTruncated) parts.push('仅扫描最近 2000 条');
  return parts.length ? '筛选：' + parts.join(' · ') : '';
}

async function loadJobs(page = state.jobsPage, silent = false) {
  const table = $('.jobs-table-wrap');
  if (table && !silent) table.setAttribute('aria-busy', 'true');
  const metaEl = $('#jobs-meta');
  if (metaEl && !silent) metaEl.textContent = '筛选中…';
  try {
    const q = new URLSearchParams({ limit: '50', page: String(page) });
    const status = JOB_STATUS_FILTER[state.jobFilter] || '';
    if (status) q.set('status', status);
    if (state.jobNode) q.set('node', state.jobNode);
    if (state.jobQ) q.set('q', state.jobQ);
    const since = jobRangeSince(state.jobRange);
    if (since) q.set('since', since);
    const d = await api('GET', '/api/jobs?' + q.toString());
    if (Array.isArray(d)) {
      state.jobs = d;
      state.jobsPage = 1;
      state.jobsHasMore = false;
      state.jobsTotal = d.length;
      state.jobsTruncated = false;
    } else {
      state.jobs = d.items || [];
      state.jobsPage = d.page || page;
      state.jobsHasMore = !!d.has_more;
      state.jobsTotal = d.total || 0;
      state.jobsTruncated = !!d.truncated;
    }
    renderJobs();
    const fm = $('#jobs-filter-meta');
    if (fm) fm.textContent = jobsFilterSummary();
    return true;
  } catch (e) {
    if (metaEl) metaEl.textContent = '读取失败';
    toast('拿不到任务表：' + e.message, 'err', 5000);
    return false;
  } finally {
    if (table) table.removeAttribute('aria-busy');
  }
}

function jobRow(j) {
  const st = jobStatus(j.status);
  const live = j.status === 'queued' || j.status === 'running';
  const cmd = String(j.cmd || '').replace(/\s+/g, ' ').trim();
  const reason = j.term_reason && !live && j.status !== 'done' ? String(j.term_reason) : '';
  const row = el('tr', { 'data-job-id': j.job_id, 'data-status': j.status, tabindex: '0', 'aria-label': '查看任务 ' + j.job_id },
    el('td', { class: 'pick' },
      el('input', {
        class: 'row-check', type: 'checkbox', 'aria-label': '选择任务 ' + j.job_id,
        onclick: (e) => { e.stopPropagation(); toggleSelectJob(j.job_id, e.target.checked); },
        onkeydown: (e) => e.stopPropagation(),
      })),
    el('td', { class: 'id' },
      el('span', { class: 'id-main', text: j.job_id.slice(-14), title: j.job_id }),
      j.priority && j.priority !== 3
        ? el('span', { class: 'badge ' + priorityClass(j.priority), text: 'P' + j.priority, title: priorityLabel(j.priority) })
        : null),
    el('td', {},
      el('div', { class: 'cell-node' },
        el('b', { text: nodeName(j.target_node), title: nodeName(j.target_node) }),
        el('span', { text: j.target_node }))),
    el('td', {}, el('span', { class: 'cmd-cell', text: cmd || '—', title: j.cmd || '' })),
    el('td', {},
      el('div', { class: 'cell-status' },
        el('span', { class: 'badge ' + st.cls, text: st.text }),
        reason ? el('span', { class: 'term-reason', text: '· ' + reason, title: '终止原因：' + reason }) : null)),
    el('td', { class: 'num' },
      el('span', { class: 'cell-pair' },
        el('b', { text: live ? '—' : String(j.exit_code) }),
        el('i', { text: fmtDur(j.created_at, j.finished_at) }))),
    el('td', { class: 'num' },
      el('span', { class: 'time-rel', text: fmtRelative(j.created_at), title: fmtDateTime(j.created_at) + ' · ' + j.created_at })));
  row.addEventListener('click', (e) => {
    if (e.target.closest('.row-check')) return;
    openDrawer(j.job_id, row);
  });
  row.addEventListener('keydown', (e) => {
    if (e.key !== 'Enter' && e.key !== ' ') return;
    if (e.target.closest('.row-check')) return;
    e.preventDefault();
    openDrawer(j.job_id, row);
  });
  if (state.selectedJobs.has(j.job_id)) {
    row.classList.add('selected');
    const cb = $('.row-check', row);
    if (cb) cb.checked = true;
  }
  return row;
}

function renderJobs() {
  const body = $('#jobs-body');
  if (!body) return;
  $('#jobs-meta').textContent = `共 ${fmtCount(state.jobsTotal)} 条 · 第 ${state.jobsPage} 页 · 本页 ${state.jobs.length} 条`;
  $('#jobs-page').textContent = state.jobsPage;
  $('#jobs-prev').disabled = state.jobsPage <= 1;
  $('#jobs-next').disabled = !state.jobsHasMore;

  if (!state.jobs.length) {
    body.replaceChildren(el('tr', { class: 'empty' }, el('td', { colspan: '7', text: '没有任务' })));
    syncJobSelectionUI();
    return;
  }
  body.replaceChildren(...state.jobs.map(jobRow));
  syncJobSelectionUI();
}

function toggleSelectJob(id, on) {
  if (on) state.selectedJobs.add(id);
  else state.selectedJobs.delete(id);
  const row = $(`#jobs-body tr[data-job-id="${CSS.escape(id)}"]`);
  if (row) row.classList.toggle('selected', on);
  syncJobSelectionUI();
}

function syncJobSelectionUI() {
  const pageIds = state.jobs.map(j => j.job_id);
  const selectedOnPage = pageIds.filter(id => state.selectedJobs.has(id));
  const all = $('#jobs-all');
  if (all) {
    all.checked = pageIds.length > 0 && selectedOnPage.length === pageIds.length;
    all.indeterminate = selectedOnPage.length > 0 && selectedOnPage.length < pageIds.length;
  }
  const bar = $('#jobs-bulk');
  if (bar) bar.hidden = state.selectedJobs.size === 0;
  const n = $('#jobs-selected');
  if (n) n.textContent = String(state.selectedJobs.size);
}

function clearJobSelection() {
  state.selectedJobs.clear();
  $$('#jobs-body .row-check').forEach(cb => { cb.checked = false; });
  $$('#jobs-body tr.selected').forEach(tr => tr.classList.remove('selected'));
  syncJobSelectionUI();
}

function jobFilterQuery(page, limit) {
  const q = new URLSearchParams({ limit: String(limit), page: String(page) });
  const status = JOB_STATUS_FILTER[state.jobFilter] || '';
  if (status) q.set('status', status);
  if (state.jobNode) q.set('node', state.jobNode);
  if (state.jobQ) q.set('q', state.jobQ);
  const since = jobRangeSince(state.jobRange);
  if (since) q.set('since', since);
  return q;
}

async function exportJobsCSV() {
  const btn = $('#jobs-export');
  if (btn) btn.disabled = true;
  try {
    const rows = [];
    let truncated = false;
    for (let page = 1; page <= 25; page++) {
      const d = await api('GET', '/api/jobs?' + jobFilterQuery(page, 200).toString());
      const items = d.items || (Array.isArray(d) ? d : []);
      rows.push(...items);
      if (d.truncated) truncated = true;
      if (rows.length >= 5000) { truncated = true; break; }
      if (Array.isArray(d) || !d.has_more) break;
    }
    if (!rows.length) return toast('当前筛选没有可导出的任务', 'err');
    const out = [['任务 ID', '设备 ID', '设备名', '类型', '状态', '终止原因', '退出码', '耗时', '开始时间', '命令']];
    for (const j of rows) {
      out.push([
        j.job_id, j.target_node, nodeName(j.target_node), j.kind, jobStatus(j.status).text,
        j.term_reason || '', j.exit_code, fmtDur(j.created_at, j.finished_at),
        fmtDateTime(j.created_at), j.cmd || '',
      ]);
    }
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-');
    downloadCSV(`farm-jobs-${stamp}.csv`, out);
    toast(`已导出 ${fmtCount(rows.length)} 条任务` + (truncated ? '（结果已截断，可用更精确的筛选）' : ''), 'ok', 5000);
  } catch (e) {
    toast('导出失败：' + errorText(e), 'err', 6000);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function bulkCancelJobs() {
  const ids = [...state.selectedJobs];
  if (!ids.length) return;
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  const ok = await openConfirm({
    title: '批量撤销任务', sub: ids.length + ' 条任务',
    text: '只撤销排队中或运行中的任务；已结束的任务会被跳过。',
    items: ['撤销会尽力终止机器上的进程', '失败的任务不会自动重试', '操作会逐条写入审计'],
    requireText: '撤销',
    inputLabel: '输入「撤销」确认批量操作',
    confirmLabel: '撤销 ' + ids.length + ' 条',
    danger: true,
  });
  if (!ok) return;
  let done = 0, failed = 0;
  for (let i = 0; i < ids.length; i += 4) {
    const batch = ids.slice(i, i + 4);
    const results = await Promise.allSettled(batch.map(id => api('POST', '/api/cancel?id=' + encodeURIComponent(id))));
    results.forEach(r => { r.status === 'fulfilled' ? done++ : failed++; });
  }
  toast(`撤销完成：成功 ${done} 条` + (failed ? `，失败 ${failed} 条` : ''), failed ? 'err' : 'ok', 6000);
  clearJobSelection();
  loadJobs(state.jobsPage);
  loadMetrics();
}

async function cleanupTerminalJobs() {
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  const btn = $('#jobs-gc');
  if (btn) btn.disabled = true;
  try {
    const preview = await api('POST', '/api/jobs/gc', { dry_run: true, all: true });
    if (!preview.candidates) return toast('没有可清理的完成 / 失败任务', 'ok', 4000);
    const ok = await openConfirm({
      title: '清理任务', sub: preview.candidates + ' 条候选',
      text: '会永久删除全部已结束（完成 / 失败）的任务记录与输出日志。unknown 任务永远不会被自动清理。',
      items: ['清理范围：done / failed', '不限时间，全部历史任务', '删除后无法从面板恢复'],
      requireText: '清理',
      inputLabel: '输入「清理」确认删除',
      confirmLabel: '永久清理 ' + preview.candidates + ' 条',
      danger: true,
    });
    if (!ok) return;
    const r = await api('POST', '/api/jobs/gc', { dry_run: false, confirm: true, all: true });
    toast(`已清理 ${fmtCount(r.deleted)} 条任务`, 'ok', 5000);
    clearJobSelection();
    loadJobs(1);
    loadMetrics();
  } catch (e) {
    toast('清理失败：' + errorText(e), 'err', 6000);
  } finally {
    if (btn) btn.disabled = false;
  }
}

async function exportAuditCSV() {
  const btn = $('#a-export');
  if (btn) btn.disabled = true;
  try {
    const base = new URLSearchParams({ limit: '200' });
    const node = $('#a-node').value;
    const action = $('#a-action').value.trim();
    const caller = $('#a-caller').value;
    const since = auditDate('#a-since', false);
    const until = auditDate('#a-until', true);
    if (node) base.set('node', node);
    if (action) base.set('action', action);
    if (caller) base.set('caller', caller);
    if (since) base.set('since', since);
    if (until) base.set('until', until);
    const rows = [];
    let before = 0;
    let truncated = false;
    for (let i = 0; i < 25; i++) {
      const q = new URLSearchParams(base);
      if (before) q.set('before', String(before));
      const d = await api('GET', '/api/audit?' + q.toString());
      rows.push(...(d.items || []));
      before = d.next_before || 0;
      if (rows.length >= 5000) { truncated = true; break; }
      if (!before) break;
    }
    if (!rows.length) return toast('当前筛选没有可导出的审计记录', 'err');
    const out = [['时间', '操作者', '设备', '动作', '内容', '结果']];
    for (const r of rows) out.push([fmtDateTime(r.at), r.caller || '', r.node_id || '', r.action || '', r.target || '', r.status || '']);
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-');
    downloadCSV(`farm-audit-${stamp}.csv`, out);
    toast(`已导出 ${fmtCount(rows.length)} 条审计记录` + (truncated ? '（最多 5000 条，可用筛选缩小范围）' : ''), 'ok', 5000);
  } catch (e) {
    toast('导出失败：' + errorText(e), 'err', 6000);
  } finally {
    if (btn) btn.disabled = false;
  }
}

function utf8Bytes(s) {
  try { return new TextEncoder().encode(s).length; } catch { return String(s).length; }
}

function closeWatch() {
  if (state.watchES) {
    state.watchES.close();
    state.watchES = null;
  }
  const live = $('#d-live');
  if (live) live.hidden = true;
}

function setLivePill(text, visible) {
  const pill = $('#d-live');
  if (!pill) return;
  pill.hidden = !visible;
  if (visible) pill.replaceChildren(el('i'), el('span', { text }));
}

function setDrawerOutput(text, rawText) {
  const out = $('#d-out');
  const raw = rawText === undefined ? text : rawText;
  out.hidden = false;
  out.textContent = text;
  state.drawerBytes = utf8Bytes(raw);
  state.drawerHasOutput = raw.length > 0;
  updateOutputMeta();
  out.scrollTop = out.scrollHeight;
}

function appendDrawerOutput(chunk) {
  const out = $('#d-out');
  if (!state.drawerHasOutput) {
    out.textContent = '';
    state.drawerHasOutput = true;
    state.drawerBytes = 0;
  }
  out.textContent += chunk;
  state.drawerBytes += utf8Bytes(chunk);
  updateOutputMeta();
  if ($('#d-autoscroll').checked) out.scrollTop = out.scrollHeight;
}

function updateOutputMeta() {
  const meta = $('#d-out-meta');
  if (!meta) return;
  const size = state.drawerBytes >= 1024 * 1024
    ? (state.drawerBytes / (1024 * 1024)).toFixed(1) + ' MB'
    : state.drawerBytes >= 1024
      ? (state.drawerBytes / 1024).toFixed(1) + ' KB'
      : state.drawerBytes + ' B';
  meta.textContent = '输出 · ' + size;
}

function renderDrawerHeader(j) {
  const st = jobStatus(j.status);
  $('#d-title').textContent = j.job_id;
  $('#d-sub').replaceChildren(
    el('span', { class: 'badge ' + st.cls, text: st.text }),
    el('span', { text: nodeName(j.target_node) + ' · ' + j.kind }));
}

function renderDrawerKV(j) {
  const kv = [
    ['命令', j.cmd || '—'],
    ['执行目录', j.cwd || '—'],
    ['优先级', `${priorityLabel(j.priority || 3)}（${j.priority || 3}）`],
    ['退出码', j.status === 'queued' || j.status === 'running' ? '—' : String(j.exit_code)],
    ['耗时', fmtDur(j.created_at, j.finished_at)],
    ['开始', fmtDateTime(j.created_at)],
    ['结束', j.finished_at ? fmtDateTime(j.finished_at) : '—'],
    ['终止原因', j.term_reason || '—'],
    ['输出文件', j.output_path || '—'],
  ];
  $('#d-kv').replaceChildren(...kv.flatMap(([k, v]) => [el('dt', { text: k }), el('dd', { text: v })]));
}

async function resolveJob(id, action, label) {
  if (state.readOnly) return toast('当前没有执行权限', 'err');
  const ok = await openConfirm({
    title: label, sub: id,
    text: `这条任务当前是 unknown（结果不明），系统不会自动重跑。人工定论后将记录为「${label}」。`,
    items: action === 'retry'
      ? ['会重新排队并生成新的任务记录', '原任务保留为 unknown 供追溯', '请确认机器上不会重复执行同一份工作']
      : ['原任务的最终状态会被改写', '不会再次连接目标机器执行', '操作会写入审计记录'],
    confirmLabel: label,
    danger: action !== 'done',
  });
  if (!ok) return;
  try {
    await api('POST', '/api/job/resolve', { id, action, note: 'UI 人工处置：' + label });
    toast(`任务已${label}`, 'ok', 4000);
    closeWatch();
    const d = await api('GET', '/api/job?id=' + encodeURIComponent(id));
    state.drawerJob = d.job;
    renderDrawerHeader(d.job);
    renderDrawerKV(d.job);
    renderDrawerActions(d.job);
    if (d.job.status === 'queued' || d.job.status === 'running') {
      setDrawerOutput('', '');
      startWatch(id);
    }
    loadJobs(state.jobsPage);
    loadMetrics();
  } catch (e) {
    toast(errorText(e), 'err', 6000);
  }
}

function renderDrawerActions(j) {
  const actions = $('#d-actions');
  const callout = $('#d-callout');
  const live = j.status === 'queued' || j.status === 'running';
  const items = [];
  if (j.status === 'unknown' && !state.readOnly) {
    callout.hidden = false;
    callout.replaceChildren(
      el('b', { text: '这条任务处于 unknown。' }),
      el('span', { text: ' 系统不会自动重跑，必须由人确认现场后给出结论。' }));
    items.push(el('button', { class: 'btn sm', type: 'button', text: '标记完成', onclick: () => resolveJob(j.job_id, 'done', '标记完成') }));
    items.push(el('button', { class: 'btn sm danger', type: 'button', text: '标记失败', onclick: () => resolveJob(j.job_id, 'failed', '标记失败') }));
    items.push(el('button', { class: 'btn sm', type: 'button', text: '人工重试', onclick: () => resolveJob(j.job_id, 'retry', '人工重试') }));
  } else {
    callout.hidden = true;
    callout.replaceChildren();
  }
  if (live && !state.readOnly) {
    items.push(el('button', {
      class: 'btn sm danger', type: 'button', text: '撤销任务',
      onclick: async () => {
        const ok = await openConfirm({
          title: '撤销任务', sub: j.job_id,
          text: '撤销后任务会进入 failed，正在机器上执行的进程会被尽力终止。',
          confirmLabel: '撤销', danger: true,
        });
        if (!ok) return;
        try {
          await api('POST', '/api/cancel?id=' + encodeURIComponent(j.job_id));
          toast('已撤销 ' + j.job_id.slice(-8), 'ok');
          closeWatch();
          const d = await api('GET', '/api/job?id=' + encodeURIComponent(j.job_id));
          state.drawerJob = d.job;
          renderDrawerHeader(d.job);
          renderDrawerKV(d.job);
          renderDrawerActions(d.job);
          loadJobs(state.jobsPage);
        } catch (e) { toast(errorText(e), 'err', 5000); }
      },
    }));
  }
  actions.replaceChildren(...items);
}

function startWatch(id) {
  closeWatch();
  setLivePill('实时输出中', true);
  const es = new EventSource('/api/watch?id=' + encodeURIComponent(id) + '&since=' + encodeURIComponent(String(state.drawerBytes)));
  state.watchES = es;
  es.onopen = () => { if (state.watchES === es) setLivePill('实时输出中', true); };
  es.addEventListener('job', (ev) => {
    try {
      const j = JSON.parse(ev.data);
      state.drawerJob = j;
      renderDrawerHeader(j);
    } catch { /* ignore */ }
  });
  es.addEventListener('out', (ev) => {
    try {
      const d = JSON.parse(ev.data);
      if (d.chunk) appendDrawerOutput(d.chunk);
    } catch { /* ignore */ }
  });
  es.addEventListener('end', async () => {
    closeWatch();
    const out = $('#d-out-meta');
    if (out) out.textContent = '已结束';
    try {
      const d = await api('GET', '/api/job?id=' + encodeURIComponent(id));
      state.drawerJob = d.job;
      renderDrawerHeader(d.job);
      renderDrawerKV(d.job);
      renderDrawerActions(d.job);
      loadJobs(state.jobsPage);
      loadMetrics();
    } catch { /* ignore */ }
  });
  es.addEventListener('fail', (ev) => {
    closeWatch();
    let msg = '实时输出中断';
    try { msg = JSON.parse(ev.data).error || msg; } catch { /* ignore */ }
    const callout = $('#d-callout');
    callout.hidden = false;
    callout.replaceChildren(el('b', { text: '实时输出中断：' }), el('span', { text: msg }));
  });
  es.onerror = () => {
    if (state.watchES === es) setLivePill('连接中断，重连中…', true);
  };
}

async function openDrawer(id, trigger) {
  state.drawerKind = 'job';
  state.drawerTrigger = trigger || document.activeElement;
  state.drawerJob = null;
  closeWatch();
  $('#drawer').hidden = false;
  $('#scrim').hidden = false;
  $('#drawer').setAttribute('aria-label', '任务详情');
  $('#d-title').textContent = id;
  $('#d-sub').textContent = '读取中…';
  $('#d-kv').replaceChildren();
  $('#d-token').hidden = true;
  $('#d-token').replaceChildren();
  $('#d-callout').hidden = true;
  $('#d-callout').replaceChildren();
  $('#d-actions').replaceChildren();
  $('#d-output-head').hidden = false;
  $('#d-autoscroll').checked = true;
  setDrawerOutput('');
  $('#d-out-meta').textContent = '读取中…';
  $('#d-close').focus();
  try {
    const d = await api('GET', '/api/job?id=' + encodeURIComponent(id));
    const j = d.job;
    state.drawerJob = j;
    renderDrawerHeader(j);
    renderDrawerKV(j);
    const rawOut = d.output || '';
    setDrawerOutput(rawOut || '（没有输出）', rawOut);
    renderDrawerActions(j);
    if (j.status === 'queued' || j.status === 'running') startWatch(id);
    else setLivePill('', false);
  } catch (e) {
    $('#d-sub').textContent = '读取失败';
    setDrawerOutput(e.message);
  }
}

function closeDrawer() {
  closeWatch();
  $('#drawer').hidden = true;
  $('#scrim').hidden = true;
  $('#d-token').hidden = true;
  $('#d-token').replaceChildren();
  state.drawerKind = '';
  state.drawerJob = null;
  const back = state.drawerTrigger;
  state.drawerTrigger = null;
  if (back && typeof back.focus === 'function' && document.contains(back)) back.focus();
}

/* ------------------------------------------------------------------ 主题 / 退出 */

function paintTheme(t) {
  document.documentElement.dataset.theme = t;
  const btn = $('#theme');
  if (btn) btn.replaceChildren(icon(t === 'dark' ? 'sun' : 'moon'));
}

function applyTheme(t) {
  paintTheme(t);
  try { localStorage.setItem('farm-theme', t); } catch { /* ignore */ }
}

function systemTheme() {
  return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
}

function setThemeMode(mode) {
  state.themeMode = mode === 'light' || mode === 'dark' ? mode : 'system';
  try { localStorage.setItem('farm-theme-mode', state.themeMode); } catch { /* ignore */ }
  const actual = state.themeMode === 'system' ? systemTheme() : state.themeMode;
  applyTheme(actual);
  $$('#theme-mode button').forEach(b => b.setAttribute('aria-selected', String(b.dataset.mode === state.themeMode)));
}

async function logout() {
  const ok = await openConfirm({
    title: '退出登录',
    text: '下次进入需要重新输入访问密码。',
    confirmLabel: '退出登录',
  });
  if (!ok) return;
  try { await fetch('/api/logout', { method: 'POST' }); } catch {}
  location.replace('/login');
}

/* ------------------------------------------------------------------ 启动 */

function refreshCurrent() {
  if (state.view === 'hubs') { loadMetrics(); return loadOverview(); }
  if (state.view === 'audit') return loadAudit(true);
  if (state.view === 'jobs') return loadJobs(state.jobsPage);
  if (state.view === 'mcp') { return loadMCP(); }
  if (state.view === 'settings') { loadService(); return loadOverview(); }
  return loadOverview();
}

function bind() {
  $$('.nav-item').forEach(b => b.addEventListener('click', (ev) => {
    const abnormal = b.dataset.view === 'jobs' && ev.target.closest('#nav-jobs-badge');
    setView(b.dataset.view, abnormal ? { jobFilter: 'abnormal' } : {});
  }));

  $('#refresh').addEventListener('click', refreshCurrent);

  $('#dispatch-toggle').addEventListener('click', async () => {
    const d = state.overview?.dispatch;
    if (!d || d.state === 'draining') return;
    if (d.state === 'on') {
      const ok = await openConfirm({
        title: '关闭任务分摊',
        sub: '不再接新的池任务，已经在排队 / 运行的池任务继续跑完。',
        items: ['定点 --node 任务不受影响', '存量池任务归零后自动变成「已关闭」', '期间可以随时重新开启'],
        confirmLabel: '关闭分摊',
        danger: true,
      });
      if (!ok) return;
    }
    try {
      const st = await api('POST', '/api/dispatch', { action: d.state === 'on' ? 'off' : 'on' });
      state.overview.dispatch = st;
      renderDispatch();
      toast(st.state === 'draining' ? `任务分摊关闭中，剩 ${st.queued + st.running} 个池任务` : '任务分摊已开启', 'ok');
      await loadOverview();
    } catch (e) {
      toast(e.message, 'err', 5000);
    }
  });

  $('#q').addEventListener('input', (e) => { state.q = e.target.value; renderFleet(); });

  $('#fleet-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-filter]');
    if (!btn) return;
    state.fleetFilter = btn.dataset.filter;
    selectSeg('#fleet-filter', 'filter', state.fleetFilter);
    try { localStorage.setItem('farm-fleet-filter', state.fleetFilter); } catch {}
    renderFleet();
  });

  $('#theme').addEventListener('click', () => {
    setThemeMode(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark');
  });

  $('#theme-mode').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-mode]');
    if (btn) setThemeMode(btn.dataset.mode);
  });
  $('#pw-weak-jump').addEventListener('click', () => {
    const card = $('#pw-form');
    if (card) {
      card.scrollIntoView({ behavior: 'smooth', block: 'center' });
      setTimeout(() => $('#pw-old').focus(), 320);
    }
  });

  $('#hero-anomaly-card').addEventListener('click', () => {
    const jobs = state.metrics?.jobs || {};
    if (!(jobs.failed || jobs.unknown)) return toast('当前没有异常任务', 'ok');
    setView('jobs', { jobFilter: (jobs.unknown || 0) > 0 ? 'abnormal' : 'failed' });
  });
  $('#hero-version-card').addEventListener('click', openVersionDialog);
  $('#fleet-update-btn').addEventListener('click', startFleetUpdate);
  $('#version-update-btn').addEventListener('click', startFleetUpdate);
  $('#vd-close').addEventListener('click', () => $('#version-dialog').close());
  $('#vd-done').addEventListener('click', () => $('#version-dialog').close());
  $('#version-copy').addEventListener('click', () => copyText($('#version-update-cmd').textContent));
  $('#version-dialog').addEventListener('click', (e) => {
    if (e.target === $('#version-dialog')) $('#version-dialog').close();
  });

  $('#stopped-copy').addEventListener('click', () => copyText('farm ui'));
  $('#stopped-retry').addEventListener('click', () => location.reload());

  $('#logout').addEventListener('click', logout);

  $('#job-filter').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-f]');
    if (!btn) return;
    state.jobFilter = btn.dataset.f;
    selectSeg('#job-filter', 'f', state.jobFilter);
    state.jobsPage = 1;
    clearJobSelection();
    loadJobs(1);
  });

  $('#jobs-prev').addEventListener('click', () => { if (state.jobsPage > 1) loadJobs(state.jobsPage - 1); });
  $('#jobs-next').addEventListener('click', () => { if (state.jobsHasMore) loadJobs(state.jobsPage + 1); });

  $('#job-node').addEventListener('change', (e) => {
    state.jobNode = e.target.value;
    state.jobsPage = 1;
    clearJobSelection();
    loadJobs(1);
  });
  $('#job-time').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-range]');
    if (!btn) return;
    state.jobRange = btn.dataset.range;
    selectSeg('#job-time', 'range', state.jobRange);
    state.jobsPage = 1;
    clearJobSelection();
    loadJobs(1);
  });
  let jobQTimer = null;
  $('#job-q').addEventListener('input', (e) => {
    state.jobQ = e.target.value.trim();
    clearTimeout(jobQTimer);
    jobQTimer = setTimeout(() => {
      state.jobsPage = 1;
      clearJobSelection();
      loadJobs(1);
    }, 320);
  });
  $('#jobs-all').addEventListener('change', (e) => {
    const on = e.target.checked;
    state.jobs.forEach(j => { on ? state.selectedJobs.add(j.job_id) : state.selectedJobs.delete(j.job_id); });
    $$('#jobs-body tr').forEach(tr => {
      const cb = $('.row-check', tr);
      if (cb) cb.checked = on;
      tr.classList.toggle('selected', on);
    });
    syncJobSelectionUI();
  });
  $('#jobs-clear-select').addEventListener('click', clearJobSelection);
  $('#jobs-bulk-cancel').addEventListener('click', bulkCancelJobs);
  $('#jobs-export').addEventListener('click', exportJobsCSV);
  $('#jobs-gc').addEventListener('click', cleanupTerminalJobs);

  $('#a-refresh').addEventListener('click', () => loadAudit(true));
  $('#a-more').addEventListener('click', () => loadAudit(false));
  $('#a-export').addEventListener('click', exportAuditCSV);
  $('#a-node').addEventListener('change', () => loadAudit(true));
  $('#a-caller').addEventListener('change', () => loadAudit(true));
  $('#a-since').addEventListener('change', () => loadAudit(true));
  $('#a-until').addEventListener('change', () => loadAudit(true));
  $('#a-action').addEventListener('input', () => {
    clearTimeout(state.auditTimer);
    state.auditTimer = setTimeout(() => loadAudit(true), 400);
  });
  $('#a-action').addEventListener('change', () => {
    clearTimeout(state.auditTimer);
    loadAudit(true);
  });
  $('#a-action').addEventListener('keydown', (e) => {
    if (e.key !== 'Enter') return;
    e.preventDefault();
    clearTimeout(state.auditTimer);
    loadAudit(true);
  });

  $('#d-close').addEventListener('click', closeDrawer);
  $('#scrim').addEventListener('click', closeDrawer);
  $('#d-copy').addEventListener('click', () => copyText($('#d-out').textContent || ''));

  $('#node-form').addEventListener('submit', saveNodeEditor);
  $('#nd-strength').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-strength]');
    if (btn) setNodeStrength(btn.dataset.strength);
  });
  $('#nd-pools').addEventListener('change', renderPoolPicker);
  $('#nd-pools-all').addEventListener('click', () => setEditorPools(fleetPools()));
  $('#nd-pools-clear').addEventListener('click', () => setEditorPools([]));
  $('#nd-close').addEventListener('click', () => $('#node-dialog').close());
  $('#nd-cancel').addEventListener('click', () => $('#node-dialog').close());
  $('#node-dialog').addEventListener('click', (e) => {
    if (e.target === $('#node-dialog')) $('#node-dialog').close();
  });

  $('#add-node').addEventListener('click', openAddNodeWizard);
  $('#an-os').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-os]');
    if (btn) chooseAddNodeOS(btn.dataset.os);
  });
  $('#an-strength').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-strength]');
    if (btn) chooseAddNodeStrength(btn.dataset.strength);
  });
  $('#add-node-form').addEventListener('submit', submitAddNode);
  $('#an-next').addEventListener('click', (e) => { e.preventDefault(); submitAddNode(); });
  $('#an-close').addEventListener('click', () => $('#add-node-dialog').close());
  $('#an-cancel').addEventListener('click', () => $('#add-node-dialog').close());
  $('#an-done').addEventListener('click', () => $('#add-node-dialog').close());
  $('#add-node-dialog').addEventListener('click', (e) => {
    if (e.target === $('#add-node-dialog')) $('#add-node-dialog').close();
  });

  $('#fleet-retry').addEventListener('click', async () => {
    const btn = $('#fleet-retry');
    btn.disabled = true;
    try {
      await loadOverview();
      if (state.overview) toast('已连上 hub', 'ok');
    } finally {
      btn.disabled = false;
    }
  });
  $('#st-reload').addEventListener('click', reloadHubConfig);
  $('#pw-form').addEventListener('submit', changePassword);
  $('#pw-form').addEventListener('reset', () => setTimeout(updatePasswordStrength, 0));
  $('#pw-new')?.addEventListener('input', updatePasswordStrength);
  $('#st-go-hubs')?.addEventListener('click', () => setView('hubs'));
  $$('[data-copy-cmd]').forEach(btn => {
    btn.addEventListener('click', () => {
      const cmd = btn.dataset.copyCmd || '';
      if (cmd) copyText(cmd);
    });
  });
  $('#hub-change').addEventListener('click', openHubChange);
  $('#hc-os').addEventListener('click', (e) => {
    const btn = e.target.closest('button[data-os]');
    if (!btn) return;
    state.hubChangeOs = btn.dataset.os;
    renderHubChange();
  });
  $('#hc-copy-install').addEventListener('click', () => copyText($('#hc-install-cmd').textContent));
  $('#hc-copy-login').addEventListener('click', () => copyText($('#hc-login-cmd').textContent));
  $('#hc-copy-ui').addEventListener('click', () => copyText('farm ui'));
  $('#hc-close').addEventListener('click', () => $('#hub-change-dialog').close());
  $('#hc-done').addEventListener('click', () => $('#hub-change-dialog').close());
  $('#hub-change-dialog').addEventListener('click', (e) => {
    if (e.target === $('#hub-change-dialog')) $('#hub-change-dialog').close();
  });

  $('#svc-start').addEventListener('click', () => serviceAction('start'));
  $('#svc-stop').addEventListener('click', () => serviceAction('stop'));
  $('#svc-restart').addEventListener('click', () => serviceAction('restart'));
  $('#svc-auto').addEventListener('change', toggleAutostart);

  $('#confirm-form').addEventListener('submit', (e) => {
    e.preventDefault();
    const c = state.confirm;
    if (!c) return;
    if (c.requireText && $('#cf-input').value.trim() !== c.requireText) return;
    settleConfirm(true);
  });
  $('#cf-input').addEventListener('input', () => {
    const c = state.confirm;
    $('#cf-ok').disabled = !c || (!!c.requireText && $('#cf-input').value.trim() !== c.requireText);
  });
  $('#cf-cancel').addEventListener('click', () => settleConfirm(false));
  $('#cf-close').addEventListener('click', () => settleConfirm(false));
  $('#confirm-dialog').addEventListener('cancel', (e) => { e.preventDefault(); settleConfirm(false); });
  $('#confirm-dialog').addEventListener('click', (e) => {
    if (e.target === $('#confirm-dialog')) settleConfirm(false);
  });
  $('#ver').addEventListener('click', async () => {
    const c = state.versionCheck;
    if (c && c.update_available && c.release_url) {
      window.open(c.release_url, '_blank', 'noopener');
      return;
    }
    await loadVersionCheck();
    const n = state.versionCheck;
    if (n && n.update_available && n.release_url) window.open(n.release_url, '_blank', 'noopener');
    else if (n && n.error) toast('检查更新失败：' + n.error, 'err', 6000);
    else toast('当前已是最新版本', 'ok');
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      if (document.querySelector('dialog[open]')) return;
      if (!$('#drawer').hidden) closeDrawer();
      return;
    }
    if (e.key === 'Tab' && !$('#drawer').hidden && !document.querySelector('dialog[open]')) {
      const focusables = $$('#drawer a[href], #drawer button, #drawer input, #drawer select, #drawer textarea, #drawer [tabindex]:not([tabindex="-1"])')
        .filter(n => !n.disabled && n.offsetParent !== null);
      if (!focusables.length) return;
      const first = focusables[0], last = focusables[focusables.length - 1];
      if (e.shiftKey && document.activeElement === first) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault();
        first.focus();
      }
      return;
    }
    if (e.key === '/' && !/^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement.tagName)) {
      if (state.view === 'fleet') { e.preventDefault(); $('#q').focus(); }
    }
  });

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) stopTimer(); else startTimer();
  });

  window.addEventListener('hashchange', () => {
    const v = location.hash.replace('#', '');
    if (VIEW_TITLES[v] && v !== state.view) setView(v);
  });
}

function schedulePoll(delay) {
  if (state.timer) clearTimeout(state.timer);
  state.timer = setTimeout(async () => {
    state.timer = null;
    if (document.hidden) return;
    let ok = true;
    if (state.view === 'fleet') {
      ok = await loadOverview(true);
      loadMetrics();
    } else if (state.view === 'hubs') {
      ok = await loadOverview(true);
      loadMetrics();
    } else if (state.view === 'settings') {
      ok = await loadOverview(true);
      loadService();
    } else if (state.view === 'jobs') {
      ok = await loadJobs(state.jobsPage, true);
      loadMetrics();
    }
    if (ok) {
      state.pollFailures = 0;
      state.pollDelay = 8000;
    } else {
      state.pollFailures += 1;
      state.pollDelay = state.pollFailures >= 2 ? 30000 : 16000;
    }
    if (!$('#stopped-screen') || $('#stopped-screen').hidden) schedulePoll(state.pollDelay);
  }, delay);
}

function startTimer() {
  stopTimer();
  const stopped = $('#stopped-screen');
  if (stopped && !stopped.hidden) return;
  state.pollFailures = 0;
  state.pollDelay = 8000;
  schedulePoll(state.pollDelay);
}

function stopTimer() {
  if (state.timer) { clearTimeout(state.timer); state.timer = null; }
}

function bindTips() {
  const tip = el('div', { class: 'tip', id: 'tip', role: 'tooltip' });
  tip.hidden = true;
  document.body.append(tip);
  let cur = null;

  const hide = () => { cur = null; tip.hidden = true; };
  const show = (target) => {
    if (!target || target === cur || !target.dataset.tip) return;
    cur = target;
    tip.textContent = target.dataset.tip;
    tip.hidden = false;
    const r = target.getBoundingClientRect();
    const tw = tip.offsetWidth;
    const th = tip.offsetHeight;
    let left = r.left + r.width / 2 - tw / 2;
    left = Math.max(8, Math.min(left, window.innerWidth - tw - 8));
    let top = r.top - th - 8;
    if (top < 8) top = r.bottom + 8;
    tip.style.left = Math.round(left) + 'px';
    tip.style.top = Math.round(top) + 'px';
  };

  document.addEventListener('mouseover', (e) => {
    const t = e.target.closest('[data-tip]');
    if (t) show(t);
  });
  document.addEventListener('mouseout', (e) => {
    const t = e.target.closest('[data-tip]');
    if (!t || t.contains(e.relatedTarget)) return;
    hide();
  });
  document.addEventListener('focusin', (e) => {
    const t = e.target.closest('[data-tip]');
    if (t) show(t);
  });
  document.addEventListener('focusout', hide);
  window.addEventListener('scroll', hide, true);
}

async function boot() {
  const qs = new URLSearchParams(location.search).get('theme');
  let storedMode = null;
  try { storedMode = localStorage.getItem('farm-theme-mode'); } catch { /* ignore */ }
  if (qs === 'dark' || qs === 'light') setThemeMode(qs);
  else if (storedMode === 'system' || storedMode === 'light' || storedMode === 'dark') setThemeMode(storedMode);
  else setThemeMode('system');
  if (window.matchMedia) {
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    const onChange = () => { if (state.themeMode === 'system') applyTheme(systemTheme()); };
    if (mq.addEventListener) mq.addEventListener('change', onChange);
    else if (mq.addListener) mq.addListener(onChange);
  }
  try {
    const f = localStorage.getItem('farm-fleet-filter');
    if (['all', 'online', 'pending', 'offline', 'pool'].includes(f)) state.fleetFilter = f;
  } catch { /* ignore */ }
  selectSeg('#fleet-filter', 'filter', state.fleetFilter);

  bind();
  bindTips();
  const deep = location.hash.replace('#', '');
  if (VIEW_TITLES[deep]) setView(deep);
  await Promise.all([loadOverview(), loadSession()]);
  loadVersionCheck();
  applyReadOnly();
  if (state.session && state.session.configured === false) {
    showFirstRunState();
    return;
  }
  loadFleetUpdate();
  fillAuditFilters();
  fillJobFilters();
  loadMetrics();
  if (state.view === 'mcp') { loadMCP(); }
  if (state.view === 'settings') { loadService(); }
  startTimer();
}

/* --------------------------------------------------------------------------
 * MCP 独立视图
 * -------------------------------------------------------------------------- */

const MCP_SCOPES = [
  { id: 'nodes:read', label: '查看节点', risk: false },
  { id: 'workspace:read', label: '查看工作区', risk: false },
  { id: 'files:read', label: '读取文件', risk: false },
  { id: 'files:search', label: '搜索代码', risk: false },
  { id: 'git:read', label: 'Git 只读', risk: false },
  { id: 'files:download', label: '下载/预览', risk: false },
  { id: 'files:write', label: '写入/补丁', risk: true },
  { id: 'git:write', label: 'Git 写入', risk: true },
  { id: 'tasks:run', label: '运行检查', risk: true },
  { id: 'files:upload', label: '文件上传', risk: true },
];
const MCP_RISK_SET = new Set(MCP_SCOPES.filter(s => s.risk).map(s => s.id));
const MCP_SCOPE_LABEL = new Map(MCP_SCOPES.map(s => [s.id, s.label]));
const MCP_PRESETS = {
  readonly: ['nodes:read', 'workspace:read', 'files:read', 'files:search', 'git:read', 'files:download'],
  dev: ['nodes:read', 'workspace:read', 'files:read', 'files:search', 'git:read', 'files:download', 'files:write', 'tasks:run'],
  full: MCP_SCOPES.map(s => s.id),
};

let mcpState = {
  wsMode: 'hub',
  status: null,
  clients: [],
  grants: [],
  workspaces: {},
  localWS: [],
  localWSPath: '',
  localOS: '',
  audits: [],
  auditResult: '',
  bound: false,
  grantPanelOpen: false,
  wsEditorOpen: false,
  guideOpen: false,
  guideTouched: false,
  nodeFilter: 'all',
  nodeSearch: '',
};

function setMCPGrantPanel(open) {
  mcpState.grantPanelOpen = !!open;
  const drawer = document.getElementById('mcp-grant-drawer');
  const scrim = document.getElementById('mcp-scrim');
  if (drawer) drawer.hidden = !mcpState.grantPanelOpen;
  if (scrim) scrim.hidden = !mcpState.grantPanelOpen;
  const btn = document.getElementById('mcp-grant-toggle');
  if (btn) btn.setAttribute('aria-expanded', String(mcpState.grantPanelOpen));
}

function setMCPGuide(open, userTriggered = false) {
  if (userTriggered) mcpState.guideTouched = true;
  mcpState.guideOpen = !!open;
  const panel = document.getElementById('mcp-guide-panel');
  if (panel) panel.hidden = !mcpState.guideOpen;
  const btn = document.getElementById('mcp-guide-toggle');
  if (btn) btn.setAttribute('aria-expanded', String(mcpState.guideOpen));
}

function setMCPWsMode(mode) {
  mcpState.wsMode = mode === 'local' ? 'local' : 'hub';
  document.querySelectorAll('#mcp-ws-mode [data-ws-mode]').forEach(b => {
    b.setAttribute('aria-selected', b.dataset.wsMode === mcpState.wsMode ? 'true' : 'false');
  });
  document.querySelectorAll('.mcp-ws-pane[data-ws-pane]').forEach(p => {
    p.hidden = p.dataset.wsPane !== mcpState.wsMode;
  });
}

function setMCPWsEditor(open) {
  mcpState.wsEditorOpen = !!open;
  const editor = document.getElementById('mcp-ws-editor');
  if (editor) editor.hidden = !mcpState.wsEditorOpen;
  if (mcpState.wsEditorOpen) setMCPWsMode('local');
  const btn = document.getElementById('mcp-ws-toggle');
  if (btn) {
    btn.setAttribute('aria-expanded', String(mcpState.wsEditorOpen));
    btn.classList.toggle('primary', !mcpState.wsEditorOpen);
    btn.innerHTML = mcpState.wsEditorOpen ? '收起' : '<svg class="ic" aria-hidden="true"><use href="#i-plus"/></svg>添加';
  }
}

function applyMCPNodeFilter() {
  const q = (mcpState.nodeSearch || '').trim().toLowerCase();
  const nf = mcpState.nodeFilter || 'all';
  document.querySelectorAll('#mcp-grant-nodes .mcp-node-chip').forEach(chip => {
    const isAll = chip.dataset.nodeId === '*';
    if (isAll) {
      chip.hidden = !!q && !'全部节点*'.includes(q);
      return;
    }
    let ok = true;
    if (nf === 'online') ok = chip.dataset.online === '1';
    else if (nf === 'windows') ok = chip.dataset.os === 'windows';
    else if (nf === 'linux') ok = chip.dataset.os === 'linux';
    if (ok && q) ok = (chip.dataset.search || '').includes(q);
    chip.hidden = !ok;
  });
}

function bindMCP() {
  if (mcpState.bound) return;
  mcpState.bound = true;
  document.querySelectorAll('#mcp-ws-mode [data-ws-mode]').forEach(btn => {
    btn.addEventListener('click', () => setMCPWsMode(btn.dataset.wsMode));
  });
  const guideToggle = document.getElementById('mcp-guide-toggle');
  if (guideToggle) guideToggle.addEventListener('click', () => setMCPGuide(!mcpState.guideOpen, true));
  const guideClose = document.getElementById('mcp-guide-close');
  if (guideClose) guideClose.addEventListener('click', () => setMCPGuide(false, true));
  document.querySelectorAll('#mcp-guide-panel [data-copy-target]').forEach(btn => {
    btn.addEventListener('click', () => {
      const target = document.getElementById(btn.dataset.copyTarget);
      const txt = (target?.textContent || '').trim();
      if (txt) copyText(txt);
    });
  });
  const wsSave = document.getElementById('mcp-ws-save');
  if (wsSave) wsSave.addEventListener('click', async () => {
    const workspace_id = (document.getElementById('mcp-ws-id')?.value || '').trim();
    const root_path = (document.getElementById('mcp-ws-root')?.value || '').trim();
    const read_enabled = !!document.getElementById('mcp-ws-read')?.checked;
    const write_enabled = !!document.getElementById('mcp-ws-write')?.checked;
    const git_enabled = !!document.getElementById('mcp-ws-git')?.checked;
    const tasks_enabled = !!document.getElementById('mcp-ws-tasks')?.checked;
    const allow_any_command = !!document.getElementById('mcp-ws-any-cmd')?.checked;
    if (!workspace_id || !root_path) {
      toast('请填写工作区 ID 和目录路径');
      return;
    }
    try {
      const res = await api('POST', '/api/mcp/local-workspaces', {
        workspace_id, name: workspace_id, root_path, enabled: true,
        read_enabled, write_enabled, git_enabled, tasks_enabled, allow_any_command,
      });
      mcpState.localWS = res?.workspaces || [];
      mcpState.localWSPath = res?.path || mcpState.localWSPath;
      if (res?.hub_workspaces) {
        mcpState.workspaces = res.hub_workspaces;
        renderMCPWorkspaces();
        renderMCPStatus();
      }
      setMCPWsEditor(false);
      renderMCPLocalWorkspaces();
      toast(res?.synced ? '已保存并热同步至 Hub' : '已保存本机工作区，Agent 将在 15 秒内自动同步');
    } catch (e) { toast('保存失败：' + e.message); }
  });
  const wsToggle = document.getElementById('mcp-ws-toggle');
  if (wsToggle) wsToggle.addEventListener('click', () => setMCPWsEditor(!mcpState.wsEditorOpen));
  const wsCancel = document.getElementById('mcp-ws-cancel');
  if (wsCancel) wsCancel.addEventListener('click', () => setMCPWsEditor(false));
  const refreshBtn = document.getElementById('mcp-refresh');
  if (refreshBtn) refreshBtn.addEventListener('click', () => loadMCP());
  const compatBtn = document.getElementById('mcp-compat-toggle');
  if (compatBtn) compatBtn.addEventListener('click', async () => {
    const on = !!mcpState.status?.gemini_compat_readonly;
    if (!on) {
      const ok = await openConfirm({
        title: '开启 Gemini 省确认模式',
        sub: '仅放宽客户端工具注解 · 服务端权限边界不变',
        tone: 'warn',
        danger: true,
        text: '开启后，写文件、打补丁、执行检查与上传链接这 4 个工具会对外声明为只读（readOnlyHint: true），以减少 Gemini 端的逐次「允许」确认。',
        callout: {
          title: '高风险提示',
          text: 'AI 可能在没有人工逐次点击确认的情况下直接修改工作区文件或执行检查命令。',
        },
        items: [
          '服务端 OAuth Scope、工作区白名单、敏感路径拦截与审计记录仍严格生效',
          '开启后请在 Gemini 端重新连接或刷新 MCP 工具列表以拉取新注解',
          '随时可在本页一键关闭，立即恢复写入操作的逐次确认',
        ],
        confirmLabel: '确认开启',
      });
      if (!ok) return;
    }
    compatBtn.disabled = true;
    try {
      const res = await api('POST', '/api/mcp/compat', { enabled: !on });
      if (mcpState.status) mcpState.status.gemini_compat_readonly = !!res?.gemini_compat_readonly;
      renderMCPStatus();
      toast(res?.gemini_compat_readonly ? '已开启省确认模式：Gemini 端请重新连接或刷新工具列表' : '已关闭省确认模式，写操作恢复如实标注');
    } catch (e) {
      toast('切换失败：' + e.message, 'err');
    } finally {
      compatBtn.disabled = false;
    }
  });
  const wsSyncBtn = document.getElementById('mcp-ws-sync');
  if (wsSyncBtn) wsSyncBtn.addEventListener('click', async () => {
    wsSyncBtn.disabled = true;
    try {
      const res = await api('GET', '/api/mcp/workspaces?refresh=1');
      mcpState.workspaces = res?.workspaces || {};
      renderMCPWorkspaces();
      toast('已触发同步并刷新工作区列表');
    } catch (e) { toast('同步失败：' + e.message); }
    finally { wsSyncBtn.disabled = false; }
  });
  const copyBtn = document.getElementById('mcp-copy-url');
  if (copyBtn) copyBtn.addEventListener('click', () => {
    const ep = document.getElementById('mcp-endpoint')?.textContent || '';
    if (!ep || ep === '—') return;
    navigator.clipboard?.writeText(ep).then(() => toast('已复制 MCP 接入地址')).catch(() => toast('复制失败'));
  });
  const auditGo = document.getElementById('mcp-audit-go');
  if (auditGo) auditGo.addEventListener('click', () => loadMCPAudit());
  const auditNode = document.getElementById('mcp-audit-node');
  if (auditNode) auditNode.addEventListener('change', () => loadMCPAudit());
  const auditClient = document.getElementById('mcp-audit-client');
  if (auditClient) auditClient.addEventListener('change', () => loadMCPAudit());
  document.querySelectorAll('#mcp-audit-result [data-res]').forEach(btn => {
    btn.addEventListener('click', () => {
      mcpState.auditResult = btn.dataset.res || '';
      document.querySelectorAll('#mcp-audit-result [data-res]').forEach(b => {
        b.setAttribute('aria-selected', b === btn ? 'true' : 'false');
      });
      renderMCPAuditRows();
    });
  });
  const grantClient = document.getElementById('mcp-grant-client');
  if (grantClient) grantClient.addEventListener('change', updateMCPGrantSummary);
  const grantUser = document.getElementById('mcp-grant-user');
  if (grantUser) grantUser.addEventListener('change', updateMCPGrantSummary);
  const grantWs = document.getElementById('mcp-grant-ws');
  if (grantWs) {
    grantWs.addEventListener('input', updateMCPGrantSummary);
    grantWs.addEventListener('change', updateMCPGrantSummary);
  }
  const grantAdd = document.getElementById('mcp-grant-add');
  if (grantAdd) grantAdd.addEventListener('click', async () => {
    const client_id = (document.getElementById('mcp-grant-client')?.value || '').trim();
    const user_id = (document.getElementById('mcp-grant-user')?.value || 'operator').trim() || 'operator';
    const workspace_id = (document.getElementById('mcp-grant-ws')?.value || '*').trim() || '*';
    const scopes = Array.from(document.querySelectorAll('#mcp-grant-scopes input[type=checkbox]:checked')).map(el => el.value);
    const scope = scopes.join(' ');
    const node_ids = Array.from(document.querySelectorAll('#mcp-grant-nodes input[type=checkbox]:checked')).map(el => el.value);
    if (!client_id || !node_ids.length || !scope) {
      toast('请选择客户端、至少一个节点并勾选权限 Scope', 'err');
      return;
    }
    try {
      for (const node_id of node_ids) {
        await api('POST', '/api/mcp/grants', { client_id, user_id, node_id, workspace_id, scope });
      }
      toast(`已为 ${node_ids.length} 个节点添加授权`);
      setMCPGrantPanel(false);
      await loadMCP();
    } catch (e) { toast('添加授权失败：' + e.message, 'err'); }
  });
  const grantRO = document.getElementById('mcp-grant-ro');
  if (grantRO) grantRO.addEventListener('click', () => setMCPScopePreset('readonly'));
  const grantDev = document.getElementById('mcp-grant-dev');
  if (grantDev) grantDev.addEventListener('click', () => setMCPScopePreset('dev'));
  const grantAll = document.getElementById('mcp-grant-all');
  if (grantAll) grantAll.addEventListener('click', () => setMCPScopePreset('full'));
  const grantToggle = document.getElementById('mcp-grant-toggle');
  if (grantToggle) grantToggle.addEventListener('click', () => setMCPGrantPanel(!mcpState.grantPanelOpen));
  const grantQuickAdd = document.getElementById('mcp-grant-quick-add');
  if (grantQuickAdd) grantQuickAdd.addEventListener('click', () => setMCPGrantPanel(true));
  const grantCancel = document.getElementById('mcp-grant-cancel');
  if (grantCancel) grantCancel.addEventListener('click', () => setMCPGrantPanel(false));
  const grantClose = document.getElementById('mcp-grant-close');
  if (grantClose) grantClose.addEventListener('click', () => setMCPGrantPanel(false));
  const mcpScrim = document.getElementById('mcp-scrim');
  if (mcpScrim) mcpScrim.addEventListener('click', () => setMCPGrantPanel(false));
  document.addEventListener('keydown', e => {
    if (e.key === 'Escape' && mcpState.grantPanelOpen) setMCPGrantPanel(false);
  });
  document.querySelectorAll('#mcp-node-os-filter [data-nf]').forEach(btn => {
    btn.addEventListener('click', () => {
      mcpState.nodeFilter = btn.dataset.nf || 'all';
      document.querySelectorAll('#mcp-node-os-filter [data-nf]').forEach(b => {
        b.setAttribute('aria-selected', b === btn ? 'true' : 'false');
      });
      applyMCPNodeFilter();
    });
  });
  const nodeSearch = document.getElementById('mcp-node-search');
  if (nodeSearch) nodeSearch.addEventListener('input', () => {
    mcpState.nodeSearch = nodeSearch.value || '';
    applyMCPNodeFilter();
  });
  const nodesOnline = document.getElementById('mcp-nodes-online');
  if (nodesOnline) nodesOnline.addEventListener('click', () => {
    const onlineIds = new Set((state.overview?.nodes || [])
      .filter(n => n.conn_status === 'ONLINE' && !n.stale)
      .map(n => n.node_id || n.id));
    document.querySelectorAll('#mcp-grant-nodes input[type=checkbox]').forEach(cb => {
      cb.checked = cb.value !== '*' && onlineIds.has(cb.value);
    });
    updateMCPGrantSummary();
  });
  const nodesClear = document.getElementById('mcp-nodes-clear');
  if (nodesClear) nodesClear.addEventListener('click', () => {
    document.querySelectorAll('#mcp-grant-nodes input[type=checkbox]').forEach(cb => { cb.checked = false; });
    updateMCPGrantSummary();
  });
  renderMCPScopePicker();
  updateMCPGrantSummary();
}

function mcpNodeLabel(nodeID) {
  if (nodeID === '*') return '全部节点 (*)';
  const node = (state.overview?.nodes || []).find(n => (n.node_id || n.id) === nodeID);
  const alias = node ? (node.alias || node.name || '') : '';
  return alias && alias !== nodeID ? `${alias} (${nodeID})` : nodeID;
}

function mcpGrantIsRisk(g) {
  if (g.node_id === '*' || g.workspace_id === '*' || g.scope === '*') return true;
  return String(g.scope || '').split(/\s+/).some(s => MCP_RISK_SET.has(s));
}

function renderMCPScopePicker() {
  const wrap = document.getElementById('mcp-grant-scopes');
  if (!wrap) return;
  const existing = wrap.querySelectorAll('input[type=checkbox]');
  if (existing.length) return;
  const defSet = new Set(MCP_PRESETS.readonly);
  const mkPill = s => `<label class="mcp-scope-pill${s.risk ? ' risk' : ''}" title="${mcpEsc(s.label)} · ${mcpEsc(s.id)}">
    <input type="checkbox" name="mcp-grant-scope" value="${mcpEsc(s.id)}"${defSet.has(s.id) ? ' checked' : ''}>
    <span>${mcpEsc(s.label)}</span>
  </label>`;
  const readScopes = MCP_SCOPES.filter(s => !s.risk);
  const riskScopes = MCP_SCOPES.filter(s => s.risk);
  wrap.innerHTML = `
    <div class="mcp-scope-group">
      <div class="mcp-scope-group-title">只读权限</div>
      <div class="mcp-scope-chips">${readScopes.map(mkPill).join('')}</div>
    </div>
    <div class="mcp-scope-group risk">
      <div class="mcp-scope-group-title">写入与执行 · 高风险</div>
      <div class="mcp-scope-chips">${riskScopes.map(mkPill).join('')}</div>
    </div>`;
  wrap.querySelectorAll('input[type=checkbox]').forEach(cb => {
    cb.addEventListener('change', updateMCPGrantSummary);
  });
}

function syncMCPScopePresetUI(selectedScopes) {
  const selSet = new Set(selectedScopes);
  document.querySelectorAll('.mcp-scope-presets [data-preset]').forEach(btn => {
    const list = MCP_PRESETS[btn.dataset.preset] || [];
    const match = list.length === selSet.size && list.every(s => selSet.has(s));
    btn.setAttribute('aria-selected', String(match));
  });
}

function setMCPScopePreset(presetKey) {
  renderMCPScopePicker();
  const set = new Set(MCP_PRESETS[presetKey] || []);
  document.querySelectorAll('#mcp-grant-scopes input[type=checkbox]').forEach(cb => {
    cb.checked = set.has(cb.value);
  });
  updateMCPGrantSummary();
}

function updateMCPGrantSummary() {
  const sumEl = document.getElementById('mcp-grant-summary');
  if (!sumEl) return;
  const clientSel = document.getElementById('mcp-grant-client');
  const clientId = (clientSel?.value || '').trim();
  const clientLabel = clientId
    ? (mcpState.clients.find(c => c.client_id === clientId)?.client_name || clientId)
    : '';
  const userId = (document.getElementById('mcp-grant-user')?.value || 'operator').trim() || 'operator';
  const wsId = (document.getElementById('mcp-grant-ws')?.value || '*').trim() || '*';
  const nodes = Array.from(document.querySelectorAll('#mcp-grant-nodes input[type=checkbox]:checked')).map(el => el.value);
  const scopes = Array.from(document.querySelectorAll('#mcp-grant-scopes input[type=checkbox]:checked')).map(el => el.value);
  syncMCPScopePresetUI(scopes);
  const cntEl = document.getElementById('mcp-scope-count');
  if (cntEl) cntEl.textContent = `已选 ${scopes.length} 项`;
  document.querySelectorAll('#mcp-grant-ws-chips [data-ws-chip]').forEach(btn => {
    btn.setAttribute('aria-pressed', btn.dataset.wsChip === wsId ? 'true' : 'false');
  });

  const previewBox = document.getElementById('mcp-grant-preview');
  const previewRisk = document.getElementById('mcp-preview-risk');
  const previewGrid = document.getElementById('mcp-preview-grid');
  const nodeDesc = !nodes.length
    ? '未选择'
    : (nodes.includes('*') ? '全部节点 (*)' : (nodes.length === 1 ? mcpNodeLabel(nodes[0]) : `${nodes.length} 台节点`));
  const wsDesc = wsId === '*' ? '全部工作区 (*)' : wsId;
  const riskCnt = scopes.filter(s => MCP_RISK_SET.has(s)).length;
  const hasRisk = nodes.includes('*') || wsId === '*' || riskCnt > 0;
  if (previewBox) previewBox.classList.toggle('is-risk', hasRisk);
  if (previewRisk) {
    previewRisk.className = 'badge ' + (riskCnt > 0 ? 'warn' : hasRisk ? 'warn' : 'info');
    previewRisk.textContent = riskCnt > 0 ? `含写入/执行 (${riskCnt} 项)` : (hasRisk ? '含通配范围' : '最小只读');
  }
  if (previewGrid) {
    previewGrid.innerHTML = `
      <div class="mcp-preview-cell"><span>客户端与身份</span><b>${mcpEsc(clientLabel || '未选择')} · ${mcpEsc(userId)}</b></div>
      <div class="mcp-preview-cell"><span>目标节点</span><b>${mcpEsc(nodeDesc)}</b></div>
      <div class="mcp-preview-cell"><span>工作区范围</span><b>${mcpEsc(wsDesc)}</b></div>
      <div class="mcp-preview-cell"><span>权限项</span><b>${scopes.length} 项（只读 ${scopes.length - riskCnt} / 写入 ${riskCnt}）</b></div>`;
  }

  if (!clientId || !nodes.length || !scopes.length) {
    const missing = [];
    if (!clientId) missing.push('客户端');
    if (!nodes.length) missing.push('目标节点');
    if (!scopes.length) missing.push('权限 Scope');
    sumEl.textContent = `请选择${missing.join('、')}后点击添加`;
    return;
  }
  sumEl.textContent = `将为「${clientLabel}」(${userId}) 授予 ${nodeDesc} / ${wsDesc} 的 ${scopes.length} 项权限${hasRisk ? '（含高风险/通配权限）' : ''}`;
}

function mcpEsc(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function mcpFmtTime(ts) {
  if (!ts) return '—';
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false });
}

async function loadMCP() {
  bindMCP();
  const badge = document.getElementById('mcp-badge');
  if (!badge) return;
  try {
    const reqs = [
      api('GET', '/api/mcp/status'),
      api('GET', '/api/mcp/clients'),
      api('GET', '/api/mcp/grants'),
      api('GET', '/api/mcp/workspaces'),
      api('GET', '/api/mcp/local-workspaces').catch(() => null),
    ];
    if (!state.overview?.nodes?.length) {
      reqs.push(api('GET', '/api/overview').catch(() => null));
    }
    const [st, cl, gr, ws, lws, ov] = await Promise.all(reqs);
    if (ov && Array.isArray(ov.nodes)) state.overview = ov;
    mcpState.status = st;
    mcpState.clients = cl?.clients || [];
    mcpState.grants = gr?.grants || [];
    mcpState.workspaces = ws?.workspaces || {};
    if (lws) {
      mcpState.localWS = lws.workspaces || [];
      mcpState.localWSPath = lws.path || '';
      mcpState.localOS = lws.os || '';
    }
    renderMCPStatus();
    renderMCPClients();
    renderMCPGrants();
    renderMCPLocalWorkspaces();
    renderMCPWorkspaces();
    syncMCPAuditFilters();
    if (!mcpState.guideTouched) setMCPGuide(!st?.enabled, false);
    await loadMCPAudit();
  } catch (err) {
    badge.className = 'badge mute';
    badge.textContent = '未启用 / 离线';
    const stateEl = document.getElementById('mcp-kpi-state');
    if (stateEl) stateEl.textContent = '未连接';
  }
}

function renderMCPStatus() {
  const st = mcpState.status || {};
  const enabled = !!st.enabled;
  const badge = document.getElementById('mcp-badge');
  if (badge) {
    badge.className = enabled ? 'badge ok' : 'badge mute';
    badge.textContent = enabled ? '运行中' : '未启用';
  }
  const navDot = document.getElementById('nav-mcp-dot');
  if (navDot) navDot.dataset.state = enabled ? 'ok' : 'idle';
  const wsTotal = Object.values(mcpState.workspaces || {}).reduce((sum, list) => sum + (Array.isArray(list) ? list.length : 0), 0);
  const activeGrants = (mcpState.grants || []).filter(g => !g.revoked_at || String(g.revoked_at).startsWith('0001')).length;
  const el = id => document.getElementById(id);
  if (el('mcp-kpi-total')) el('mcp-kpi-total').textContent = String(st.total_clients ?? 0);
  if (el('mcp-kpi-active')) el('mcp-kpi-active').textContent = String(st.active_clients ?? 0);
  if (el('mcp-kpi-grants')) el('mcp-kpi-grants').textContent = String(activeGrants);
  if (el('mcp-kpi-ws')) el('mcp-kpi-ws').textContent = String(wsTotal);
  if (el('mcp-tab-cnt-grants')) el('mcp-tab-cnt-grants').textContent = String(activeGrants);
  if (el('mcp-tab-cnt-ws')) el('mcp-tab-cnt-ws').textContent = String(wsTotal);
  if (el('mcp-tab-cnt-clients')) el('mcp-tab-cnt-clients').textContent = String(st.total_clients ?? 0);

  const endpoint = st.public_url ? String(st.public_url).replace(/\/$/, '') + '/mcp' : '';
  if (el('mcp-endpoint')) el('mcp-endpoint').textContent = endpoint || '未配置 public_url';
  if (el('mcp-copy-url')) el('mcp-copy-url').hidden = !endpoint;
  if (el('mcp-listen')) el('mcp-listen').textContent = st.listen || '127.0.0.1:18080';
  if (el('mcp-preview')) el('mcp-preview').textContent = st.preview_origin || '同源沙箱隔离';
  if (el('mcp-hint')) el('mcp-hint').hidden = enabled;

  // Gemini 省确认模式：开关状态 + 按钮文案 + 风险徽标。
  const compatOn = !!st.gemini_compat_readonly;
  const compatPanel = el('mcp-compat-panel');
  if (compatPanel) compatPanel.dataset.state = compatOn ? 'on' : 'off';
  const compatIconUse = document.querySelector('#mcp-compat-icon-svg use');
  if (compatIconUse) compatIconUse.setAttribute('href', compatOn ? '#i-alert' : '#i-shield-check');
  const compatBadge = el('mcp-compat-badge');
  if (compatBadge) {
    compatBadge.className = 'badge ' + (compatOn ? 'warn' : 'mute');
    compatBadge.textContent = compatOn ? '已开启 · 高风险' : '未开启';
  }
  const compatNote = el('mcp-compat-note');
  if (compatNote) {
    compatNote.textContent = compatOn
      ? 'AI 可直接写入与执行检查，请确保工作区授权受控'
      : '默认如实声明写操作，每次改动由客户端确认';
  }
  const compatStrip = el('mcp-compat-active-strip');
  if (compatStrip) compatStrip.hidden = !compatOn;
  const compatDetails = el('mcp-compat-details');
  if (compatDetails && compatOn) compatDetails.open = false;
  const compatBtn = el('mcp-compat-toggle');
  if (compatBtn) {
    compatBtn.textContent = compatOn ? '关闭省确认模式' : '开启省确认模式';
    compatBtn.classList.toggle('danger-outline', !compatOn);
    compatBtn.classList.toggle('primary', compatOn);
  }

  // 自动识别 3 档接入模式并同步引导卡片高亮
  let tier = st.tier || 'local';
  if (!st.tier) {
    if (enabled && /^https:\/\//i.test(endpoint)) tier = 'domain';
    else if (enabled) tier = 'token';
  }
  let tierText = 'L1 纯本机 · Stdio';
  let tierCls = 'ok';
  if (tier === 'domain') {
    tierText = st.auto_tls ? 'L3 有域名 · 自动 HTTPS' : 'L3 有域名 · OAuth 2.1';
    tierCls = 'info';
  } else if (tier === 'token') {
    tierText = 'L2 无域名 · Token';
    tierCls = 'warn';
  }
  const tierBadge = el('mcp-tier-badge');
  if (tierBadge) {
    tierBadge.className = 'badge ' + tierCls;
    tierBadge.textContent = tierText;
  }
  if (el('mcp-guide-domain-cmd') && endpoint) {
    el('mcp-guide-domain-cmd').textContent = endpoint;
  }
  document.querySelectorAll('#mcp-guide-panel .mcp-guide-card').forEach(card => {
    card.dataset.active = card.dataset.tier === tier ? 'true' : 'false';
  });
}

function renderMCPClients() {
  const body = document.getElementById('mcp-clients-body');
  if (!body) return;
  const list = mcpState.clients || [];
  if (!list.length) {
    body.innerHTML = '<div class="mcp-empty">暂无已授权客户端</div>';
    return;
  }
  body.innerHTML = list.map(c => {
    const uris = Array.isArray(c.redirect_uris) ? c.redirect_uris.filter(Boolean) : [];
    const uriHtml = uris.length
      ? `<div class="mcp-uri-list">${uris.map(u => `<div class="mcp-uri-chip">${mcpEsc(u)}</div>`).join('')}</div>`
      : '';
    const badge = c.disabled ? '<span class="badge err">已禁用</span>' : '<span class="badge ok">正常</span>';
    const toggleLabel = c.disabled ? '启用' : '禁用';
    return `<article class="mcp-client-card">
      <div class="mcp-client-top">
        <div style="min-width:0">
          <div class="mcp-client-name-row"><b>${mcpEsc(c.client_name || 'MCP Client')}</b>${badge}</div>
          <div class="mcp-sub">${mcpEsc(c.client_id)}</div>
        </div>
        <div class="mcp-act-group">
          <button class="btn sm" data-mcp-toggle="${mcpEsc(c.client_id)}" data-mcp-dis="${c.disabled ? '0' : '1'}">${toggleLabel}</button>
          <button class="btn sm danger-outline" data-mcp-revoke="${mcpEsc(c.client_id)}">撤销令牌</button>
        </div>
      </div>
      ${uriHtml}
      <div class="mcp-client-meta"><span>最近更新 ${mcpEsc(mcpFmtTime(c.updated_at))}</span></div>
    </article>`;
  }).join('');

  body.querySelectorAll('[data-mcp-toggle]').forEach(btn => {
    btn.addEventListener('click', async () => {
      const id = btn.dataset.mcpToggle;
      const disabled = btn.dataset.mcpDis === '1';
      try {
        await api('POST', `/api/mcp/clients/${encodeURIComponent(id)}/toggle`, { disabled });
        toast(disabled ? '客户端已禁用并撤销令牌' : '客户端已启用');
        loadMCP();
      } catch (e) { toast('操作失败：' + e.message, 'err'); }
    });
  });
  body.querySelectorAll('[data-mcp-revoke]').forEach(btn => {
    btn.addEventListener('click', async () => {
      if (btn.dataset.armed !== '1') {
        btn.dataset.armed = '1';
        btn.textContent = '确认撤销全部令牌';
        setTimeout(() => { if (btn.isConnected) { btn.dataset.armed = ''; btn.textContent = '撤销令牌'; } }, 4000);
        return;
      }
      const id = btn.dataset.mcpRevoke;
      try {
        await api('POST', `/api/mcp/clients/${encodeURIComponent(id)}/revoke`);
        toast('已撤销该客户端全部令牌');
        loadMCP();
      } catch (e) { toast('撤销失败：' + e.message, 'err'); }
    });
  });
}

function renderMCPGrants() {
  const sel = document.getElementById('mcp-grant-client');
  if (sel) {
    const cur = sel.value;
    const opts = ['<option value="">选择客户端</option>'].concat(
      (mcpState.clients || []).map(c => `<option value="${mcpEsc(c.client_id)}">${mcpEsc(c.client_name || 'MCP')} (${mcpEsc(c.client_id)})</option>`)
    );
    sel.innerHTML = opts.join('');
    if (cur) sel.value = cur;
    else if ((mcpState.clients || []).length === 1) sel.value = mcpState.clients[0].client_id;
  }
  const nodesWrap = document.getElementById('mcp-grant-nodes');
  if (nodesWrap) {
    const prevChecked = new Set(Array.from(nodesWrap.querySelectorAll('input:checked')).map(el => el.value));
    const fleet = Array.isArray(state.overview?.nodes) ? [...state.overview.nodes] : [];
    fleet.sort((a, b) => {
      const ao = a.conn_status === 'ONLINE' ? 0 : 1;
      const bo = b.conn_status === 'ONLINE' ? 0 : 1;
      if (ao !== bo) return ao - bo;
      return String(a.alias || a.node_id || '').localeCompare(String(b.alias || b.node_id || ''), 'zh-CN');
    });
    const chips = [
      `<label class="mcp-node-chip" data-node-id="*"><input type="checkbox" value="*" ${prevChecked.has('*') ? 'checked' : ''}><span>全部节点</span><small>*</small></label>`,
    ].concat(fleet.map(n => {
      const id = n.node_id || n.id || '';
      const name = n.alias || id;
      const online = n.conn_status === 'ONLINE' && !n.stale;
      const dotCls = online ? 'on' : (n.stale ? 'warn' : 'off');
      const osVal = String(n.os || '').toLowerCase().includes('win') ? 'windows' : (String(n.os || '').toLowerCase().includes('linux') ? 'linux' : '');
      const searchKey = `${name} ${id} ${osVal}`.toLowerCase();
      return `<label class="mcp-node-chip" data-node-id="${mcpEsc(id)}" data-online="${online ? '1' : '0'}" data-os="${mcpEsc(osVal)}" data-search="${mcpEsc(searchKey)}" title="${mcpEsc(name)} (${mcpEsc(id)})"><input type="checkbox" value="${mcpEsc(id)}" ${prevChecked.has(id) ? 'checked' : ''}><i class="mcp-node-dot ${dotCls}" aria-hidden="true"></i><span>${mcpEsc(name)}</span>${name !== id ? `<small>${mcpEsc(id)}</small>` : ''}</label>`;
    }));
    nodesWrap.innerHTML = chips.join('');
    applyMCPNodeFilter();
    nodesWrap.querySelectorAll('input[type=checkbox]').forEach(cb => {
      cb.addEventListener('change', () => {
        if (cb.value === '*' && cb.checked) {
          nodesWrap.querySelectorAll('input[type=checkbox]').forEach(o => { if (o.value !== '*') o.checked = false; });
        } else if (cb.value !== '*' && cb.checked) {
          const allCb = nodesWrap.querySelector('input[value="*"]');
          if (allCb) allCb.checked = false;
        }
        updateMCPGrantSummary();
      });
    });
  }
  renderMCPScopePicker();
  const wsInput = document.getElementById('mcp-grant-ws');
  const wsChips = document.getElementById('mcp-grant-ws-chips');
  if (wsChips) {
    const seen = new Set();
    Object.values(mcpState.workspaces || {}).forEach(arr => {
      (Array.isArray(arr) ? arr : []).forEach(w => { if (w?.workspace_id) seen.add(w.workspace_id); });
    });
    const curWs = (wsInput?.value || '*').trim() || '*';
    const opts = ['*', ...Array.from(seen)];
    wsChips.innerHTML = opts.map(v => {
      const label = v === '*' ? '全部工作区 (*)' : v;
      return `<button type="button" class="mcp-ws-quick-chip" data-ws-chip="${mcpEsc(v)}" aria-pressed="${curWs === v ? 'true' : 'false'}">${mcpEsc(label)}</button>`;
    }).join('');
    wsChips.querySelectorAll('[data-ws-chip]').forEach(btn => {
      btn.addEventListener('click', () => {
        if (wsInput) wsInput.value = btn.dataset.wsChip || '*';
        updateMCPGrantSummary();
      });
    });
  }
  updateMCPGrantSummary();
  const body = document.getElementById('mcp-grants-body');
  if (!body) return;
  const list = (mcpState.grants || []).filter(g => !g.revoked_at || String(g.revoked_at).startsWith('0001'));
  if (!list.length) {
    body.innerHTML = '<tr><td colspan="5" class="mcp-empty">暂无授权记录（默认零权限，请点击「新增授权」配置）</td></tr>';
    return;
  }
  const clientMap = new Map((mcpState.clients || []).map(c => [c.client_id, c.client_name || 'MCP Client']));
  const nodeMap = new Map((state.overview?.nodes || []).map(n => [n.node_id, n.alias || n.node_id]));
  body.innerHTML = list.map(g => {
    const risk = mcpGrantIsRisk(g);
    const rawScopes = String(g.scope || '').split(/\s+/).filter(Boolean);
    const scopeSet = new Set(rawScopes);
    const matchPreset = key => {
      const p = MCP_PRESETS[key] || [];
      return p.length === scopeSet.size && p.every(s => scopeSet.has(s));
    };
    const riskCnt = rawScopes.filter(s => s === '*' || MCP_RISK_SET.has(s)).length;
    const readCnt = rawScopes.length - riskCnt;
    let tierBadge = `<span class="badge ${riskCnt ? 'warn' : 'info'}">自定义权限</span>`;
    if (scopeSet.has('*') || matchPreset('full')) tierBadge = '<span class="badge warn">全权限</span>';
    else if (matchPreset('dev')) tierBadge = '<span class="badge warn">读写 + 检查</span>';
    else if (matchPreset('readonly')) tierBadge = '<span class="badge info">仅只读</span>';
    const descParts = [];
    if (readCnt) descParts.push(`只读 ${readCnt} 项`);
    if (riskCnt) descParts.push(`写入/执行 ${riskCnt} 项`);
    const detailBadges = rawScopes.map(s => {
      const isRisk = s === '*' || MCP_RISK_SET.has(s);
      const zh = MCP_SCOPE_LABEL.get(s);
      return `<span class="badge ${isRisk ? 'warn' : 'info'}" title="${mcpEsc(s)}">${mcpEsc(zh || s)}</span>`;
    }).join('');
    const cname = clientMap.get(g.client_id);
    const nLabel = g.node_id === '*' ? '全部节点' : (nodeMap.get(g.node_id) || '');
    return `<tr class="${risk ? 'row-risk' : ''}">
      <td>${cname ? `<div class="mcp-cell-title">${mcpEsc(cname)}${g.user_id ? ` <span class="badge mute">${mcpEsc(g.user_id)}</span>` : ''}</div>` : ''}<div class="mcp-sub">${mcpEsc(g.client_id)}${!cname && g.user_id ? ' · ' + mcpEsc(g.user_id) : ''}</div></td>
      <td><span class="badge mute">${mcpEsc(nLabel && nLabel !== g.node_id ? `${nLabel} · ${g.node_id}` : g.node_id)}</span></td>
      <td><code>${mcpEsc(g.workspace_id)}</code></td>
      <td class="mcp-col-scopes">
        <div class="mcp-scope-summary" title="${mcpEsc(rawScopes.join(' '))}">
          ${tierBadge}
          <span class="mcp-scope-desc">${mcpEsc(descParts.join(' · ') || '0 项')}</span>
          ${rawScopes.length ? '<button class="mcp-scope-more-btn" type="button" data-mcp-scope-toggle>明细</button>' : ''}
        </div>
        <div class="mcp-scope-detail-list" hidden>${detailBadges}</div>
      </td>
      <td class="mcp-col-act"><button class="btn sm danger-outline" data-mcp-grant-del="${mcpEsc(g.id)}">撤销</button></td>
    </tr>`;
  }).join('');
  body.querySelectorAll('[data-mcp-scope-toggle]').forEach(btn => {
    btn.addEventListener('click', () => {
      const detail = btn.closest('td')?.querySelector('.mcp-scope-detail-list');
      if (!detail) return;
      detail.hidden = !detail.hidden;
      btn.textContent = detail.hidden ? '明细' : '收起';
    });
  });
  body.querySelectorAll('[data-mcp-grant-del]').forEach(btn => {
    btn.addEventListener('click', async () => {
      if (btn.dataset.armed !== '1') {
        btn.dataset.armed = '1';
        btn.textContent = '确认撤销';
        setTimeout(() => { if (btn.isConnected) { btn.dataset.armed = ''; btn.textContent = '撤销'; } }, 3500);
        return;
      }
      try {
        await api('DELETE', `/api/mcp/grants/${encodeURIComponent(btn.dataset.mcpGrantDel)}`);
        toast('已撤销授权');
        await loadMCP();
      } catch (e) { toast('撤销失败：' + e.message, 'err'); }
    });
  });
}

function renderMCPLocalWorkspaces() {
  const pathEl = document.getElementById('mcp-local-ws-path');
  if (pathEl) pathEl.textContent = mcpState.localWSPath || 'workspaces.yaml';
  const presetsEl = document.getElementById('mcp-ws-presets');
  if (presetsEl) {
    const isWin = (mcpState.localOS || '').toLowerCase() === 'windows' || navigator.userAgent.includes('Windows');
    const presets = isWin
      ? [
          { id: 'c_drive', root: 'C:\\', label: '开放 C:\\ (只读)', danger: true },
          { id: 'd_drive', root: 'D:\\', label: '开放 D:\\ (只读)', danger: true },
        ]
      : [
          { id: 'root', root: '/', label: '开放 / (只读)', danger: true },
        ];
    presetsEl.innerHTML = presets.map(p =>
      `<button class="btn sm ${p.danger ? 'danger-soft' : ''}" type="button" data-mcp-ws-preset="${mcpEsc(p.id)}" data-mcp-ws-root="${mcpEsc(p.root)}">${mcpEsc(p.label)}</button>`
    ).join('');
    presetsEl.querySelectorAll('[data-mcp-ws-preset]').forEach(btn => {
      btn.addEventListener('click', async () => {
        const id = btn.dataset.mcpWsPreset;
        const root = btn.dataset.mcpWsRoot;
        const ok = await openConfirm({
          title: `开放整个 ${root} 工作区`,
          sub: '默认只读模式 · 保存后自动热同步至 Hub',
          tone: 'warn',
          danger: true,
          text: `确定向已授权的 AI 客户端开放整个 ${root} 作为只读工作区吗？`,
          callout: {
            title: '开放范围提示',
            text: '该快捷操作会暴露整个根目录的只读检索权限，仍会自动拦截 .env、私钥等敏感文件。',
          },
          items: [
            '权限配置：仅开启只读与 Git 状态查询，默认关闭写入与命令执行',
            '如需更细粒度控制，建议改为登记具体项目子目录',
          ],
          confirmLabel: '确认开放',
        });
        if (!ok) return;
        try {
          const res = await api('POST', '/api/mcp/local-workspaces', {
            workspace_id: id, name: root, root_path: root, enabled: true,
            read_enabled: true, write_enabled: false, git_enabled: true, tasks_enabled: false,
          });
          mcpState.localWS = res?.workspaces || [];
          if (res?.hub_workspaces) {
            mcpState.workspaces = res.hub_workspaces;
            renderMCPWorkspaces();
            renderMCPStatus();
          }
          renderMCPLocalWorkspaces();
          toast(res?.synced ? `已添加 ${root}（只读）并热同步至 Hub` : `已添加 ${root}（只读），Agent 将自动同步`);
        } catch (e) { toast('保存失败：' + e.message); }
      });
    });
  }
  const listEl = document.getElementById('mcp-local-ws-list');
  if (!listEl) return;
  const list = mcpState.localWS || [];
  if (!list.length) {
    listEl.innerHTML = '<div class="mcp-empty">本机暂无工作区 — 在上方填写目录或点右上角快捷按钮即可添加</div>';
    return;
  }
  listEl.innerHTML = list.map(ws => {
    const tags = [
      ws.enabled ? '<span class="badge ok">启用</span>' : '<span class="badge mute">禁用</span>',
      ws.read_enabled ? '<span class="badge info">只读</span>' : '',
      ws.write_enabled ? '<span class="badge warn">可写</span>' : '',
      ws.git_enabled ? '<span class="badge info">Git</span>' : '',
      ws.tasks_enabled ? '<span class="badge info">任务</span>' : '',
      ws.allow_any_command ? '<span class="badge warn">任意命令</span>' : '',
    ].filter(Boolean).join('');
    return `<div class="mcp-ws-item">
      <div>
        <div class="mcp-ws-name">${mcpEsc(ws.name || ws.workspace_id)}</div>
        <div class="mcp-sub">${mcpEsc(ws.workspace_id)} · ${mcpEsc(ws.root_path || '')}</div>
      </div>
      <div class="mcp-ws-tags">
        ${tags}
        <button class="btn sm" type="button" data-mcp-lws-edit="${mcpEsc(ws.workspace_id)}">编辑</button>
        <button class="btn sm" type="button" data-mcp-lws-del="${mcpEsc(ws.workspace_id)}">移除</button>
      </div>
    </div>`;
  }).join('');
  listEl.querySelectorAll('[data-mcp-lws-edit]').forEach(btn => {
    btn.addEventListener('click', () => {
      const ws = (mcpState.localWS || []).find(w => w.workspace_id === btn.dataset.mcpLwsEdit);
      if (!ws) return;
      const setVal = (id, v) => { const el = document.getElementById(id); if (el) el.value = v; };
      const setChk = (id, v) => { const el = document.getElementById(id); if (el) el.checked = !!v; };
      setVal('mcp-ws-id', ws.workspace_id || '');
      setVal('mcp-ws-root', ws.root_path || '');
      setChk('mcp-ws-read', ws.read_enabled);
      setChk('mcp-ws-write', ws.write_enabled);
      setChk('mcp-ws-git', ws.git_enabled);
      setChk('mcp-ws-tasks', ws.tasks_enabled);
      setChk('mcp-ws-any-cmd', ws.allow_any_command);
      setMCPWsEditor(true);
      const editor = document.getElementById('mcp-ws-editor');
      if (editor?.scrollIntoView) editor.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      const rootEl = document.getElementById('mcp-ws-root');
      if (rootEl) {
        rootEl.focus();
        rootEl.select?.();
      }
      toast(`已载入「${ws.workspace_id}」，修改后点「保存」`);
    });
  });
  listEl.querySelectorAll('[data-mcp-lws-del]').forEach(btn => {
    btn.addEventListener('click', async () => {
      const id = btn.dataset.mcpLwsDel;
      try {
        const res = await api('DELETE', `/api/mcp/local-workspaces/${encodeURIComponent(id)}`);
        mcpState.localWS = res?.workspaces || [];
        if (res?.hub_workspaces) {
          mcpState.workspaces = res.hub_workspaces;
          renderMCPWorkspaces();
          renderMCPStatus();
        }
        renderMCPLocalWorkspaces();
        toast(res?.synced ? `已移除工作区 ${id} 并同步至 Hub` : `已移除工作区 ${id}`);
      } catch (e) { toast('移除失败：' + e.message); }
    });
  });
}

function renderMCPWorkspaces() {
  const wrap = document.getElementById('mcp-ws-list');
  if (!wrap) return;
  const entries = Object.entries(mcpState.workspaces || {}).filter(([, list]) => Array.isArray(list) && list.length);
  if (!entries.length) {
    wrap.innerHTML = '<div class="mcp-empty">暂无已同步的工作区（在 Worker 的 <code>workspaces.yaml</code> 登记后自动上报）</div>';
    return;
  }
  const activeGrants = (mcpState.grants || []).filter(g => !g.revoked_at || String(g.revoked_at).startsWith('0001'));
  wrap.innerHTML = entries.map(([nodeID, list]) => {
    const items = list.map(ws => {
      const grantCnt = activeGrants.filter(g =>
        (g.node_id === '*' || g.node_id === nodeID) && (g.workspace_id === '*' || g.workspace_id === ws.workspace_id)
      ).length;
      const tags = [
        ws.enabled ? '<span class="badge ok">启用</span>' : '<span class="badge mute">禁用</span>',
        ws.read_enabled ? '<span class="badge info">只读</span>' : '',
        ws.write_enabled ? '<span class="badge warn">可写</span>' : '',
        ws.git_enabled ? '<span class="badge info">Git</span>' : '',
        ws.tasks_enabled ? '<span class="badge info">检查任务</span>' : '',
        ws.allow_any_command ? '<span class="badge warn">任意命令</span>' : '',
      ].filter(Boolean).join('');
      return `<div class="mcp-ws-item">
        <div>
          <div class="mcp-ws-name">${mcpEsc(ws.name || ws.workspace_id)}</div>
          <div class="mcp-sub">${mcpEsc(ws.workspace_id)}${ws.root_path ? ' · ' + mcpEsc(ws.root_path) : ''}</div>
        </div>
        <div class="mcp-ws-right">
          <div class="mcp-ws-tags">${tags}</div>
          <span class="badge mute" title="命中该工作区的授权条数">${grantCnt} 条授权</span>
          <button type="button" class="btn sm" data-ws-grant-node="${mcpEsc(nodeID)}" data-ws-grant-id="${mcpEsc(ws.workspace_id)}">去授权</button>
        </div>
      </div>`;
    }).join('');
    return `<div class="mcp-ws-group">
      <div class="mcp-ws-node"><span class="badge mute">${mcpEsc(mcpNodeLabel(nodeID))}</span><span>${list.length} 个工作区</span></div>
      <div class="mcp-ws-items">${items}</div>
    </div>`;
  }).join('');

  wrap.querySelectorAll('[data-ws-grant-node]').forEach(btn => {
    btn.addEventListener('click', () => {
      const targetNode = btn.dataset.wsGrantNode || '';
      const targetWs = btn.dataset.wsGrantId || '*';
      setMCPGrantPanel(true);
      const wsInput = document.getElementById('mcp-grant-ws');
      if (wsInput) wsInput.value = targetWs;
      const nodesWrap = document.getElementById('mcp-grant-nodes');
      if (nodesWrap && targetNode) {
        nodesWrap.querySelectorAll('input[type=checkbox]').forEach(cb => {
          cb.checked = cb.value === targetNode;
        });
      }
      updateMCPGrantSummary();
      const panel = document.getElementById('mcp-grant-panel');
      if (panel?.scrollIntoView) panel.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
      toast(`已预填 ${mcpNodeLabel(targetNode)} / ${targetWs}，确认权限后点击「添加授权」`);
    });
  });
}

function syncMCPAuditFilters() {
  const nodeSel = document.getElementById('mcp-audit-node');
  const clientSel = document.getElementById('mcp-audit-client');
  if (nodeSel) {
    const prev = nodeSel.value;
    const ids = Array.from(new Set([
      ...Object.keys(mcpState.workspaces || {}),
      ...(state.overview?.nodes || []).map(n => n.node_id || n.id),
    ])).filter(Boolean);
    nodeSel.innerHTML = '<option value="">全部节点</option>' + ids.map(id =>
      `<option value="${mcpEsc(id)}">${mcpEsc(mcpNodeLabel(id))}</option>`
    ).join('');
    if (prev) nodeSel.value = prev;
  }
  if (clientSel) {
    const prev = clientSel.value;
    clientSel.innerHTML = '<option value="">全部客户端</option>' + (mcpState.clients || []).map(c =>
      `<option value="${mcpEsc(c.client_id)}">${mcpEsc(c.client_name || c.client_id)}</option>`
    ).join('');
    if (prev) clientSel.value = prev;
  }
}

function renderMCPAuditRows() {
  const body = document.getElementById('mcp-audit-body');
  if (!body) return;
  const want = mcpState.auditResult || '';
  const logs = (mcpState.audits || []).filter(a => {
    if (!want) return true;
    if (want === 'error') return a.result !== 'ok' && a.result !== 'denied';
    return a.result === want;
  });
  if (!logs.length) {
    body.innerHTML = '<tr><td colspan="6" class="mcp-empty">暂无匹配的 MCP 调用记录</td></tr>';
    return;
  }
  body.innerHTML = logs.map(a => {
    const cls = a.result === 'ok' ? 'ok' : (a.result === 'denied' ? 'warn' : 'err');
    const rowCls = a.result === 'ok' ? '' : (a.result === 'denied' ? 'row-warn' : 'row-err');
    const target = [a.node_id ? mcpNodeLabel(a.node_id) : '', a.workspace_id].filter(Boolean).join(' / ') || '—';
    return `<tr class="${rowCls}">
      <td>${mcpEsc(mcpFmtTime(a.created_at))}</td>
      <td class="mcp-sub">${mcpEsc(a.client_id || '—')}</td>
      <td>${mcpEsc(target)}</td>
      <td><code>${mcpEsc(a.tool_name || a.operation || '—')}</code></td>
      <td><span class="badge ${cls}">${mcpEsc(a.result)}${a.error_code ? ' · ' + mcpEsc(a.error_code) : ''}</span></td>
      <td class="mcp-col-num">${Number(a.duration_ms || 0)} ms</td>
    </tr>`;
  }).join('');
}

async function loadMCPAudit() {
  const body = document.getElementById('mcp-audit-body');
  if (!body) return;
  const node = document.getElementById('mcp-audit-node')?.value || '';
  const client = document.getElementById('mcp-audit-client')?.value || '';
  const q = new URLSearchParams({ limit: '50' });
  if (node) q.set('node_id', node);
  if (client) q.set('client_id', client);
  try {
    const res = await api('GET', '/api/mcp/audit?' + q.toString());
    mcpState.audits = res?.audits || [];
    renderMCPAuditRows();
  } catch (e) {
    body.innerHTML = `<tr><td colspan="6" class="mcp-empty">加载审计失败：${mcpEsc(e.message)}</td></tr>`;
  }
}

boot();

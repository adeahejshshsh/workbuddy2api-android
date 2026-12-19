'use strict';
/* ── 状态 ─────────────────────────────────────────────────────────── */
const LS_KEY = 'wb2api.key', LS_THEME = 'wb2api.theme';
const LS_NAV_COLLAPSED = 'wb2api.navCollapsed'; // 桌面侧栏收起（theme.js 首屏也读它）

/* ── 访问密钥的存放（W3-04）───────────────────────────────────────────
   此前管理员密钥与下游客户端 key 共用同一槽位，明文写进 localStorage：面板 origin
   是明文 HTTP，设备 root 或回环抓包就能拿到全池管理员权限，而且永不过期、不轮换。
   现在分三层，且**不再写 localStorage**：
     1. 内存变量 authKeyMem —— 最高优先级。宿主 App（MainActivity）可以在页面加载
        后把密钥注入 window.__WB2A_ADMIN_KEY，刷新也不落盘；
     2. sessionStorage —— 同标签页刷新还在，关掉页面即消失（可选的便利层）；
     3. 旧的 localStorage 值只在启动时迁移一次，迁完立刻删除，磁盘上不留明文。
   所有读写都必须走 authKey()/setAuthKey()，别再直接碰 localStorage 里那把 key。 */
let authKeyMem = '';
function injectedAuthKey() {
  try {
    const v = (typeof window !== 'undefined') ? window.__WB2A_ADMIN_KEY : '';
    return typeof v === 'string' ? v.trim() : '';
  } catch (e) { return ''; }
}
function authKey() {
  if (authKeyMem) return authKeyMem;
  const inj = injectedAuthKey();
  if (inj) { authKeyMem = inj; return inj; }
  try {
    if (typeof sessionStorage !== 'undefined') return sessionStorage.getItem(LS_KEY) || '';
  } catch (e) { /* 隐私模式：当作没存 */ }
  return '';
}
function setAuthKey(k) {
  authKeyMem = k || '';
  try {
    if (typeof sessionStorage !== 'undefined') {
      if (authKeyMem) sessionStorage.setItem(LS_KEY, authKeyMem);
      else sessionStorage.removeItem(LS_KEY);
    }
  } catch (e) { /* 隐私模式：只留内存 */ }
  // 清掉历史版本留下的明文副本（迁移与后续更新都走这里）。
  try { localStorage.removeItem(LS_KEY); } catch (e) { /* 桩/隐私模式 */ }
}
/* 一次性迁移：老版本把 key 存在 localStorage。升级后第一次加载搬到 sessionStorage
   并删除原值 —— 不然用户会莫名其妙被要求重新输入，而明文副本还留在磁盘上。 */
function migrateLegacyAuthKey() {
  try {
    if (typeof sessionStorage !== 'undefined' && sessionStorage.getItem(LS_KEY)) return;
    const legacy = localStorage.getItem(LS_KEY);
    if (legacy) setAuthKey(legacy);
  } catch (e) { /* 隐私模式：忽略 */ }
}
migrateLegacyAuthKey();

/* 自举令牌（W3-02）：宿主 App 注入到 window.__WB2A_BOOTSTRAP_TOKEN，
   桌面浏览器则从 <数据目录>/panel_bootstrap_token（0600）复制到弹窗输入框。
   只读内存，不落任何存储。 */
function bootstrapToken() {
  try {
    const v = (typeof window !== 'undefined') ? window.__WB2A_BOOTSTRAP_TOKEN : '';
    return typeof v === 'string' ? v.trim() : '';
  } catch (e) { return ''; }
}

let theme = localStorage.getItem(LS_THEME) || 'auto';   // auto | light | dark
let view = 'accounts';
let overviewData = null, cfgLoaded = null;
let logPin = true, loginState = null, loginTimer = null, loginStartAt = 0;
/* 添加账号（浏览器登录）的轮询状态（审查 W4F1-027/028）：
   loginGen   —— 弹窗代数：关窗/重开都自增，在途请求回来时代数不符就整段作废。
                 否则「请求在途时点关闭」之后 .then 落地仍会把 3s 轮询复活，
                 弹窗已关却还在每 3s 打一次登录态；
   loginBusy  —— 单飞：上游慢于 3s 时 setInterval 会叠请求，后端 poll 若是
                 「消费一次即失效」，并发 poll 会互相抢结果导致 done 丢失；
   closeAddTimer —— 成功后 1.6s 的自动关窗定时器，必须纳入 stopPoll 一起清，
                 否则它会在用户重新打开添加弹窗时把新弹窗关掉。 */
let loginGen = 0, loginBusy = false, closeAddTimer = null;
let refTimer = null;
/* 视图级筛选状态（模块级声明放在文件顶部，避免顶层 go() 早于声明执行时踩 TDZ）。 */
let mdFilter = { q: '', realm: '', cap: '', effort: '', promo: '', sort: 'default' };
let mdAll = [], mdProbes = {}, mdProbeOf = () => undefined;
let reqFilter = { q: '', outcome: '', effort: '' };
let reqEntries = [];
// reqErrText 请求记录接口的错误文案（bug #1）：renderRequestTable 会被筛选防抖与
// 下拉 change 单独调用，读不到 loadLogs 的局部变量 —— 用模块级变量承载。
let reqErrText = '';
let usDim = 'account', usCreditDim = 'account', usSort = 'total';
let usageData = null;

/* 列表请求序号（审查 W4F1-015 / 016 / 043 / 061 / 065）：日志 / 模型 / 任务 / 余额 /
   积分包五个列表都可能被多个入口并发触发（导航、频道 chip、下拉 change、刷新按钮、
   轮询）。没有序号时「先发后到」的旧响应会覆盖新数据 —— 表现为「切了域却显示上一个
   域」「刚领取的任务又变回可领取」「旧窗口的曲线盖掉新窗口」。做法：每次请求自增一份
   序号，回来时只接受序号仍是最新的那一份，旧的直接丢弃（不写 DOM、不写缓存）。 */
let logsSeq = 0, modelsSeq = 0, tasksSeq = 0, balanceSeq = 0, packagesSeq = 0;
/* 日志轮询每次拉多少条（W3-15）：后端上限 500、缺省 200。 */
const LOGS_POLL_LIMIT = 200;
/* 401 单飞（审查 W4F1-003）：首屏 go() 并发 5+ 请求，全部 401 时 openKey() 会被连调
   多次 —— 重复 openVeil 会反复覆盖 veilOpener（关闭后焦点还原错位），更糟的是密钥
   弹窗已被用户关掉后，后到的 401 又把它弹回来。一轮 401 只弹一次，提交密钥时复位。 */
let keyPrompting = false;
/* 403 admin_key_required 单飞：同一次首屏并发里多个敏感接口同时 403 时，别把
   「设置管理员密钥」弹窗连开多次（与 keyPrompting 同一个理由）。 */
let admkPrompting = false;
/* adminKeySet 面板是否已有独立管理员密钥（overview 的 admin_key_set）。403 时要据此
   分岔：false → 去「设置」；true → 说明当前会话用的是旧客户端 key，去「输入」。
   不区分就会在已配好的部署上弹出一个只能 409 的设置窗。 */
let adminKeySet = null;

const $ = id => document.getElementById(id);

/* ── 主题 ─────────────────────────────────────────────────────────── */
/* 三态：跟随系统 → 浅色 → 深色 → 跟随系统（页面按钮的 title 同步显示当前态）。
   每次点击都切换可见外观；「跟随系统」是唯一会被存成 auto（删键）的态。 */
function effTheme() {
  return theme === 'auto' ? (matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark') : theme;
}
function applyTheme() {
  const eff = effTheme();
  document.documentElement.dataset.theme = eff;
  $('icoTheme').innerHTML = eff === 'light'
    ? '<circle cx="8" cy="8" r="3"/><path d="M8 1v2M8 13v2M1 8h2M13 8h2M3.2 3.2l1.4 1.4M11.4 11.4l1.4 1.4M12.8 3.2l-1.4 1.4M4.6 11.4l-1.4 1.4"/>'
    : '<path d="M13.2 9.6A5.6 5.6 0 0 1 6.4 2.8a5.6 5.6 0 1 0 6.8 6.8z"/>';
  const label = theme === 'auto' ? '跟随系统（当前：' + (eff === 'light' ? '浅色' : '深色') + '）'
    : (theme === 'light' ? '浅色' : '深色');
  $('btnTheme').title = '当前：' + label + '，点击切换';
  $('btnTheme').setAttribute('aria-label', '切换主题（当前：' + label + '）');
}
// 只跟随系统配色变化（审查 W4F1-005）：系统深浅色变化只在 MediaQueryList 上派发，
// window 的 change 事件收不到。仅 auto 态跟随，手动选了浅/深就不被系统覆盖。
try {
  if (typeof matchMedia === 'function') {
    const mqTheme = matchMedia('(prefers-color-scheme: dark)');
    if (mqTheme && typeof mqTheme.addEventListener === 'function') {
      mqTheme.addEventListener('change', () => { if (theme === 'auto') applyTheme(); });
    }
  }
} catch (e) { /* 旧 WebView 无 MediaQueryList.addEventListener：忽略，主题仍可手动切换 */ }
$('btnTheme').onclick = () => {
  theme = theme === 'auto' ? (effTheme() === 'light' ? 'dark' : 'light')
    : (theme === 'light' ? 'dark' : 'auto');
  try {
    if (theme === 'auto') localStorage.removeItem(LS_THEME);
    else localStorage.setItem(LS_THEME, theme);
  } catch (e) { /* 隐私模式：退回跟随系统 */ }
  applyTheme();
};
applyTheme();

/* ── 请求 ─────────────────────────────────────────────────────────── */
/* 请求超时（审查 W4F1-002）：此前 fetch 既无超时也无 abort，上游 60s 卡住时
   Promise 永久挂起 —— 调用方的「加载中…」态永不结束，而 go() 每次切页又发一轮，
   悬挂请求越积越多。
   分两档：普通接口 15s；「逐账号实时查上游」的接口给 120s —— 46 个号在慢上游下
   本来就要几十秒，用 15s 会把「慢」误判成「挂」，比不加超时更糟。 */
const REQ_TIMEOUT_MS = 15000;
const REQ_TIMEOUT_SLOW_MS = 120000;
const SLOW_API_RE = /^(packages|models|model_probes|balance_history|usage|request_logs|logs\/export|config)(\?|$)/;
/* ── 桌面侧栏收起（≥861px 图标栏） ──────────────────────────────────── */
const navCollapseBtn = $('btnNavCollapse');
const navEl = document.querySelector('.nav');
const navSigEl = navEl ? navEl.querySelector('.sig') : null;
function navCollapsed() {
  return document.documentElement.classList.contains('nav-collapsed');
}
function navCollapseLabel(on) {
  const text = on ? '展开侧栏' : '收起侧栏';
  if (!navCollapseBtn) return;
  navCollapseBtn.title = text;
  navCollapseBtn.setAttribute('aria-label', text);
  navCollapseBtn.setAttribute('aria-expanded', String(!on));
}
function navSigTitle() {
  if (!navSigEl) return;
  const state = $('navState') ? $('navState').textContent : '';
  const ver = $('navVer') ? $('navVer').textContent : '';
  const redis = $('navRedis') ? $('navRedis').textContent : '';
  navSigEl.title = [state, ver, redis].filter(Boolean).join(' · ');
}
function setNavCollapsed(on, persist = true) {
  document.documentElement.classList.toggle('nav-collapsed', !!on);
  navCollapseLabel(!!on);
  navSigTitle();
  if (!persist) return;
  try {
    if (on) localStorage.setItem(LS_NAV_COLLAPSED, '1');
    else localStorage.removeItem(LS_NAV_COLLAPSED);
  } catch (e) { /* 隐私模式：收起状态只留本次会话 */ }
}
let navAnimTimer = null;
function navMarkAnimating() {
  if (typeof matchMedia !== 'function' || matchMedia('(prefers-reduced-motion: reduce)').matches) return;
  document.documentElement.classList.add('nav-animating');
  if (navAnimTimer) clearTimeout(navAnimTimer);
  navAnimTimer = setTimeout(() => {
    document.documentElement.classList.remove('nav-animating');
    navAnimTimer = null;
  }, 200);
}
if (navCollapseBtn) {
  navCollapseBtn.onclick = () => {
    navMarkAnimating();
    setNavCollapsed(!navCollapsed());
  };
}
(function initNavCollapsed() {
  let stored = false;
  try { stored = localStorage.getItem(LS_NAV_COLLAPSED) === '1'; } catch (e) { /* 隐私模式 */ }
  setNavCollapsed(stored || navCollapsed(), false);
})();

async function api(path, opts = {}) {
  const h = Object.assign({}, opts.headers || {});
  const k = authKey();
  if (k) h['Authorization'] = 'Bearer ' + k;
  if (opts.body) h['Content-Type'] = 'application/json';
  const init = Object.assign({}, opts, { headers: h });
  const timeoutMs = Number(opts.timeoutMs) > 0 ? Number(opts.timeoutMs)
    : (SLOW_API_RE.test(path) ? REQ_TIMEOUT_SLOW_MS : REQ_TIMEOUT_MS);
  delete init.timeoutMs;   // 这是 api() 自己的选项，不该出现在 fetch 的 init 里
  // AbortSignal.timeout 是 Chrome 103+ 才有的（部分 Android WebView 更旧）：探测不到
  // 就不设超时、退回旧行为 —— 不能为了「加超时」把面板打成所有请求立刻失败。
  const canTimeout = typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function';
  if (canTimeout && !init.signal) init.signal = AbortSignal.timeout(timeoutMs);
  let r;
  try {
    r = await fetch('/panel/api/' + path, init);
  } catch (e) {
    // 超时/中断的原文是英文（"signal timed out" / "The user aborted a request"），
    // 直接冒到 toast 里运维看不懂：统一换成中文，并把秒数与接口名写出来。
    if (e && (e.name === 'TimeoutError' || e.name === 'AbortError')) {
      const te = new Error('请求超时（' + Math.round(timeoutMs / 1000) + ' 秒）：' + path);
      te.status = 0;
      throw te;
    }
    throw e;
  }
  // 401 单飞（审查 W4F1-003）：见 keyPrompting 注释，只弹一次密钥门。
  if (r.status === 401) {
    if (!keyPrompting) { keyPrompting = true; openKey(); }
    throw new Error('密钥无效或未填写');
  }
  const d = await r.json().catch(() => ({}));
  if (!r.ok) {
    // 403 admin_key_required（adminkey.go）：老部署升级上来的典型形态 —— 没配
    // admin_api_key，敏感接口全拒。这里把横幅顶出来并弹一次设置窗，否则用户只会
    // 看到一串看不懂的 403，而面板里没有任何地方能填这个值。
    if (r.status === 403 && String(d.error || '').includes('admin_key_required')) {
      const e = new Error(adminKeySet === true
        ? '该操作需要管理员密钥：请输入 admin_api_key（当前会话用的是下游 api_key）'
        : '该操作需要管理员密钥：请先在顶部横幅里设置 admin_api_key');
      e.status = r.status;
      e.adminKeyRequired = true;
      if (adminKeySet === true) {
        // 已配过：缺的是「输入」，不是「设置」——再弹设置窗只会拿到 409。
        if (!keyPrompting) { keyPrompting = true; openKey(); }
      } else {
        const bar = $('adminKeyBar');
        if (bar) bar.hidden = false;
        if (!admkPrompting) { admkPrompting = true; openAdminKey(); }
      }
      throw e;
    }
    // 带上状态码（BUG-14）：调用方要区分「state 真失效（4xx）」与「网络抖动/5xx（可重试）」
    const e = new Error(d.error || ('HTTP ' + r.status));
    e.status = r.status;
    throw e;
  }
  return d;
}
function toast(msg, cls) {
  const el = document.createElement('div');
  el.className = 'tst ' + (cls || '');
  el.textContent = msg;
  $('toasts').appendChild(el);
  setTimeout(() => el.remove(), 3600);
}
// esc 文本/属性双安全转义。不能只用 div.innerHTML（它转义 <>& 但不转义引号），
// 否则字符串拼进 HTML 属性（如 title="uid: ..."）时引号可闭合属性并注入事件处理器。
// 显式替换 5 个字符：& < > " '（& 必须最先，避免二次转义）。
function esc(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}
// hasRealTime 判断后端时间字段是否"有值"（BUG-09/BUG-10）：Go 的 time.Time 零值
// 会序列化成 "0001-01-01T00:00:00Z"，new Date 能解析成一个巨大的负时间戳 ——
// 只判 !isNaN 会把"没有时间"当成"很久以前"，排序时排到所有真实时间之前。
function hasRealTime(v) {
  if (!v) return false;
  const t = new Date(v);
  if (isNaN(t.getTime())) return false;
  return t.getFullYear() >= 1970;
}

function ago(iso) {
  if (!hasRealTime(iso)) return '—';
  const s = (Date.now() - new Date(iso)) / 1000;
  if (s < 0) return '刚刚';
  if (s < 60) return Math.floor(s) + ' 秒前';
  if (s < 3600) return Math.floor(s / 60) + ' 分钟前';
  if (s < 86400) return Math.floor(s / 3600) + ' 小时前';
  return Math.floor(s / 86400) + ' 天前';
}
function dur(sec) {
  sec = Math.max(0, Math.round(sec));
  const h = Math.floor(sec / 3600), m = Math.floor(sec % 3600 / 60), s = sec % 60;
  return h ? h + '时' + String(m).padStart(2, '0') + '分' : m ? m + '分' + String(s).padStart(2, '0') + '秒' : s + '秒';
}
function parseAPITime(value) {
  const text = String(value || '');
  if (!text || text.startsWith('0001-')) return 0;
  const ms = Date.parse(text);
  return Number.isFinite(ms) ? ms : 0;
}
function fmtLocalDateTime(ms) {
  const d = new Date(ms);
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}

/* ── 时间范围控件（用量 / 请求记录共用）────────────────────────────────
   预设项：今天 / 近 24 小时 / 近 3 天 / 近 7 天 / 近 30 天 / 全部历史 / 自定义。

   为什么区间一律由前端算好再发：
     - 「今天」必须是**浏览器本地时区**的 00:00 起。服务端时区未必与浏览器一致
       （容器常挂 TZ=Asia/Shanghai，而浏览器可能在任何时区），让服务端算"今天"
       会在跨时区时切错日子。
     - 「自定义」本来就是用户挑的具体时刻，没有任何服务端推导空间。

   滚动预设（近 N 小时/天）则保留 hours 参数：服务端按整点对齐的滚动窗口与旧
   行为逐位一致，前端自己减 N 小时会多算/少算一个边界桶。 */
const TRANGE_PRESETS = [
  ['today', '今天'],
  ['24', '近 24 小时'],
  ['72', '近 3 天'],
  ['168', '近 7 天'],
  ['720', '近 30 天'],
  ['0', '全部历史'],
  ['custom', '自定义…'],
];
const TRANGE_DEFAULT = '72';
const trangeStates = new Map(); // hostId → { preset, from: Date|null, to: Date|null }

// dtLocalValue / dtLocalParse 与 <input type=datetime-local> 的取值格式互转
// （YYYY-MM-DDTHH:mm，本地时区；ES 里"带时间的日期串"按本地解析，正是我们要的）。
function dtLocalValue(d) {
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}
function dtLocalParse(s) {
  if (!s) return null;
  const d = new Date(s);
  return isNaN(d.getTime()) ? null : d;
}

// trangeMidnight 今天 00:00（本地时区）。
function trangeMidnight() {
  const d = new Date();
  d.setHours(0, 0, 0, 0);
  return d;
}

function trangeState(id) {
  if (!trangeStates.has(id)) {
    // 「自定义」的初始值给一段有意义的默认：今天 00:00 → 现在。
    trangeStates.set(id, { preset: TRANGE_DEFAULT, from: trangeMidnight(), to: new Date() });
  }
  return trangeStates.get(id);
}

// inReqRange 判断一条记录的时间是否落在「请求记录」的时间范围里（BUG-2）。
// 归档开启时由服务端按时间取；归档关闭时只剩内存里的最近 100 条，
// 必须在客户端用同一套范围状态筛一遍，否则区间外的旧记录照样显示。
// 注意：v1.29.0 曾在 loadLogs 里直接调这个函数却忘了定义它 —— 归档关闭时
// 整页抛 ReferenceError，运行日志固定显示「读取失败」。
function inReqRange(iso) {
  if (!iso) return true;
  const t = new Date(iso).getTime();
  if (isNaN(t)) return true;
  // 预设模式不会回写 st.from/st.to（trangeQuery 走的是 hours / now-Nh），
  // 只读 from/to 会让「近 7 天 / 全部历史」永远按初始的「今天 00:00 → 现在」筛
  // （报告 #5）。这里按预设现算窗口，与 trangeQuery 口径一致。
  const st = trangeState('reqRange');
  let from = null, to = null;
  if (st.preset === 'custom') {
    from = st.from; to = st.to;
  } else if (st.preset === '0') {
    return true;                       // 全部历史：不筛
  } else if (st.preset === 'today') {
    from = trangeMidnight(); to = new Date();
  } else {
    from = new Date(Date.now() - Number(st.preset) * 3600 * 1000); to = new Date();
  }
  if (from && t < from.getTime()) return false;
  if (to && t > to.getTime()) return false;
  return true;
}

// trangeRender 画出控件骨架（幂等：重复调用会保留当前状态）。
function trangeRender(id) {
  const host = $(id);
  if (!host) return;
  const st = trangeState(id);
  const custom = st.preset === 'custom';
  host.innerHTML =
    '<select class="tr-preset" aria-label="时间范围">' +
    TRANGE_PRESETS.map(([v, label]) =>
      '<option value="' + v + '"' + (v === st.preset ? ' selected' : '') + '>' + esc(label) + '</option>').join('') +
    '</select>' +
    '<span class="tr-custom"' + (custom ? '' : ' hidden') + '>' +
    '<input type="datetime-local" class="tr-from" value="' + esc(st.from ? dtLocalValue(st.from) : '') + '" aria-label="起始时间">' +
    '<span class="tr-sep">→</span>' +
    '<input type="datetime-local" class="tr-to" value="' + esc(st.to ? dtLocalValue(st.to) : '') + '" aria-label="结束时间">' +
    '</span>';
  const preset = host.querySelector('.tr-preset');
  if (preset) preset.onchange = () => {
    // 先记下旧预设（报告 #19）：trangeState 初始化时 from/to 就有值，
    // `!st.from || !st.to` 恒假 → 注释承诺的「重置为今天 00:00 → 现在」从不生效。
    const prevPreset = st.preset;
    st.preset = preset.value;
    // 从别的预设切到自定义时，把区间重置为"今天 00:00 → 现在"，
    // 免得用户上次留下的半年区间被无声沿用。
    if (st.preset === 'custom' && prevPreset !== 'custom') { st.from = trangeMidnight(); st.to = new Date(); }
    trangeRender(id);
    trangeEmit(id);
  };
  const fromEl = host.querySelector('.tr-from');
  const toEl = host.querySelector('.tr-to');
  const readCustom = () => {
    st.from = dtLocalParse(fromEl.value);
    st.to = dtLocalParse(toEl.value);
    // 起止颠倒就地标红（不静默纠正：用户可能正输到一半）。
    const bad = st.from && st.to && st.from > st.to;
    fromEl.classList.toggle('tr-bad', !!bad);
    toEl.classList.toggle('tr-bad', !!bad);
    if (bad) return;
    trangeEmit(id);
  };
  if (fromEl) fromEl.onchange = readCustom;
  if (toEl) toEl.onchange = readCustom;
}

const trangeHandlers = new Map();
// trangeBind 渲染控件并登记变化回调。**不**在绑定时触发回调：各视图的首次加载
// 由 go() 统一驱动，这里再触发一次会让打开页面时打两遍接口。
function trangeBind(id, onChange, preset) {
  trangeHandlers.set(id, onChange);
  if (preset) trangeState(id).preset = preset;
  trangeRender(id);
}
function trangeEmit(id) {
  const fn = trangeHandlers.get(id);
  if (fn) fn();
}

// trangeQuery 把当前选择翻译成查询参数。
//   rolling=true  → 滚动预设发 hours（服务端整点对齐），今天/自定义发 from/to
//   rolling=false → 一律发 from/to（归档是线性日志，前端算区间更直观）
// 「全部历史」两者都不发。
function trangeQuery(id, rolling) {
  const st = trangeState(id);
  const q = new URLSearchParams();
  const sec = d => Math.floor(d.getTime() / 1000);
  if (st.preset === 'custom') {
    if (st.from) q.set('from', sec(st.from));
    if (st.to) q.set('to', sec(st.to));
    return q;
  }
  if (st.preset === 'today') {
    q.set('from', sec(trangeMidnight()));
    return q;
  }
  // 全部历史：滚动端点（用量）必须**显式**传 hours=0。
  //
  // 后端对「什么都不给」的缺省是 72 小时（见 panel.go 的说明：
  // 「都不给：等同于 hours=72（保持旧调用方行为）」），所以这里返回空 query 会被
  // 当成「近 3 天」—— 正是 issue #121 报的现象：选了「全部历史」，数字却和
  // 「近 3 天」一模一样。
  //
  // 非滚动端点（请求记录）没有缺省窗口：不传 from/to 即"不限起点"，保持空 query。
  if (st.preset === '0') {
    if (rolling) q.set('hours', '0');
    return q;
  }
  if (rolling) { q.set('hours', st.preset); return q; }
  q.set('from', sec(new Date(Date.now() - Number(st.preset) * 3600 * 1000)));
  return q;
}

// trangeLabel 人读口径，用于「用量总览」右上角这类需要回显区间的位置。
function trangeLabel(id) {
  const st = trangeState(id);
  const found = TRANGE_PRESETS.find(p => p[0] === st.preset);
  if (st.preset !== 'custom') return found ? found[1] : '';
  if (!st.from && !st.to) return '自定义';
  const f = d => d ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0') + ' ' +
    String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0') : '…';
  return f(st.from) + ' → ' + f(st.to);
}
function rateLimitMeta(row, now) {
  const model = String(row && row.model || '未知模型');
  const kind = String(row && row.kind || 'rate_limit');
  const resetAt = parseAPITime(row && row.reset_at);
  const until = parseAPITime(row && row.until);
  const deadline = resetAt || until;
  const remaining = deadline > now ? Math.round((deadline - now) / 1000) : 0;
  if (kind === 'model_unavailable') {
    return {
      model,
      kind,
      // 11102「该后端无此模型」是**确定性**负缓存（6h 起、指数退避）：重试无意义。
      // 写「预计 X 后重试」既误导又刷屏（一次目录差异能堆出二十多行）。
      detail: '该账号无此模型（不重试）',
      title: model + '\n上游 11102：该后端无此模型，重试无意义' +
        (deadline ? '\n负缓存到期：' + fmtLocalDateTime(deadline) + '（到期后才会重新探测）' : ''),
    };
  }
  // 审计行（无重置时间的 6004）**不参与选号**：文案必须中性，否则会被读成
  // 「这个模型被挡住了」，而路由其实仍会选它（报告 #10）。
  if (row && row.audit_only) {
    return {
      model,
      kind,
      detail: '仅记录（不参与选号）',
      title: model + '\n上游 6004 未给重置时间：只记录，不挡选号',
    };
  }
  const title = [model, resetAt ? '上游重置：' + fmtLocalDateTime(resetAt) : '上游重置：时间未知'];
  let detail;
  if (until && resetAt && until < resetAt) {
    // 双时钟（上游 issue #171 问题二）：黄框的出现/消失由 until 决定（网关为防超长
    // 限流拖死全池，把重试封顶在 now+softRateMax），而主文字原先按 resetAt 显示，
    // 于是「写的解封时间」与「实际掉框时刻」不一致。这里同时明示两个时刻，
    // 倒计时跟随 until（与实际掉框、与模型锁池表的 until 口径一致）。
    const retryIn = until > now ? Math.round((until - now) / 1000) : 0;
    detail = '网关 ' + fmtLocalDateTime(until) + ' 起重试' + (retryIn ? '（剩余 ' + dur(retryIn) + '）' : '') +
      ' · 上游称 ' + fmtLocalDateTime(resetAt) + ' 恢复';
    title.push('网关最早重试：' + fmtLocalDateTime(until));
  } else {
    detail = resetAt
      ? '预计 ' + fmtLocalDateTime(resetAt) + ' 解封' + (remaining ? '（剩余 ' + dur(remaining) + '）' : '')
      : (until ? '预计 ' + fmtLocalDateTime(until) + ' 恢复（剩余 ' + dur(remaining) + '）' : '预计解封时间未知');
  }
  return { model, kind, detail, title: title.join('\n') };
}
/* fallbackTargetFor 查该 (域, 模型) 配置的降级目标（未配置 → 空串）。
   配置键既可能是裸名，也可能带 cn:/global: 前缀，查找顺序必须与网关侧一致：
   **带域前缀的键优先，再回退裸名**。此前这里写的是裸名优先，两域各配了不同
   目标时会把 cn 的显示成 global 的。限流行与锁池表共用。 */
function fallbackTargetFor(model, realm) {
  if (!model) return '';
  const bare = String(model).replace(/^[a-z]+:/, '');
  const t = (overviewData && overviewData.model_fallback) || {};
  return (realm ? t[realm + ':' + bare] : '') || t[model] || t[bare] || '';
}

function rateLimitRowsHtml(rows, now) {
  const all = Array.isArray(rows) ? rows.filter(row => row && row.model) : [];
  if (!all.length) return '';
  // 11102 负缓存逐条列成「预计 X 后重试」既误导又刷屏（一次目录差异就能堆出二十多行）。
  // 折叠成一条汇总，模型名放 title；可重试的限流仍逐条显示。
  const unavailable = all.filter(row => String(row.kind || '') === 'model_unavailable');
  const list = all.filter(row => String(row.kind || '') !== 'model_unavailable');
  let html = '';
  if (list.length) {
    // 降级路由标注（overview.model_fallback）：限流的模型若配了等价模型，请求已被
    // 同账号改道 —— 不标出来用户会以为「v4.1 限流 = 服务断了」。
    html += list.map(row => {
      const m = rateLimitMeta(row, now);
      const to = fallbackTargetFor(m.model, row.realm);
      const route = to ? ' <i class="bh-route" title="该模型限流期间，请求已改道到 ' + esc(to) + '">⤳ ' + esc(to) + '</i>' : '';
      return '<div class="rate-limit" title="' + esc(m.title) + '"><b>' + esc(m.model) +
        '</b><span>' + esc(m.detail) + route + '</span></div>';
    }).join('');
  }
  if (unavailable.length) {
    const names = unavailable.map(r => String(r.model));
    const title = '上游 11102：以下模型该账号不可用，重试无意义\n' + names.join('\n');
    html += '<div class="rate-limit model-unavailable" title="' + esc(title) + '"><b>' +
      unavailable.length + ' 个模型</b><span>该账号无此模型（不重试）</span></div>';
  }
  return html ? '<div class="rate-limits">' + html + '</div>' : '';
}

// 用量单位制：english（k/m/b，默认）或 zh（万/亿/万亿/亿亿）。
let tokenUnitStyle = (() => {
  try {
    return (typeof localStorage !== 'undefined' && localStorage.getItem('wb2api.tokenUnit') === 'zh') ? 'zh' : 'english';
  } catch (_) {
    return 'english';
  }
})();
const zhTokenUnits = [
  { suffix: '亿亿', base: 1e16 },
  { suffix: '万亿', base: 1e12 },
  { suffix: '亿', base: 1e8 },
  { suffix: '万', base: 1e4 },
];

function formatTokenCount(tokens) {
  if (tokens == null || tokens === '') return '—';
  const n = Number(tokens);
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n < 1000) return String(Math.round(n));
  if (typeof tokenUnitStyle !== 'undefined' && tokenUnitStyle === 'zh') {
    let picked = null;
    for (const u of zhTokenUnits) {
      if (n >= u.base) { picked = u; break; }
    }
    if (!picked) return String(Math.round(n));
    let v = Number((n / picked.base).toFixed(1));
    const idx = zhTokenUnits.indexOf(picked);
    if (idx > 0 && v >= 10000) {
      picked = zhTokenUnits[idx - 1];
      v = Number((n / picked.base).toFixed(1));
    }
    return v + picked.suffix;
  }
  const units = [['k', 1e3], ['m', 1e6], ['b', 1e9]];
  let unit = units[0];
  for (const candidate of units) {
    if (n >= candidate[1]) unit = candidate;
  }
  let value = n / unit[1];
  let rounded = Number(value.toFixed(1));
  // 999999 → 1m，而不是 1000k；四舍五入后自动升级单位。
  const next = units[units.indexOf(unit) + 1];
  if (next && rounded >= 1000) {
    unit = next;
    value = n / unit[1];
    rounded = Number(value.toFixed(1));
  }
  return rounded + unit[0];
}

function formatLatency(ms) {
  if (ms == null || ms === '') return '—';
  const n = Number(ms);
  if (!Number.isFinite(n) || n <= 0) return '—';
  return n < 1000 ? Math.round(n) + 'ms' : (n / 1000).toFixed(1).replace(/\.0$/, '') + 's';
}
function formatRate(rate) {
  if (rate == null || rate === '') return '—';
  const n = Number(rate);
  if (!Number.isFinite(n) || n < 0) return '—';
  return n.toFixed(1) + 'tok/s';
}

/* ── 弹窗键盘可达性 ─────────────────────────────────────────────────
   五个 .veil 弹窗此前只有鼠标能关：Esc 无效、Tab 会跑到背景页面上（背景没被
   禁用，键盘用户能一路 Tab 到背后的按钮）、关掉后焦点落回 body。这里统一收口，
   各弹窗自己的关闭逻辑（停轮询、清状态）一律不动，只在外面包一层。
   keyVeil 例外：它是鉴权门，按一下 Esc 就进不了面板，所以只做焦点圈定、不响应 Esc。 */
const VEIL_CLOSERS = {
  taskVeil: () => closeTasks(),
  addVeil: () => closeAdd(),
  remarkVeil: () => closeRemarks(),
  evCtxVeil: () => { $('evCtxVeil').classList.remove('on'); restoreFocus('evCtxVeil'); },
  // keyVeil 关闭时必须复位 401 单飞标志（审查 W4F1-003）：否则用户误关密钥弹窗后，
  // 后续 401 因 keyPrompting=true 不再弹窗，面板就永久停在「拿不到密钥」的状态。
  keyVeil: () => { keyPrompting = false; $('keyVeil').classList.remove('on'); restoreFocus('keyVeil'); },
  ruleVeil: () => closeRuleDlg(),
  accRuleVeil: () => closeAccRuleDlg(),
  accPickVeil: () => closeAccPickDlg(),
  // 关窗要解除 403 单飞，否则用户误关一次后，后续 403 不再弹窗（同 keyVeil 的理由）。
  adminKeyVeil: () => { admkPrompting = false; $('adminKeyVeil').classList.remove('on'); restoreFocus('adminKeyVeil'); },
  // 限流编辑弹窗：独立表单，关闭时清掉草稿标记（下次打开按当前行重新填）。
  mrlVeil: () => { mrlEditing = null; $('mrlVeil').classList.remove('on'); restoreFocus('mrlVeil'); },
};
const VEIL_ESC_LOCKED = new Set(['keyVeil']);
const veilOpener = new Map(); // veil id -> 打开它的控件（关闭后焦点还回去）

// focusables 弹窗里可 Tab 到的控件（按 DOM 顺序，跳过 disabled / 不可见的）。
function focusables(root) {
  return [...root.querySelectorAll('a[href],button,input,select,textarea,[tabindex]')]
    .filter(el => !el.disabled && el.tabIndex >= 0 && el.getClientRects().length > 0);
}
// openVeil 打开弹窗：记住是谁打开的，把焦点送进弹窗（focusSel 缺省取第一个可聚焦控件）。
function openVeil(id, focusSel) {
  const veil = $(id);
  if (!veil) return;
  const opener = document.activeElement;
  if (opener && opener !== document.body) veilOpener.set(id, opener);
  veil.classList.add('on');
  syncVeilScroll();
  const dlg = veil.querySelector('.dlg') || veil;
  const target = (focusSel && dlg.querySelector(focusSel)) || focusables(dlg)[0];
  if (target) setTimeout(() => target.focus(), 0);
}
// restoreFocus 关闭后把焦点还回打开它的控件（该控件可能已被重绘掉，那就留在原地）。
function restoreFocus(id) {
  syncVeilScroll();
  const opener = veilOpener.get(id);
  veilOpener.delete(id);
  if (opener && opener.isConnected && typeof opener.focus === 'function') {
    setTimeout(() => opener.focus(), 0);
  }
}
// syncVeilScroll 有弹窗打开时锁住背景滚动。手机上手势会穿透到背后的页面：
// 弹窗开着还能把列表滑走，看起来像「弹窗飘在别的内容上」。
function syncVeilScroll() {
  document.body.classList.toggle('veil-open', document.querySelectorAll('.veil.on').length > 0);
}
// topVeil 最上层（最后打开）的弹窗。
function topVeil() {
  const on = document.querySelectorAll('.veil.on');
  return on.length ? on[on.length - 1] : null;
}
function closeVeil(id) {
  const close = VEIL_CLOSERS[id];
  if (close) close();
}
document.addEventListener('keydown', ev => {
  const veil = topVeil();
  if (!veil) return;
  if (ev.key === 'Escape' && !VEIL_ESC_LOCKED.has(veil.id)) { ev.preventDefault(); closeVeil(veil.id); return; }
  if (ev.key !== 'Tab') return;
  const list = focusables(veil.querySelector('.dlg') || veil);
  if (!list.length) { ev.preventDefault(); return; }
  const first = list[0], last = list[list.length - 1], cur = document.activeElement;
  const inside = list.includes(cur);
  if (ev.shiftKey) {
    if (!inside || cur === first) { ev.preventDefault(); last.focus(); }
  } else if (!inside || cur === last) { ev.preventDefault(); first.focus(); }
});

/* ── 密钥门 ───────────────────────────────────────────────────────── */
function openKey() { openVeil('keyVeil', '#keyInput'); }
$('btnKey').onclick = async () => {
  const v = $('keyInput').value.trim();
  if (!v) return;
  // 先存再校验会留下坏值（审查 W4F1-008）：密钥错时坏值已落盘，刷新后 start()
  // 仍带着它跑一轮全量 401。这里记下原值，校验失败就回滚。
  const prev = authKey();
  setAuthKey(v);
  try {
    await api('overview');
    $('keyErr').hidden = true;
    keyPrompting = false;   // 密钥已通过校验：解除 401 单飞（审查 W4F1-003），下一轮再失效还能再弹
    closeVeil('keyVeil');
    start();
  } catch (e) {
    setAuthKey(prev);       // 坏值不留在任何一层存储里（W3-04）
    $('keyErr').hidden = false;
  }
};
/* ── 管理员密钥自举（internal/panel/adminkey.go） ────────────────────
   背景：P0-1 之后，没配 admin_api_key 的部署在敏感接口上一律 403（导出凭据 / 读写
   配置 / 导入 / 登录 / 账号增删停改），而「配它」本身要写配置 —— 正好也在被拒名单
   里，等于门锁上、钥匙锁在屋里。后端给了一条只接受回环的引导路径，这里接成
   横幅 + 弹窗：不接的话老用户升级上来只会看到一串 403，且不知道该去哪填。 */
const LS_ADMK_DISMISS = 'wb2api.admk.dismissed';
function syncAdminKeyBar(set) {
  const bar = $('adminKeyBar');
  if (!bar) return;
  // 老服务端没有这个字段（undefined）：不显示，别凭空吓人。
  const need = set === false && sessionStorage.getItem(LS_ADMK_DISMISS) !== '1';
  bar.hidden = !need;
}
/* 安全现状横幅（W5-03 / W5-04）：只读 overview 里的两个字段渲染，不自己判断。
   - empty_key_only_loopback：后端「空 key 只放行回环」已经生效（require_api_key=true）；
   - at_rest_key.builtin：at-rest 用的是源码内置密钥（auth 文件可离线解密）。
   两条都不是「引导」，是配置现状的风险 —— 因此不给「稍后」按钮，改好才消失。 */
function renderSecBars(d) {
  const e = $('emptyKeyBar'), a = $('atRestBar');
  if (e) e.hidden = !(d && d.empty_key_only_loopback);
  if (a) a.hidden = !(d && d.at_rest_key && d.at_rest_key.builtin);
}
function openAdminKey() {
  const err = $('admkErr');
  if (err) err.hidden = true;
  // 宿主注入的令牌直接预填（W3-02）：用户只需生成并保存新密钥。
  if ($('admkToken') && !$('admkToken').value && bootstrapToken()) $('admkToken').value = bootstrapToken();
  // 不清空输入框（issue #172）：用户点了「取消」又回来，框里还留着刚生成的串才有救。
  // 只有「保存成功后的那一次关闭」才需要清（见 resetAdminKeyDialog）。
  const inp = $('admkInput'), inp2 = $('admkInput2');
  if (inp) inp.disabled = false;
  if (inp2) inp2.disabled = false;
  if ($('btnAdmkSave')) { $('btnAdmkSave').textContent = '保存'; $('btnAdmkSave').onclick = saveAdminKey; }
  if ($('admkNote')) $('admkNote').hidden = true;
  if ($('admkCopyTip')) $('admkCopyTip').textContent = '';
  // 输入框已有内容 → 明文块也留着（那就是用户上次生成、还没抄走的那串）
  if ($('admkPlainBox') && inp && inp.value) {
    $('admkPlain').textContent = inp.value;
    $('admkPlainBox').hidden = false;
  } else if ($('admkPlainBox')) {
    $('admkPlainBox').hidden = true;
  }
  openVeil('adminKeyVeil', '#admkInput');
}

/** 保存成功、用户点「我已保存」之后复位，下次打开是干净的。 */
function resetAdminKeyDialog() {
  if ($('admkToken')) { $('admkToken').value = ''; $('admkToken').disabled = false; }
  if ($('admkInput')) { $('admkInput').value = ''; $('admkInput').disabled = false; }
  if ($('admkInput2')) { $('admkInput2').value = ''; $('admkInput2').disabled = false; }
  if ($('admkPlainBox')) $('admkPlainBox').hidden = true;
  if ($('admkPlain')) $('admkPlain').textContent = '';
  if ($('admkNote')) $('admkNote').hidden = true;
  if ($('admkCopyTip')) $('admkCopyTip').textContent = '';
  if ($('btnAdmkSave')) { $('btnAdmkSave').textContent = '保存'; $('btnAdmkSave').onclick = saveAdminKey; }
}
function genAdminKey() {
  const a = new Uint8Array(24);
  crypto.getRandomValues(a);
  const s = Array.from(a, b => b.toString(16).padStart(2, '0')).join('');
  $('admkInput').value = s;
  $('admkInput2').value = s;
  $('admkErr').hidden = true;
  // 密码框里那串圆点等于没给（issue #172）：另起一块明文，可全选、可一键复制。
  $('admkPlain').textContent = s;
  $('admkPlainBox').hidden = false;
  $('admkCopyTip').textContent = '';
  $('admkInput').focus();
  toast('已生成随机密钥：先点「复制」存下来，再保存', 'ok');
}
async function saveAdminKey() {
  const k = ($('admkInput').value || '').trim();
  const k2 = ($('admkInput2').value || '').trim();
  const err = $('admkErr');
  err.hidden = true;
  if (k.length < 16) { err.textContent = '至少 16 位（只在本会话内存里用，太短等于没设）'; err.hidden = false; return; }
  if (k !== k2) { err.textContent = '两次输入不一致'; err.hidden = false; return; }
  // 自举令牌（W3-02）：POST /panel/api/admin_key 现在要求一次性令牌。宿主 App 通过
  // window.__WB2A_BOOTSTRAP_TOKEN 注入；桌面浏览器从 <数据目录>/panel_bootstrap_token
  // （0600，启动时生成）复制到输入框。令牌用后即作废，不会留在任何存储里。
  const bt = (($('admkToken') && $('admkToken').value) || bootstrapToken()).trim();
  if (!bt) {
    err.textContent = '缺少引导令牌：填写启动日志里那串一次性令牌（文件 panel_bootstrap_token），或让宿主 App 注入';
    err.hidden = false;
    return;
  }
  let saved = null;
  try {
    saved = await api('admin_key', {
      method: 'POST',
      body: JSON.stringify({ admin_api_key: k, bootstrap_token: bt }),
    });
  } catch (e) {
    err.textContent = e.message || String(e);
    err.hidden = false;
    return;
  }
  // 保存成功 → 立刻把当前会话切到这把 key。面板此后按 admin key 鉴权，沿用旧客户端
  // key 会让每个敏感接口继续 403（用户会以为「没保存成功」）。
  setAuthKey(k);                       // 只进内存 / sessionStorage（W3-04）
  sessionStorage.removeItem(LS_ADMK_DISMISS);
  admkPrompting = false;
  syncAdminKeyBar(true);
  // 不立刻关窗（issue #172）：关掉之后这串就再也取不回来了。留一块明文 + 复制按钮，
  // 并把后端那句「丢了只能改 config.json」原样显示出来。
  $('admkPlain').textContent = k;
  $('admkPlainBox').hidden = false;
  $('admkInput').disabled = true;
  $('admkInput2').disabled = true;
  if ($('admkToken')) $('admkToken').disabled = true;   // 一次性令牌已作废

  if (saved && saved.note) {
    $('admkNote').textContent = saved.note;
    $('admkNote').hidden = false;
  }
  $('btnAdmkSave').textContent = '我已保存';
  $('btnAdmkSave').onclick = () => { closeVeil('adminKeyVeil'); resetAdminKeyDialog(); start(); };
  toast('管理员密钥已保存并生效', 'ok');
}
if ($('btnAdminKey')) $('btnAdminKey').onclick = () => openAdminKey();
if ($('btnAdminKeyLater')) $('btnAdminKeyLater').onclick = () => {
  sessionStorage.setItem(LS_ADMK_DISMISS, '1');
  $('adminKeyBar').hidden = true;
};
if ($('btnAdmkGen')) $('btnAdmkGen').onclick = genAdminKey;
if ($('btnAdmkCancel')) $('btnAdmkCancel').onclick = () => closeVeil('adminKeyVeil');
if ($('btnAdmkSave')) $('btnAdmkSave').onclick = saveAdminKey;
// 显示/隐藏（照配置页 btnEye 的写法，但指向管理员密钥这两个框）
[['btnAdmkEye1', 'admkInput'], ['btnAdmkEye2', 'admkInput2']].forEach(([btn, id]) => {
  if (!$(btn)) return;
  $(btn).onclick = () => {
    const el = $(id);
    const show = el.type === 'password';
    el.type = show ? 'text' : 'password';
    $(btn).textContent = show ? '隐藏' : '显示';
  };
});
if ($('btnAdmkCopy')) $('btnAdmkCopy').onclick = () => {
  const k = ($('admkPlain').textContent || $('admkInput').value || '').trim();
  if (!k) return;
  copyText(k).then(() => {
    $('admkCopyTip').textContent = '已复制';
    toast('密钥已复制到剪贴板', 'ok');
  }).catch(() => {
    // 复制失败也要给一条出路：明文块本身 user-select:all，长按可全选
    $('admkCopyTip').textContent = '复制失败，请长按上面那行手动全选';
  });
};
if ($('admkInput2')) $('admkInput2').addEventListener('keydown', e => {
  if (e.key === 'Enter') { e.preventDefault(); saveAdminKey(); }
});

// 表单提交必须显式拦掉（bug #17）：CSP 是 script-src 'self'，HTML 里原来的
// onsubmit="return false" 内联处理器**不会执行**，回车触发浏览器隐式提交 →
// 整页 GET 刷新，异步的 api('overview') 被中断，输错密钥时看不到提示。
$('keyForm').addEventListener('submit', e => e.preventDefault());
$('keyInput').addEventListener('keydown', e => {
  if (e.key === 'Enter') { e.preventDefault(); $('btnKey').click(); }
});

/* ── 路由 ─────────────────────────────────────────────────────────── */
/* 积分包明细共享缓存：「积分构成」视图与首页「积分到期提醒」卡片共用同一份
   /panel/api/packages 数据（逐账号实时查上游，能省一次是一次）。声明在路由区
   是因为 go() 的初始调用就会触发首页卡片的渲染，必须先于它就位。 */
let lastPackages = null;
let lastPackagesAt = 0;
// invalidatePackages 账号/凭据/余额变更后作废积分构成与到期明细缓存：
// 重新登录换的是凭据，缓存里的旧行（尤其 401 那一行）必须立刻失效，
// 否则用户点「检查」看到的还是登录前的失败结果。
function invalidatePackages() { lastPackages = null; lastPackagesAt = 0; }
let expFetching = false;                       // 到期卡片在途标记（防重复打上游）
const EXP_FRESH_MS = 2 * 60 * 1000;            // 缓存新鲜窗口：2 分钟内复用

const TITLES = { accounts: '账号池', agents: '客户端接入', usage: '用量', packages: '积分构成', balhist: '余额趋势', models: '模型与档位', config: '配置', logs: '运行日志', modelrules: '模型规则', modellimits: '模型限流映射', tasks: '任务中心', quotascan: '额度扫描', restrict: '连坐暂停' };
function go(v) {
  view = v;
  document.querySelectorAll('.view').forEach(s => s.hidden = s.id !== 'view-' + v);
  document.querySelectorAll('.nav a').forEach(a => a.classList.toggle('on', a.dataset.view === v));
  $('ttl').textContent = TITLES[v];
  // 用「成功加载」标记判断（bug P2-4）：此前看 mdBody 有没有子节点，
  // 而 loadModels 失败时会写一行错误进去 → children.length 非 0 → 之后
  // 每次切回「模型与档位」都不再自动请求，一直显示那行旧错误，只能手点刷新。
  if (v === 'models' && !mdLoaded) loadModels();
  if (v === 'modelrules') loadModelRules();
  if (v === 'modellimits') loadModelLimits();
  if (v === 'config') loadConfig();
  if (v === 'logs') loadLogs();
  if (v === 'usage') loadUsage();
  if (v === 'balhist') loadBalance();
  if (v === 'packages') loadPackages();
  // 实时任务卡只在「进入本页」时启动一次。不能挂在 refreshVisible（5s 全局轮询）里：
  // 那样用户选的刷新间隔与「关」都会被每 5 秒重置一次，等于失效。
  if (v === 'tasks') startLiveTasks();
  if (v === 'quotascan') loadQuotaScan();
  if (v === 'agents') loadAgentConfig();
  // 到期提醒卡片：默认可见，进页面即用 overview 快照渲染（零上游请求，随首页统计
  // 每轮刷新）。不再「打开账号池就打上游」——逐账号实时查在账号多时会卡死面板。
  // 完整逐包明细由卡片上的「检查」按钮显式触发（loadPackages/loadExpiry）。
}
document.querySelectorAll('.nav a').forEach(a => a.onclick = e => { e.preventDefault(); go(a.dataset.view); history.replaceState(null, '', '#' + a.dataset.view); });
/* 首次进入延到本轮脚本求值之后再 go()。
   原因：go() 会同步触发视图的数据加载（loadUsage/loadLogs/loadPackages…），而这些
   函数读到的模块级 let/const（usageRateWarmAt、PK_* 等）在文件后半段才初始化——
   直接深链 #usage / #packages 打开页面时会踩 TDZ（"Cannot access 'x' before
   initialization"），表现为该页永远显示"读取失败"，而点导航进去一切正常。
   延迟 0ms 让整份脚本先求值完，是修这一类问题最省事也最不容易再犯的办法。 */
setTimeout(() => {
  const hash = (location.hash || '#accounts').slice(1);
  go(hash in TITLES ? hash : 'accounts');
}, 0);

/* ── 账号池 ───────────────────────────────────────────────────────── */
// disabledKind 按 reason 归类禁用成因，每类带语气色与**建议动作**。
//
// 为什么要分类：四种成因的处置方式完全不同 —— 上游封禁要申诉（revive 无效）、
// 登录失效要重登、鉴权失败要查账号类型、手动禁用随时可恢复。只给一行原始 reason，
// 运维得先读懂才敢动手。
function disabledKind(reason) {
  const r = String(reason || '');
  if (/11140|异常行为|封禁|封号|banned/i.test(r)) {
    return { label: '上游封禁', tone: 'bad', advice: '需在官方申诉，解冻无效' };
  }
  if (/12153|401|refresh|session dead|登录/i.test(r)) {
    return { label: '登录失效', tone: 'warn', advice: '需重新登录，解冻无效' };
  }
  if (/11128|11[-‑]128|11129|channel|通道|鉴权/i.test(r)) {
    return { label: '鉴权失败', tone: 'warn', advice: '检查账号类型与通道' };
  }
  if (/手动|manual/i.test(r)) {
    return { label: '手动禁用', tone: 'mute', advice: '随时可解冻' };
  }
  return { label: '已禁用', tone: 'mute', advice: '见下方原因' };
}

// disabledAge 把禁用时刻转成「多久以前」。只看原因分不清「刚被禁」和「禁了一周
// 没人管」，而后者往往意味着没人看面板，处置优先级差很远。
function disabledAge(iso) {
  if (!iso) return '';
  const t = Date.parse(iso);
  if (!isFinite(t)) return '';
  const sec = Math.max(0, (Date.now() - t) / 1000);
  if (sec < 60) return '刚刚';
  if (sec < 3600) return Math.floor(sec / 60) + ' 分钟前';
  if (sec < 86400) return Math.floor(sec / 3600) + ' 小时前';
  return Math.floor(sec / 86400) + ' 天前';
}

// 账号池「国内版 / 国际版」分类：模块级状态（切换时只重渲染本地副本，不再拉接口）。
let accRealmFilter = 'all';
let lastAccountsList = [];

// 分组筛选（issue #159）：空串 = 全部分组。只影响**可见行**，不动数据。
let accGroupFilter = '';

/* 多选（批量暂停 / 恢复选号）：选中集合按 uid 存，跨筛选与 5s 轮询都保留——
   renderAccounts 每轮重建 tbody，勾选态只能由集合重画，不能存在 DOM 上。
   只服务暂停 / 恢复选号：禁用、签到等仍走行内单号按钮与「组内批量」（#159）。 */
const accSel = new Set();

// syncAccSelBar 按当前集合刷新选择条与表头全选框（数量、当前视图内数量、checked / indeterminate）。
// 集合跨筛选保留，所以要同时报「已选 N · 当前视图 M」，免得对看不见的行误操作。
function syncAccSelBar() {
  const bar = $('accSelBar');
  if (bar) bar.hidden = !accSel.size;
  const vis = lastVisibleAccounts.length;
  const picked = lastVisibleAccounts.filter(s => accSel.has(String(s.uid))).length;
  const cnt = $('accSelCnt');
  if (cnt) {
    cnt.textContent = '已选 ' + accSel.size + ' 个' + (picked !== accSel.size ? ' · 当前视图 ' + picked : '');
  }
  const all = $('accSelAll');
  if (all) {
    all.checked = vis > 0 && picked === vis;
    all.indeterminate = picked > 0 && picked < vis;
  }
}

/* accStateOf 状态下拉的归类（只在前端多一层，不改服务端 auth_state）：
   - 服务端 auth_state 非 ok 就原样用（待重登 / 上游封禁 / 其它禁用 / 续期失效 / 疑似登录失效）
     —— #338 就是按这些原因筛的，合并成「其它禁用」会让待重登/封禁号筛不出来；
   - ok 且暂停选号 → 「已暂停」伪状态（暂停只是临时让位，与禁用不是一回事）；
   - 其余 → 服务端 auth_state（正常）。
   这样「正常」= 真正在选号池里的号，暂停号不再混在里面数。 */
function accStateOf(s) {
  const st = s.auth_state || '';
  if (st && st !== 'ok') return st;
  if (s.paused) return 'paused';
  return st;
}

/* syncStateFilter 重建状态下拉（数量按全池算，与 realm 页签同口径）。 */
function syncStateFilter() {
  const sel = $('accStateFilter');
  if (!sel) return;
  const cnt = {};
  lastAccountsList.forEach(s => { const k = accStateOf(s); cnt[k] = (cnt[k] || 0) + 1; });
  const opts = ACC_STATES.filter(([k]) => cnt[k]);
  // 空池守卫：renderAccounts 会被 5s 轮询用 d.accounts || [] 调用，一次空快照不能把
  // 刚恢复的偏好清掉（lastAccountsList 为空时不做回退判定）。
  if (lastAccountsList.length && accStateFilter && !opts.some(([k]) => k === accStateFilter)) {
    accStateFilter = '';
    prefSet('accState', '');
  }
  setHTML(sel, '<option value="">全部状态</option>' + opts.map(([k, label]) =>
    '<option value="' + k + '">' + esc(label) + ' (' + cnt[k] + ')</option>').join(''));
  sel.value = accStateFilter;
}

// refreshGroupFilter 按当前账号列表重建分组下拉；选中值不在新列表里就退回「全部分组」
// —— 否则筛到一个已清空的组会看到永远空表。
function refreshGroupFilter() {
  const sel = $('accGroupFilter');
  if (!sel) return;
  const groups = [];
  for (const s of lastAccountsList) {
    const g = String(s.group || '');
    if (g && !groups.includes(g)) groups.push(g);
  }
  groups.sort();
  // 空池守卫（#381）：轮询偶发空快照（d.accounts || []）不等于「组都消失了」，
  // 不能把用户选中的分组当陈旧值清掉；组真的从非空池里消失时仍正常回退。
  if (lastAccountsList.length && accGroupFilter && !groups.includes(accGroupFilter)) accGroupFilter = '';
  sel.innerHTML = '<option value="">全部分组</option>' +
    groups.map(g => '<option value="' + esc(g) + '"' + (g === accGroupFilter ? ' selected' : '') + '>' +
      esc(g) + '（' + lastAccountsList.filter(s => String(s.group || '') === g).length + '）</option>').join('');
  const acts = $('accGroupActions');
  if (acts) acts.hidden = !accGroupFilter;
}

// visibleAccounts 当前筛选下真正可见的行 —— 组内批量的作用域就是它，
// 不是「整池」：按钮文案与作用域必须一致，否则一次误点会波及全池。
//
// realm 也必须纳入（审查 W4F1-073）：表格显示的是「realm ∧ group」的交集，
// 而这里此前只看 group —— 在「国内版」标签下点「组内签到」，实际会对同组里
// **看不见的**国际版账号发起上游请求（确认框还只报总数，不暴露这件事）。
// 过滤顺序与 renderAccounts 完全一致：先 realm、后 group，两处口径同源。
function visibleAccounts() {
  let rows = lastAccountsList;
  if (accRealmFilter === 'cn') rows = rows.filter(s => s.realm !== 'global');
  else if (accRealmFilter === 'global') rows = rows.filter(s => s.realm === 'global');
  if (accGroupFilter) rows = rows.filter(s => String(s.group || '') === accGroupFilter);
  return rows;
}

/* 签到四态文案（checkin_state 由后端按回执判定，见 upstream.CheckinState）：
   checked = 本次真签到、上游发了积分；already = 今天早就签过、一个积分都没发；
   pending = 上游还在处理；failed = 上游拒签；skipped = 该账号没有签到体系。
   关键：already 和 checked 的事实不同。以前只凭 checkin_done 一律显示「签到完成」，
   重复点按钮看起来像能无限刷积分。积分数字只取上游这次真实带回的 checkin_credit，
   取不到就不显示，绝不硬编码。 */
function checkinResultNote(r) {
  if (r.skipped || r.checkin_skipped) {
    return { message: r.skip_reason || r.checkin_message || '该账号不适用签到', severity: '' };
  }
  const balance = r.credits != null ? '，当前积分 ' + r.credits + (r.credits_total > 0 ? '/' + r.credits_total : '') : '';
  const state = r.checkin_state || (r.checkin_done ? 'checked' : 'failed');
  if (state === 'skipped') return { message: r.checkin_message || r.skip_reason || '该账号不适用签到', severity: '' };
  if (state === 'already') return { message: '今天已签到，无需重复，上游不会再发积分' + balance, severity: '' };
  if (state === 'pending') return { message: '签到未完成：上游还在处理，稍后重试' + balance, severity: 'warn' };
  if (state !== 'checked') return { message: '签到未完成：' + (r.checkin_message || '请稍后重试') + balance, severity: 'err' };
  const gain = typeof r.checkin_credit === 'number' ? '，+' + r.checkin_credit + ' 积分' : '';
  if (r.balance_error) return { message: '签到成功' + gain + '；余额刷新失败：' + r.balance_error, severity: 'err' };
  return { message: '签到成功' + gain + balance, severity: 'ok' };
}

function inFlightCell(s) {
  const used = Number(s.in_flight || 0);
  const max = Number(s.in_flight_max || 0);
  const usedColor = used > 0 ? 'var(--ok)' : 'var(--ink)';
  const usedHtml = '<span style="color:' + usedColor + '">' + used + '</span>';
  if (max <= 0) {
    return '<td class="num" data-label="在途" title="在途 ' + used + '（未设上限）">' + usedHtml + '</td>';
  }
  const full = used >= max;
  const maxColor = full ? 'var(--bad)' : 'var(--ink-3)';
  const tip = full
    ? '在途 ' + used + ' / 上限 ' + max + ' —— 已触顶，该账号此刻不参与选号（等有请求完成后自动恢复）'
    : '在途 ' + used + ' / 上限 ' + max;
  return '<td class="num" data-label="在途" title="' + esc(tip) + '">' + usedHtml +
    '<span style="color:var(--ink-3)"> / </span>' +
    '<span style="color:' + maxColor + '">' + max + '</span></td>';
}

function renderAccounts(list) {
  const tb = $('accBody');
  lastAccountsList = Array.isArray(list) ? list : [];
  // 账号被移除后清掉它的勾选：集合里只留当前池里还在的 uid。
  // 空池守卫：5s 轮询偶发空快照不等于「账号都没了」，不能把刚勾的一批清掉。
  if (accSel.size && lastAccountsList.length) {
    const alive = new Set(lastAccountsList.map(s => String(s.uid)));
    for (const u of [...accSel]) if (!alive.has(u)) accSel.delete(u);
  }
  const total = lastAccountsList.length;
  const globalCnt = lastAccountsList.filter(s => s.realm === 'global').length;
  const cnCnt = total - globalCnt;

  refreshGroupFilter();
  syncStateFilter();
  const elTabs = $('accRealmTabs');
  if (elTabs) {
    const cAll = $('accCntAll'), cCn = $('accCntCn'), cGl = $('accCntGlobal');
    if (cAll) cAll.textContent = total;
    if (cCn) cCn.textContent = cnCnt;
    if (cGl) cGl.textContent = globalCnt;
    elTabs.querySelectorAll('button[data-realm]').forEach(b => {
      b.classList.toggle('on', b.dataset.realm === accRealmFilter);
    });
  }

  let filtered = lastAccountsList;
  if (accRealmFilter === 'cn') {
    filtered = lastAccountsList.filter(s => s.realm !== 'global');
  } else if (accRealmFilter === 'global') {
    filtered = lastAccountsList.filter(s => s.realm === 'global');
  }
  // 分组筛选叠加在 realm 之上：两个维度都生效，用户看到的就是两个条件都满足的行。
  if (accGroupFilter) {
    filtered = filtered.filter(s => String(s.group || '') === accGroupFilter);
  }
  // 鉴权状态与 realm/分组是「与」关系：筛了待重登再筛国内版，看的是国内的待重登。
  if (accStateFilter) {
    filtered = filtered.filter(s => accStateOf(s) === accStateFilter);
  }
  lastVisibleAccounts = filtered;
  // 选择条与表头全选框由集合推导，空表 / 切筛选后也要刷新（勾选跨筛选保留）。
  syncAccSelBar();

  if (!filtered.length) {
    if (!total) {
      tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">账号池是空的</div>点击右上角「添加账号」，用浏览器登录一个 WorkBuddy 账号</div></td></tr>';
    } else if (accGroupFilter) {
      tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">分组「' + esc(accGroupFilter) + '」下没有账号</div>在「备注」里给账号填上分组后就会出现在这里</div></td></tr>';
    } else if (accStateFilter) {
      tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">当前筛选下没有该鉴权状态的账号</div>换个状态或点「全部状态」看看</div></td></tr>';
    } else if (accRealmFilter === 'cn') {
      tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">暂无国内版账号</div>当前账号池内均为国际版账号（共 ' + globalCnt + ' 个）</div></td></tr>';
    } else {
      tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">暂无国际版账号</div>当前账号池内均为国内版账号（共 ' + cnCnt + ' 个）</div></td></tr>';
    }
    return;
  }
  // 有总额度（credits_total）→ 进度条按自身 剩余/总额 百分比；旧数据无总额 → 退回池内最高=100%
  // 用 reduce 而不是 Math.max(1, ...arr)（审查 W4F1-009）：展开会把整表塞进实参，
  // 账号数上万时抛 RangeError: Maximum call stack size exceeded，renderAccounts 整个
  // 崩掉、表格只剩空白；同时 Number() 兜底，credits 是字符串/缺字段时不再算出 NaN%
  // 的进度条宽度。
  const maxCred = filtered.reduce((m, s) => Math.max(m, Number(s.credits) || 0), 1);
  tb.innerHTML = filtered.map(s => {
    const bl = (new Date(s.breaker_until || 0) - Date.now()) / 1000;
    const dg = (new Date(s.degrade_until || 0) - Date.now()) / 1000;
    const cool = Math.max(s.cool_remaining_sec || 0, bl > 0 ? bl : 0, dg > 0 ? dg : 0);
    let cls = '', tag;
    if (s.disabled) {
      cls = 'off';
      const dk = disabledKind(s.disabled_reason);
      const age = disabledAge(s.disabled_at);
      // label 优先取服务端 auth_state（issue #338）：/healthz 的 reauth_required 与面板
      // tag 必须同源。此前只按 disabled_reason 正则分类，reauth 号会落到「登录失效」或
      // 「已禁用」—— 于是 healthz 说 6 个待重登、面板上数不出 6 个。
      // 取不到 auth_state 时回落 disabledKind 的文本分类；tone 与 age 都是本仓增量，保留。
      const stLabel = (ACC_STATES.find(([k]) => k === s.auth_state) || [])[1] || dk.label;
      tag = '<span class="tag ' + dk.tone + '">' + esc(stLabel) + (age ? ' · ' + esc(age) : '') + '</span>';
    }
    else if (s.paused) { cls = 'off'; tag = '<span class="tag warn">已暂停选号</span>'; }
    else if (cool > 0) {
      cls = 'cool';
      // cool_remaining_sec 已经是三个截止里的最大值，再拿 bl/dg 去比恒为假
      // （报告 #6）→ 熔断/降权永远显示成「限流冷却」。直接按后端 cool_kind 映射。
      const KIND_LABEL = { hard_credit: '积分冷却', breaker: '熔断', degraded: '连败降权', soft_rate: '限流冷却' };
      const kind = KIND_LABEL[s.cool_kind]
        || (bl > 0 ? '熔断' : (dg > 0 ? '连败降权' : '限流冷却'));
      tag = '<span class="tag warn">' + kind + ' · ' + dur(cool) + '</span>';
    } else tag = '<span class="tag ok">可用</span>'; // 两个分支都返回空串的三元已删（bug-14）
    // 每日预算（pool.daily_credit_limit）：满额号加上警示徽标——网关已经不给它派单了，
    // 状态列还写「可用」会让人以为池子没毛病。
    const dayLimit = Number(s.daily_credit_limit) || 0;
    const daySpent = Number(s.daily_credit_spent) || 0;
    const dayCapped = s.daily_credit_capped === true;
    if (dayCapped) {
      tag += '<span class="tag bad" style="margin-left:6px" title="今日已满额，网关已停止给它派单，次日 0 点（北京时间）恢复">今日额度已满</span>';
    }
    // 禁用行：先给「该怎么办」，原始 reason 作为细节跟在后面（运维排障时才需要它）。
    const note = s.disabled
      ? '<div class="hint" style="font-size:11.5px;color:var(--ink-3);margin-top:3px">' +
          esc(disabledKind(s.disabled_reason).advice) +
          (s.disabled_reason ? ' · ' + esc(s.disabled_reason) : '') + '</div>'
      : (s.reason ? '<div class="hint" style="font-size:11.5px;color:var(--ink-3);margin-top:3px">' + esc(s.reason) + '</div>' : '');
    const rateLimits = rateLimitRowsHtml(s.rate_limited_models, Date.now());
    // 不可续期（issue #296）：上游已判死 refresh token，access token 一到期就再没有
    // 自动续期路径。与冷却/限流不同，它等不回来——必须在那天之前手工重登，所以要把
    // 到期倒计时直接写在行里，而不是让人自己去翻 auths 里的 JWT。
    const renewNote = s.renew_dead
      ? '<div class="hint" style="font-size:11.5px;color:var(--ink-3);margin-top:3px">' +
        '<span class="tag bad" style="margin-right:6px">不可续期' +
        (s.renew_dead_kind ? ' · ' + esc(s.renew_dead_kind) : '') + '</span>' +
        (s.access_expires
          ? esc(pkExpiryText(new Date(s.access_expires).getTime())) + '后断服务，需重新登录'
          : 'access token 到期即断服务，需重新登录') +
        '</div>'
      : '';
    // 缺 uid 时兜底（报告 #15）：任一元素没有 uid（快照占位、字段裁剪、旧缓存）会抛
    // TypeError，map 中断 → 整张账号表只剩骨架。
    const uidText = String(s.uid == null ? '' : s.uid);
    const short = uidText.length > 16 ? uidText.slice(0, 16) + '…' : (uidText || '—');
    // 企业版不限量：上游 limitNum == -1，网关以 credits_total=-1 透出（见 upstream
    // enterpriseUnlimitedTotal）。此时剩余额度不参与展示，直接标「不限」。
    // 与顶部汇总卡同一判据（报告 #14）：行内只认 credits_total === -1 时，
    // 缺该字段但 credits 是 1<<40 哨兵的账号会在表里显示成 1e12 的巨额余额，
    // 而汇总卡把它排除了 —— 两处互相打架。
    const unlimited = Number(s.credits_total) === -1 || Number(s.credits) >= 1e12;
    // 两个数值都过 esc（审查 W4F1-017）：这是本函数里唯一直接拼 innerHTML 的数值。
    // 现在后端字段恰好是数字，但一旦透传成字符串（上游异常文本 / 字段放宽）就是注入点，
    // 而同一行其余字段全都 esc 过了 —— 这里属于防线缺口，不是「已经安全」。
    const cred = unlimited ? '不限'
      : (s.credits == null ? '—' : (s.credits_total > 0 ? esc(s.credits) + '<span class="of">/' + esc(s.credits_total) + '</span>' : esc(s.credits)));
    const pct = unlimited ? 100
      : (s.credits_total > 0
        ? Math.min(100, Math.round((s.credits || 0) / s.credits_total * 100))
        : Math.round((s.credits || 0) / maxCred * 100));
    // 成本台账 tooltip（model_costs）：每模型实测单价（≤0 = 实测免费），运维据此
    // 看「为什么总选它」——免费号垄断 / 单价排序一眼可见。
    let credTip;
    if (unlimited) credTip = '企业版不限量（上游 limitNum=-1）';
    else if (s.credits_total > 0) {
      credTip = (s.enterprise ? '企业版剩余额度 ' : '剩余 ')
        + s.credits + ' / ' + (s.enterprise ? '分配 ' : '总额 ') + s.credits_total + '（' + pct + '%）';
    } else credTip = '积分（相对池内最高）';
    // 禁用号的 credits 是「当前可用量」= 0（见 pool.activeCredits），真实冻结快照在
    // credits_raw。行内仍显示 0（可用），但把快照放进 tooltip：否则运维看不到死号里
    // 还压着多少积分，误以为余额被清空了（移植上游 f5d08c0，不改口径）。
    if (s.disabled && s.credits_raw > 0) credTip += '\n已禁用：可用 0，冻结快照 ' + s.credits_raw;
    if (dayLimit > 0) {
      credTip += '\n今日已用 ' + daySpent + ' / ' + dayLimit +
        (dayCapped ? '（已满额，次日 0 点恢复）' : '');
    }
    const costs = (s.model_costs || []).filter(c => c.model);
    if (costs.length) {
      credTip += '\n实测单价（credits/1K）：\n' + costs.map(c =>
        '  ' + c.model + '：' + (c.cost_per_1k <= 0 ? '免费' : c.cost_per_1k)).join('\n');
    }
    const frozen = s.disabled || cool > 0;
    const tu = s.token_usage || {};
    const req = tu.request_count || 0;
    const totalTok = formatTokenCount(tu.total_tokens);
    const totalTokUnit = totalTok === '—' ? '' : '<em>tok</em>';
    const latency = formatLatency(tu.last_latency_ms);
    const rate = formatRate(tu.last_tokens_per_second);
    const usageTitle = '最近一次：' + req + ' 次 / ' + totalTok + ' / 延迟 ' + latency + ' / ' + rate;
    const picked = accSel.has(String(s.uid));
    return '<tr class="' + cls + (picked ? ' sel-on' : '') + '" title="uid: ' + esc(s.uid) + '">' +
      '<td class="mark" aria-hidden="true"><i></i></td>' +
      '<td class="sel"><input type="checkbox" data-acc-sel="' + esc(s.uid) + '"' +
        (picked ? ' checked' : '') + ' aria-label="选择 ' +
        esc(s.nickname || String(s.uid || '').slice(0, 8)) + '"></td>' +
      '<td class="who"><div class="nm">' + remarkName(s.uid, s.nickname ? esc(s.nickname) : '<span style="color:var(--ink-3)">未命名</span>') + (s.realm === 'global' ? ' <span class="realm-tag">国际版</span>' : '') + (s.enterprise ? ' <span class="realm-tag">企业版</span>' : '') + (s.api_key ? ' <span class="realm-tag">API Key</span>' : '') + '</div><div class="id">' + esc(short) + '</div>' +
        (s.remark ? '<div class="hint" style="font-size:11.5px;color:var(--accent);margin-top:2px">备注：' + esc(s.remark) + '</div>' : '') +
        '<button class="xs remark-btn" data-uid="' + esc(s.uid) + '" data-remark="' + esc(s.remark || '') + '" style="margin-top:3px">备注</button></td>' +
      // data-label：窄屏把行渲染成卡片时，靠它显示「状态 / 积分 / …」标签
      // （thead 在卡片模式里是隐藏的）。
      '<td data-label="状态">' + tag + note + rateLimits + renewNote + '</td>' +
      '<td class="cred" data-label="积分" title="' + esc(credTip) + '"><div class="n">' + cred + '</div><div class="bar"><i style="width:' + pct + '%"></i></div></td>' +
      '<td class="num" data-label="成功 / 失败">' + (s.success_count || 0) + ' <span style="color:var(--ink-3)">/</span> <span style="color:var(--bad)">' + (s.err_total || 0) + '</span></td>' +
      inFlightCell(s) +
      '<td class="num usage-cell" data-label="用量" title="' + esc(usageTitle) + '"><span class="usage-line" aria-label="' + esc(usageTitle) + '">' +
        '<span class="usage-item usage-count"><b>' + req + '</b><em>次</em></span>' +
        '<span class="usage-item usage-total"><b>' + totalTok + '</b>' + totalTokUnit + '</span>' +
        '<span class="usage-item usage-latency"><b>' + latency + '</b></span>' +
        '<span class="usage-item usage-rate"><b>' + rate + '</b></span>' +
      '</span></td>' +
      '<td class="num" data-label="最近成功" style="color:var(--ink-3)">' + ago(s.last_success) + '</td>' +
      // 八个动作按**固定槽位**输出，缺位留空 span —— CSS 用 grid 固定列宽逐行对齐。
      // 否则按钮个数随状态变化（解冻/暂停/恢复互斥、企业号没有签到/任务），
      // 不同行的按钮起点不一致，整列左右错位。
      '<td class="acts"><div class="acts-inner">' + [
        // 企业版无个人成长体系（签到 400「企业账号不支持该操作」/ 成长任务 403）：
        // 不渲染「签到」「任务」按钮，只留「额度」——点它走 /balance，企业额度由
        // upstream 的 get-enterprise-user-usage 口径填充。
        // 国际版签到活动 2026-12-16 起已开放：与 CN 同一条签到链，不再隐藏。
        ((s.enterprise || s.api_key) ? '' :
          '<button class="xs ghost" data-a="checkin" data-u="' + esc(s.uid) + '"' + (s.checkin_done ? ' title="今日已签到：重复签发不了积分，点击只是重查状态并刷新余额"' : '') + '>' + (s.checkin_done ? '已签' : '签到') + '</button>'),
        '<button class="xs ghost" data-a="balance" data-u="' + esc(s.uid) + '"' + (s.enterprise ? ' title="刷新企业版已分配额度（上游 get-enterprise-user-usage）"' : '') + '>' + (s.enterprise ? '额度' : '余额') + '</button>',
        // 国际版保留查询入口（上游任务是只读 schema）：按钮照常渲染，写操作在弹窗里
        // 按 capabilities 禁用。企业版/API Key 仍隐藏——它们连查询都没有个人体系。
        ((s.enterprise || s.api_key) ? '' :
          '<button class="xs ghost" data-a="tasks" data-u="' + esc(s.uid) + '">任务</button>'),
        // 探活只对冻结号有意义（只读探测上游是否已解封，不改池状态）。
        ((frozen && !s.paused) ? '<button class="xs ghost" data-a="probe_ban" data-u="' + esc(s.uid) + '" title="只读探测上游是否已解封：不 revive、不参与选号、不改任何状态">探活</button>' : ''),
        // 暂停优先于冷却（bug #16）：一个"已暂停 + 正好在冷却中"的号此前会显示
        // 「解冻」（走 revive，会连带清掉暂停状态和全部冷却），与按钮文案不符。
        (s.paused ? '<button class="xs primary" data-a="resume" data-u="' + esc(s.uid) + '">恢复选号</button>'
                  : (frozen ? '<button class="xs primary" data-a="revive" data-u="' + esc(s.uid) + '">解冻</button>'
                            : '<button class="xs ghost" data-a="pause" data-u="' + esc(s.uid) + '" title="' + (s.enterprise ? '退出选号，但照常保活 / 刷新额度' : '退出选号，但照常签到 / 活跃上报 / 保活 / 刷新余额') + '">暂停选号</button>')),
        (s.disabled ? '' : '<button class="xs ghost" data-a="disable" data-u="' + esc(s.uid) + '">禁用</button>'),
        // 账号类型：点一下在 自动 / 强制企业 / 强制个人 之间循环。落 auth 文件，
        // 重启与热重载都保持。用在「上游把个人号判成企业版」的情况（曾有整批误判）。
        ((s.api_key) ? '' :
          '<button class="xs ghost" data-a="ent_type" data-u="' + esc(s.uid) + '" data-o="' + esc(s.enterprise_override || '') + '" title="' + esc(entTypeTip(s)) + '">' + esc(entTypeLabel(s)) + '</button>'),
        '<button class="xs ghost" data-a="remark" data-u="' + esc(s.uid) + '" title="给这个账号起个本机备注（只存浏览器）">备注</button>',
        '<button class="xs ghost danger" data-a="remove" data-u="' + esc(s.uid) + '">移除</button>',
      ].map(html => html || '<span class="slot" aria-hidden="true"></span>').join('') +
      '</div></td></tr>';
  }).join('');
}

/* 鉴权状态筛选（issue #338）：取值就是服务端 Status.auth_state 的枚举，不在前端另立一套。 */
  // 国际版签到活动 2026-12-16 起已开放，与 CN 同一条签到链（不再按 realm 隐藏）。
  const ACC_STATES = [
  ['reauth', '待重登'], ['restricted', '上游封禁'], ['renew_dead', '续期失效'],
  ['session_dead', '疑似登录失效'], ['disabled', '其它禁用'], ['paused', '已暂停选号'],
  ['ok', '正常'],
];
/* 选中值按 #160 的下拉记忆落本机（wb2api.pref.v1 的 accState）：**首访仍是「全部状态」**
   （#338 的可见性不动，新浏览器照样先看到待重登/封禁号），但用户主动选过一次之后，
   刷新/重开保持该选择——运营常用「正常」视图，不必每次重选。空值 = 删键 = 全部。 */
let accStateFilter = prefGet('accState');
let lastVisibleAccounts = [];

// renderModelLocks 模型锁池：哪些模型不能用、锁了几个号、还要锁多久。
// 后端 model_locks 已按「整池不可用 → 没号可用 → 部分限流」排好序，这里只做展示。
function renderModelLocks(rows) {
  const tb = $('mlBody');
  if (!tb) return;
  const note = $('mlNote');
  if (!rows || !rows.length) {
    tb.innerHTML = '<tr><td colspan="8"><div class="empty">当前没有模型级限流 —— 所有模型均可选</div></td></tr>';
    if (note) note.textContent = '';
    return;
  }
  const STATE = { locked: ['bad', '整池不可用'], starved: ['warn', '没号可用'], partial: ['warn', '部分限流'] };
  const left = iso => {
    const ms = parseAPITime(iso);
    return ms ? dur(Math.max(0, Math.round((ms - Date.now()) / 1000))) : '—';
  };
  tb.innerHTML = rows.map(r => {
    // 「锁了但请求照样能过」是这张表最容易误读的地方：配了降级路由表时，该模型在
    // 本域不可用期间请求已被改道到等价模型继续服务。不标出来，会把「锁定」直接
    // 读成「服务中断」。
    const _alt = fallbackTargetFor(r.model, r.realm);
    const fbTag = _alt ? '<div class="note" title="该模型在本域不可用时，请求已自动改道到 ' +
      esc(_alt) + '">⤳ 已路由至 ' + esc(_alt) + '</div>' : '';
    // 兜底分支的 r.state 是服务端原值，必须 esc（审查 W4F1-018）：本函数其余字段
    // 全部转义过，只有这一处把状态串原样拼进 innerHTML，属防线缺口。
    const st = STATE[r.state] || ['mute', esc(r.state || '—')];
    const realm = r.realm === 'global' ? '国际版' : '国内版';
    return '<tr>' +
      '<td><b>' + esc(r.model) + '</b>' + fbTag + '</td>' +
      // 域就只是文字：同一列里「国内版」是纯文本、「国际版」套了蓝框，看起来像
      // 两种性质不同的东西。状态已有颜色（全池锁定红 / 部分限流绿），域不必再抢。
      '<td>' + realm + '</td>' +
      '<td><span class="tag ' + st[0] + '">' + st[1] + '</span></td>' +
      '<td class="num">' + (r.servable || 0) + ' / ' + (r.total || 0) + '</td>' +
      '<td class="num">' + (r.locked || 0) + '</td>' +
      '<td class="num">' + left(r.unlock_at || r.fully_unlock_at) + '</td>' +
      '<td class="num">' + left(r.fully_unlock_at) + '</td>' +
      '<td>' + (r.reason ? '<div class="note">' + esc(r.reason) + '</div>' : '—') + '</td>' +
      '</tr>';
  }).join('');
  if (note) {
    const bad = rows.filter(r => r.state === 'locked' || r.state === 'starved').length;
    note.textContent = bad ? bad + ' 个模型整池不可用' : rows.length + ' 个模型部分限流';
  }
}

// overviewSig 上一次渲染用的账号+锁池快照（JSON 文本）。轮询每 5 秒一次，内容没变时
// 跳过表格重渲染：重建 innerHTML 会丢掉行内焦点与悬停，几十个号就是每 5 秒抖一次。
let overviewSig = '';

async function loadOverview(quiet) {
  try {
    const d = await api('overview');
    overviewData = d;
    $('sTotal').textContent = d.total;
    $('sHealthy').textContent = d.healthy;
    $('sCooling').textContent = d.cooling;
    $('sDisabled').textContent = d.disabled;
    // 暂停选号单列（issue #125）：它只关选号、照常签到保活，与禁用是两种状态。
    if ($('sPaused')) $('sPaused').textContent = d.paused == null ? '-' : d.paused;
    // 企业版不限量在池内的等价表示是 credits=1<<40、credits_total=-1（Go 侧
    // enterpriseUnlimitedRemain/Total），直接相加会把"剩余"撑成天文数字、把"总额"
    // 减掉账号个数（bug #9）。这两类账号不计入汇总。
    const isUnlimited = s => Number(s.credits_total) === -1 || Number(s.credits) >= 1e12;
    const remSum = (d.accounts || []).filter(s => !isUnlimited(s))
      .reduce((a, s) => a + (Number(s.credits) || 0), 0);
  const totSum = (d.accounts || []).filter(s => !isUnlimited(s))
    .reduce((a, s) => a + (Number(s.credits_total) > 0 ? Number(s.credits_total) : 0), 0);
  $('sCredits').textContent = totSum > 0 ? remSum + ' / ' + totSum : remSum;
    $('sSticky').textContent = d.sticky_sessions;
    // 今日救援次数（issue #273）：按类型拼在悬停提示里，卡片上只放合计。
    if ($('sRescue')) {
      const rs = d.rescue_today || {};
      const total = Object.values(rs).reduce((a, n) => a + n, 0);
      $('sRescue').textContent = total;
      const parts = Object.keys(rs).sort().map(k => k + ' ' + rs[k]);
      $('sRescue').title = parts.length ? parts.join(' / ') : 'narration / toolonly / starved';
    }
    $('navSub').textContent = 'v' + d.version;
    $('navVer').textContent = 'v' + d.version;
    $('navRedis').textContent = d.redis_mode === 'upstash' ? 'Redis 镜像' : '本地内存';
    $('navState').textContent = d.healthy > 0 ? '服务正常' : (d.total ? '无可用账号' : '待添加账号');
    if (typeof navSigTitle === 'function') navSigTitle();
    adminKeySet = d.admin_key_set;
    syncAdminKeyBar(d.admin_key_set);
    renderSecBars(d);
    const p = $('navPulse');
    p.className = 'pulse' + (d.healthy > 0 ? '' : (d.total ? ' warn' : ' bad'));
    $('accNote').textContent = d.in_flight_full ? d.in_flight_full + ' 个账号在途占满' : '';
    const up = Math.floor(d.uptime_sec);
    $('subMeta').textContent = '运行 ' + (up >= 86400 ? Math.floor(up / 86400) + ' 天 ' : '') + Math.floor(up % 86400 / 3600) + ' 时 ' + Math.floor(up % 3600 / 60) + ' 分';
    // 只在载荷真变了才重建两张表（见 overviewSig 注释）；统计卡与到期提醒照常刷新。
    const sig = JSON.stringify([d.accounts || [], d.model_locks || []]);
    if (sig !== overviewSig) {
      overviewSig = sig;
      renderAccounts(d.accounts || []);
      renderModelLocks(d.model_locks);
    }
    // 到期卡片跟随首页统计同步刷新（用同一份响应里的到期快照，不额外发请求）。
    // 已有逐包明细缓存时不再覆盖——明细信息量更大，别把它降级成快照。
    if ($('expBox') && !lastPackages) renderExpirySnapshot(d);
  } catch (e) {
    // 轮询（quiet）时也留痕：渲染异常被静默吞掉的表现就是「统计正常、表格空白、
    // 控制台干净」—— 只能靠反推，排查代价极高（上游 issue #241 的实际经历）。
    console.error('[panel] 首页刷新失败', e);
    if (!quiet) toast(e.message, 'err');
  }
  // 必须返回响应体（报告 #1）：调用方 `const ov = await loadOverview(true)` 拿返回值
  // 判断 balance_refreshing —— 此前没有 return，恒为 undefined，于是每点一次刷新都
  // 白等满 20×1.5s 并必定误报「仍在后台」。
  return overviewData;
}

$('accBody').addEventListener('click', async ev => {
  // 勾选只翻转集合，不发请求；重画一遍让行高亮、表头全选态与选择条都跟着集合走。
  const box = ev.target.closest('input[data-acc-sel]');
  if (box) {
    if (box.checked) accSel.add(box.dataset.accSel); else accSel.delete(box.dataset.accSel);
    renderAccounts(lastAccountsList);
    return;
  }
  const b = ev.target.closest('button[data-a]');
  if (!b) return;
  const u = b.dataset.u, a = b.dataset.a;
  if (a === 'remove' && !confirm('移除账号将删除池状态与 auths/ 下的凭证文件，且不可恢复。确认移除？')) return;
  if (a === 'disable' && !confirm('禁用后该账号不再参与选号（保号任务默认也跳过），需手动解冻才能恢复。若只是想临时让位、仍要保号，请改用「暂停选号」。确认禁用？')) return;
  // 行内「备注」只开本机编辑器，不打后端接口：提前返回，跳过后面的 disable 与 confirm。
  if (a === 'remark') { openRemarks(u); return; }
  b.disabled = true;
  try {
    if (a === 'checkin') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/checkin', { method: 'POST' });
      // 四态文案交给纯函数（checkinResultNote）：跳过 / 今日早已签 / 处理中 / 真签到 / 失败。
      // 此前一律拼成「签到完成（<上游错误原文>）」，把幂等拒绝说成了签到成功。
      const note = checkinResultNote(r);
      toast(note.message, note.severity || 'ok');
    } else if (a === 'balance') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/balance', { method: 'POST' });
      toast('余额已更新：' + r.credits + (r.credits_total > 0 ? ' / ' + r.credits_total : ''), 'ok');
    } else if (a === 'probe_ban') {
      // 只读探测：后端不改任何池状态，所以这里**不刷新** overview（没有变化）。
      // 结论用 toast 说清处置动作，而不是只报一句「仍被封」——运维要知道下一步做什么。
      const r = await api('accounts/' + encodeURIComponent(u) + '/probe_ban', { method: 'POST' });
      const map = {
        lifted: ['已解封，可以点「解冻」恢复使用', 'ok'],
        still_banned: ['仍被封禁，继续等待（勿反复 revive，可能加重风控）', 'warn'],
        blocked: ['会话仍有效，但被上游风控拦截（可能仍是封禁）—— 继续观察', 'warn'],
        session_dead: ['不是封禁问题 —— 登录态失效，需重新登录', 'warn'],
        inconclusive: ['探测无明确结论（网络/限流等），稍后再试', 'warn'],
        unknown: ['无法探测：上游客户端未配置', 'err'],
      };
      const m = map[r.verdict] || [r.verdict + (r.detail ? '：' + r.detail : ''), 'warn'];
      toast(m[0], m[1]);
      return; // 探测不改变状态，跳过下面的 loadOverview
    } else if (a === 'revive') {
      await api('accounts/' + encodeURIComponent(u) + '/revive', { method: 'POST' });
      toast('已解冻', 'ok');
    } else if (a === 'disable') {
      await api('accounts/' + encodeURIComponent(u) + '/disable', { method: 'POST' });
      toast('已禁用', 'ok');
    } else if (a === 'pause') {
      await api('accounts/' + encodeURIComponent(u) + '/pause', { method: 'POST' });
      toast('已暂停选号（签到 / 保活照常）', 'ok');
    } else if (a === 'resume') {
      await api('accounts/' + encodeURIComponent(u) + '/resume', { method: 'POST' });
      toast('已恢复选号', 'ok');
    } else if (a === 'ent_type') {
      // 循环："" → enterprise → personal → ""
      const cur = b.dataset.o || '';
      const next = cur === '' ? 'enterprise' : (cur === 'enterprise' ? 'personal' : '');
      const r = await api('accounts/' + encodeURIComponent(u) + '/enterprise', {
        method: 'POST', body: JSON.stringify({ override: next }),
      });
      const name = next === '' ? '自动判定' : (next === 'enterprise' ? '强制企业版' : '强制个人版');
      toast('账号类型：' + name + (r.changed ? '' : '（判定结果未变）'), 'ok');
    } else if (a === 'tasks') {
      openTasks(u);
    } else if (a === 'remove') {
      // 后端删凭证文件失败时直接 500 并**不**移除账号（bug #15），
      // 所以这里不再有 file_error 分支（原分支恒为 undefined，是死代码）。
      await api('accounts/' + encodeURIComponent(u) + '/remove', { method: 'POST' });
      toast('已移除', 'ok');
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { b.disabled = false; loadOverview(true); }
});

/* 全池批量动作统一入口（审查 W4F1-014）：这四个按钮此前既无 disabled 也无二次
   确认，onclick 直接 POST —— 连点 3 次 = 对全池发起 3 轮签到/巡检，上游按账号
   计数，直接触发限流甚至封号（对比行内按钮的 b.disabled = true，此处是遗漏）。
   现在：点击即 disable（finally 恢复），并先确认把「影响多少个账号」讲清楚。 */
function bindPoolAction(id, path, label, okMsg) {
  const b = $(id);
  if (!b) return;
  b.onclick = async () => {
    const n = lastAccountsList.length;
    if (!confirm('将对全池 ' + (n ? n + ' 个' : '全部') + '账号执行「' + label +
      '」，上游按账号计入风控且无法撤回。确认继续？')) return;
    b.disabled = true;
    try {
      await api(path, { method: 'POST' });
      toast(okMsg, 'ok');
    } catch (e) { toast(e.message, 'err'); }
    finally { b.disabled = false; }
  };
}
bindPoolAction('btnCheckinAll', 'checkin_all', '全部签到', '全部签到已开始，结果见日志');
bindPoolAction('btnKeepaliveAll', 'keepalive_all', '全部保活', '全部保活已开始，结果见日志');
// toggleTokenUnit 切换用量单位（英文 k/m/b ⇄ 中文 万/亿/万亿/亿亿）。
function toggleTokenUnit() {
  tokenUnitStyle = tokenUnitStyle === 'zh' ? 'english' : 'zh';
  try { localStorage.setItem('wb2api.tokenUnit', tokenUnitStyle); } catch (_) {}
  const btn = $('btnTokenUnit');
  if (btn) btn.textContent = '单位：' + (tokenUnitStyle === 'zh' ? '中文' : '英文');
  if (typeof lastAccountsList !== 'undefined' && lastAccountsList.length) renderAccounts(lastAccountsList);
  if (typeof usageData !== 'undefined' && usageData && usageData.totals) {
    try { renderUsage(usageData); } catch (_) {}
  }
  toast('用量单位已切换为' + (tokenUnitStyle === 'zh' ? '中文数量级（万/亿/万亿）' : '英文缩写（k/m/b）'), 'ok');
}
const btnTokenUnit = $('btnTokenUnit');
if (btnTokenUnit) {
  btnTokenUnit.textContent = '单位：' + (tokenUnitStyle === 'zh' ? '中文' : '英文');
  btnTokenUnit.addEventListener('click', toggleTokenUnit);
}
const usStatsEl = $('usStats');
if (usStatsEl && typeof usStatsEl.addEventListener === 'function') {
  usStatsEl.addEventListener('click', ev => {
    const card = ev.target && ev.target.closest ? ev.target.closest('[data-kpi-act]') : null;
    if (card && card.dataset.kpiAct === 'tokenUnit') toggleTokenUnit();
  });
}
bindPoolAction('btnTravelAll', 'travel_all', '旅行巡检', '旅行巡检已开始（含领养链路），结果见日志');
bindPoolAction('btnActivityAll', 'activity_all', '活跃上报', '活跃上报已开始，结果见日志');

/* ── 模型 ─────────────────────────────────────────────────────────── */
/* 实测上限标注：scripts/probe_max_tokens.py --panel-out 写入探测结果，
   /panel/api/model_probes 只读透传。探测键带域前缀（cn:glm-5.2），模型表
   显示裸名，按「精确命中或 :后缀」关联。无数据时本列退回上游声称值。 */
function fmtK(n) { n = Number(n || 0); return n >= 1000 ? Math.round(n / 1000) + 'K' : String(n); }
function probeDays(ts) {
  if (!ts) return null;
  const t = new Date(String(ts).replace(' ', 'T'));
  const d = (Date.now() - t.getTime()) / 86400000;
  return isNaN(d) ? null : Math.floor(d);
}
function outCell(m, pr) {
  if (!pr) return '<td class="num">' + (m.max_output_tokens ? fmtK(m.max_output_tokens) : '—') + '</td>';
  const tip = '声称 ' + (pr.claimed ? fmtK(pr.claimed) : '?') + ' · 实测 ' + (pr.measured ? fmtK(pr.measured) : '?') +
    (pr.note ? ' · ' + pr.note : '') + (pr.tested_at ? ' · 探测于 ' + pr.tested_at : '');
  const days = probeDays(pr.tested_at);
  const stale = days !== null && days > 30 ? ' · ' + days + ' 天前' : '';
  if (pr.verdict === 'clamped' && pr.measured) {
    if (pr.claimed && pr.measured < pr.claimed) {
      const x = pr.claimed / pr.measured;
      const xs = (x >= 10 ? Math.round(x) : Math.round(x * 10) / 10) + '×';
      return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--warn);font-weight:600">' +
        fmtK(pr.measured) + ' ⚠</span><div class="note">钳制 ' + xs + stale + '</div></td>';
    }
    return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--ok)">' + fmtK(pr.measured) +
      (pr.claimed && pr.measured > pr.claimed ? ' ↑' : ' ✓') + '</span></td>';
  }
  if (pr.verdict === 'at_least' && pr.measured)
    return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--ink-3)">≥' + fmtK(pr.measured) + '</span></td>';
  return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--ink-3)">?</span><div class="note">未测出' + stale + '</div></td>';
}

/* rateCell 倍率列：牌价 vs 生效价。上游 credits 是牌价（转正后基准倍率），
   modelPromotions 给当前生效折扣（限时免费 factor=0 / 夜间五折 0.5 等）——
   WorkBuddy 客户端显示的正是生效价。有折扣：生效价大字 + 标签 + 划线牌价，
   悬停带时段说明；无 factor 只有标签（错峰类）：牌价 + 标签。 */
function rateCell(m) {
  const tip = m.promo_note ? ' title="' + esc(m.promo_note) + '"' : '';
  if (m.promo_factor != null && m.promo_credits) {
    const base = m.credits ? ' <s style="color:var(--ink-3);font-size:11.5px">' + esc(m.credits) + '</s>' : '';
    const label = m.promo_label ? ' <span class="tag ok">' + esc(m.promo_label) + '</span>' : '';
    return '<span' + tip + ' style="cursor:help"><b>' + esc(m.promo_credits) + '</b>' + label + base + '</span>';
  }
  if (m.promo_label) {
    return '<span' + tip + ' style="cursor:help">' + (m.credits ? esc(m.credits) : '—') +
      ' <span class="tag warn">' + esc(m.promo_label) + '</span></span>';
  }
  return m.credits ? esc(m.credits) : '—';
}

// mdLoaded 上次 loadModels 是否成功（失败保持 false，切回来会重试）
let mdLoaded = false;

async function loadModels() {
  // 请求序号（审查 W4F1-016）：btnModels（刷新）、go('models')、mdTier change 都能
  // 并发触发本函数。此前没有序号，先发后到的旧目录会覆盖新目录，还会把 mdLoaded
  // 按旧响应置真/置假（表现为「切回模型页却看到旧列表」「勾了显示全部又被刷回」）。
  const seq = ++modelsSeq;
  const tb = $('mdBody');
  tb.innerHTML = '<tr><td colspan="9"><div class="empty">正在向上游查询…</div></td></tr>';
  try {
    // 探测数据是可选增强：拉取失败不影响模型列表本身
      const showTier = !!($('mdTier') && $('mdTier').checked);
      const [d, pr] = await Promise.all([
        api('models' + (showTier ? '?all=1' : '')),
        api('model_probes').catch(() => ({}))]);
    if (seq !== modelsSeq) return;   // 旧目录：直接丢弃，不写 mdAll / mdLoaded / DOM
    mdAll = d.models || [];
    mdProbes = pr.probes || {};
    if (!mdAll.length) {
      mdLoaded = true; // 上游确实没返回：算加载成功，不必反复重试
      // 别写死「上游未返回模型」（bug P2-3）：后端在「所有模型都被账号等级闸门
      // 11158 隐藏」时返回 200 + models:[] + hidden_tier + note，正是为了避免
      // 把「你这批号等级不够」误报成「上游没给目录」。有 note 就用 note。
      const msg = d.note || '上游未返回模型';
      tb.innerHTML = '<tr><td colspan="9"><div class="empty">' + esc(msg) + '</div></td></tr>';
      $('mdCount').textContent = '';
      $('mdNote').textContent = d.hidden_tier
        ? ('已按账号等级隐藏 ' + d.hidden_tier + ' 个模型')
        : msg;
      return;
    }
    // 探测键带域前缀（cn:glm-5.2），模型表显示裸名，按「精确命中或 :后缀」关联。
    const probeKeys = Object.keys(mdProbes);
    mdProbeOf = id => mdProbes[id] || mdProbes[probeKeys.find(k => k.endsWith(':' + id))];
    const hit = mdAll.filter(m => mdProbeOf(m.id)).length;
    $('mdNote').textContent = mdAll.length + ' 个模型 · 已刷新降级缓存' + (hit ? ' · ' + hit + ' 个有实测上限' : '') + ((d.hidden_tier && !showTier) ? ' · 已按账号等级隐藏 ' + d.hidden_tier + ' 个（勾选左侧开关可显示）' : (showTier && mdAll.some(m => m.tier_denied) ? ' · 其中 ' + mdAll.filter(m => m.tier_denied).length + ' 个标记为等级不支持' : ''));
    mdLoaded = true;
    renderModels();
  } catch (e) {
    if (seq !== modelsSeq) return;   // 旧请求的失败不该把最新一次的成功结果打回错误态
    mdLoaded = false;
    mdAll = [];
    tb.innerHTML = '<tr><td colspan="9"><div class="empty">' + esc(e.message) + '</div></td></tr>';
    $('mdCount').textContent = '';
  }
}

/* ── 模型筛选（按条件查询）───────────────────────────────────────────
   模型目录一次拉全（几十条），筛选与排序全部在前端完成：改条件零延迟，且不会
   因为调一次筛选就打一次上游——/panel/api/models 是直连上游的实时查询，很贵。
   条件之间是 AND；每个条件为空即不参与判定。 */
// mdRateValue 当前生效的积分倍率数值：优先促销价（限时免费 = 0），无倍率记为
// Infinity 排到最后（排序时"没有价格"不该冒充最便宜）。
function mdRateValue(m) {
  const raw = (m.promo_credits != null && m.promo_credits !== '') ? m.promo_credits : m.credits;
  const n = parseFloat(String(raw == null ? '' : raw).replace(/[^\d.]/g, ''));
  return Number.isFinite(n) ? n : Infinity;
}

// mdSearchText 参与关键字搜索的字段（ID / 展示名 / 厂商 / 描述 / 标签）。
function mdSearchText(m) {
  return [m.id, m.name, m.vendor, m.description, (m.tags || []).join(' ')]
    .filter(Boolean).join(' ').toLowerCase();
}

// mdMatch 单个模型是否满足全部筛选条件。
function mdMatch(m, f) {
  f = f || mdFilter;
  if (f.q) {
    const text = mdSearchText(m);
    // 空格分词后逐个匹配：多关键词是 AND，便于"cn 视觉"这类组合查询。
    for (const kw of f.q.toLowerCase().split(/\s+/).filter(Boolean)) {
      if (!text.includes(kw)) return false;
    }
  }
  if (f.realm && !String(m.id || '').startsWith(f.realm + ':')) return false;
  if (f.cap === 'tool' && !m.supports_tool_call) return false;
  if (f.cap === 'vision' && !m.supports_images) return false;
  if (f.cap === 'reasoning' && !m.supports_reasoning) return false;
  if (f.cap === 'default' && !m.is_default) return false;
  if (f.effort === 'off') {
    if (!m.can_disable_thinking) return false;
  } else if (f.effort && !(m.supported_efforts || []).includes(f.effort)) {
    return false;
  }
  const factor = m.promo_factor == null ? null : Number(m.promo_factor);
  if (f.promo === 'promo' && factor == null && !m.promo_label) return false;
  if (f.promo === 'free' && !(factor === 0)) return false;
  if (f.promo === 'discount' && !(factor != null && factor > 0)) return false;
  return true;
}

// mdSortList 按当前排序条件返回新数组（不改动入参，保持上游原始顺序可回溯）。
function mdSortList(list, f) {
  f = f || mdFilter;
  const out = list.slice();
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  if (f.sort === 'rate') out.sort((a, b) => mdRateValue(a) - mdRateValue(b));
  else if (f.sort === 'context') out.sort((a, b) => num(b.context_length) - num(a.context_length));
  else if (f.sort === 'output') out.sort((a, b) => num(b.max_output_tokens) - num(a.max_output_tokens));
  else if (f.sort === 'name') out.sort((a, b) => String(a.id || '').localeCompare(String(b.id || '')));
  return out;
}

// 1017 版 DeepSeek 4.1 Flash 的标识：官方直连的 id 是 deepseek-flash，
// WorkBuddy 目录里是带 realm 前缀的 v4.1-flash（含 -sg 新加坡线）。
const MD_1017_KEYS = ['deepseek-flash', 'deepseek-v4.1-flash', 'deepseek-v4.1-flash-sg'];

// mdModelKey 归一化模型标识：去 realm 前缀（cn: / global:）、转小写、空格下划线统一成连字符。
// 不归一化的话 "CN:Deepseek-V4.1-Flash" / "Deepseek-V4.1-Flash-SG" 这类名字一个都对不上。
function mdModelKey(v) {
  return String(v == null ? '' : v).trim().toLowerCase()
    .replace(/^(?:cn|global)\s*:\s*/, '').replace(/[\s_]+/g, '-');
}

// is1017Model 判断是否 1017 版 DeepSeek 4.1 Flash。
// id 或 name 任一命中即可：上游目录这两个字段并不总一致（id 带 realm 前缀、name 带厂商前缀）。
// 注意 deepseek-v4-flash（v4，不是 v4.1）不在名单里，不能顺带标成 1017。
function is1017Model(m) {
  if (!m) return false;
  const id = mdModelKey(m.id), name = mdModelKey(m.name);
  return MD_1017_KEYS.indexOf(id) >= 0 || MD_1017_KEYS.indexOf(name) >= 0;
}

// mdRowHtml 单个模型行（纯渲染，便于独立测试）。
// 上游模型繁忙度（/v2/chat/busy）文案：只标需要避让的三档，idle/normal 不打扰。
const BUSY_WORDS = { busy: '繁忙', congested: '拥堵', unavailable: '不可用' };

function mdRowHtml(m, pr) {
  const eff = (m.supported_efforts || []).slice();
  if (m.can_disable_thinking && eff.length && !eff.includes('off')) eff.push('off（可关）');
  const effs = eff.length ? eff.map(e => '<span class="tag warn">' + esc(e) + '</span>').join(' ')
    : '<span style="color:var(--ink-3);font-size:12.5px">' + (m.supports_reasoning ? '固定档 · 默认 ' + esc(m.default_effort || '?') : '不支持思考') + '</span>';
  // 能力徽标：版本（1017）/ 默认模型 / 工具调用 / 视觉 / 纯推理（上游目录全字段透出，缺失不显示）
  const caps = [];
  if (is1017Model(m)) caps.push('<span class="tag info">1017</span>');
  if (m.tier) caps.push('<span class="tag warn" title="上游付费层级（' + esc(m.tier) + '）：切换模型前留意，免费账号可能调不通或排队靠后">' + esc(m.tier) + '</span>');
  if (m.is_default) caps.push('<span class="tag ok">默认</span>');
  if (m.supports_tool_call) caps.push('<span class="tag warn">工具</span>');
  if (m.supports_images) caps.push('<span class="tag warn">视觉</span>');
  if (m.supports_reasoning && !m.can_disable_thinking) caps.push('<span class="tag warn">思考常开</span>');
  if (BUSY_WORDS[m.busy]) {
    const bad = m.busy === 'congested' || m.busy === 'unavailable';
    caps.push('<span class="tag ' + (bad ? 'bad' : 'warn') + '" title="上游繁忙度 ' + esc(m.busy) + '（/v2/chat/busy 实时；服务端偶发无数据，同一批重查可能变）">' + BUSY_WORDS[m.busy] + '</span>');
  }
  const capHtml = caps.length ? '<div class="id" style="margin-top:2px">' + caps.join(' ') + '</div>' : '';
  const tip = m.description ? ' title="' + esc(m.description) + '"' : '';
  // 网关档位：选项原样取该模型「支持的思考档位」（可关思考的模型再补 off），不合成
  // "最高档（x）"之类的文案；默认选中支持的最高档（= 缺省 default_effort=max 的语义）。
  // 上游固定档模型（没有 supported_efforts）也给单选项，表示网关只会跟随该档；
  // 出图模型与完全没有档位声明的模型渲染 —。
  const EFFORT_RANK = { off: 0, minimal: 1, low: 2, medium: 3, high: 4, xhigh: 5, max: 6 };
  const gwOpts = [];
  for (const e of (m.supported_efforts || [])) {
    const v = String(e).trim().toLowerCase();
    if (v && !gwOpts.includes(v)) gwOpts.push(v);
  }
  const fixedTier = !gwOpts.length && m.supports_reasoning && m.default_effort
    ? String(m.default_effort).trim().toLowerCase() : '';
  if (fixedTier) gwOpts.push(fixedTier);
  if (m.can_disable_thinking && gwOpts.length && !gwOpts.includes('off')) gwOpts.push('off');
  const gwTop = gwOpts.filter(t => t !== 'off')
    .sort((a, b) => (EFFORT_RANK[b] || 0) - (EFFORT_RANK[a] || 0))[0] || '';
  const gwPicked = gwOpts.includes(m.gateway_effort) ? m.gateway_effort : gwTop;
  let gw;
  if (m.image_generation || !gwOpts.length) {
    gw = '<td class="gw"><span style="color:var(--ink-3)">—</span></td>';
  } else {
    const gwFixed = !!fixedTier && !m.can_disable_thinking;
    const gwDisabled = m.gateway_policy_enabled === false || gwFixed;
    const gwTitle = m.gateway_policy_enabled === false
      ? ' title="思考档位策略已关闭，网关不会注入档位；到「配置 → 思考档位」打开"'
      : (gwFixed ? ' title="上游固定档，网关只需跟随，不可调"' : '');
    gw = '<td class="gw"><select data-effort-id="' + esc(m.id) + '"' +
      (gwDisabled ? ' disabled' : '') + gwTitle + '>' +
      gwOpts.map(t => '<option value="' + esc(t) + '"' + (t === gwPicked ? ' selected' : '') + '>' + esc(t) + '</option>').join('') +
      '</select></td>';
  }
  // 下游可见：关掉 = 进 models.hidden（/v1/models 不列、点名调用直接拒绝），保存即热生效。
  const vis = '<td class="vis"><label title="' + (m.hidden
      ? '当前不对下游暴露：客户端列表里看不到且点名调用会被拒绝；打开即恢复'
      : '当前对下游暴露：关闭后 /v1/models 不再列出该模型，点名调用直接拒绝') + '">' +
    '<input type="checkbox" data-model-id="' + esc(m.id) + '"' + (m.hidden ? '' : ' checked') + '>可见</label>' +
    // 单模型测试（issue #334）：钉在一个指定账号上发一条最小对话。
    '<div style="margin-top:4px">' + (mdTestResults[m.id] || '') +
    '<button class="xs ghost" type="button" data-test-id="' + esc(m.id) +
    '" title="用指定账号发一条最小对话：只看这一次能不能通，不动选号/冷却/权重">测</button></div></td>';
  return '<tr' + (m.hidden ? ' class="md-off"' : '') + '><td class="mark" aria-hidden="true"><i></i></td><td class="who"' + tip + '><div class="nm">' + esc(m.id) + '</div><div class="id">' + esc(m.name || '') + '</div>' + capHtml + '</td>' +
    '<td class="num">' + rateCell(m) + '</td>' +
    '<td>' + (m.default_effort ? '<span class="tag ok">' + esc(m.default_effort) + '</span>' : '<span style="color:var(--ink-3)">—</span>') + '</td>' +
    '<td class="efs" style="white-space:normal">' + effs + '</td>' + gw + vis +
    '<td class="num">' + (m.context_length ? Math.round(m.context_length / 1000) + 'K' : '—') + '</td>' +
    outCell(m, pr) + '</tr>';
}

// mdTestResults 单模型测试的最近结果（模型 id → 一小段 HTML）。放在渲染数据里而不是
// 直接改 DOM：表格每轮刷新都会重建行，直接写 DOM 的结果会被冲掉。
let mdTestResults = {};

function renderModels() {
  const tb = $('mdBody');
  const list = mdSortList(mdAll.filter(m => mdMatch(m)));
  if (!list.length) {
    tb.innerHTML = '<tr><td colspan="9"><div class="empty">没有符合当前筛选条件的模型</div></td></tr>';
  } else {
    tb.innerHTML = list.map(m => mdRowHtml(m, mdProbeOf(m.id))).join('');
  }
  const filtered = list.length !== mdAll.length;
  $('mdCount').textContent = !mdAll.length ? ''
    : filtered ? '命中 ' + list.length + ' / ' + mdAll.length + ' 个模型'
    : mdAll.length + ' 个模型';
  // 只切换修饰类（审查 W4F1-023）：整串覆盖 className 会抹掉 HTML 上原有的其它类，
  // 以后往 #mdCount 加任何样式类都会被这一行清掉。
  $('mdCount').classList.toggle('src-off', filtered);
}

// 行内「测」（issue #334）：点一下出「账号下拉 + 发」，选中的账号发一条最小对话。
// 服务端是旁路观测 —— 不动选号、冷却、权重，所以这次失败不会影响真实流量。
$('mdBody').addEventListener('click', async ev => {
  const btn = ev.target.closest('button[data-test-id]');
  if (!btn) return;
  const id = btn.dataset.testId;
  const cell = btn.closest('td.vis');
  if (!cell || cell.querySelector('[data-test-pick]')) return;
  let list = lastAccountsList || [];
  if (!list.length) {
    try { const o = await api('overview'); list = Array.isArray(o.accounts) ? o.accounts : []; }
    catch (e) { toast('读取账号列表失败：' + e.message, 'err'); return; }
    if (!list.length) { toast('号池为空，没有可测的账号', 'err'); return; }
  }
  const opts = list.map(s => '<option value="' + esc(s.uid) + '">' +
    esc(s.nickname || String(s.uid).slice(0, 8)) +
    '（' + (s.realm === 'global' ? '国际版' : '国内版') + (s.disabled ? '·停用' : '') + '）</option>').join('');
  const box = document.createElement('div');
  box.setAttribute('data-test-pick', '1');
  box.style.marginTop = '4px';
  box.innerHTML = '<select style="max-width:150px">' + opts + '</select> ' +
    '<button class="xs primary" type="button" data-go="1">发</button> ' +
    '<button class="xs ghost" type="button" data-cancel="1">取消</button>';
  cell.insertBefore(box, btn);
  const sel = box.querySelector('select');
  box.querySelector('[data-cancel]').addEventListener('click', () => box.remove());
  const go = box.querySelector('[data-go]');
  go.addEventListener('click', async () => {
    const who = sel.selectedOptions[0] ? sel.selectedOptions[0].textContent : sel.value;
    go.disabled = true; go.textContent = '测试中…';
    let r;
    try {
      r = await api('models/test', { method: 'POST', body: JSON.stringify({ uid: sel.value, model: id }) });
    } catch (e) {
      box.remove();
      mdTestResults[id] = '<span class="id" style="color:var(--err)">✗ ' + esc(e.message || String(e)) + '</span>';
      renderModels();
      return;
    }
    box.remove();
    // 结论直接用服务端给的三态：通了 / 额度满（给了重置时刻）/ 其它错误带原始回执。
    const head = r.ok ? '✓ ' : (r.limited ? '⏳ 额度满 ' : '✗ ');
    const bits = [(r.elapsed_ms / 1000).toFixed(1) + 's'];
    if (r.reset_at) bits.push('重置 ' + fmtLocalDateTime(r.reset_at));
    if (!r.ok && r.detail) bits.push(String(r.detail).slice(0, 60));
    // 点了国际站的模型却选了国内站的号：上游必然 11102/11158，先点名，别让人以为是号坏了。
    if (r.realm_mismatch) bits.push('号在' + (r.account_realm === 'global' ? '国际站' : '国内站'));
    mdTestResults[id] = '<div class="id" style="color:' + (r.ok ? 'var(--ok)' : 'var(--err)') + '">' +
      esc(head + bits.join(' · ')) + '</div><div class="id" style="color:var(--ink-3)">' + esc(who) + '</div>';
    renderModels();
    toast(r.ok ? '可用：' + id : '不可用：' + id + (r.detail ? '（' + r.detail + '）' : ''), r.ok ? 'ok' : 'err');
  });
});

function resetModelFilter() {
  // 清掉待触发的防抖定时器（bug B14）：输入关键字后 120ms 内点「重置」，
  // 定时器到点会把上一次输入的值写回 mdFilter.q，列表「重置了又自己过滤回去」。
  clearTimeout(mdQTimer);
  mdQTimer = null;
  mdFilter = { q: '', realm: '', cap: '', effort: '', promo: '', sort: 'default' };
  $('mdQ').value = ''; $('mdRealm').value = ''; $('mdCap').value = '';
  $('mdEffort').value = ''; $('mdPromo').value = ''; $('mdSort').value = 'default';
  renderModels();
}

// 筛选控件：输入框防抖 120ms（长列表逐字符重排不必每键一次），下拉即时。
let mdQTimer = null;
// 余额趋势页的刷新与时间窗（review #7）：此前两者都没有事件绑定 —— 点「刷新」
// 无反应，切窗口后图表不变，只有切到别的页再切回来才按新值加载。
if ($('btnBalHist')) $('btnBalHist').onclick = () => loadBalance();
if ($('bhWindow')) $('bhWindow').onchange = () => loadBalance();

$('mdQ').oninput = () => {
  clearTimeout(mdQTimer);
  mdQTimer = setTimeout(() => { mdFilter.q = $('mdQ').value.trim(); renderModels(); }, 120);
};
// loadModels 没有形参，也不存在客户端缓存（面板 models 端点每次直连上游）——
// 原来传的 `true` 被静默忽略（bug #16）。删掉实参，别让人以为有 force 语义。
$('mdTier').onchange = () => loadModels();
for (const [id, key] of [['mdRealm', 'realm'], ['mdCap', 'cap'], ['mdEffort', 'effort'], ['mdPromo', 'promo'], ['mdSort', 'sort']]) {
  const el = $(id);
  if (!el) continue;
  el.onchange = () => { mdFilter[key] = el.value; renderModels(); };
}
$('mdReset').onclick = resetModelFilter;
$('btnModels').onclick = loadModels;

/* ── 日志（频道：全部/任务/对话/系统） ─────────────────────────────── */
let logCh = 'all';
$('logChips').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-ch]');
  if (!b) return;
  logCh = b.dataset.ch;
  document.querySelectorAll('#logChips .chip').forEach(c => c.classList.toggle('on', c === b));
  loadLogs();
});
// ── 面板偏好记忆（issue #160）──
// 只记「展示类」偏好：写不进去就当没设过，偏好丢了不影响任何功能。
// 模型 / 来源下拉不记 —— 它们每次按当前归档重建选项，记住容易指向已不存在的事件。
const LS_PREF = 'wb2api.pref.v1';
function prefGet(k) {
  try { return (JSON.parse(localStorage.getItem(LS_PREF)) || {})[k] || ''; } catch (e) { return ''; }
}
function prefSet(k, v) {
  try {
    const m = JSON.parse(localStorage.getItem(LS_PREF)) || {};
    if (v) m[k] = v; else delete m[k];
    localStorage.setItem(LS_PREF, JSON.stringify(m));
  } catch (e) { /* 隐私模式 / 配额满：忽略，功能不受影响 */ }
}

// 清空归档（issue #160）：删的是磁盘上的事件文件，不可恢复，二次确认后再打。
// 后端由归档写循环串行执行删除 —— 否则会把正在写的文件删成「已删除但仍在写」。
if ($('btnEventClearLogs')) $('btnEventClearLogs').onclick = async () => {
  if (!confirm('清空归档会删掉归档目录里的全部请求事件文件（不可恢复，导出过的 JSON 不受影响）。确认清空？')) return;
  const b = $('btnEventClearLogs');
  b.disabled = true;
  try {
    const r = await api('request_logs/clear', { method: 'POST' });
    toast('已清空归档：删除 ' + (r.files || 0) + ' 个文件（' + fmtBytes(r.bytes || 0) + '）', 'ok');
    await loadLogs();
  } catch (e) {
    toast('清空失败：' + e.message, 'err');
  } finally { b.disabled = false; }
};

if ($('reqLimit')) {
  const saved = prefGet('reqLimit');
  if (saved) $('reqLimit').value = saved;
  $('reqLimit').addEventListener('change', () => prefSet('reqLimit', $('reqLimit').value));
}

async function loadLogs() {
  // 请求序号（审查 W4F1-015）：频道 chip、切页、reqLimit change、清空归档后的刷新
  // 都能并发触发本函数。此前没有序号，后返回的旧响应会覆盖新响应；更麻烦的是
  // reqErrText 是模块级的，会被两次请求交替写 —— 错误文案与表格数据可能来自
  // 两次不同的请求。现在错误文案随序号一起提交。
  const seq = ++logsSeq;
  const box = $('logBox');
  const atEnd = box.scrollTop + box.clientHeight >= box.scrollHeight - 24;
  if ($('reqLimit') && !$('reqLimit').value) {
    const saved = prefGet('reqLimit');
    if (saved) $('reqLimit').value = saved;
  }
  const limit = ($('reqLimit') && $('reqLimit').value) || 100;
  // 时间范围由归档侧过滤（不是前端筛已拉取的条目）：区间落在更早的时间段时，
  // 「最近 N 条」里根本不会有那些记录，必须让服务端按时间取。
  const rq = trangeQuery('reqRange', false);
  rq.set('limit', limit);
  try {
    // 请求记录接口失败要透出来（bug #7）：此前 `.catch(() => ({entries: []}))` 把
    // 500/超时/密钥失效静默替换成空数组，而 archiveOn 为真 → 表格显示「暂无请求记录」、
    // 计数显示 0 条，用户以为筛选或归档没数据，实际是接口挂了。
    // 文案先存局部（审查 W4F1-015），过序号校验后再落到模块级 reqErrText。
    let errText = '';
    const requestLogs = api('request_logs?' + rq.toString())
      .catch(e => { errText = e.message; return { entries: [] }; });
    const [d, metrics, requestRows, errSum] = await Promise.all([
      // W3-15：5 秒一轮只拉最近 200 条（后端 ?limit= 默认就是 200，这里显式带上
      // 便于将来调参；全量历史走「导出」而不是每轮全环重渲染）。
      api('logs?limit=' + LOGS_POLL_LIMIT),
      api('request_metrics').catch(() => ({})),
      requestLogs,
      // 错误汇总失败不该拖垮整页日志（它只是视图之一）：失败按 null 渲染成「—」。
      api('error_summary').catch(() => null),
    ]);
    if (seq !== logsSeq) return;   // 旧响应：不写 DOM、不覆盖 reqErrText
    reqErrText = errText;
    // 归档开启时以归档为准——「区间内没有记录」是一个真实结果，不能回落成内存里
    // 的最近 100 条（那会把筛选条件之外、时间范围之外的请求显示出来）。
    // 只有归档关闭时才回落到内存指标，保证没有归档的部署仍能看到最近请求。
    // metrics 拉取失败时不能据此判「归档关闭」（review #9）：那样会把已成功取回的
    // request_logs 丢掉，表格显示「暂无请求记录」并把来源列标成「未记录」。
    // 判据改为「metrics 明确说归档关闭」才算关闭；拿不到 metrics 就按归档在用处理。
    const metricsKnown = !!(metrics && metrics.archive);
    const archiveOn = metricsKnown ? !!metrics.archive.enabled : true;
    // 归档关闭时回落到内存最近 100 条，但**同样要过时间范围筛选**（BUG-10）：
    // 此前直接整份喂给表格，用户选「今天 / 自定义区间」仍会看到区间外的旧记录，
    // 与筛选器文案自相矛盾。
    const recent = archiveOn ? (requestRows.entries || [])
      : (metrics.recent || []).filter(e => !e || !e.time || inReqRange(e.time));
    renderRequestMetrics(metrics, recent);
    const entries = (d.entries || []).filter(e => logCh === 'all' || e.ch === logCh);
    box.innerHTML = entries.length
      ? entries.map(e => {
        // 后端日志前缀是 WARN: / ERR: / INFO:（大写），正则必须带 i（报告 #7）。
        // `err` 这一支不能漏（issue #188）：只写 `error` 的话，`i` 标志只能解决大小写，
        // 拼写对不上 —— 27 处 `ERR:` 前缀的错误行一条都不会标红。注释早就写着要覆盖
        // `ERR:`，实现一直没跟上。
    const lvl = /error|err|失败|错误/i.test(e.text) ? ' e' : /warn|冷却|熔断/i.test(e.text) ? ' w' : '';
        const t = e.ts ? new Date(e.ts).toLocaleTimeString('zh-CN', { hour12: false }) : '';
        // 频道兜底分支必须 esc（审查 W4F1-019）：左侧 class 用了 esc(e.ch)，右侧的
        // 显示文案却把同一个服务端原值裸拼进 innerHTML —— 同一表达式两套口径。
        const ch = logCh === 'all' ? '<i class="lch c-' + esc(e.ch) + '">' + esc({ task: '任务', chat: '对话', sys: '系统' }[e.ch] || e.ch) + '</i>' : '';
        return '<span class="ln' + lvl + '">' + ch + esc(t + ' ' + e.text) + '</span>';
      }).join('')
      : '<span style="color:var(--ink-3)">暂无日志</span>';
    if (logPin && atEnd) box.scrollTop = box.scrollHeight;
    const counts = {};
    for (const e of (d.entries || [])) counts[e.ch] = (counts[e.ch] || 0) + 1;
    $('logNote').textContent = logCh === 'all'
      ? '任务 ' + (counts.task || 0) + ' · 对话 ' + (counts.chat || 0) + ' · 系统 ' + (counts.sys || 0)
      : (logCh === 'task' ? '任务' : logCh === 'chat' ? '对话' : '系统') + ' ' + entries.length + ' 行';
    renderErrorSummary(errSum);
  } catch (e) {
    if (seq !== logsSeq) return;   // 旧请求的失败不该覆盖最新一次的结果
    // 拉取失败要提示（bug #15）：此前完全吞掉，页面保持上一次内容，
    // 用户以为"日志没更新"，实际是请求失败了。
    const n = $('logNote');
    if (n) n.textContent = '日志读取失败：' + e.message;
  }
}

function renderRequestMetrics(m, entries) {
  m = m || {};
  const a = m.archive || {};
  $('reqSummary').textContent =
    '已完成 ' + fmtTok(m.completed) +
    ' · 成功 ' + (m.success_rate == null ? '—' : Number(m.success_rate).toFixed(1) + '%') +
    ' · HTTP ' + (m.http_success_rate == null ? '—' : Number(m.http_success_rate).toFixed(1) + '%') +
    ' · 平均 ' + fmtMs(m.avg_duration_ms) +
    ' · 进行中 ' + String(m.in_flight || 0);
  $('reqNote').textContent = a.enabled
    ? 'JSONL 归档 ' + fmtBytes(a.bytes) + (a.dropped_writes ? ' · 丢弃 ' + a.dropped_writes + ' 条' : '') +
      (a.last_error ? ' · 错误：' + a.last_error : '')
    : '仅内存指标，JSONL 归档已关闭';

  reqEntries = entries || [];
  renderRequestTable();
}

/* reqModelCell 模型列：降级过就显示「请求模型 ⤳ 实际模型」，hover 给出完整说明。
   model_eff 记的是出站线协议原值（通常裸名），不造域前缀——造了就和上游实际收到的
   名字对不上，排障时会被误导。 */
/* 客户端显式关思考的表述见下方 eventEffortOffReq（放在 reqModelCell 之后，
   与 reqModelCell 一起被前端纯函数切片测试收录）。 */
function reqModelCell(e) {
  const want = e && e.model || '';
  const eff = e && e.model_eff || '';
  // 落在哪个域（issue #320）：cn 与 global 有同名模型，而 Model / ModelEff 常是不带域
  // 前缀的裸名 —— 没有这一列，裸名只能两边都认。
  const realmTag = e && e.realm === 'global' ? ' <span class="realm-tag">国际版</span>'
    : (e && e.realm ? ' <span class="realm-tag">国内版</span>' : '');
  const effortTag = eventEffortOff(e)
    ? ' <span class="tag mute" title="客户端显式关闭思考（off），网关原样透传。标题生成、上下文摘要、压缩、Timeline 报告等辅助请求常这么发——它们的前缀与主对话不同，缓存命中率天然偏低，不是网关改的">off</span>'
    : (e && e.reasoning_effort ? ' <span class="tag mute" title="本次生效的思考档位">' + esc(e.reasoning_effort) + '</span>' : '');
  const head = esc(want || '—') + realmTag + effortTag;
  if (!eff || eff === want) return head;
  return head + ' <span class="muted" title="' + esc('6004 模型级限流 → 已改用 ' + eff) + '">⤳</span> ' + esc(eff);
}

/* 客户端显式关思考的表述：off/none/disabled（与 upstream effortValueOff 同口径）。
   标题生成 / 摘要 / 压缩 / Timeline 报告等辅助请求会带 reasoning_effort=off，
   其前缀与主对话不同、缓存命中率天然偏低 —— 它们不是网关主动关思考（issue #393）。 */
function eventEffortOffReq(v) {
  const s = String(v || '').trim().toLowerCase();
  return s === 'off' || s === 'none' || s === 'disabled';
}

// 这一行显示/请求的档位是否「关闭思考」：有生效档看生效档，否则看客户端原始请求。
function eventEffortOff(e) {
  return eventEffortOffReq((e && e.reasoning_effort) || (e && e.reasoning_effort_requested));
}

/* reqMatch 请求记录筛选：q 对 IP/UA/模型/账号/请求 ID 做空格分词的 AND 包含匹配，
   outcome 精确匹配。两者都在已拉取的条目上做（最多 1000 条），不发新请求。 */
function reqMatch(e, f) {
  f = f || reqFilter;
  if (f.outcome && String(e && e.outcome || '') !== f.outcome) return false;
  if (f.effort && eventEffortOff(e) !== (f.effort === 'off')) return false;
  if (f.q) {
    const text = [e && e.client_ip, e && e.user_agent, e && e.model, e && e.model_eff, e && e.account, e && e.request_id]
      .filter(Boolean).join(' ').toLowerCase();
    for (const kw of f.q.toLowerCase().split(/\s+/).filter(Boolean)) {
      if (!text.includes(kw)) return false;
    }
  }
  return true;
}

function reqOutcomeTag(e) {
  const outcome = String(e && e.outcome || '');
  const label = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' }[outcome] || outcome || '—';
  const cls = outcome === 'success' ? 'ok'
    : outcome === 'interrupted' ? 'warn'
    : outcome ? 'bad' : 'mute';
  return '<span class="tag ' + cls + '">' + esc(String(e && e.status || '—') + ' ' + label) + '</span>';
}

function reqTokenCell(e) {
  const total = Number(e && e.total_tokens || 0) ||
    (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
  return total ? fmtTok(total) : '—';
}

function reqCreditCell(e) {
  if (!e || !e.credit_known) return '<span class="muted">—</span>';
  const v = Number(e.credit);
  return Number.isFinite(v) ? trimFixed(v.toFixed(2)) : '<span class="muted">—</span>';
}

/* ── 请求记录 CSV 导出 ───────────────────────────────────────────────
   导出的是**当前筛选后的列表**（与表格可见行一致，受「最近 N 条」上限），
   不是归档全量；转义与公式注入防护口径同 kiro2cc 的 usage CSV 导出。 */
const REQ_CSV_HEADER = ['time', 'result', 'model', 'account', 'client_ip', 'user_agent', 'duration_ms', 'total_tokens', 'credit', 'request_id'];

/* reqCsvField RFC 4180 字段转义。guardFormula 用于模型 / UA / 账号这类来自客户端或
   上游的文本：以 = + - @ 或制表/回车开头时前置单引号，避免被 Excel / WPS 当公式执行。 */
function reqCsvField(value, guardFormula) {
  const s = String(value == null ? '' : value);
  const guard = guardFormula && /^[=+\-@\t\r]/.test(s);
  if (!guard && !/[",\r\n]/.test(s)) return s;
  return '"' + (guard ? "'" : '') + s.replace(/"/g, '""') + '"';
}

function reqCsvTime(iso) {
  const d = new Date(iso || '');
  if (isNaN(d.getTime())) return '';
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
    p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
}

function reqCsvText(rows) {
  const lines = [REQ_CSV_HEADER.join(',')];
  const labels = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' };
  for (const e of rows || []) {
    const model = (e && e.model) || '';
    const eff = (e && e.model_eff) || '';
    const total = Number(e && e.total_tokens || 0) ||
      (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
    lines.push([
      reqCsvField(reqCsvTime(e && e.time), false),
      reqCsvField(e && e.status ? String(e.status) + ' ' + (labels[e && e.outcome] || e.outcome || '') : '', false),
      reqCsvField(!model ? '' : (eff && eff !== model ? model + '->' + eff : model), true),
      reqCsvField(e && e.account, true),
      reqCsvField(e && e.client_ip, true),
      reqCsvField(e && e.user_agent, true),
      reqCsvField(e && e.duration_ms == null ? '' : e.duration_ms, false),
      reqCsvField(total, false),
      reqCsvField(e && e.credit_known ? e.credit : '', false),
      reqCsvField(e && e.request_id, true),
    ].join(','));
  }
  // BOM 让 Excel 按 UTF-8 识别中文；CRLF 是 RFC 4180 的换行。
  return '\uFEFF' + lines.join('\r\n') + '\r\n';
}

/* ── 账号状态清单 CSV（issue #338）─────────────────────────────────────
   与「导出账号」（凭证 JSON）并列：那个含 token、用于换实例；这份**不含任何 token**、
   用于派活/对账/钉群里。范围 = 当前筛选视图（lastVisibleAccounts）。 */
const ACC_STATE_HEADER = ['uid', 'nickname', 'realm', 'auth_state', 'disabled_reason', 'session_dead_fails', 'last_fail_at', 'last_success_at'];

function accStateCsvText(rows) {
  const lines = [ACC_STATE_HEADER.join(',')];
  for (const s of rows || []) {
    lines.push([
      reqCsvField(s && s.uid, false),
      reqCsvField(s && s.nickname, true),
      reqCsvField(s && s.realm, false),
      reqCsvField(s && s.auth_state, false),
      reqCsvField(s && s.disabled_reason, true),
      reqCsvField((s && s.session_dead_fails) || 0, false),
      reqCsvField(reqCsvTime(s && s.last_err), false),
      reqCsvField(reqCsvTime(s && s.last_success), false),
    ].join(','));
  }
  return '\uFEFF' + lines.join('\r\n') + '\r\n';
}

/* renderRequestTable 渲染请求记录表。来源列是这一版的重点：IP 用等宽字体方便扫，
   UA 单行截断（完整值在 title 里，行本身用 requestLogText 作 tooltip）。 */
function renderRequestTable() {
  const list = reqEntries.filter(e => reqMatch(e));
  const tb = $('reqBody');
  if (!tb) return;
  // data-ev 存**原始下标**（不是过滤后的）：点行打开上下文时要能取回同一条。
  tb.innerHTML = reqEntries.map((e, i) => ({ e, i })).filter(x => reqMatch(x.e)).map(({ e, i }) => {
    const when = e && e.time ? new Date(e.time).toLocaleTimeString('zh-CN', { hour12: false }) : '—';
    const ip = e && e.client_ip ? e.client_ip : '';
    const ua = e && e.user_agent ? e.user_agent : '';
    const rid = e && e.request_id ? e.request_id : '';
    const hasCtx = !!(e && e.context);
    return '<tr data-ev="' + i + '"' + (hasCtx
        ? ' class="has-ctx" title="点击查看请求上下文"'
        : ' title="' + esc(requestLogText(e)) + '"') + '>' +
      '<td class="num">' + esc(when) + '</td>' +
      '<td>' + reqOutcomeTag(e) + '</td>' +
      '<td>' + reqModelCell(e) + '</td>' +
      '<td>' + esc(e && e.account || '—') + '</td>' +
      '<td>' + (ip ? '<span class="clip ip" title="' + esc(ip) + '">' + esc(ip) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '<td>' + (ua ? '<span class="clip" title="' + esc(ua) + '">' + esc(ua) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '<td class="num">' + fmtMs(e && e.duration_ms) + '</td>' +
      '<td class="num">' + reqTokenCell(e) + '</td>' +
      '<td class="num">' + reqCreditCell(e) + '</td>' +
      '<td>' + (rid ? '<span class="clip rid" title="' + esc(rid) + '">' + esc(rid) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '</tr>';
  }).join('') || '<tr><td colspan="10" class="empty">' +
      (reqErrText ? '请求记录读取失败：' + esc(reqErrText)
              : reqEntries.length ? '没有符合当前筛选条件的请求记录' : '暂无请求记录') + '</td></tr>';

  const filtered = list.length !== reqEntries.length;
  // 归档里的旧条目没有来源字段（该功能上线前写入）：这时提示开关/历史原因，
  // 而不是让人以为筛选坏了。
  const hasSource = reqEntries.some(e => e && (e.client_ip || e.user_agent));
  $('reqCount').textContent = !reqEntries.length ? ''
    : (filtered ? '命中 ' + list.length + ' / ' + reqEntries.length + ' 条' : reqEntries.length + ' 条') +
      (hasSource ? '' : ' · 来源未记录');
  // 只切换修饰类（审查 W4F1-035）：整串覆盖 className 会抹掉 HTML 上的其它类。
  $('reqCount').classList.toggle('src-off', (filtered || !hasSource));
}

/* renderErrorSummary 渲染错误汇总（后端 /panel/api/error_summary 已聚合+排序）：
   只渲染，不在这里再算。severity 决定行配色（bad 红 / warn 黄 / info 常规）。 */
function renderErrorSummary(d) {
  const rows = (d && d.rows) || [];
  // 「已读」标记存本机 localStorage（issue #288）：按 last_unix 比较而不是 last（HH:MM:SS
  // 跨天不可比）。历史错误一直挂在表里时，靠它把「这次新增的」挑出来。
  let readAt = 0, hideRead = false;
  try {
    readAt = Number(localStorage.getItem('wb2api.errReadAt')) || 0;
    hideRead = localStorage.getItem('wb2api.errHideRead') === '1';
  } catch (e) { /* 隐私模式 / 无 localStorage：一律当未读，全部显示 */ }
  const isRead = r => readAt > 0 && r.last_unix > 0 && r.last_unix <= readAt;
  const readN = rows.filter(isRead).length;
  const show = hideRead ? rows.filter(r => !isRead(r)) : rows;
  const tb = $('errBody');
  if (tb) {
    tb.innerHTML = show.length ? show.map(r =>
      '<tr class="' + (isRead(r) ? 'is-read ' : '') + (r.sev === 'bad' ? 'lv-e' : r.sev === 'warn' ? 'lv-w' : '') + '">' +
      '<td>' + esc(r.account || '—') + '</td>' +
      '<td>' + esc(r.kind) + '</td>' +
      '<td>' + esc(r.code || '—') + '</td>' +
      '<td>' + esc(r.model || '—') + '</td>' +
      // count 是聚合出来的计数，同表其余列都 esc 过（审查 W4F1-036）：字段一旦
      // 被序列化成字符串（JSON number→string 的字段漂移）就是注入点。
      '<td class="num">' + esc(r.count == null ? 0 : r.count) + '</td>' +
      '<td>' + esc(r.last || '—') + '</td>' +
      '<td>' + esc(r.until || '—') + '</td>' +
      '<td class="sample" title="' + esc(r.sample_full || r.sample || '') + '">' + esc(r.sample || '') + '</td></tr>'
    ).join('') : '<tr><td colspan="8" style="color:var(--ink-3)">' +
      (readN ? '没有未读错误（' + readN + ' 条已读被隐藏）' : '窗口内没有 WARN/ERR') + '</td></tr>';
  }
  const note = $('errNote');
  if (note) {
    note.textContent = d
      ? '扫描 ' + (d.scanned || 0) + ' 行 · ' + rows.length + ' 类' +
        (readN ? ' · 已读 ' + readN : '') +
        (hideRead ? ' · 隐藏已读' : '') +
        ' · 截至 ' + (d.updated_at || '—')
      : '—';
  }
}

/* renderEventContext 把一次请求的会话上下文渲染成「角色 + 原文」块。
   只认 archiveContext 写出的三种键（system / messages / prompt）；content 是数组的
   多模态块原样 JSON 展示——拆开反而丢掉结构。 */
function renderEventContext(ctx) {
  if (!ctx) return '<div class="ev-ctx-empty">本次请求没有记录上下文（在「配置 → 日志」打开「记录请求上下文」后新产生的请求才有）</div>';
  const textOf = c => typeof c === 'string' ? c : (c == null ? '' : JSON.stringify(c, null, 2));
  const block = (role, text) => '<div class="ev-ctx-msg"><span class="ev-ctx-role">' + esc(role) + '</span><pre>' + esc(text) + '</pre></div>';
  const parts = [];
  if (ctx.system != null) parts.push(block('system', textOf(ctx.system)));
  if (ctx.prompt != null) parts.push(block('prompt', textOf(ctx.prompt)));
  (ctx.messages || []).forEach(m => parts.push(block((m && m.role) || '?', textOf(m && m.content))));
  return '<div class="ev-ctx">' + parts.join('') + '</div>';
}

/* 请求记录点行打开上下文弹窗。挂 tbody 一次，重渲染后照样有效。
   只有带 context 的行才响应——没有上下文时保持原来的「整行 tooltip」。 */
if ($('reqBody')) $('reqBody').onclick = ev => {
  const tr = ev.target.closest('tr[data-ev]');
  if (!tr || !tr.classList.contains('has-ctx')) return;
  const e = reqEntries[Number(tr.dataset.ev)] || {};
  // 标题带上请求身份：弹窗遮住表格后，否则看不出打开的是哪一条。
  $('evCtxHint').textContent = [e.time ? fmtLocalDateTime(e.time) : '', e.path, e.model].filter(Boolean).join(' · ');
  $('evCtxBody').innerHTML = renderEventContext(e.context);
  openVeil('evCtxVeil', '#btnEvCtxClose');
};
if ($('btnEvCtxClose')) $('btnEvCtxClose').onclick = () => closeVeil('evCtxVeil');
// 点遮罩关闭（与其它弹窗一致：只在点在 veil 自身时关，点内容不关）。
if ($('evCtxVeil')) $('evCtxVeil').onclick = ev => { if (ev.target === $('evCtxVeil')) closeVeil('evCtxVeil'); };

/* 请求记录筛选控件。搜索框防抖 150ms：最多 1000 行重渲染，不必每键一次。
   这段顶层绑定放在 requestLogText 之前，是为了让"纯函数切片"式前端测试
   （slice requestLogText → fmtBytes）只拿到无副作用的格式化函数。 */
let reqQTimer = null;
if ($('reqQ')) $('reqQ').oninput = () => {
  clearTimeout(reqQTimer);
  reqQTimer = setTimeout(() => { reqFilter.q = $('reqQ').value.trim(); renderRequestTable(); }, 150);
};
if ($('reqOutcome')) $('reqOutcome').onchange = () => {
  reqFilter.outcome = $('reqOutcome').value;
  renderRequestTable();
};
if ($('reqEffort')) $('reqEffort').onchange = () => {
  reqFilter.effort = $('reqEffort').value;
  renderRequestTable();
};
if ($('reqLimit')) $('reqLimit').onchange = loadLogs;
if ($('btnReqReload')) $('btnReqReload').onclick = loadLogs;
if ($('btnReqCsv')) $('btnReqCsv').onclick = () => {
  const list = reqEntries.filter(e => reqMatch(e));
  if (!list.length) { toast('当前列表没有可导出的请求记录', 'err'); return; }
  // 复用模型限流导出的 blob 下载助手（函数声明提升，定义在文件后部不影响）。
  mrlDownload('request-logs-' + mrlStamp() + '.csv', reqCsvText(list), 'text/csv;charset=utf-8');
  toast('已导出 ' + list.length + ' 条', 'ok');
};
// 时间范围：默认「全部历史」——请求记录页的历史行为就是"取最近 N 条"，
// 加一个默认收窄的区间会让打开页面时看到的条数凭空变少。
if ($('reqRange')) trangeBind('reqRange', loadLogs, '0');

function requestLogText(e) {
  const when = e && e.time ? new Date(e.time).toLocaleTimeString('zh-CN', { hour12: false }) : '—';
  const outcomeLabel = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' };
  const token = Number(e && e.total_tokens || 0) ||
    (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
  let credit = 'credit —';
  if (e && e.credit_known) {
    const value = Number(e.credit);
    if (Number.isFinite(value)) credit = String(Number(value.toFixed(2))) + ' credit';
  }
  return [
    when,
    String(e && e.status || '—') + ' ' + (outcomeLabel[e && e.outcome] || (e && e.outcome) || '—'),
    // 复制/导出只保留一列模型：降级信息在表格里用「⤳ 实际模型」呈现，
    // 塞进纯文本会改变既有的复制格式（有测试钉着），而排障需要的是「看到」不是「导出」。
    e && e.model || '—',
    e && e.account || '—',
    e && e.client_ip || '—',
    e && e.user_agent || '—',
    fmtMs(e && e.duration_ms),
    fmtTok(token) + ' tok',
    credit,
    cacheRateText(e && e.cache_hit_tokens, e && e.cache_miss_tokens) === '—' ? '' : '命中 ' + cacheRateText(e && e.cache_hit_tokens, e && e.cache_miss_tokens),
    e && e.request_id || '—',
  ].filter(Boolean).join(' | ');
}

/* 缓存命中率纯文本（issue #92）：requestLogText 与积分表/kpi 卡共用。
   自包含（不依赖 trimFixed）：前端纯函数切片测试只截取本段。 */
function cacheRateText(hit, miss) {
  const h = Number(hit || 0), m = Number(miss || 0), total = h + m;
  if (!total) return '—';
  return String(Math.round(h / total * 1000) / 10) + '%';
}

function fmtBytes(bytes) {
  const n = Number(bytes || 0);
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1024 / 1024).toFixed(1) + ' MB';
}
/* 运行日志导出：落盘文件按区间打包成 ZIP。
 *
 * 必须自己带 Authorization（审查 W4F1-026）：/panel/api/* 全部由 httpauth.VerifyBearer
 * 统一鉴权，而原来的 `fetch(url,{method:'HEAD'})` 与随后的 `fetch(url)` 都不带 Bearer
 * → HEAD 得 401 → !resp.ok → GET 再 401 → 弹「密钥无效或未填写」，功能整体不可用。
 * 更根本的是 `location.href = url` 这种**导航请求**永远带不上 Authorization：
 * 即便 HEAD 通过也只会把 401 JSON 当文件下载下来。
 * 所以改成 fetch + blob：鉴权头照常带，成功后用 blob URL 触发下载。
 * 代价是整包进内存（运维本地面板，可接受）；拿不到 createObjectURL 时退回
 * location.href —— 那是「后端未配 api_key」的部署，导航请求本来也不需要头。 */
$('btnLogExport').onclick = async () => {
  const b = $('btnLogExport');
  const days = $('logExportDays').value || '3';
  const url = '/panel/api/logs/export?days=' + encodeURIComponent(days);
  // 打包几十 MB 要时间：按钮进禁用态并改文案，避免连点叠出多个下载。
  if (b) { b.dataset.label = b.textContent; b.disabled = true; b.textContent = '打包中…'; }
  try {
    const k = authKey();
    const resp = await fetch(url, { headers: k ? { Authorization: 'Bearer ' + k } : {} });
    if (!resp.ok) {
      const detail = await resp.text().catch(() => '');
      let msg = 'HTTP ' + resp.status;
      try { msg = JSON.parse(detail).error || msg; } catch (e) { }
      alert('导出失败：' + msg);
      return;
    }
    const blob = await resp.blob();
    if (typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = 'workbuddy2api-logs-' + days + 'd.zip';
      document.body.appendChild(a);
      a.click();
      a.remove();
      // 立刻 revoke 会让部分 WebView 取消下载：留 30s 余量再释放。
      setTimeout(() => { try { URL.revokeObjectURL(a.href); } catch (e) { } }, 30000);
    } else {
      location.href = url;
    }
  } catch (e) {
    alert('导出失败：' + (e && e.message ? e.message : e));
  } finally {
    if (b) { b.disabled = false; b.textContent = b.dataset.label || '导出 ZIP'; }
  }
};
$('btnLogPin').onclick = () => {
  logPin = !logPin;
  $('btnLogPin').textContent = '自动滚动：' + (logPin ? '开' : '关');
};

/* 错误汇总「已读」（issue #288）：标记存本机，不动日志环——日志是排查证据，清空等于
   把还没处理的故障也删了。标为已读后新出现的行 last_unix 更大，仍然正常显示。 */
$('btnErrRead').onclick = () => {
  try { localStorage.setItem('wb2api.errReadAt', String(Math.floor(Date.now() / 1000))); }
  catch (e) { toast('本机存储不可用，标为已读未生效', 'err'); return; }
  loadOverview(true);
};
$('btnErrHideRead').onclick = () => {
  let on = false;
  try {
    on = localStorage.getItem('wb2api.errHideRead') === '1';
    localStorage.setItem('wb2api.errHideRead', on ? '0' : '1');
  } catch (e) { /* 隐私模式：翻转无效，下次渲染仍读不到标记 */ }
  $('btnErrHideRead').textContent = '隐藏已读：' + (on ? '关' : '开');
  loadOverview(true);
};
try {
  if (localStorage.getItem('wb2api.errHideRead') === '1') $('btnErrHideRead').textContent = '隐藏已读：开';
} catch (e) { /* 隐私模式 */ }

/* ── 配置 ─────────────────────────────────────────────────────────── */
const CFG_MAP = {
  listen: ['listen'], api_key: ['api_key'],
  package_detail_limit: ['panel', 'package_detail_limit'],
  poll_interval_sec: ['panel', 'poll_interval_sec'],
  selection_strategy: ['pool', 'selection_strategy'],
  reload_interval: ['accounts', 'reload_interval'],
  reload_delete_confirm: ['accounts', 'reload_delete_confirm'],
  panel_log_enabled: ['logging', 'panel_log_enabled'],
  panel_log_retention_days: ['logging', 'panel_log_retention_days'],
  panel_log_max_mb: ['logging', 'panel_log_max_mb'],
  checkin_hours: ['schedule', 'checkin_hours'], checkin_enabled: ['schedule', 'checkin_enabled'], 
  travel_hours: ['schedule', 'travel_hours'], travel_enabled: ['schedule', 'travel_enabled'],
  activity_hours: ['schedule', 'activity_hours'], activity_enabled: ['schedule', 'activity_enabled'],
  web_activity_enabled: ['schedule', 'web_activity_enabled'],
  keepalive_hours: ['schedule', 'keepalive_hours'], keepalive_enabled: ['schedule', 'keepalive_enabled'],
  keepalive_refresh_window: ['schedule', 'keepalive_refresh_window'],
  balance_refresh_enabled: ['schedule', 'balance_refresh_enabled'], balance_refresh_minutes: ['schedule', 'balance_refresh_minutes'],
  balance_refresh_jitter_permill: ['schedule', 'balance_refresh_jitter_permill'],
  task_sweep_enabled: ['schedule', 'task_sweep_enabled'], task_sweep_minutes: ['schedule', 'task_sweep_minutes'],
  task_sweep_jitter_permill: ['schedule', 'task_sweep_jitter_permill'],
  include_disabled_in_tasks: ['schedule', 'include_disabled_in_tasks'],
  // 补齐缺失键（报告 #20）：这些字段此前在配置页既回显不了也改不了。
  growth_hours: ['schedule', 'growth_hours'], growth_enabled: ['schedule', 'growth_enabled'],
  // 连登管家没有独立排程（它在签到末尾自动跑，见 scheduler.runStreakBonus），
  // 所以这里**不能**加 streak_enabled/streak_hours（报告 #18）——
  // 加了只会得到「永远回显为关、改了也不生效」的死字段。
  // 分域 base（上游 39fba11）：配置里是嵌套的 cn.* / global.*，此前面板既回显
  // 不了也改不了，只能手改配置文件。
  cn_chat_base: ['cn', 'chat_base'], cn_billing_base: ['cn', 'billing_base'],
  global_chat_base: ['global', 'chat_base'], global_billing_base: ['global', 'billing_base'],
  request_archive_enabled: ['logging', 'request_archive_enabled'],
  // 键名必须与 Go 的 `logging.request_retention_days` 一致（报告 #17）：
  // 此前写成 request_archive_days，读不到现值，保存时又以未知键落盘，永不生效。
  request_retention_days: ['logging', 'request_retention_days'],
  max_in_flight: ['pool', 'max_in_flight'], max_in_flight_global: ['pool', 'max_in_flight_global'],
  breaker_threshold: ['pool', 'breaker_threshold'],
  degrade_threshold: ['pool', 'degrade_threshold'], degrade_cooldown: ['pool', 'degrade_cooldown'],
  degrade_cooldown_max: ['pool', 'degrade_cooldown_max'],
  cost_explore_interval: ['pool', 'cost_explore_interval'],
  credit_floor: ['pool', 'credit_floor'],
  credit_floor_max_rate: ['pool', 'credit_floor_max_rate'], reserve_credits: ['pool', 'reserve_credits'], reserve_credits_soft: ['pool', 'reserve_credits_soft'],
  prefer_expiring: ['pool', 'prefer_expiring'], expiring_soon: ['pool', 'expiring_soon'],
  soft_rate: ['cooldown', 'soft_rate'], soft_rate_max: ['cooldown', 'soft_rate_max'],
  thinking_enabled: ['thinking', 'enabled'],
  thinking_default_effort: ['thinking', 'default_effort'],
  thinking_client_priority: ['thinking', 'client_priority'],
  thinking_override_scope: ['thinking', 'override_scope'],
  breaker_cooldown: ['pool', 'breaker_cooldown'], breaker_cooldown_max: ['pool', 'breaker_cooldown_max'],
  idle_weight_per_hour: ['pool', 'idle_weight_per_hour'], idle_weight_max: ['pool', 'idle_weight_max'],
  ttl: ['session_sticky', 'ttl'],
  timeout_seconds: ['upstream', 'timeout_seconds'], header_timeout_seconds: ['upstream', 'header_timeout_seconds'],
  idle_timeout_seconds: ['upstream', 'idle_timeout_seconds'], user_agent: ['upstream', 'user_agent'],
  prompt_mode: ['prompt', 'mode'], prompt_file: ['prompt', 'file'],
  prompt_keep_recent_rounds: ['prompt', 'keep_recent_rounds'],
  request_archive_max_mb: ['logging', 'request_archive_max_mb'],
  account_spread_seconds: ['schedule', 'account_spread_seconds'],
  prompt_identity_override_enabled: ['prompt', 'identity_override_enabled'],
  prompt_identity_override_text: ['prompt', 'identity_override_text'],
  sanitize_blacklist_fingerprints: ['features', 'sanitize_blacklist_fingerprints'],
  sanitize_brand_scope: ['features', 'sanitize_brand_scope'],
  redact_enabled: ['features', 'redact_enabled'],
  redact_words: ['features', 'redact_words'],
  redact_allow: ['features', 'redact_allow'],
  embeddings_enabled: ['features', 'embeddings_enabled'],
  three_d_enabled: ['features', 'three_d_enabled'],
  hosted_web_search_enabled: ['features', 'hosted_web_search_enabled'],
  session_sticky_enabled: ['session_sticky', 'enabled'],
  request_client_info: ['logging', 'request_client_info'],
  request_archive_context: ['logging', 'request_archive_context'],
};
/* 「覆盖型」文本字段：空串本身是有意义的取值（= 回落到内置默认），必须照发。
 *
 * 其余文本字段保持「空 = 不下发」的既有语义——那是防误清空的保护，不是 bug：
 * 表单里某个框没填，通常意味着"没改"，把它当成"请清空"会静默抹掉配置。
 *
 * 但覆盖型字段正好相反：清空 = 明确要求回到默认。漏发它们会让面板显示"已保存"
 * 而值其实没变（issue #102 附带发现 2：user_agent 清空后 config.json 里仍是旧值）。
 *
 * 刻意不含 api_key：清空它 = 关闭整个鉴权，误触代价是网关变成无鉴权公开服务。
 * 该字段（以及提示文案"留空 = 不鉴权"与现状不符的问题）单独处理。
 */
/* 默认网关档位不支持提示：选中档位若高于/低于某些模型的支持范围，网关会按
   「≤ 目标档的最高支持档，没有更低的正档则取最低正档」降级（off 不参与降级）。
   数据来自 /panel/api/models 的 gateway_effort_wanted vs gateway_effort——
   后端用出站同一套 ResolveGatewayEffort 算的，提示与真实注入不会漂移。
   目录为空时静默隐藏（不编造）。 */
function refreshEffortDowngradeNote() {
  const el = $('effortDowngradeNote');
  if (!el) return;
  const sel = $('cfgForm') && $('cfgForm').elements['thinking_default_effort'];
  const want = sel ? String(sel.value || '').trim().toLowerCase() : '';
  const models = (typeof mdAll !== 'undefined' && Array.isArray(mdAll)) ? mdAll : [];
  if (!want || !models.length) { el.textContent = ''; return; }
  // 只统计「真正会降级」的模型：目标档与生效档不同，且生效档非空（空 = 不改写，
  // 比如该模型根本没声明档位，不属于降级）。
  const downgraded = models.filter(m => {
    const got = String(m.gateway_effort || '').trim().toLowerCase();
    const w = String(m.gateway_effort_wanted || '').trim().toLowerCase();
    return got && w === want && got !== want;
  });
  if (!downgraded.length) { el.textContent = ''; return; }
  // 按落点聚合，几十个模型全列出来会把面板撑爆。
  const byTarget = {};
  for (const m of downgraded) {
    const t = String(m.gateway_effort || '').toLowerCase();
    (byTarget[t] || (byTarget[t] = [])).push(m.id || '');
  }
  const parts = Object.keys(byTarget).sort().map(t => byTarget[t].length + ' 个降到 ' + t);
  el.textContent = '⚠ 当前有 ' + downgraded.length + ' 个模型不支持 ' + want + '：' + parts.join('、') +
    '（逐个模型可在「模型与档位」页的「网关档位」列单独指定）';
}
// 改「默认网关档位」时立刻重算降级提示：让操作员在保存前就看到「这一档有几个模型
// 支持、几个会降级」，而不是保存后去事件日志里猜实际生效的档位。
// typeof 守卫：面板 JS 的单测沙箱只提供 elements 表、没有 addEventListener。
if ($('cfgForm') && typeof $('cfgForm').addEventListener === 'function') {
  $('cfgForm').addEventListener('change', ev => {
    if (ev.target.name === 'thinking_default_effort') refreshEffortDowngradeNote();
  });
}

const CLEARABLE_CFG = new Set(['user_agent', 'prompt_file', 'prompt_identity_override_text',
  'cn_chat_base', 'cn_billing_base', 'global_chat_base', 'global_billing_base']);

// cfgRealmFilter 配置页分域切换：all 显示全部；cn/global 仅显示该域专属字段
// （data-realm 标记）。共享配置（无 data-realm）始终显示。保存时仍回传整份配置，
// 故切换只控制可见性、不丢字段。
let cfgRealmFilter = 'all';
function applyCfgRealmFilter() {
  // 只切**字段**的可见性，跳过导航本身：#cfgRealmTabs 就在 #cfgForm 里，三个 tab 按钮
  // 自己也带 data-realm —— 全选会把它们一起 display:none，选「国际版」时「全部」「国内版」
  // 两个 tab 直接消失、tab 栏塌成只剩一个（图上看像整页塌了，实际只有导航被隐藏）。
  document.querySelectorAll('#cfgForm [data-realm]').forEach(el => {
    if (el.closest('#cfgRealmTabs')) return;
    const r = el.getAttribute('data-realm');
    el.style.display = (cfgRealmFilter === 'all' || cfgRealmFilter === r) ? '' : 'none';
  });
  const tabs = $('cfgRealmTabs');
  if (tabs) tabs.querySelectorAll('button[data-realm]').forEach(b => b.classList.toggle('on', b.dataset.realm === cfgRealmFilter));
}
if ($('cfgRealmTabs')) {
  $('cfgRealmTabs').addEventListener('click', ev => {
    const btn = ev.target.closest('button[data-realm]');
    if (!btn) return;
    cfgRealmFilter = btn.dataset.realm;
    applyCfgRealmFilter();
  });
  applyCfgRealmFilter();
}

/* 身份首句替换只在 passthrough / append 下有意义（custom 模式没有客户端身份句）。
   这里按当前 prompt_mode 禁用/启用那两个控件；**保留**它们的值，切回 passthrough
   后无需重填。 */
function updateIdentityOverrideInputs() {
  const f = $('cfgForm');
  if (!f) return;
  const modeEl = f.elements.prompt_mode;
  const enEl = f.elements.prompt_identity_override_enabled;
  const txEl = f.elements.prompt_identity_override_text;
  if (!modeEl || !enEl || !txEl) return;
  const allowed = modeEl.value === 'passthrough' || modeEl.value === 'append';
  enEl.disabled = !allowed;
  txEl.disabled = !allowed || !enEl.checked;
}

function dig(obj, path) { return path.reduce((o, k) => (o == null ? undefined : o[k]), obj); }
function put(obj, path, val) {
  let o = obj;
  for (let i = 0; i < path.length - 1; i++) { if (typeof o[path[i]] !== 'object' || o[path[i]] === null) o[path[i]] = {}; o = o[path[i]]; }
  o[path[path.length - 1]] = val;
}

async function loadConfig() {
  try {
    const d = await api('config');
    cfgLoaded = d.config;
    $('cfgPath').textContent = d.path || '';
    const f = $('cfgForm');
    for (const [name, path] of Object.entries(CFG_MAP)) {
      const el = f.elements[name];
      if (!el) continue;
      const v = dig(cfgLoaded, path);
      if (el.type === 'checkbox') el.checked = !!v;
      else if (Array.isArray(v)) el.value = v.join(', ');
      else el.value = v == null ? '' : v;
    }
    // 刷新间隔可能变了：按新值重建定时器（否则改完要刷新页面才生效）。
    if (refTimer) { clearInterval(refTimer); refTimer = null; }
    {
      const ms = pollIntervalMs();
      if (ms > 0) refTimer = setInterval(refreshVisible, ms);
    }
    markDurationFields(); // 回填后重置校验态（清掉残留红框；现值来自后端必然合法）
    updateIdentityOverrideInputs();
    $('cfgNote').textContent = '';
  } catch (e) { toast('读取配置失败：' + e.message, 'err'); }
}
/* 必须是 JSON 数字的配置字段。
   根因（回归）：input 漏写 type="number" 时 collectConfig 会发字符串，
   config.json 落成 "7"，而 Go 侧是 int —— 下次启动直接
   "cannot unmarshal string into Go struct field ... of type int"，网关起不来。
   这份集合是**第二道保险**：控件类型写错也仍然发数字。 */
const NUMERIC_CFG = new Set([
  'request_retention_days', 'request_archive_max_mb', 'package_detail_limit', 'poll_interval_sec',
  'max_in_flight', 'max_in_flight_global', 'breaker_threshold', 'degrade_threshold',
  'credit_floor', 'balance_refresh_minutes', 'prompt_keep_recent_rounds', 'account_spread_seconds',
  'balance_refresh_jitter_permill',
  'timeout_seconds', 'header_timeout_seconds', 'idle_timeout_seconds',
  'idle_weight_per_hour', 'idle_weight_max',
]);

function collectConfig() {
  const f = $('cfgForm'), out = {};
  for (const [name, path] of Object.entries(CFG_MAP)) {
    const el = f.elements[name];
    if (!el) continue;
    let v;
    if (el.type === 'checkbox') v = el.checked;
    else if (el.type === 'number') {
      // 必须校验有限性（报告 #13）：NaN/Infinity 经 JSON.stringify 变成 null，
      // Go 侧 int 收到 null 取零值 —— 配置被静默改成 0，界面还提示「已保存」。
      const raw = el.value.trim();
      if (raw === '') v = undefined;
      else {
        const n = Number(raw);
        if (!Number.isFinite(n)) throw new Error('「' + name + '」不是有效数字：' + raw);
        v = n;
      }
    }
    else if (NUMERIC_CFG.has(name)) {
      // 控件类型写错也兜住：空 → 不下发；非数字 → 当场报错（别把字符串塞进 config.json）
      const raw = el.value.trim();
      if (raw === '') v = undefined;
      else {
        const n = Number(raw);
        if (!Number.isFinite(n)) throw new Error('「' + name + '」必须是数字：' + raw);
        v = n;
      }
    }
    else {
      const raw = el.value.trim();
      // 覆盖型字段空串照发（见 CLEARABLE_CFG）；其余空 = 不下发。
      if (raw === '') v = CLEARABLE_CFG.has(name) ? '' : undefined;
      // 出站双向脱敏词表（issue #378）：逗号 / 中文逗号 / 换行分隔，空串 = 显式清空。
      else if (name === 'redact_words' || name === 'redact_allow') v = raw.split(/[,，\n]+/).map(s => s.trim()).filter(Boolean);
      else if (name.endsWith('_hours')) {
        // 非法小时必须当场拦下（bug #15）：`9, 2x` 会得到 [9, NaN]，
        // JSON.stringify 把 NaN 变成 null，Go 反序列化 []int 时 null 保持零值 →
        // 任务被悄悄排到 00:00 执行，前端一句提示都没有。
        const arr = raw.split(/[,，\s]+/).filter(Boolean).map(Number);
        if (arr.some(n => !Number.isInteger(n) || n < 0 || n > 23)) {
          throw new Error('小时必须是 0-23 的整数：' + name + ' = ' + raw);
        }
        v = arr;
      }
      else v = raw;
    }
    if (v !== undefined) put(out, path, v);
  }
  return out;
}
/* Go 时长字段即时校验：空 = 沿用现值（collectConfig 跳过发送）；非空必须是
   ParseDuration 语法（30m / 2h / 600s / 1h30m，可组合可带小数）。与后端
   config.go normalize() 的 time.ParseDuration 同口径，脏值在前端就地标红，
   不再等到保存被拒。 */
// "0" 是合法的 Go 时长（time.ParseDuration("0") == 0），后端用它表示"关停"：
// cost_explore_interval: "0" 关停探索、expiring_soon: "0" 关闭快过期加权。
// 此前正则要求必须带单位，填 0 会被标红且 onsubmit 直接拦截，保存请求发不出去（bug #8）。
const DURATION_RE = /^(0|(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+)$/;
const DURATION_FIELDS = ['soft_rate', 'soft_rate_max', 'breaker_cooldown', 'breaker_cooldown_max',
  'degrade_cooldown', 'degrade_cooldown_max', 'cost_explore_interval', 'expiring_soon', 'ttl',
  'keepalive_refresh_window'];
const DURATION_TIP = '格式应为 Go 时长：30m / 2h / 600s / 1h30m';
function durationBad(name) {
  const el = $('cfgForm').elements[name];
  if (!el) return false;
  const v = el.value.trim();
  return v !== '' && !DURATION_RE.test(v);
}
function markDurationFields() {
  for (const name of DURATION_FIELDS) {
    const el = $('cfgForm').elements[name];
    if (!el) continue;
    const bad = durationBad(name);
    el.classList.toggle('invalid', bad);
    el.title = bad ? DURATION_TIP : '';
  }
}
$('cfgForm').addEventListener('input', ev => {
  if (DURATION_FIELDS.includes(ev.target.name)) markDurationFields();
});
$('cfgForm').addEventListener('change', ev => {
  if (ev.target.name === 'prompt_mode' || ev.target.name === 'prompt_identity_override_enabled') {
    updateIdentityOverrideInputs();
  }
});
$('btnEye').onclick = () => {
  const el = $('cfgKey');
  const show = el.type === 'password';
  el.type = show ? 'text' : 'password';
  $('btnEye').textContent = show ? '隐藏' : '显示';
};
$('btnCfgReload').onclick = loadConfig;
$('cfgForm').onsubmit = async ev => {
  ev.preventDefault();
  // 时长字段脏值拦截：标红 + toast 点名，不发保存请求（后端同样会拒，这里前置）。
  markDurationFields();
  const firstBad = DURATION_FIELDS.find(durationBad);
  if (firstBad) {
    const el = $('cfgForm').elements[firstBad];
    el.focus();
    toast('「' + (el.closest('.fld')?.querySelector('.lb')?.textContent || firstBad) + '」' + DURATION_TIP, 'err');
    return;
  }
  const btn = $('btnCfgSave');
  btn.disabled = true; btn.textContent = '保存中…';
  try {
    const r = await api('config', { method: 'POST', body: JSON.stringify(collectConfig()) });
    const n = (r.restart_required || []).length;
    toast(n ? '配置已保存，其中 ' + n + ' 项需重启进程生效' : '配置已保存并立即生效', 'ok');
    // 密钥可能已改：本次会话沿用新值，避免下一次轮询被 401。
    const k = $('cfgKey').value.trim();
    if (k) setAuthKey(k);
    loadConfig();
    loadOverview(true);
  } catch (e) { toast('保存失败：' + e.message, 'err'); }
  finally { btn.disabled = false; btn.textContent = '保存配置'; }
};

/* ── 添加账号 ─────────────────────────────────────────────────────── */
function openAdd() {
  openVeil('addVeil');
  // 重置到登录标签
  switchAddTab('login');
  $('addPick').hidden = false;
  $('addLoad').hidden = true; $('addReady').hidden = true;
  $('addDone').hidden = true; $('addErr').hidden = true;
  $('importDone').hidden = true; $('importErr').hidden = true;
  $('btnCopyUrl').hidden = true; $('btnOpenUrl').hidden = true;
  $('btnStartLogin').hidden = false; $('btnStartLogin').disabled = false;
  // 重开弹窗 = 新一代（审查 W4F1-027）：上一轮在途的 login/start 落地后不得再把
  // 3s 轮询挂到这个刚打开的空弹窗上（否则会显示上一次会话的链接并开始轮询）。
  loginGen++;
  stopPoll();
}
function switchAddTab(tab) {
  document.querySelectorAll('#addTabs .tab').forEach(b => b.classList.toggle('on', b.dataset.tab === tab));
  $('addTabLogin').hidden = tab !== 'login';
  $('addTabImport').hidden = tab !== 'import';
  // 底部「获取授权链接」属于浏览器登录这条流程：留在导入页上会让人以为导入也得先走
  // 一遍 OAuth（截图反馈）。链接已就绪时（复制链接可见）本来就不该再显示它。
  if (tab === 'login') {
    $('btnStartLogin').hidden = !$('btnCopyUrl').hidden;
  } else {
    $('btnStartLogin').hidden = true;
  }
}
document.querySelectorAll('#addTabs .tab').forEach(b => {
  b.onclick = () => switchAddTab(b.dataset.tab);
});
function startAddLogin() {
  const realm = (document.querySelector('input[name="addRealm"]:checked') || {}).value || 'cn';
  // 弹窗代数（审查 W4F1-027）：这次登录属于「当前这一代」弹窗。请求在途时用户点了
  // 关闭 → closeAdd 把代数 +1，下面的 .then 落地时代数已不符 → 直接作废，
  // 不会再把 3s 轮询复活到一个已经关掉的弹窗上。
  const gen = ++loginGen;
  $('btnStartLogin').disabled = true;
  $('addLoad').hidden = false; $('addErr').hidden = true;
  api('login/start', { method: 'POST', body: JSON.stringify({ realm }) }).then(r => {
    if (gen !== loginGen) return;   // 弹窗已关/已重开：这次结果作废
    loginState = r.state;
    loginStartAt = Date.now();   // 90s 未完成时给一次可操作提示（见 pollLogin）
    $('addUrl').textContent = r.url;
    $('addPick').hidden = true; // 选域锁定（会话已按该域发起）
    $('addLoad').hidden = true; $('addReady').hidden = false;
    $('btnStartLogin').hidden = true;
    $('btnCopyUrl').hidden = false; $('btnOpenUrl').hidden = false;
    // 赋值前先清旧 timer（报告 #18）：任何绕过按钮的重复调用都会叠出两个 3s 轮询，
    // 对同一 state 双倍请求（后端 consumed 只挡重复执行，挡不住请求量）。
    stopPoll();
    loginTimer = setInterval(pollLogin, 3000);
  }).catch(e => {
    if (gen !== loginGen) return;   // 弹窗已关：不要把错误写回一个已关闭的弹窗
    $('addLoad').hidden = true;
    $('btnStartLogin').disabled = false;
    $('addErr').hidden = false;
    $('addErr').textContent = e.message;
  });
}
/* stopPoll 一次清干净两条定时器（审查 W4F1-027）：只清 loginTimer 的话，
   登录成功后那个 1.6s 的「自动关窗」还会落地 —— 用户在这 1.6s 内重新打开添加
   弹窗，就会被上一次的延迟关闭打断。 */
function stopPoll() {
  if (loginTimer) { clearInterval(loginTimer); loginTimer = null; }
  if (closeAddTimer) { clearTimeout(closeAddTimer); closeAddTimer = null; }
}
// pollFails 连续查询失败计数：网络抖动不该让用户以为「重新登录没用」。OAuth 可能已经在
// 浏览器侧完成，只是这次没收到结果——停掉轮询账号就永远不入池。
let pollFails = 0;
const POLL_MAX_FAILS = 20;
async function pollLogin() {
  if (!loginState) return;
  // 单飞（审查 W4F1-028）：上游慢于 3s 时 setInterval 会让请求叠加，同一个 state
  // 并发多个 poll；后端 poll 若是「消费一次即失效」，并发会互相抢掉结果导致
  // done 永远拿不到（表现为「登录成功了但弹窗一直转圈」）。
  if (loginBusy) return;
  loginBusy = true;
  const gen = loginGen, state = loginState;
  try {
    const r = await api('login/poll?state=' + encodeURIComponent(state));
    if (gen !== loginGen) return;   // 弹窗已关/已换：结果作废（finally 仍会解锁）
    pollFails = 0;
    if (r.fatal) {
      // 上游许可类终态（席位满 / 许可证过期 / 试用到期）：重试无意义，直接把上游
      // 原话给用户（官方 SignLicenseError 行为）。
      stopPoll();
      $('addReady').hidden = true;
      $('addErr').hidden = false;
      $('addErr').textContent = r.message || '登录被上游拒绝';
      return;
    }
    if (r.done) {
      stopPoll();
      $('addReady').hidden = true;
      $('addDone').hidden = false;
      // credits_ok=false 表示「余额查询失败」，与「积分 0」必须区分开（报告 #8）：
      // 此前只判 r.credits >= 0，undefined >= 0 为 false → 整段静默消失。
      const credTxt = r.credits_ok === false
        ? ' · 积分查询失败'
        : (typeof r.credits === 'number' && r.credits >= 0
          ? ' · 积分 ' + r.credits + (r.credits_total > 0 ? '/' + r.credits_total : '')
          : '');
      // 余额校验失败必须回显：凭据落盘了但上游仍拒 billing，用户只会看到「已添加」
      // 却继续 401，误以为重新登录没用（Q1 复测反馈）。
      const warn = r.balance_error ? '；但余额校验失败：' + r.balance_error : '';
      $('addDone').textContent = '已添加 ' + (r.nickname || r.uid) + (r.realm === 'global' ? '（国际版）' : '') + credTxt + '，账号已载入池中' + warn;
      invalidatePackages(); // 凭据换新：缓存里的旧 401 行必须作废
      closeAddTimer = setTimeout(() => { closeAdd(); loadOverview(true); }, 1600);
      return;
    }
    // 浏览器侧一旦显示「登录失败」，这边只会一直 pending 到 15 分钟 TTL，用户盯着
    // 「等待中」不知道要不要重来。90s 后给一次可操作提示，别让他空等。
    if (loginStartAt && Date.now() - loginStartAt > 90000 && $('addErr').hidden) {
      $('addErr').hidden = false;
      $('addErr').textContent = '仍在等待浏览器完成登录。若浏览器已显示「登录失败」，请关闭本窗口重新获取授权链接（链接 15 分钟内有效）。';
    }
  } catch (e) {
    if (gen !== loginGen) return;
    if (e.status === 404 || e.status === 410) {
      stopPoll();
      $('addReady').hidden = true;
      $('addErr').hidden = false;
      $('addErr').textContent = '登录会话已过期，请关闭后重新添加';
      return;
    }
    pollFails++;
    if (pollFails >= POLL_MAX_FAILS) {
      stopPoll();
      $('addReady').hidden = true;
      $('addErr').hidden = false;
      $('addErr').textContent = '连续 ' + POLL_MAX_FAILS + ' 次查询失败，已停止轮询：' + e.message + '（授权可能已完成，可关闭后重新添加）';
      return;
    }
    $('addErr').hidden = false;
    $('addErr').textContent = '网络中断，自动重试中（' + pollFails + '/' + POLL_MAX_FAILS + '）：' + e.message;
  } finally {
    loginBusy = false;
  }
}
function closeAdd() {
  loginGen++;                 // 让在途的 login/start 与 login/poll 结果全部作废（审查 W4F1-027）
  stopPoll();
  loginState = null;
  $('addVeil').classList.remove('on');
  restoreFocus('addVeil');
}
$('btnCloseAdd').onclick = closeAdd;
$('btnStartLogin').onclick = startAddLogin;
// 只放行 http(s)（审查 W4F1-034）：addUrl 是服务端/上游下发的登录地址，直接 open()
// 一个 javascript: 会让部分 WebView 在 opener 上下文执行脚本。
$('btnOpenUrl').onclick = () => {
  const u = $('addUrl').textContent;
  let ok = false;
  try { const p = new URL(u); ok = p.protocol === 'https:' || p.protocol === 'http:'; } catch (e) { ok = false; }
  if (!ok) { toast('登录链接不是 http(s) 地址，已拒绝打开', 'err'); return; }
  open(u, '_blank');
};
$('btnCopyUrl').onclick = () => navigator.clipboard.writeText($('addUrl').textContent)
  .then(() => toast('链接已复制', 'ok'), () => toast('复制失败，请手动选择复制', 'err'));
// 粘贴导入（WebView 里 <input type=file> 唤不起选择器时的兜底）：
// 与选文件走同一个后端接口，只是 body 由 textarea 内容构造。
$('btnImportPaste').onclick = async () => {
  const txt = ($('importPaste').value || '').trim();
  $('importDone').hidden = true; $('importErr').hidden = true;
  if (!txt) { $('importErr').hidden = false; $('importErr').textContent = '请先粘贴 JSON'; return; }
  try { JSON.parse(txt); }
  catch (e) { $('importErr').hidden = false; $('importErr').textContent = '不是合法 JSON：' + e.message; return; }
  const fd = new FormData();
  fd.append('file', new Blob([txt], { type: 'application/json' }), 'pasted.json');
  const h = {};
  const k = authKey();
  if (k) h['Authorization'] = 'Bearer ' + k;
  try {
    const r = await fetch('/panel/api/import/cockpit', { method: 'POST', body: fd, headers: h });
    const d = await r.json();
    if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
    $('importDone').hidden = false;
    $('importDone').textContent = '导入完成：成功 ' + d.imported + ' 个' + (d.skipped ? '，跳过 ' + d.skipped + ' 个' : '');
    if (d.errors && d.errors.length) console.warn('import errors:', d.errors);
    $('importPaste').value = '';
  } catch (e) {
    $('importErr').hidden = false;
    $('importErr').textContent = '导入失败：' + e.message;
  }
};

// 导出已登录账号：把池里的凭据导成 JSON（与导入同构，可原样粘回去）。
// WebView 里 <a download> 不生效（宿主没实现 DownloadListener），所以主路径是
// 「导出 → 复制 → 粘贴/存文件」；下载链接只在桌面浏览器里有用。
$('btnExportAccounts').onclick = async () => {
  const h = {};
  const k = authKey();
  if (k) h['Authorization'] = 'Bearer ' + k;
  $('exportHint').hidden = true; $('exportOut').hidden = true;
  $('btnCopyExport').hidden = true; $('exportDownload').hidden = true;
  try {
    const r = await fetch('/panel/api/export/accounts', { headers: h });
    if (!r.ok) throw new Error('HTTP ' + r.status);
    const txt = await r.text();
    const arr = JSON.parse(txt);
    const ta = $('exportOut');
    ta.value = txt;
    ta.rows = Math.min(14, Math.max(5, txt.split('\n').length));
    ta.hidden = false;
    $('btnCopyExport').hidden = false;

    const cd = r.headers.get('Content-Disposition') || '';
    const m = cd.match(/filename="([^"]+)"/);
    const fname = m ? m[1] : 'workbuddy-accounts.json';

    // 先交给壳写进系统「下载」文件夹（JS 桥，见 MainActivity.PanelBridge）。
    // 网页自己下载在 WebView 里是不生效的：<a download> 要宿主实现 DownloadListener，
    // 而 blob: URL 宿主读不到内容 —— 所以「导出为文件」必须由壳来写。
    let savedPath = '', saveErr = '';
    if (arr.length && window.WB2API && typeof window.WB2API.saveJson === 'function') {
      // 写盘前二次确认（审查 W4F1-029）：导出内容含 refresh token，落到系统「下载」
      // 目录后任何 App 都能读；此前是静默写盘，用户以为只是「导出看看」。
      // 取消时不写文件，下面的提示自然走「未落盘」分支（复制 / 下载链接仍可用）。
      // confirm 用 try 包住：个别宿主/内嵌环境不实现 window.confirm，调用会抛错 ——
      // 不能因为「弹不出确认框」就让整个导出功能失效（此时按确认处理，行为同旧版）。
      let ok = true;
      try {
        ok = confirm('导出文件包含账号 refresh token，将写入系统「下载」文件夹（其它 App 可读）。\n\n确认写入？点「取消」则只在页面里显示，可手动复制。');
      } catch (e) { ok = true; }
      if (ok) {
        try {
          const res = String(window.WB2API.saveJson(fname, txt) || '');
          if (res.indexOf('ok|') === 0) savedPath = res.slice(3);
          else saveErr = (res.indexOf('err|') === 0 ? res.slice(4) : res) || '未知错误';
        } catch (e) { saveErr = String(e && e.message ? e.message : e); }
      }
    }

    $('exportHint').hidden = false;
    if (!arr.length) {
      $('exportHint').textContent = '池里没有可导出的账号（需要账号带 refresh token）。';
    } else if (savedPath) {
      $('exportHint').textContent = '已导出 ' + arr.length + ' 个账号，并保存到「下载」文件夹：'
        + savedPath.split('/').pop() + '（含 refresh token，注意保管）。';
    } else if (saveErr) {
      $('exportHint').textContent = '已导出 ' + arr.length + ' 个账号，但写文件失败（' + saveErr
        + '）。请点「复制」后自行保存。';
    } else {
      $('exportHint').textContent = '已导出 ' + arr.length
        + ' 个账号（含 refresh token）。点「复制」后可直接粘到上面的输入框，或点下面的链接下载。';
    }

    // 只有没落盘时（桌面浏览器 / 桥不可用）才给下载链接
    const a = $('exportDownload');
    a.href = URL.createObjectURL(new Blob([txt], { type: 'application/json' }));
    a.download = fname;
    a.hidden = !!savedPath;
  } catch (e) {
    $('exportHint').hidden = false;
    $('exportHint').textContent = '导出失败：' + e.message;
  }
};
$('btnCopyExport').onclick = async () => {
  const ta = $('exportOut');
  const txt = ta.value || '';
  if (!txt) return;
  try {
    await navigator.clipboard.writeText(txt);
    toast('已复制到剪贴板', 'ok');
  } catch (e) {
    // 剪贴板不可用（老 WebView / 无权限）时退化成「全选，用户手动复制」
    ta.focus(); ta.select();
    toast('自动复制失败，已全选，请手动复制', 'err');
  }
};

// 导入页：先「选文件」（只选择与展示），再点「导入所选文件」提交。
// 拆成两步是为了让「到底选没选中」看得见：此前选完就直接上传，WebView 若没把文件
// 交给页面，用户只看到「未选择文件」，完全不知道是选择器的问题还是导入失败。
let importPicked = [];
function renderImportPick() {
  const el = $('importPick'), btn = $('btnImportFiles');
  if (!el) return;
  if (!importPicked.length) {
    el.textContent = '还没有选择文件';
    if (btn) { btn.disabled = true; btn.textContent = '导入所选文件'; }
    return;
  }
  const names = importPicked.map(f => f.name);
  el.textContent = '已选 ' + names.length + ' 个：' + names.slice(0, 5).join('、') +
    (names.length > 5 ? ' 等' : '');
  if (btn) { btn.disabled = false; btn.textContent = '导入所选 ' + names.length + ' 个文件'; }
}
renderImportPick();
if ($('btnPickFiles')) $('btnPickFiles').onclick = () => $('importFile').click();
$('importFile').onchange = () => {
  importPicked = Array.from($('importFile').files || []);
  $('importDone').hidden = true; $('importErr').hidden = true;
  renderImportPick();
};
$('btnImportFiles').onclick = async () => {
  const files = importPicked.slice();
  if (!files.length) return;
  $('importDone').hidden = true; $('importErr').hidden = true;
  const fd = new FormData();
  if (files.length === 1) {
    fd.append('file', files[0]);
  } else {
    // 多选（迁移场景：auths/ 下有几十个 workbuddy-<uid>.json）：后端只收一个 file 字段，
    // 这里逐个 parse 拼成数组再上传。任何一份不是合法 JSON 就整体中止 —— 半份导入比
    // 不导入更难收拾（用户不知道哪几个进去了）。
    const merged = [];
    for (const f of files) {
      let v;
      try { v = JSON.parse(await f.text()); }
      catch (e) {
        $('importErr').hidden = false;
        $('importErr').textContent = '文件 ' + f.name + ' 不是合法 JSON：' + e.message;
        return;
      }
      if (Array.isArray(v)) merged.push(...v); else merged.push(v);
    }
    fd.append('file', new Blob([JSON.stringify(merged)], { type: 'application/json' }), 'merged.json');
  }
  const h = {};
  const k = authKey();
  if (k) h['Authorization'] = 'Bearer ' + k;
  try {
    const r = await fetch('/panel/api/import/cockpit', { method: 'POST', body: fd, headers: h });
    const d = await r.json();
    if (!r.ok) {
      const e = new Error(d.error || ('HTTP ' + r.status));
      e.status = r.status;
      throw e;
    }
    $('importDone').hidden = false;
    $('importDone').textContent = '导入完成：成功 ' + d.imported + ' 个' +
      (d.skipped ? '，跳过 ' + d.skipped + ' 个' : '');
    if (d.errors && d.errors.length) console.warn('import errors:', d.errors);
    importPicked = [];
    $('importFile').value = '';
    renderImportPick();
    loadOverview(true);
  } catch (e) {
    $('importErr').hidden = false;
    $('importErr').textContent = '导入失败：' + e.message;
  }
};

/* ── 顶部动作 ─────────────────────────────────────────────────────── */
$('btnAdd').onclick = openAdd;
$('btnRefresh').onclick = async () => {
  const b = $('btnRefresh');
  b.disabled = true; b.textContent = '刷新中…';
  try {
    // 后端已改成异步（起 goroutine 立刻返回，bug #9）：这里轮询几次把结果拉回来，
    // 不再假装"已刷新完成"（46 个号在上游慢时最坏要几分钟）。
    await api('balance_all', { method: 'POST' });
    toast('已触发余额刷新（后台进行中，完成前显示的是旧值）', 'ok');
    // 余额刷新是**异步长任务**（46 个号在慢上游下最坏几分钟）：固定轮询 3 次 ×1.5s
    // 只覆盖前 4.5 秒，慢的时候面板停在半程数据且没有任何提示（报告 #21）。
    // 改为按「仍在刷新」状态轮询，最多 ~30s，超时如实告知还在后台跑。
    let done = false, left = false;
    for (let i = 0; i < 20; i++) {
      await new Promise(r => setTimeout(r, 1500));
      // 用户切走后别再空转（审查 W4F1-040）：此前跑满 30s 且每轮 loadOverview，
      // 人已经在别的页面上，后台却还在每 1.5s 拉一次账号池。
      // 余额趋势页也用这份 overview 缓存（「可用 N/M」），所以这两屏都继续。
      if (view !== 'accounts' && view !== 'balhist') { left = true; break; }
      const ov = await loadOverview(true);
      if (ov && ov.balance_refreshing === false) { done = true; break; }
    }
    // 只有「还在本页且没等到结束」才提示；用户主动切走不该再弹一条 toast。
    if (!done && !left) toast('余额刷新仍在后台进行，稍后自动更新', 'ok');
  } catch (e) { toast('刷新失败：' + e.message, 'err'); await loadOverview(true); }
  finally { b.disabled = false; b.textContent = '刷新'; }
  if (view === 'logs') loadLogs();
};

/* ── 轮询 ─────────────────────────────────────────────────────────── */
function refreshVisible() {
  if (view === 'accounts') loadOverview(true);
  else if (view === 'logs') loadLogs();
  // 余额趋势的「可用 N/M」取自 overview 缓存（口径与账号池同一处，避免两处漂移），
  // 所以停在这一屏时也要跟着刷新，否则显示的是打开那一刻的账号状态。
  else if (view === 'balhist') loadOverview(true);
  // 限流映射页：额度是滚动的，停在这一屏要跟着自动刷新。quiet=true 让失败保留上一屏
  // 数字（闪成空态比过期数字更糟），也不打字任何 toast。
  else if (view === 'modellimits') loadModelLimits(true);
}
// pollIntervalMs 面板自动刷新间隔（毫秒）；<=0 表示不自动刷新。
function pollIntervalMs() {
  const v = cfgLoaded && cfgLoaded.panel ? cfgLoaded.panel.poll_interval_sec : undefined;
  const secs = Number(v);
  if (Number.isFinite(secs) && secs < 0) return 0;
  if (Number.isFinite(secs) && secs > 0) return secs * 1000;
  return 5000; // 未配置 = 5s（旧行为）
}

function start() {
  loadOverview(true);
  if (refTimer) clearInterval(refTimer);
  // 自动刷新间隔（panel.poll_interval_sec）：0 = 缺省 5s；负值 = 关闭自动刷新
  // （只想把面板当监控看、账号很多时的省电选项）。定时器在 loadConfig 之后按新值重建。
  const ms = pollIntervalMs();
  refTimer = ms > 0 ? setInterval(refreshVisible, ms) : null;
  checkAuthGate();
}
async function checkAuthGate() {
  try { await api('overview'); }
  catch (e) { if (String(e.message).includes('密钥') || String(e.message).includes('api_key')) return; }
}
start();

/* ── 积分任务 ─────────────────────────────────────────────────────── */
let taskUID = null;
/* taskGen 任务弹窗代数（审查 W4F1-039）：openTasks / closeTasks 各 +1。
   auto_all 的异步作业轮询最多跑 400×3s = 20 分钟，此前**不随弹窗关闭而中止** ——
   关掉弹窗后循环照样打接口、照样往已隐藏的按钮写文字；此时再开另一个账号的任务
   弹窗，就会有两个循环并行跑。每轮校验代数，不符即退出。 */
let taskGen = 0;
/* taskAutoTimer 弹窗开着期间的 30s 静默刷新（上游 38dca39）。关窗/换号必须清掉：
   gen 能挡住写 DOM，但请求本身还是会白发出去。 */
let taskAutoTimer = null;

// 可自动完成的任务（与后端 autoActions 表一致）：判据为行为事件、可经网关复现。
// 其余任务需在官方客户端内交互，面板只展示指引（行 title 提示）。
// 注意：键含点号的必须加引号，否则会被解析成属性访问 + 数字字面量。
const AUTO_TASKS = {
  'chat_5': '上报 5 条对话活跃事件（自动补足差额）',
  'first_buddy': '上报解锁 → 同意协议 → 领取第一只 Buddy',
  'RichMeow_Chat': '桌面指纹事件链上报（已验证可点亮）',
  'Buddy_App': '上报「进入 Buddy 应用」事件链（已验证可点亮）',
  'automation_1': '上报「定时任务创建」事件（已验证可点亮）',
  'Library_read': '上报「读资料库介绍」事件（已验证可点亮）',
  'template_5': '上报「使用模板创建任务」事件组 ×5（三账号实测点亮）',
  'playbook_prompt': '上报「灵感案例做同款发送 Prompt」事件组（三账号实测点亮）',
  'expert_5': '真实专家召唤+使用链 ×5（专家市场+真实 chat，三账号实测点亮）',
  'Expert_team_use_3': '真实专家团召唤+使用链 ×3（三账号实测点亮）',
  'Hp_Appearance': '设置主题 API + 皮肤生效事件（两账号实测点亮）',
  'Expert_lighthouse': '真实轻量云专家召唤+使用链（真实对话 requestId，两账号实测点亮）',
  'WorkBuddy_Valorant': '真实「无畏契约拼豆专家」召唤+使用链（真实对话 requestId，截止 11-15）',
  'expert_use_maidehao': '「中国电商运营专家」召唤+使用链（专家页搜索口径，截止 11-20，+50 分）',
  'expert_use_douyinyin': '「抖音策略师」召唤+使用链（专家页搜索口径，截止 11-20，+50 分）',
  'expert_use_shangjia_xuanchuan': '「商家宣传页与海报设计师」召唤+使用链（专家页搜索口径，截止 11-20，+50 分）',
  'expert_use_bowangwang': '「直播电商教练」召唤+使用链（专家页搜索口径，截止 11-20，+50 分）',
  'skill_1': '真实对话 + skill_info 技能加载事件（实测点亮）',
  'school_season': '校园日（小程序口径）：accept → mini 对话+activityId 上报 → 领奖（+100c+5e）',
  'Sequential_Tasks_1': '小程序首对话（小程序口径）：accept → mini 对话上报 → 领奖（+100c+5e）',
  'Sequential_Tasks_2': '小程序选专家对话（小程序口径）：市场专家 id → accept → expert_actual_use 上报 → 领奖（+200c+5e）',
  'Sequential_Tasks_3': '小程序五次对话（小程序口径）：accept → mini 对话上报 ×5（自动补差额）→ 领奖（+300c+5e）',
  'Sequential_Tasks_4': '小程序定时任务（预留，每日零点解锁一环）：accept → 定时任务创建事件 → 领奖（判据待解锁验证）',
  'Sequential_Tasks_5': '小程序使用 GLM5.2（预留）：accept → 带模型字段的 mini 对话上报 → 领奖（判据待解锁验证）',
  'Sequential_Tasks_6': '小程序十次对话（预留）：accept → mini 对话上报 ×target（自动补差额）→ 领奖',
  'Sequential_Tasks_7': '体验灵感功能（预留，疑 PC 口径）：accept → 灵感事件组（PC+mp 双形态）→ 领奖（判据待解锁验证）'
};
// autoTaskLabel 忽略大小写查一键完成任务表（报告 #18）：后端 autoActionFor 用
// EqualFold，前端精确匹配会让「上游改一下大小写」的码永远渲染成「接受」而不是
// 「一键完成」，两个入口行为分叉。
function autoTaskLabel(code) {
  if (!code) return '';
  if (AUTO_TASKS[code]) return AUTO_TASKS[code];
  const k = Object.keys(AUTO_TASKS).find(x => x.toLowerCase() === String(code).toLowerCase());
  return k ? AUTO_TASKS[k] : '';
}


/* 账号类型文案：按钮上显示「自动 / 企业 / 个人」，title 说明为什么可能是人工设的。 */
function entTypeLabel(s) {
  const o = s.enterprise_override || '';
  if (o === 'enterprise') return '类型：企业';
  if (o === 'personal') return '类型：个人';
  return s.enterprise ? '类型：企业（自动）' : '类型：个人（自动）';
}
function entTypeTip(s) {
  const o = s.enterprise_override || '';
  const base = '点击切换：自动判定 → 强制企业版 → 强制个人版 → 自动判定。\n' +
    '自动判据看上游客端的 account.type 与 enterpriseId —— 国服个人号常带默认租户的 ' +
    'enterpriseId，会被误判成企业版（签到 400、成长任务 403）。\n' +
    '覆盖值写入该账号的 auth 文件，重启与目录热重载后仍然有效。';
  if (o === 'enterprise') return base + '\n当前：强制企业版。';
  if (o === 'personal') return base + '\n当前：强制个人版。';
  return base + '\n当前：自动判定（结果为' + (s.enterprise ? '企业版' : '个人版') + '）。';
}

function openTasks(uid) {
  taskGen++;                  // 新一次打开 = 新一代（审查 W4F1-039），上一代的作业轮询自动失效
  taskUID = uid;
  $('taskWho').textContent = uid.slice(0, 16);
  openVeil('taskVeil', '#btnCloseTask');
  $('btnTaskReload').hidden = false;
  loadTasks();
  // 弹窗开着期间定时静默刷新：上游任务进度是分钟级聚合，30 秒一轮足够跟上，
  // 又不会让用户为了看到变化去点「重新加载」。标签页在后台不刷（弹窗忘了关时，
  // 国内号每轮是一次上游读）；typeof 守卫：前端测试在没有 document 的沙箱里求值这段。
  if (taskAutoTimer) clearInterval(taskAutoTimer);
  taskAutoTimer = setInterval(() => {
    if (taskUID === uid && !(typeof document !== 'undefined' && document.hidden)) loadTasks(true);
  }, 30000);
}
function closeTasks() {
  taskGen++;                  // 关闭即中止该弹窗的一切在途轮询（审查 W4F1-039）
  if (taskAutoTimer) clearInterval(taskAutoTimer);
  taskAutoTimer = null;
  $('taskVeil').classList.remove('on');
  taskUID = null;
  restoreFocus('taskVeil');
}
$('btnCloseTask').onclick = closeTasks;
// 手动点「重新查询」必须是非静默：直接挂 loadTasks 会把点击事件当成 silent 参数，
// 于是「查询中」不显示、失败也不报错 —— 看起来像按钮没反应。
$('btnTaskReload').onclick = () => loadTasks();

// 全部接受：把该账号未接受的任务一次性报名（幂等，跳过已接受/已领取）。
// 清空跳过名单（bug B7）：跳过名单此前只有 API 没有 UI 出口，而 409 文案却让用户
// 去点"任务中心「清空跳过名单」"（该界面已下线）—— 用户只能等 7 天或用 curl。
$('btnTaskSkipClear').onclick = async () => {
  if (!confirm('清空跳过名单？\n\n清空后，此前被判「反复无进展」的 (账号,任务) 会重新尝试；\n若它们本来就做不了，会再累积 3 次后重新进入跳过名单。')) return;
  try {
    const r = await api('tasks/skip', { method: 'POST', body: JSON.stringify({ clear: true }) });
    toast('已清空跳过名单（' + (r.cleared || 0) + ' 项）', 'ok');
    if (taskUID) loadTasks(); // 刷新当前账号的任务列表（跳过状态已变）
  } catch (e) { toast('清空失败：' + e.message, 'err'); }
};

$('btnTaskAcceptAll').onclick = async () => {
  if (!taskUID) return;
  const btn = $('btnTaskAcceptAll');
  btn.disabled = true; btn.textContent = '接受中…';
  try {
    const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/accept_all', { method: 'POST' });
    const n = r.accepted || 0;
    if (r.failed && r.failed.length) {
      toast(`已接受 ${n} 个，${r.failed.length} 个被上游拒绝（可重试）`, 'err');
    } else {
      toast(n ? `已接受 ${n} 个任务` : (r.message || '所有任务均已接受'), 'ok');
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { btn.disabled = false; btn.textContent = '全部接受'; loadTasks(); }
};

// 一键完成全部可自动任务（耗时较长：含真实对话，逐项回读验证）。
//
// 走异步形态：服务端受理后立刻 202 返回作业 ID，进度靠轮询单账号作业拿到。
// 同步形态会把这条连接占住几分钟 —— 浏览器同源连接有上限，批量点几个号就会
// 让整个面板刷不出数据（用户视角是「点了之后面板死了」）。旧服务端不支持
// async 参数时会直接回同步结果，这里按同一口径折算，不要求两端同版本。
$('btnTaskAutoAll').onclick = async () => {
  if (!taskUID) return;
  const btn = $('btnTaskAutoAll');
  if (!confirm('将依次执行：补报对话事件、领取 Buddy、glm-5.2 对话、尝试上报。\n过程约 1-2 分钟（含真实对话），确认继续？')) return;
  // 记下这一代弹窗（审查 W4F1-039）：关窗/换号后循环必须自己退出。
  const gen = taskGen;
  btn.disabled = true; btn.textContent = '执行中…';
  try {
    const base = 'accounts/' + encodeURIComponent(taskUID);
    const r = await api(base + '/tasks/auto_all?async=1', { method: 'POST' });
    let j = null;
    if (r.async) {
      for (let i = 0; i < 400; i++) {
        await new Promise(res => setTimeout(res, 3000));
        // 弹窗已关 / 已换账号：停止轮询（审查 W4F1-039）。finally 仍会恢复按钮，
        // 后端作业不受影响，只是不再有人盯进度。
        if (gen !== taskGen) return;
        const d = await api(base + '/tasks/job');
        j = d.job;
        if (!j) continue;
        const done = (j.completed || 0) + (j.failed || 0) + (j.skipped || 0);
        btn.textContent = `执行中 ${done}${j.total ? '/' + j.total : ''} 项`;
        if (j.status !== 'running') break;
      }
      if (!j) throw new Error('服务端没有返回作业记录，进度不可见（请看运行日志）');
      if (j.status === 'running') throw new Error('执行超过 20 分钟仍未结束，请到「作业历史」查看');
    } else {
      const rs = r.results || [];
      j = {
        status: rs.some(x => x.status === 'error') ? 'partial' : 'done',
        completed: rs.filter(x => x.status === 'done').length,
        skipped: rs.filter(x => x.status === 'skipped').length,
        failed: rs.filter(x => x.status === 'error').length,
        results: rs,
      };
    }
    const errN = j.failed || 0;
    toast(`执行完成：成功 ${j.completed || 0} 项，跳过 ${j.skipped || 0} 项${errN ? '，失败 ' + errN + ' 项' : ''}`, errN ? 'err' : 'ok');
    console.log('auto_all results:', j.results || j);
  } catch (e) { toast(e.message, 'err'); }
  finally { btn.disabled = false; btn.textContent = '一键完成可自动任务'; loadTasks(); }
};

async function loadTasks(silent) {
  if (!taskUID) return;
  // 序号 + 弹窗代数（审查 W4F1-043 / 039）：btnTaskReload、行内动作的 finally、
  // 「全部接受」的 finally、清空跳过名单后的刷新都能并发触发本函数 —— 后返回的旧
  // 任务列表会把刚领取的任务又显示成「可领取」。弹窗关闭后落地的那份同样丢弃。
  const seq = ++tasksSeq, gen = taskGen, uid = taskUID;
  const st = $('taskState'), tb = $('taskTable');
  // silent = 定时静默刷新：不闪「查询中」、失败也不清空表格 —— 轮询抖动不该把
  // 用户正在看的列表打空。手动刷新（按钮/行内动作的 finally）仍是可见的那一套。
  if (!silent) {
    st.hidden = false;
    st.className = 'state';
    st.innerHTML = '<span class="dots">查询中</span>';
    tb.hidden = true;
  }
  try {
    const d = await api('accounts/' + encodeURIComponent(uid) + '/tasks');
    if (seq !== tasksSeq || gen !== taskGen) return;   // 旧响应 / 弹窗已关：不写 DOM
    const list = d.tasks || [];
    // capabilities：国际区任务只读（accept/claim/automate 均为 false），按钮据此关掉，
    // 而不是让用户点了必然失败。message 里是「为什么只读」的一句话说明。
    const caps = d.capabilities || {};
    // 说明只在有内容时显示：空 div 也会占一行高度，弹窗会被推高。
    const msgEl = $('taskMsg');
    msgEl.textContent = d.message || '';
    msgEl.hidden = !d.message;
    if (!list.length) {
      // 静默刷新也可能第一次拿到空列表（任务刚领完）：状态行与表格一起换过来，
      // 否则旧行会留在表格里、和「暂无任务」同时显示。
      st.hidden = false;
      st.className = 'state';
      st.textContent = d.message || '该账号暂无任务';
      tb.hidden = true;
      return;
    }
    // 有进度或可领取的排前面，已领取沉底——一眼看到"现在该做什么"。
    list.sort((a, b) => (a.claimed - b.claimed) || (b.claimable - a.claimable) || String(a.task_code).localeCompare(String(b.task_code)));
    $('taskBody').innerHTML = list.map(t => {
      // 进度：current 可能缺失（0 或被上游省略）——用 ?? 兜底，避免渲染成 "undefined / N"
      const cur = t.current ?? 0, tgt = t.target ?? 0;
      const prog = tgt ? cur + ' / ' + tgt : (tgt === 0 && cur > 0 ? String(cur) : '—');
      const parts = [];
      if (t.credit) parts.push('+' + t.credit + ' 分');
      if (t.energy) parts.push('+' + t.energy + ' 能');
      if (t.reward_buddy) parts.push('Buddy');
      const reward = parts.length ? parts.join(' ') : '—';
      const badge = t.claimed ? '<span class="tag ok">已领取</span>'
        : t.claimable ? '<span class="tag warn">可领取</span>'
        : t.locked ? '<span class="tag mute">未解锁</span>'
        : t.accept_status === 'accepted' ? '<span class="tag mute">进行中</span>'
        : '<span class="tag mute">未接受</span>';
      const canAccept = caps.accept !== false, canClaim = caps.claim !== false, canAuto = caps.automate !== false;
      const acted = t.claimed || t.locked ? ''
        : t.claimable ? (canClaim ? '<button class="xs primary" data-t="claim" data-c="' + esc(t.task_code) + '">领取</button>' : '<span class="tag mute" title="国际区暂不支持领取">只读</span>')
        : autoTaskLabel(t.task_code) ? (canAuto ? '<button class="xs primary" data-t="auto" data-c="' + esc(t.task_code) + '" title="' + esc(autoTaskLabel(t.task_code)) + '">一键完成</button>' : '<span class="tag mute">只读</span>')
        : t.accept_status === 'accepted' ? ''
        : (canAccept ? '<button class="xs" data-t="accept" data-c="' + esc(t.task_code) + '">接受</button>' : '<span class="tag mute">只读</span>');
      // 操作指引（description/task_desc）挂 title 提示：如何完成交给用户看
      const tip = [t.title, t.task_desc || t.description, t.jump_url ? '跳转：' + t.jump_url : ''].filter(Boolean).join('\n');
      return '<tr title="' + esc(tip) + '"><td class="mark" aria-hidden="true"><i></i></td>' +
        '<td class="who"><div class="nm">' + esc(t.title || t.task_code) + '</div><div class="id">' + esc(t.task_code) + (t.tag ? ' · ' + esc(t.tag) : '') + '</div></td>' +
        '<td class="num" data-label="进度">' + esc(prog) + '</td>' +
        '<td class="num" data-label="奖励">' + esc(reward) + '</td>' +
        '<td data-label="状态">' + badge + '</td>' +
        '<td class="acts">' + acted + '</td></tr>';
    }).join('');
    st.hidden = true;
    tb.hidden = false;
  } catch (e) {
    if (seq !== tasksSeq || gen !== taskGen) return;   // 旧请求的失败别覆盖最新一次结果
    if (silent) return;   // 静默刷新失败：保留上一份列表，别把界面打空
    st.className = 'state err';
    st.textContent = e.message;
  }
}

$('taskBody').addEventListener('click', async ev => {
  const b = ev.target.closest('button[data-t]');
  if (!b || !taskUID) return;
  const kind = b.dataset.t, code = b.dataset.c;
  b.disabled = true;
  try {
    if (kind === 'auto') {
      // 一键完成：后端执行动作 → 回读进度 → 汇报（耗时可到分钟级，含真实对话）
      b.textContent = '执行中…';
      const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/auto', {
        method: 'POST', body: JSON.stringify({ task_code: code })
      });
      if (r.skipped) {
        toast(r.message || '已跳过', 'ok');
      } else {
        // 回读失败时 progress_after 是空串，与 "3/5" 不等会被判成「有进展」并弹绿色
        // （报告 #12）。后端新增 progress_unknown 标记，这里优先认它。
        const advanced = !r.progress_unknown && r.progress_before !== r.progress_after;
        let msg = r.message || '已执行';
        if (r.progress_after) msg += `（进度 ${r.progress_before} → ${r.progress_after}）`;
        if (r.claimed) msg += '，奖励已自动到账';
        else if (r.claimable) msg += r.claim_error ? '，可点「领取」重试' : '';
        else if (r.attempt && !advanced) msg += '；进度未动，该任务可能需要官方客户端';
        toast(msg, (r.claimed || advanced) ? 'ok' : 'err');
      }
      loadOverview(true);
    } else {
      const path = 'accounts/' + encodeURIComponent(taskUID) + '/tasks/' + (kind === 'claim' ? 'claim' : 'accept');
      const body = kind === 'claim' ? { task_code: code } : { task_codes: [code] };
      await api(path, { method: 'POST', body: JSON.stringify(body) });
      toast(kind === 'claim' ? '已领取奖励' : '已接受任务', 'ok');
      if (kind === 'claim') loadOverview(true);
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { loadTasks(); }
});

/* ── 实时任务（任务中心）─────────────────────────────────────────────
   数据源：GET /panel/api/tasks/live（后端按 TTL 缓存，一行一个账号；只有还有事可做
   的账号才带任务表）。为什么要这块：账号任务弹窗只在打开时拉一次，而本仓 v1.23.0
   下线了旧的「扫描待办 / 执行队列」界面 —— 面板上根本没有全局任务进度；这里进页面
   就自动拉、按间隔自动刷。

   轮询只在「本页可见 + 浏览器在前台」时跑：切走就停，避免后台标签页把上游当靶子练。
   启动只由 go() 在进入本页时调一次 —— 5 秒全局轮询（refreshVisible）只刷账号池 /
   日志 / 余额，挂在那里会让用户选的间隔与「关」全部失效。 */
// 一轮 = 每个启用账号一次上游 GET：默认 2 分钟，可选档位都不低于后端缓存 TTL
// （1 分钟），再密只是读缓存。
const LIVE_EVERY_CHOICES = [0, 60, 120, 300];
let liveTimer = null, liveEvery = 120, liveLoading = false, liveRetry = null, liveLastKey = '';

// liveTaskRow 把一条上游任务折成一行：状态徽标 + 标题/任务码 + 进度 + 奖励。
// 返回对象而不是 HTML：渲染只在 liveRowHTML 里做一次（先渲染成 HTML 再当行对象
// 喂给渲染函数，整行会变成空白 + "undefined"）。
function liveTaskRow(t) {
  const cur = t.current ?? 0, tgt = t.target ?? 0;
  const prog = tgt > 0 ? cur + '/' + tgt : (cur > 0 ? String(cur) : '');
  const parts = [];
  if (t.credit) parts.push('+' + t.credit + ' 分');
  if (t.energy) parts.push('+' + t.energy + ' 能');
  if (t.reward_buddy) parts.push('Buddy');
  const tip = [t.title, t.task_desc || t.description, t.jump_url ? '跳转：' + t.jump_url : ''].filter(Boolean).join('\n');
  return {
    code: t.task_code,
    title: t.title || t.task_code || '(未命名任务)',
    prog,
    reward: parts.join(' '),
    tip,
    badge: t.claimed ? ['已领取', 'ok']
      : t.claimable ? ['可领取', 'warn']
      : t.locked ? ['未解锁', 'mute']
      : t.accept_status === 'accepted' ? ['进行中', 'mute']
      : ['未接受', 'info'],
  };
}
function liveRowHTML(r) {
  return '<div class="live-row" title="' + esc(r.tip) + '">' +
    '<span class="tag ' + r.badge[1] + '">' + r.badge[0] + '</span>' +
    '<span class="t">' + esc(r.title) + '<i class="id">' + esc(r.code) + '</i></span>' +
    (r.prog ? '<span class="p">' + esc(r.prog) + '</span>' : '') +
    (r.reward ? '<span class="p">' + esc(r.reward) + '</span>' : '') +
    '</div>';
}
function liveSummary(accts, d) {
  if (!accts.length) return '';
  let pending = 0, claimable = 0;
  accts.forEach(a => { pending += a.pending || 0; claimable += a.claimable || 0; });
  return accts.length + ' 个账号 · ' + pending + ' 待办 · ' + claimable + ' 可领 · ' +
    ((d && d.age_sec) ? d.age_sec + ' 秒前' : '刚更新') + (d && d.refreshing ? ' · 更新中' : '');
}
function renderLiveTasks(d) {
  const list = $('liveList'), empty = $('liveEmpty'), note = $('liveNote');
  const accts = (d && d.accounts) || [];
  // 数据没变就不重画：账号多时一轮是几百个分组，每个间隔重建一遍 DOM 纯属浪费，
  // 还会冲掉用户正在选中的文字。age_sec / cached 每次都变，不进比较。
  const key = JSON.stringify(accts);
  note.hidden = true;   // 上一轮失败的提示在恢复后要收起，包括「数据没变」的早退分支
  if (key === liveLastKey && list.innerHTML) {
    $('liveSummary').textContent = liveSummary(accts, d);
    return;
  }
  liveLastKey = key;
  const groups = accts.filter(a => (a.tasks || []).length || a.error).map(a => {
    const nick = a.nickname || String(a.uid).slice(0, 8);
    const cnt = a.error ? '查询失败'
      : (a.pending || 0) + ' 待办 · ' + (a.claimable || 0) + ' 可领 · ' + (a.claimed || 0) + ' 已领';
    const rows = a.error
      ? '<div class="live-row bad"><span class="tag bad">出错</span><span class="t">' + esc(a.error) + '</span></div>'
      : (a.tasks || []).map(liveTaskRow).map(liveRowHTML).join('');
    return '<div class="live-grp"><header><span class="nm">' + esc(nick) + '</span>' +
      '<span class="cnt">' + esc(cnt) + '</span><span class="grow"></span>' +
      '<button class="xs" data-live-uid="' + esc(a.uid) + '">打开任务</button></header>' + rows + '</div>';
  });
  if (!groups.length) {
    list.innerHTML = '';
    empty.hidden = false;
    // 有账号却没有分组 = 全部领完了（只有待办 / 可领 / 查询失败的号才带任务表或错误）
    empty.textContent = accts.length ? '任务都领完了：没有待办、可领或查询失败的账号。'
      : (d && d.refreshing) ? '首轮查询中：账号多时第一轮要一会儿，查完会自动显示。'
      : '还没有数据：点「立即刷新」拉一次。';
    $('liveSummary').textContent = liveSummary(accts, d);
    return;
  }
  empty.hidden = true;
  list.innerHTML = groups.join('');
  $('liveSummary').textContent = liveSummary(accts, d);
}
async function loadLiveTasks(fresh) {
  if (liveLoading) return;
  liveLoading = true;
  const btn = $('btnLiveReload');
  if (btn) btn.disabled = true;
  if (liveRetry) { clearTimeout(liveRetry); liveRetry = null; }
  try {
    const d = await api('tasks/live' + (fresh ? '?fresh=1' : ''));
    renderLiveTasks(d);
    // 后台那一轮还没跑完（返回的是上一份快照，可能是空的）：几秒后再取一次，不等下一个
    // 轮询间隔，否则卡片总比数据慢一个间隔。这只是读服务端缓存，不产生上游请求；
    // 一轮结束 refreshing 变 false 就停。
    if (d && d.refreshing) {
      liveRetry = setTimeout(() => { liveRetry = null; if (liveVisible()) loadLiveTasks(false); }, 8000);
    }
  } catch (e) {
    const note = $('liveNote');
    note.hidden = false;
    note.className = 'state err';
    note.textContent = '实时任务查询失败：' + e.message;
  } finally {
    liveLoading = false;
    if (btn) btn.disabled = false;
  }
}
// liveVisible 本页在前台才轮询：切走视图、切到别的标签页都算不可见。
function liveVisible() { return view === 'tasks' && !(typeof document !== 'undefined' && document.hidden); }
function liveTasksTick() {
  if (!liveVisible()) return;
  loadLiveTasks(false);
}
let liveVisBound = false;
function startLiveTasks() {
  // 可见性监听只绑一次，且放在这里而不是模块顶层：前端测试会把这一段单独切到
  // 没有 document 的沙箱里求值，顶层绑定会直接 ReferenceError。
  if (!liveVisBound && typeof document !== 'undefined' && document.addEventListener) {
    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && view === 'tasks') loadLiveTasks(false);
    });
    liveVisBound = true;
  }
  loadLiveTasks(false);
  if (liveTimer) clearInterval(liveTimer);
  liveTimer = null;
  if (liveEvery > 0) liveTimer = setInterval(liveTasksTick, liveEvery * 1000);
}
if ($('liveEvery')) {
  $('liveEvery').value = String(liveEvery);
  $('liveEvery').onchange = ev => {
    liveEvery = Number(ev.target.value) || 0;
    try { localStorage.setItem('wb2api.liveEvery', String(liveEvery)); } catch (e) { /* 隐私模式 */ }
    if (liveTimer) clearInterval(liveTimer);
    liveTimer = liveEvery > 0 ? setInterval(liveTasksTick, liveEvery * 1000) : null;
  };
  // typeof 守卫同上：前端测试会把这一段单独切出来在无 localStorage 的沙箱里求值。
  const savedRaw = typeof localStorage !== 'undefined' ? localStorage.getItem('wb2api.liveEvery') : null;
  if (savedRaw !== null && savedRaw !== '') {
    const saved = Number(savedRaw);
    if (LIVE_EVERY_CHOICES.includes(saved)) { liveEvery = saved; $('liveEvery').value = String(saved); }
  }
}
if ($('btnLiveReload')) $('btnLiveReload').onclick = () => loadLiveTasks(true);
if ($('liveList')) {
  $('liveList').addEventListener('click', ev => {
    const b = ev.target.closest('button[data-live-uid]');
    if (b) openTasks(b.dataset.liveUid);
  });
}

/* ── 开学季任务单元（账号详情的任务弹窗用）───────────────────────── */
// 开学季任务单元：✓ 已领（绿）｜◐ x/y 进行中（琥珀）｜○ 未做（灰）
function staskHTML(t) {
  if (!t) return '<span class="stask todo"><span class="mark">·</span>—</span>';
  if (t.status === 'claimed') return '<span class="stask ok"><span class="mark">✓</span>已领</span>';
  if (t.status === 'completed') return '<span class="stask warn"><span class="mark">◆</span>可领</span>';
  if (t.status === 'in_progress') {
    // progress / target_count 来自上游，必须 esc（审查 W4F1-044）：本函数其余分支
    // 都是常量，只有这一处把服务端原值插进 innerHTML。
    const fr = t.target_count ? '<span class="fr">' + esc(t.progress) + '/' + esc(t.target_count) + '</span>' : '';
    return '<span class="stask warn"><span class="mark">◐</span>' + fr + '</span>';
  }
  return '<span class="stask todo"><span class="mark">○</span>未做</span>';
}
const LUCK_SVG = '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><path d="M3.2 5.2 5 1.8l3 2.4 3-2.4 1.8 3.4-1.4 2.6 1.4 2.6-3.4 2.2H6l-3.4-2.2 1.4-2.6z" opacity=".9"/><circle cx="8" cy="9" r="1.1" fill="currentColor" stroke="none"/></svg>';
const SCHOOL_TITLES = {
  share_invite: '分享活动 +100c', desktop_chat_1_time: '桌面端体验 +100c（单次）',
  chat_3_times: '和 AI 对话 3 次 +50c', expert_use: '召唤开学季专家 +50c',
  task_student_verify: '学生认证 +100c（需真实认证，不做）',
};

/* ── 精简 QR 编码器（券码二维码用）────────────────────────────────────
   规格子集：byte 模式、ECC L、版本 1-5（全部单纠错块，免块交织）、固定掩码 0。
   完整性：规范允许任选掩码（解码器按格式信息位自行去掩码），固定掩码不影响
   可扫描性；已用 python qrcode 库对多输入多版本做逐像素交叉验证（强制 byte
   模式 + mask 0，5/5 全部 diff=0）。面板 CSP 只允许 self，外链 QR 服务不可用。 */
// qr_gen.js —— 精简 QR 编码器（浏览器用 + node 可跑交叉验证）
// 规格子集：byte 模式、ECC L、版本 1-5（全部单纠错块，免块交织）、固定掩码 0。
// 完整性说明：规范允许编码器任选掩码（解码器按格式信息位自行去掩码），
// 固定掩码不影响可扫描性；券码为短文本，v1-5（26 字节起）绰绰有余。

// GF(256) 对数/指数表（本原多项式 0x11d）
const QR_EXP = new Array(512), QR_LOG = new Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) { QR_EXP[i] = x; QR_LOG[x] = i; x <<= 1; if (x & 0x100) x ^= 0x11d; }
  for (let i = 255; i < 512; i++) QR_EXP[i] = QR_EXP[i - 255];
})();
const gmul = (a, b) => (a && b) ? QR_EXP[QR_LOG[a] + QR_LOG[b]] : 0;

// 各版本参数（下标 = 版本-1）：[数据码字总数, 每块纠错码字数, 块数]，ECC L。
// v1-5 单块（免交织）；v6 两块相等各 68 数据字。授权链接约 108 字节，v5 上限 106
// 差两个字节，正好卡在版本边界上，所以必须补 v6。
const QR_V = [[19, 7, 1], [34, 10, 1], [55, 15, 1], [80, 20, 1], [108, 26, 1], [136, 18, 2], [156, 20, 2], [194, 24, 2], [232, 30, 2]];
// 对齐图案中心坐标（v2+；与定位图案重叠的位置在放置时跳过）
const QR_ALIGN = [[], [6, 18], [6, 22], [6, 26], [6, 30], [6, 34], [6, 22, 38], [6, 24, 42], [6, 26, 46]];
const QR_MASK = (r, c) => (r + c) % 2 === 0; // 掩码模式 0

// 生成多项式（最高次系数在前，g[0] 恒为 1）
function qrGenPoly(deg) {
  let g = [1];
  for (let i = 0; i < deg; i++) {
    const a = QR_EXP[i], ng = new Array(g.length + 1).fill(0);
    ng[0] = g[0];
    for (let j = 1; j < g.length; j++) ng[j] = g[j] ^ gmul(a, g[j - 1]);
    ng[g.length] = gmul(a, g[g.length - 1]);
    g = ng;
  }
  return g;
}

// Reed-Solomon 求余（综合除法），返回 deg 个纠错码字
function rsRem(data, deg) {
  const g = qrGenPoly(deg);
  const res = data.concat(new Array(deg).fill(0));
  for (let i = 0; i < data.length; i++) {
    const f = res[i];
    if (f) for (let j = 0; j < g.length; j++) res[i + j] ^= gmul(g[j], f);
  }
  return res.slice(data.length);
}

// 文本 → 码字流（byte 模式：0100 + 8 位计数 + 数据 + 终止符 + 0xEC/0x11 填充）
function qrDataCodewords(text, dataCap) {
  const bytes = Array.from(new TextEncoder().encode(text));
  const bits = [];
  const push = (val, n) => { for (let i = n - 1; i >= 0; i--) bits.push((val >> i) & 1); };
  push(4, 4);            // byte 模式
  push(bytes.length, 8); // v1-9 计数 8 位
  for (const b of bytes) push(b, 8);
  const cap = dataCap * 8;
  push(0, Math.min(4, cap - bits.length));   // 终止符
  while (bits.length % 8) bits.push(0);
  const out = [];
  for (let i = 0; i < bits.length; i += 8) {
    let v = 0; for (const b of bits.slice(i, i + 8)) v = (v << 1) | b;
    out.push(v);
  }
  for (let p = 0; out.length < dataCap; p ^= 1) out.push(p ? 0x11 : 0xEC);
  return out;
}

// 主入口：text → 布尔矩阵（true=深色模块）
function qrMatrix(text) {
  const bytes = Array.from(new TextEncoder().encode(text));
  // 版本选择：需求 ≈ 2 码字头 + 文本长度，取首个放得下的版本
  let ver = 0;
  for (let v = 0; v < QR_V.length; v++) { if (bytes.length + 2 <= QR_V[v][0]) { ver = v + 1; break; } }
  if (!ver) throw new Error('QR: text too long (>' + (QR_V[QR_V.length - 1][0] - 2) + ' bytes)');
  const [dataCap, ecCap, nblk] = QR_V[ver - 1];
  const n = 17 + 4 * ver;

  const M = Array.from({ length: n }, () => new Array(n).fill(false));
  const F = Array.from({ length: n }, () => new Array(n).fill(false)); // 功能模块占位

  const setF = (r, c, v) => { M[r][c] = v; F[r][c] = true; };
  // 定位图案 + 分隔带
  const finder = (r0, c0) => {
    for (let r = -1; r <= 7; r++) for (let c = -1; c <= 7; c++) {
      const rr = r0 + r, cc = c0 + c;
      if (rr < 0 || cc < 0 || rr >= n || cc >= n) continue;
      const dark = r >= 0 && r <= 6 && c >= 0 && c <= 6 && (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
      setF(rr, cc, dark);
    }
  };
  finder(0, 0); finder(0, n - 7); finder(n - 7, 0);
  // 校正图形（仅贯穿两定位图案之间：8..n-9，不得覆盖定位图案本体）
  for (let r = 8; r <= n - 9; r++) setF(r, 6, r % 2 === 0);
  for (let c = 8; c <= n - 9; c++) setF(6, c, c % 2 === 0);
  // 对齐图案（v2+，只跳过与三个定位图案重叠的位置；v7+ 的中心会落在贯穿线上，
  // 那时按 F 判定会整块漏掉，所以判据只看是否压到定位图案的 9×9 区域）
  const align = QR_ALIGN[ver - 1] || [];
  const hitsFinder = (r, c) =>
    (r <= 8 && c <= 8) || (r <= 8 && c >= n - 9) || (r >= n - 9 && c <= 8);
  for (const ar of align) for (const ac of align) {
    if (hitsFinder(ar, ac)) continue;
    for (let r = -2; r <= 2; r++) for (let c = -2; c <= 2; c++)
      setF(ar + r, ac + c, Math.max(Math.abs(r), Math.abs(c)) !== 1);
  }
  // 暗模块 + 格式信息（ECC L=01，掩码 0）——BCH(15,5) + 0x5412 异或。
  // 位序遵循规范（与 python qrcode 逐位对齐验证）：bit i 从 LSB 起数，
  // 副本一走左上角 L 形、副本二走右下 L 形。
  let fmt = (1 << 3) | 0; // L<<3 | mask
  let rem = fmt << 10;
  for (let i = 14; i >= 10; i--) if ((rem >> i) & 1) rem ^= 0x537 << (i - 10);
  fmt = ((fmt << 10) | rem) ^ 0x5412; // 15 位
  const fb = i => (fmt >> i) & 1;
  // 副本一（左上）：位 0..5 → (i,8)；6 → (7,8)；7 → (8,8)
  for (let i = 0; i <= 5; i++) setF(i, 8, !!fb(i));
  setF(7, 8, !!fb(6)); setF(8, 8, !!fb(7));
  // 副本一续 + 副本二（右下）：位 8..14 → (n-15+i, 8)；位 0..7 → (8, n-1-i)；8 → (8,7)；9..14 → (8,14-i)
  for (let i = 8; i <= 14; i++) setF(n - 15 + i, 8, !!fb(i));
  for (let i = 0; i <= 7; i++) setF(8, n - 1 - i, !!fb(i));
  setF(8, 7, !!fb(8));
  for (let i = 9; i <= 14; i++) setF(8, 14 - i, !!fb(i));
  // 暗模块（恒为深色，位于副本一垂直段末端）
  setF(n - 8, 8, true);
  // 版本信息块（v7+ 必填，18 位 BCH(6,18) 多项式 0x1F25，两份副本：
  // 右上 6×3 与左下转置位置）。低版本没有这块，多写会破坏数据区。
  if (ver >= 7) {
    let vi = ver << 12;
    for (let i = 17; i >= 12; i--) if ((vi >> i) & 1) vi ^= 0x1F25 << (i - 12);
    vi = (ver << 12) | (vi & 0xFFF);
    for (let i = 0; i < 18; i++) {
      const bit = ((vi >> i) & 1) === 1;
      setF((i / 3) | 0, n - 11 + i % 3, bit);
      setF(n - 11 + i % 3, (i / 3) | 0, bit);
    }
  }

  // 数据码字 + 纠错码字 → 位流
  const dcw = qrDataCodewords(text, dataCap);
  // 分块独立算纠错，再按规范交织：先逐列取数据字，再逐列取纠错字（单块时即原顺序）
  const per = dataCap / nblk;
  const blk = Array.from({ length: nblk }, (_, i) => dcw.slice(i * per, (i + 1) * per));
  const ecs = blk.map(b => rsRem(b, ecCap));
  const cw = [];
  for (let i = 0; i < per; i++) for (const b of blk) cw.push(b[i]);
  for (let i = 0; i < ecCap; i++) for (const e of ecs) cw.push(e[i]);
  const bits = [];
  for (const b of cw) for (let i = 7; i >= 0; i--) bits.push((b >> i) & 1);

  // 蛇形放置（成对列，从右向左，跳过第 6 列），写数据时直接异或掩码
  let bi = 0, up = true;
  for (let x = n - 1; x > 0; x -= 2) {
    if (x === 6) x--;
    for (let i = 0; i < n; i++) {
      const r = up ? n - 1 - i : i;
      for (const c of [x, x - 1]) {
        if (F[r][c]) continue;
        const bit = bi < bits.length ? bits[bi++] : 0;
        M[r][c] = bit ? !QR_MASK(r, c) : QR_MASK(r, c);
      }
    }
    up = !up;
  }
  return M;
}

// 矩阵 → SVG（quiet zone 4 模块）
function qrSVG(M, px) {
  const n = M.length, q = 4, total = n + q * 2;
  let s = '<svg viewBox="0 0 ' + total + ' ' + total + '" width="' + px + '" height="' + px + '" shape-rendering="crispEdges" role="img" style="background:#fff">';
  for (let r = 0; r < n; r++) for (let c = 0; c < n; c++)
    if (M[r][c]) s += '<rect x="' + (c + q) + '" y="' + (r + q) + '" width="1" height="1"/>';
  return s + '</svg>';
}

/* ── 剪贴板复制（clipboard API 只在 secure context 可用，降级 execCommand）── */
/* copyText：clipboard API 只在 secure context（https/localhost）可用，
   远程 http 面板会拿不到 navigator.clipboard → 降级 execCommand。 */
function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) return navigator.clipboard.writeText(text);
  return new Promise((resolve, reject) => {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.cssText = 'position:fixed;opacity:0';
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand('copy') ? resolve() : reject(new Error('copy failed')); }
    catch (e) { reject(e); }
    finally { ta.remove(); }
  });
}



/* ── 用量 ─────────────────────────────────────────────────────────── */
/* 图表用原生 SVG 手绘：面板是 go:embed 单文件、无构建步骤，引入图表库
   就得带上打包器，得不偿失。这里只需要堆叠柱状图，二十行足够。 */

function fmtTok(n) {
  n = Number(n || 0);
  if (typeof tokenUnitStyle !== 'undefined' && tokenUnitStyle === 'zh') {
    if (n >= 1e16) return (n / 1e16).toFixed(2) + '亿亿';
    if (n >= 1e12) return (n / 1e12).toFixed(2) + '万亿';
    if (n >= 1e8) return (n / 1e8).toFixed(2) + '亿';
    if (n >= 1e4) return (n / 1e4).toFixed(1) + '万';
    return String(n);
  }
  if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B';
  if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M';
  if (n >= 1e3) return (n / 1e3).toFixed(1) + 'k';
  return String(n);
}
function fmtMs(ms) {
  ms = Number(ms || 0);
  if (!ms) return '—';
  if (ms >= 1000) return (ms / 1000).toFixed(2) + 's';
  return Math.round(ms) + 'ms';
}
function fmtRate(r) { return r ? Number(r).toFixed(1) + ' tok/s' : '—'; }
function trimFixed(s) {
  if (!String(s).includes('.')) return String(s);
  return String(s).replace(/0+$/, '').replace(/\.$/, '');
}
function fmtCredit(n) {
  const v = Number(n || 0);
  if (!Number.isFinite(v)) return '—';
  return trimFixed(v.toFixed(2));
}
function fmtCreditRatio(v, samples, tokens) {
  if (!samples || !tokens) return '—';
  const n = Number(v || 0);
  if (!Number.isFinite(n)) return '—';
  return trimFixed(n.toFixed(4)) + ' / 1M';
}
function fmtModelRate(rate) {
  const s = String(rate || '').trim();
  return s ? 'x' + s : '—';
}

/* usKpi 用量页的指标卡。比账号池的 .stat 多两样：语义色轨（cls）与副标题（sub，
   放"占比 / 均速率"这类解释性数字）；bar 是卡片内的构成条 HTML，只有需要时才传。 */
function usKpi(v, k, cls, sub, bar, act) {
  const actAttr = act
    ? ' data-kpi-act="' + esc(act) + '" style="cursor:pointer" title="点击切换单位（英文 / 中文数量级）"'
    : '';
  return '<div class="kpi ' + (cls || '') + '"' + actAttr + '>' +
    '<div class="k">' + esc(k) + '</div>' +
    '<div class="v">' + esc(v) + '</div>' +
    (bar || '') +
    (sub ? '<div class="s">' + esc(sub) + '</div>' : '') +
    '</div>';
}

/* usMixBar prompt/completion 占比条。宽度按百分比而不是固定像素：表列宽随窗口变化，
   像素宽度在窄屏会溢出、宽屏又显得没信息。 */
function usMixBar(prompt, completion, total) {
  const t = Number(total || 0);
  if (!t) return '';
  const pp = Math.max(0, Math.min(100, Number(prompt || 0) / t * 100));
  const pc = Math.max(0, Math.min(100, Number(completion || 0) / t * 100));
  return '<span class="us-mix" title="prompt（输入）' + pp.toFixed(1) + '% · completion（输出）' + pc.toFixed(1) + '%">' +
    '<i class="p" style="width:' + pp.toFixed(2) + '%"></i>' +
    '<i class="c" style="width:' + pc.toFixed(2) + '%"></i>' +
    '</span>';
}

/* usPct 占比文案（0 值不显示 "0.0%"，直接 —，避免一行全是零）。 */
function usPct(part, total) {
  const t = Number(total || 0);
  if (!t) return '—';
  return (Number(part || 0) / t * 100).toFixed(1) + '%';
}

/* usRow 生成一行。mid 是插在「名称」之后、请求数之前的额外单元格（如「域」列）。
   withPerf 控制延迟/速率两列；列开关显式传入，避免调用方改动后与表头错列。 */
function usRow(name, sub, a, mid, withPerf, nameHtml) {
  // nameHtml 是**已转义**的 HTML（remarkNameWithUID 的输出）；缺省时退回 esc(name)。
  return '<tr>' +
    '<td class="mark" aria-hidden="true"></td>' +
    '<td>' + (nameHtml || esc(name)) + (sub ? '<div class="note">' + esc(sub) + '</div>' : '') + '</td>' +
    (mid || '') +
    '<td class="num">' + fmtTok(a.requests) + '</td>' +
    '<td class="num">' + (a.errors ? '<span style="color:var(--warn)">' + fmtTok(a.errors) + '</span>' : '—') + '</td>' +
    '<td class="num">' + fmtTok(a.prompt_tokens) + '</td>' +
    '<td class="num">' + fmtTok(a.completion_tokens) + '</td>' +
    '<td class="num">' + fmtTok(a.total_tokens) +
      usMixBar(a.prompt_tokens, a.completion_tokens, a.total_tokens) + '</td>' +
    (withPerf
      ? '<td class="num">' + fmtMs(a.avg_latency_ms) + '</td>' +
        '<td class="num">' + fmtRate(a.avg_tokens_per_second) + '</td>'
      : '') +
    '</tr>';
}

/* ── 用量明细：三个维度共用一张表 + 页内切换 ──────────────────────────
   账号 / 模型 / 域三张表此前各自占一个 box，页面纵向拉得很长且表头结构几乎一样。
   现在合成一个 box：表头由维度定义生成，行渲染复用 usRow，切换零请求。 */
const US_DIMS = {
  account: { key: 'by_account', title: '账号', withRealm: true, withPerf: true, span: 10 },
  model: { key: 'by_model', title: '模型', withRealm: false, withPerf: false, span: 7 },
  realm: { key: 'by_realm', title: 'realm', withRealm: false, withPerf: false, span: 7 },
};

// usSortRows 按当前排序字段降序（默认合计 Token，最大者最相关）。
function usSortRows(rows, sort) {
  const out = rows.slice();
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  const val = a => sort === 'requests' ? num(a.requests)
    : sort === 'errors' ? num(a.errors)
    : sort === 'latency' ? num(a.avg_latency_ms)
    : num(a.total_tokens);
  out.sort((a, b) => val(b) - val(a));
  return out;
}

function usDimHead(dim) {
  const m = US_DIMS[dim] || US_DIMS.account;
  return '<tr><th class="mark" aria-hidden="true"></th><th>' + esc(m.title) + '</th>' +
    (m.withRealm ? '<th>域</th>' : '') +
    '<th class="num">请求</th><th class="num">失败</th>' +
    '<th class="num">Prompt</th><th class="num">Completion</th><th class="num">合计</th>' +
    (m.withPerf ? '<th class="num">均延迟</th><th class="num">均速率</th>' : '') +
    '</tr>';
}

/* usTabsHtml 维度切换按钮（带条数徽标）。整段 innerHTML 重写而不是逐个改 class：
   容器的 click 监听是委托式的，换掉子节点不会丢事件，代码也更短。 */
function usTabsHtml(dims, active, counts) {
  return dims.map(([k, label]) => {
    const n = counts ? counts[k] : null;
    return '<button data-dim="' + k + '"' + (k === active ? ' class="on"' : '') + '>' +
      esc(label) + (n == null ? '' : '<span class="cnt">' + n + '</span>') + '</button>';
  }).join('');
}

const US_DIM_TABS = [['account', '按账号'], ['model', '按模型'], ['realm', '按域']];

function renderUsageDim() {
  const d = usageData || {};
  const m = US_DIMS[usDim] || US_DIMS.account;
  const rows = usSortRows(d[m.key] || [], usSort);
  $('usDimTabs').innerHTML = usTabsHtml(US_DIM_TABS, usDim, {
    account: (d.by_account || []).length,
    model: (d.by_model || []).length,
    realm: (d.by_realm || []).length,
  });
  $('usDimHead').innerHTML = usDimHead(usDim);
  $('usDimBody').innerHTML = rows.map(x => {
    const isAcct = usDim === 'account';
    const uid8 = String(x.key || '').slice(0, 8);
    // 账号行：主文本「备注 / 昵称 / uid8」三档回落，另挂 uid8 虚体保证能定位；
    // 副行只在有备注时放昵称——没备注时主文本已经是昵称，副行再写一遍是重复。
    return usRow(isAcct ? uid8 : x.key,
      isAcct ? (remarkOf(x.key) ? (x.extra || '') : '') : '',
      x,
      isAcct ? '<td class="num">' + esc(x.realm || '') + '</td>' : '',
      m.withPerf,
      isAcct ? remarkNameWithUID(x.key, esc(uid8)) : '');
  }).join('') || '<tr><td colspan="' + m.span + '" class="empty">暂无数据</td></tr>';
  $('usDimNote').textContent = rows.length + ' 行 · 请求数含失败尝试';
}

/* 积分扣除：按账号 / 按模型两个维度共用一张表（同上，两个 box 合成一个）。 */
function usCreditHead(dim) {
  return dim === 'model'
    ? '<tr><th class="mark" aria-hidden="true"></th><th>模型</th><th>积分倍率</th>' +
      '<th class="num">请求</th><th class="num">扣除积分</th>' +
      '<th class="num">有效样本 Token</th><th class="num">积分 / 1M Token</th><th class="num">缓存命中率</th></tr>'
    : '<tr><th class="mark" aria-hidden="true"></th><th>账号</th>' +
      '<th class="num">请求</th><th class="num">扣除积分</th>' +
      '<th class="num">有效样本 Token</th><th class="num">积分 / 1M Token</th><th class="num">缓存命中率</th></tr>';
}

/* 缓存命中率（issue #92）：颜色即健康度——≥90% 绿 / 80–90% 黄 / <80% 红，
   样本不足灰。title 带命中/未命中绝对量，供逐项核对。 */
function cacheRateCell(hit, miss) {
  const h = Number(hit || 0), m = Number(miss || 0), total = h + m;
  if (!total) return '<span class="muted">—</span>';
  const pct = h / total * 100;
  const color = pct >= 90 ? 'var(--ok)' : (pct >= 80 ? 'var(--warn)' : 'var(--bad)');
  const txt = trimFixed(pct.toFixed(1)) + '%';
  return '<span style="color:' + color + '" title="命中 ' + fmtTok(h) + ' / 未命中 ' + fmtTok(m) + ' tok">' + txt + '</span>';
}

function renderCreditDim() {
  const d = usageData || {};
  $('usCreditHead').innerHTML = usCreditHead(usCreditDim);
  const empty = '暂无积分扣除记录；升级前仅含 Token 的历史不会伪造积分。';
  if (usCreditDim === 'model') {
    const models = d.credit_by_model || [];
    $('usCreditBody').innerHTML = models.map(row =>
      '<tr>' +
        '<td class="mark" aria-hidden="true"></td>' +
        '<td>' + esc(row.key || '—') + '</td>' +
        '<td>' + esc(fmtModelRate(row.rate)) + '</td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtCredit(row.credits) + '</td>' +
        '<td class="num">' + fmtTok(row.credit_tokens) + '</td>' +
        '<td class="num">' + fmtCreditRatio(row.credits_per_1m_tokens, row.credit_samples, row.credit_tokens) + '</td>' +
        '<td class="num">' + cacheRateCell(row.cache_hit_tokens, row.cache_miss_tokens) + '</td>' +
      '</tr>'
    ).join('') || '<tr><td colspan="8" class="empty">' + empty + '</td></tr>';
  } else {
    const accounts = d.credit_by_account || [];
    $('usCreditBody').innerHTML = accounts.map(row => {
      const uid = String(row.key || '');
      const account = row.nickname || uid.slice(0, 8) || '—';
      return '<tr>' +
        '<td class="mark" aria-hidden="true"></td>' +
        '<td>' + esc(account) + '<div class="note">' + esc(row.realm || '') + ' · ' + esc(uid.slice(0, 8)) + '</div></td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtCredit(row.credits) + '</td>' +
        '<td class="num">' + fmtTok(row.credit_tokens) + '</td>' +
        '<td class="num">' + fmtCreditRatio(row.credits_per_1m_tokens, row.credit_samples, row.credit_tokens) + '</td>' +
        '<td class="num">' + cacheRateCell(row.cache_hit_tokens, row.cache_miss_tokens) + '</td>' +
        '</tr>';
    }).join('') || '<tr><td colspan="9" class="empty">' + empty + '</td></tr>';
  }
  $('usCreditTabs').innerHTML = usTabsHtml([['account', '按账号'], ['model', '按模型']], usCreditDim, {
    account: (d.credit_by_account || []).length,
    model: (d.credit_by_model || []).length,
  });
}

function renderUsage(d) {
  usageData = d || {};
  const t = usageData.totals || {};
  const total = Number(t.total_tokens || 0);
  const pt = Number(t.prompt_tokens || 0);
  const ct = Number(t.completion_tokens || 0);
  const reqs = Number(t.requests || 0);
  const errs = Number(t.errors || 0);
  const okRate = reqs ? (reqs - errs) / reqs * 100 : null;
  // 构成条要的是合法 CSS 宽度，usPct 在无样本时返回 "—"，不能直接拼进 style。
  const pctW = (part) => total ? Math.max(0, Math.min(100, Number(part || 0) / total * 100)).toFixed(2) + '%' : '0%';
  // 六张卡：主指标用强调色，completion 用成功色（与图表里的绿柱呼应），
  // 失败/延迟只在有值时上语义色——全绿全黄的仪表盘等于没有重点。
  $('usStats').innerHTML =
    usKpi(fmtTok(reqs), '请求数', 'c-accent',
      errs ? '其中失败 ' + errs + ' 次' : '全部成功') +
    usKpi(fmtTok(total), '总 token', 'c-accent',
      'prompt（输入）' + usPct(pt, total) + ' · completion（输出）' + usPct(ct, total),
      '<div class="kbar"><i style="width:' + pctW(pt) + ';background:var(--accent)"></i>' +
      '<i style="width:' + pctW(ct) + ';background:var(--ok)"></i></div>', 'tokenUnit') +
    usKpi(fmtTok(pt), 'prompt（输入）', 'c-soft', '占比 ' + usPct(pt, total)) +
    usKpi(fmtTok(ct), 'completion（输出）', 'c-ok', '占比 ' + usPct(ct, total)) +
    usKpi(String(errs), '失败尝试', errs ? 'c-warn' : 'c-mute',
      okRate == null ? '—' : (errs ? '成功率 ' + okRate.toFixed(1) + '%' : '成功率 100%')) +
    usKpi(fmtMs(t.avg_latency_ms), '平均延迟', 'c-soft',
      t.avg_tokens_per_second ? '吐字 ' + fmtRate(t.avg_tokens_per_second) : '无速率样本');

  // 卡片、明细表与时序图全部按所选窗口统计（切窗口数字随之变化）；
  // 「全部历史」含 90 天前折叠出的日桶。这里标注当前口径与数据起点。
  const winLabel = trangeLabel('usRange');
  // 服务端回显的实际区间优先（自定义区间下它就是权威口径）；滚动窗口没有回显，
  // 用控件自己的标签。
  const rangeEcho = usageData.window_from
    ? String(usageData.window_from).replace('T', ' ').slice(0, 16) +
      (usageData.window_to ? ' → ' + String(usageData.window_to).replace('T', ' ').slice(0, 16) : ' → 现在')
    : '';
  const note = (rangeEcho || winLabel ? (rangeEcho || winLabel) + ' · ' : '') +
    (usageData.buckets || 0) + ' 个分桶' +
    (usageData.since ? ' · 数据自 ' + usageData.since.replace('T', ' ') : '') +
    (usageData.file_bytes ? ' · 文件 ' + (usageData.file_bytes / 1024).toFixed(1) + ' KB' : '');
  $('usNote').textContent = note;
  $('usNote').title = note; // 窄屏单行截断时靠悬停看全

  // 积分扣除的四张卡片与说明。
  $('usCreditStats').innerHTML =
    usKpi(fmtCredit(t.credits), '扣除积分', 'c-accent',
      (t.credit_samples ? '按上游 usage.credit 累计'
        : (reqs ? '有请求·上游未回积分' : '本区间无请求'))) +
    usKpi(fmtTok(t.credit_tokens), '匹配 Token', 'c-mute', '与积分同时观测到的 Token') +
    usKpi(fmtCreditRatio(t.credits_per_1m_tokens, t.credit_samples, t.credit_tokens),
      '平均积分 / 1M Token', 'c-ok', '越低越划算') +
    usKpi(String(t.credit_samples || 0), '有效积分样本', 'c-mute', '缺字段的历史不参与折算') +
    usKpi(cacheRateText(t.cache_hit_tokens, t.cache_miss_tokens), '缓存命中率', 'c-mute',
      '上游前缀缓存命中 / (命中+未命中)；低命中意味着费用数倍放大');
  $('usCreditNote').textContent =
    (usageData.credit_by_account || []).length + ' 个账号 · ' +
    (usageData.credit_by_model || []).length + ' 个模型倍率分组 · 仅统计与积分同时观测到的 Token';

  renderUsageDim();
  renderCreditDim();
  renderUsageChart(usageData.series || []);
  renderUsageSpeedChart(usageData.series || []);
  renderUsageHours(usageData.series || []);
}

/* renderUsageHours 填「积分与 token 按小时」表：直接消费 series 时序点（hour 点
   一小时一行、day 点一行代表当天聚合），最新时段排在最上面。此前这张表只有静态
   表头、没有任何渲染代码，用户永远看到一张空表。token/积分 = 合计 Token ÷ 该时段
   实测扣除积分（兑换率），没有积分样本的时段留 —，不拿 0 顶替。 */
function renderUsageHours(series) {
  const body = $('usHourBody');
  if (!body) return;
  const rows = [];
  for (const p of (series || [])) {
    if (parsePointTime(p) !== null) rows.push(p);
  }
  // 最新时段排最上面。后端 series 是「日桶升序 + 小时桶升序」两段拼接，简单 reverse
  // 对混合窗口会错序，直接按时间戳降序排，与输入顺序解耦。
  rows.sort((a, b) => parsePointTime(b) - parsePointTime(a));
  body.innerHTML = rows.map(p => {
    const tt = Number(p.total_tokens || 0);
    const cr = Number(p.credits || 0);
    return '<tr>' +
      '<td class="mark" aria-hidden="true"></td>' +
      '<td>' + esc(usHourLabel(p)) + '</td>' +
      '<td class="num">' + fmtTok(p.requests) + '</td>' +
      '<td class="num">' + fmtTok(p.prompt_tokens) + '</td>' +
      '<td class="num">' + fmtTok(p.completion_tokens) + '</td>' +
      '<td class="num">' + fmtTok(p.total_tokens) + '</td>' +
      '<td class="num">' + (cr ? fmtCredit(p.credits) : '—') + '</td>' +
      '<td class="num">' + (cr > 0 && tt > 0 ? fmtTok(tt / cr) : '—') + '</td>' +
      '</tr>';
  }).join('') || '<tr><td colspan="8" class="empty">暂无数据</td></tr>';
}

/* usHourLabel 时段列的完整标签：小时桶「MM-DD HH:00」（跨天窗口下只有 HH:00 分不清
   是哪天），日桶「MM-DD」。t 的形态判别与 parsePointTime 同口径（长度 13 = 小时桶）。 */
function usHourLabel(p) {
  const s = p.t.length === 13 ? p.t + ':00:00' : p.t + 'T00:00:00';
  const d = new Date(s);
  if (isNaN(d.getTime())) return p.t;
  const day = (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0');
  return p.scope === 'day' ? day : day + ' ' + String(d.getHours()).padStart(2, '0') + ':00';
}

// 模型行内两处即时改写：网关档位（写 config thinking.model_defaults）与下游可见
// （写 config models.hidden）。两者都走 POST，保存即热生效，成功后重渲染一次让行态跟上。
if ($('mdBody')) {
  $('mdBody').addEventListener('change', async ev => {
    const sel = ev.target.closest('select[data-effort-id]');
    if (sel) {
      // 保存失败要回滚选中值（审查 W4F1-049）：此前只把 disabled 解开，界面就停在
      // 一个后端并未接受的档位上，与旁边「保存失败」的 toast 自相矛盾。
      // 旧值取 option[selected]：那是渲染时写进 HTML 的**属性**，用户改选只改
      // property，属性仍指向原来那一档（不必给 mdRowHtml 加额外字段，避免影响
      // 模型行 HTML 的既有契约）。
      const prevOpt = sel.querySelector('option[selected]');
      const prev = prevOpt ? prevOpt.value : sel.value;
      sel.disabled = true;
      try {
        await api('model_effort', { method: 'POST', body: JSON.stringify({ id: sel.dataset.effortId, effort: sel.value }) });
        toast('网关档位已更新：' + sel.dataset.effortId + ' → ' + sel.value, 'ok');
        await loadModels();
      } catch (e) {
        sel.value = prev;
        toast('网关档位保存失败：' + e.message, 'err');
        sel.disabled = false;
      }
      return;
    }
    const box = ev.target.closest('input[data-model-id]');
    if (box) {
      box.disabled = true;
      try {
        await api('model_hidden', { method: 'POST', body: JSON.stringify({ id: box.dataset.modelId, hidden: !box.checked }) });
        toast((box.checked ? '已对下游可见：' : '已从下游隐藏：') + box.dataset.modelId, 'ok');
        await loadModels();
      } catch (e) { toast('可见性保存失败：' + e.message, 'err'); box.disabled = false; box.checked = !box.checked; }
    }
  });
}

// 账号池域分类切换：只重渲染本地副本（不重新拉 /panel/api/accounts）。
/* 导出状态清单（issue #338）：不含 token，范围 = 当前筛选视图。 */
if ($('btnAccStateCsv')) $('btnAccStateCsv').onclick = () => {
  if (!lastVisibleAccounts.length) { toast('当前视图没有可导出的账号', 'err'); return; }
  mrlDownload('wb2api-account-state-' + mrlStamp() + '.csv', accStateCsvText(lastVisibleAccounts), 'text/csv;charset=utf-8');
  toast('已导出 ' + lastVisibleAccounts.length + ' 个账号的状态（不含 token）', 'ok');
};
if ($('accStateFilter')) {
  $('accStateFilter').onchange = () => {
    accStateFilter = $('accStateFilter').value;
    // 选「全部状态」（空值）= 删键：用户的清除动作必须真的清掉记忆（#193 同口径）。
    prefSet('accState', accStateFilter);
    renderAccounts(lastAccountsList);
  };
}
if ($('accRealmTabs')) $('accRealmTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-realm]');
  if (!b) return;
  accRealmFilter = b.dataset.realm;
  renderAccounts(lastAccountsList);
});

// 维度切换 / 排序控件。
if ($('usDimTabs')) $('usDimTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-dim]');
  if (!b) return;
  usDim = b.dataset.dim;
  renderUsageDim();
});
if ($('usCreditTabs')) $('usCreditTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-dim]');
  if (!b) return;
  usCreditDim = b.dataset.dim;
  renderCreditDim();
});
if ($('usSort')) $('usSort').onchange = () => {
  usSort = $('usSort').value;
  renderUsageDim();
};

/* renderUsageChart 画堆叠柱状图。
 *
 * x 轴是**真实时间轴**，不是按序号等距。这一点很重要：数据里存在 1 小时的
 * 间隔，也存在 6~8 小时的断档（没请求的时段不产生桶），等距排布会把 8 小时
 * 画得和 1 小时一样宽，让「什么时候用的」完全失真。
 *
 * 另外不再用 preserveAspectRatio="none"：那会把 viewBox 横向拉伸到容器宽度，
 * 柱子和文字都变形。改为固定比例、按容器宽度自适应高度。
 *
 * viewBox 取 1200×200（原 760×180）：SVG 以 width:100% 渲染，高宽比决定实际
 * 高度——旧比例在 1500px 宽的主区里会撑到 ~355px，只有一两根柱子时整块几乎是
 * 空白。宽 viewBox 把同宽度下的高度压到 ~250px，与下方表格的视觉重量相当。
 *
 * 时间轴用本地时间解析（后端返回的就是本地时区），day 点按当天 00:00 参与定位，
 * 与 hour 点在同一个连续轴上——日桶本来就是他那天所有小时的聚合。
 */

/* parsePointTime 把后端的 t 解析成毫秒时间戳。 */
function parsePointTime(p) {
  // hour: "2026-09-16T13"  day: "2026-09-16"
  const s = p.t.length === 13 ? p.t + ':00:00' : p.t + 'T00:00:00';
  const d = new Date(s);
  return isNaN(d.getTime()) ? null : d.getTime();
}

/* fmtTokTimeLabel 时间桶的短标签，与 x 轴刻度同一口径（日桶 MM-DD，小时桶 HH:00）。 */
function fmtTokTimeLabel(p) {
  // 日桶必须按**本地**解析（bug #7）：`new Date("2026-09-16")` 按 ECMAScript 规范
  // 解析成 UTC 零点，西半球时区会整体早一天；而柱子的横向位置用的是
  // parsePointTime（补了 T00:00:00 走本地解析）—— 标签与柱子因此错开一天。
  const s = p.scope === 'day' ? p.t + 'T00:00:00' : p.t + ':00:00';
  const d = new Date(s);
  const p2 = n => String(n).padStart(2, '0');
  return p.scope === 'day'
    ? (d.getMonth() + 1) + '-' + p2(d.getDate())
    : p2(d.getHours()) + ':00';
}

function renderUsageChart(series) {
  const host = $('usChart');

  // 丢掉时间解析不出来的点，而不是让 NaN 传染整张图。
  const pts = [];
  for (const p of series) {
    const t = parsePointTime(p);
    if (t === null) continue;
    const pt = Number(p.prompt_tokens || 0);
    const ct = Number(p.completion_tokens || 0);
    pts.push({ t, scope: p.scope, raw: p.t, pt, ct, tt: Number(p.total_tokens || 0) || (pt + ct),
               ch: Number(p.cache_hit_tokens || 0), cm: Number(p.cache_miss_tokens || 0),
               req: p.requests || 0 });
  }
  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">暂无用量数据。发起一次对话后再刷新。</div>';
    $('usChartNote').textContent = '—';
    return;
  }

  // 缓存命中率 = 命中/(命中+未命中)。没这两个字段的点（旧桶/上游没给）留 null，
  // 曲线在那里断开，不拿 0 顶替——0% 和「没观测到」是两件事。
  let hasHit = false;
  for (const p of pts) {
    p.rate = (p.ch + p.cm) > 0 ? p.ch / (p.ch + p.cm) : null;
    if (p.rate !== null) hasHit = true;
  }

  const W = 1200, H = 200, PL = 58, PR = hasHit ? 34 : 14, PT = 18, PB = 30;
  const iw = W - PL - PR, ih = H - PT - PB;

  const t0 = pts[0].t;
  const t1 = pts[pts.length - 1].t;
  const span = Math.max(1, t1 - t0);

  const max = Math.max(1, ...pts.map(p => p.tt));
  const peak = pts.reduce((a, b) => (b.tt > a.tt ? b : a), pts[0]);
  const avg = pts.reduce((s, p) => s + p.tt, 0) / pts.length;
  $('usChartNote').textContent =
    pts.length + ' 个点 · 峰值 ' + fmtTok(peak.tt) + ' @ ' + fmtTokTimeLabel(peak) +
    ' · 均值 ' + fmtTok(avg);

  // 柱宽取「最小真实间隔」的 70%，并夹在合理区间内——窗口拉到 30 天时柱子会
  // 变细，但不会细到看不见。
  let minGap = Infinity;
  for (let i = 1; i < pts.length; i++) minGap = Math.min(minGap, pts[i].t - pts[i - 1].t);
  if (!isFinite(minGap) || minGap <= 0) minGap = span;
  const slot = iw * (minGap / span);
  const bw = Math.max(2, Math.min(30, slot * 0.7));

  // 首尾各让出半个柱宽：否则第一个点和最后一个点的柱子会各有一半跑到绘图区外
  // （末点柱子贴着卡片右边缘被切掉），刻度仍用同一个 xOf，标签与柱子始终对齐。
  const xOf = t => PL + bw / 2 + (t - t0) / span * Math.max(1, iw - bw);
  const yOf = v => PT + ih - ih * (v / max);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" ' +
            'preserveAspectRatio="xMidYMid meet">';

  // 柱体渐变：顶部实、底部略透，堆叠时两段仍能一眼分清（纯色块并排会糊成一片）。
  // 注意 stop-color 必须走 style 而不是 presentation 属性——Blink/WebKit 不解析
  // 属性里的 var()，写成 stop-color="var(--accent)" 会整条渐变失效（柱子全透明）。
  out += '<defs>' +
    '<linearGradient id="usGradP" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" style="stop-color:var(--accent);stop-opacity:1"/>' +
    '<stop offset="1" style="stop-color:var(--accent);stop-opacity:.6"/></linearGradient>' +
    '<linearGradient id="usGradC" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" style="stop-color:var(--ok);stop-opacity:1"/>' +
    '<stop offset="1" style="stop-color:var(--ok);stop-opacity:.6"/></linearGradient>' +
    '</defs>';

  // y 轴网格 + 刻度
  for (let i = 0; i <= 4; i++) {
    const y = PT + ih - (ih * i / 4);
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) +
           '" text-anchor="end">' + fmtTok(max * i / 4) + '</text>';
  }

  // 均值参考线：一眼看出"这根是不是异常高"，比只给刻度省心。
  // 标签放左侧：右侧常被峰值柱占用（峰值柱往往就是最后一根），贴左不会被压住。
  if (avg > 0 && avg < max) {
    const y = yOf(avg);
    out += '<line class="avg" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk-avg" x="' + (PL + 5) + '" y="' + (y - 4).toFixed(1) +
           '" text-anchor="start">均值 ' + fmtTok(avg) + '</text>';
  }

  // 柱子
  const yBase = PT + ih;
  for (const p of pts) {
    const x = xOf(p.t) - bw / 2;
    const hTot = ih * (p.tt / max);
    const hP = p.tt ? hTot * (p.pt / p.tt) : 0;
    const hC = Math.max(p.tt && p.ct ? 1 : 0, hTot - hP);
    // 圆角只给堆叠顶端（贴轴的底边保持方角，柱子才像"立"在基线上）。
    // 类名用 usbar 而不是 bar：账号池的积分条是 .bar{height:3px}，而 SVG2 里
    // height 是 rect 的 CSS 几何属性，同名类会把每根柱子压成 3px 高（踩过）。
    // 每根柱子一个 <g>，<title> 作为它的**子元素**：
    //   - <title> 只有作为元素的子节点才是那个元素的悬停提示；挂在 <svg> 根下时浏览器
    //     把它当整图的说明，于是**所有柱子都显示最后一条数据**（issue #128 的
    //     「细节数据好像所有柱状图都相同」）。
    //   - 两个 rect（prompt/completion 堆叠）共用一个 <title>，悬停任一段都是同一份明细。
    out += '<g><title>' + esc(p.raw) + '  ' + fmtTok(p.pt) + ' prompt（输入）/ ' +
           fmtTok(p.ct) + ' completion（输出）/ ' + p.req + ' 次</title>';
    if (hP > 0) out += '<rect class="usbar" x="' + x.toFixed(2) + '" y="' + (yBase - hP).toFixed(2) +
      '" width="' + bw.toFixed(2) + '" height="' + hP.toFixed(2) +
      '" fill="url(#usGradP)"' + (hC > 0 ? '' : ' rx="1.5"') + '/>';
    if (hC > 0) out += '<rect class="usbar" x="' + x.toFixed(2) + '" y="' + (yBase - hP - hC).toFixed(2) +
      '" width="' + bw.toFixed(2) + '" height="' + hC.toFixed(2) +
      '" fill="url(#usGradC)" rx="1.5"/>';
    out += '</g>';
  }

  // 峰值标注：柱子够窄时文字压在柱顶，够宽时贴右侧避免和柱体重叠。
  {
    const px = xOf(peak.t);
    const py = yOf(peak.tt);
    const anchor = px > W - PR - 90 ? 'end' : 'middle';
    out += '<text class="tk-peak" x="' + Math.max(PL, Math.min(W - PR, px)).toFixed(1) +
           '" y="' + Math.max(10, py - 5).toFixed(1) + '" text-anchor="' + anchor + '">' +
           '峰值 ' + fmtTok(peak.tt) + '</text>';
  }

  // x 轴基线画在柱子之后，避免压在柱底
  out += '<line class="ax" x1="' + PL + '" y1="' + yBase + '" x2="' + (W - PR) +
         '" y2="' + yBase + '"/>';

  // x 轴刻度：按真实时间等距取 6 个位置，取该位置**最近的实际柱子**做标签，
  // 所以标签永远落在有数据的点上，不会指到空档里。
  const TICKS = Math.min(6, pts.length);
  const usedLabel = new Set();
  for (let k = 0; k < TICKS; k++) {
    const target = t0 + span * (TICKS === 1 ? 0.5 : k / (TICKS - 1));
    let bi = 0, best = Infinity;
    for (let i = 0; i < pts.length; i++) {
      const d = Math.abs(pts[i].t - target);
      if (d < best) { best = d; bi = i; }
    }
    if (usedLabel.has(bi)) continue;
    usedLabel.add(bi);
    const p = pts[bi];
    // 首尾标签靠边对齐，避免被裁掉
    const cx = xOf(p.t);
    const anchor = cx < PL + 14 ? 'start' : (cx > W - PR - 14 ? 'end' : 'middle');
    out += '<text class="tk" x="' + Math.max(PL, Math.min(W - PR, cx)).toFixed(1) +
           '" y="' + (PT + ih + 15) + '" text-anchor="' + anchor + '">' + esc(fmtTokTimeLabel(p)) + '</text>';
  }

  // 跨天时补一条日期分隔线，让「日界」在长窗口里可见
  let prevDay = null;
  for (const p of pts) {
    const d = new Date(p.t).getDate();
    if (prevDay !== null && d !== prevDay) {
      const x = xOf(p.t).toFixed(1);
      out += '<line class="gl" x1="' + x + '" y1="' + PT + '" x2="' + x + '" y2="' +
             (PT + ih) + '" style="opacity:.45"/>';
    }
    prevDay = d;
  }

  // 命中率曲线：右轴 50-100%，断开处不连线（见上）。
  if (hasHit) {
    const RATE_MIN = 0.5;
    const yRate = r => PT + ih - ih * ((r - RATE_MIN) / (1 - RATE_MIN));
    for (const pct of [50, 75, 100]) {
      const y = yRate(pct / 100);
      out += '<text class="tk" x="' + (W - PR + 4) + '" y="' + (y + 3.5).toFixed(1) + '">' + pct + '%</text>';
    }
    let seg = [];
    const flush = () => {
      if (seg.length > 1) out += '<polyline class="hitline" points="' + seg.join(' ') + '"/>';
      seg = [];
    };
    for (const p of pts) {
      if (p.rate === null) { flush(); continue; }
      const clamped = Math.max(RATE_MIN, p.rate);
      const x = xOf(p.t).toFixed(1), y = yRate(clamped).toFixed(1);
      out += '<circle class="hitdot" cx="' + x + '" cy="' + y + '" r="1.4"/>';
      seg.push(x + ',' + y);
    }
    flush();
  }

  out += '</svg>';
  host.innerHTML = out;
}

function renderUsageSpeedChart(series) {
  const host = $('usSpeedChart');
  if (!host) return;
  const pts = [];
  for (const p of series) {
    const t = parsePointTime(p);
    if (t === null) continue;
    const r = Number(p.avg_tokens_per_second || 0);
    pts.push({ t, scope: p.scope, raw: p.t, rate: r > 0 ? r : null, req: Number(p.requests || 0) });
  }
  const note = $('usSpeedNote');
  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">暂无用量数据。</div>';
    if (note) note.textContent = '—';
    return;
  }
  const valid = pts.filter(p => p.rate !== null);
  if (!valid.length) {
    host.innerHTML = '<div class="us-empty">暂无速率样本（只有流式且能测到首帧→末帧的请求才计入）。</div>';
    if (note) note.textContent = '—';
    return;
  }

  const W = 1200, H = 160, PL = 58, PR = 14, PT = 16, PB = 28;
  const iw = W - PL - PR, ih = H - PT - PB;
  const t0 = pts[0].t, t1 = pts[pts.length - 1].t;
  const span = Math.max(1, t1 - t0);

  let peak = valid[0];
  let sum = 0;
  for (const p of valid) {
    sum += p.rate;
    if (p.rate > peak.rate) peak = p;
  }
  const avg = sum / valid.length;
  const max = Math.max(1, peak.rate * 1.08);
  if (note) {
    note.textContent =
      valid.length + ' 个样本点 · 峰值 ' + fmtRate(peak.rate) + ' @ ' + fmtTokTimeLabel(peak) +
      ' · 均值 ' + fmtRate(avg);
  }

  const xOf = t => PL + (t - t0) / span * iw;
  const yOf = v => PT + ih - ih * (v / max);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" preserveAspectRatio="xMidYMid meet">';

  // y 轴网格 + 刻度（单位 tok/s，标在刻度值上）
  for (let i = 0; i <= 4; i++) {
    const y = PT + ih - (ih * i / 4);
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) +
           '" text-anchor="end">' + Math.round(max * i / 4) + '</text>';
  }

  // 均值虚线（与 Token 图同语言：虚线 = 参考线）
  if (avg > 0 && avg < max) {
    const y = yOf(avg);
    out += '<line class="avg" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk-avg" x="' + (PL + 5) + '" y="' + (y - 4).toFixed(1) +
           '" text-anchor="start">均值 ' + fmtRate(avg) + '</text>';
  }

  // 折线：无观测处断开（不跨空档连线），每点小圆点带 <title> 悬停看明细。
  // 用 smoothPath（Fritsch–Carlson 单调保形，和余额图同一套）而不是 polyline：
  // 72 个点铺 1200px 每点 16px，折线拐角会看起来"尖"；单调保形保证极值点
  // 切线=0 → 峰值不被削、也不出现过冲（不会把真实跳变画小或画大）。
  let seg = [];
  const flush = () => {
    if (seg.length > 1) out += '<path class="speedline" d="' + smoothPath(seg) + '"/>';
    seg = [];
  };
  for (const p of pts) {
    if (p.rate === null) { flush(); continue; }
    const x = Number(xOf(p.t).toFixed(1)), y = Number(yOf(p.rate).toFixed(1));
    seg.push({ x: x, y: y });
    out += '<circle class="speeddot" cx="' + x.toFixed(1) + '" cy="' + y.toFixed(1) + '" r="1.8"><title>' +
           esc(p.raw) + '  ' + fmtRate(p.rate) + ' / ' + p.req + ' 次</title></circle>';
  }
  flush();

  // 峰值标注
  {
    const px = xOf(peak.t), py = yOf(peak.rate);
    const anchor = px > W - PR - 90 ? 'end' : 'middle';
    out += '<text class="tk-peak" x="' + Math.max(PL, Math.min(W - PR, px)).toFixed(1) +
           '" y="' + Math.max(10, py - 5).toFixed(1) + '" text-anchor="' + anchor + '">峰值 ' +
           fmtRate(peak.rate) + '</text>';
  }

  out += '<line class="ax" x1="' + PL + '" y1="' + (PT + ih) + '" x2="' + (W - PR) + '" y2="' + (PT + ih) + '"/>';

  // x 轴刻度：与上图相同口径（6 个位置取最近的实际点）
  const TICKS = Math.min(6, pts.length);
  const usedLabel = new Set();
  for (let k = 0; k < TICKS; k++) {
    const target = t0 + span * (TICKS === 1 ? 0.5 : k / (TICKS - 1));
    let bi = 0, best = Infinity;
    for (let i = 0; i < pts.length; i++) {
      const d = Math.abs(pts[i].t - target);
      if (d < best) { best = d; bi = i; }
    }
    if (usedLabel.has(bi)) continue;
    usedLabel.add(bi);
    const p = pts[bi];
    const cx = xOf(p.t);
    const anchor = cx < PL + 14 ? 'start' : (cx > W - PR - 14 ? 'end' : 'middle');
    out += '<text class="tk" x="' + Math.max(PL, Math.min(W - PR, cx)).toFixed(1) +
           '" y="' + (PT + ih + 15) + '" text-anchor="' + anchor + '">' + esc(fmtTokTimeLabel(p)) + '</text>';
  }

  out += '</svg>';
  host.innerHTML = out;
}

// fmtTokTip 图表 tooltip 的数值格式（与柱体标签同口径；前端测试以此为切片标记）。
let usageRateWarmAt = 0;
// warmUsageModelRates 旁路预热模型倍率（可选增强）：10 分钟内不重复打。
// 单独抽出来是因为它原先是 loadUsage 的一部分，被 renderUsageChart 的替换区间
// 一并吞掉了 —— 少了这两个定义，loadUsage 里那行 warmUsageModelRates() 会直接
// ReferenceError，整张用量页白屏。
async function warmUsageModelRates() {
  if (Date.now() - usageRateWarmAt < 10 * 60 * 1000) return;
  try {
    await api('models');
  } catch (e) {
    // 倍率回填是可选增强；失败不阻塞用量统计，10 分钟后再试。
  }
  usageRateWarmAt = Date.now();
}

function fmtEntryTime(v) {
  const ms = Date.parse(String(v || ''));
  return Number.isFinite(ms) ? fmtLocalDateTime(ms) : String(v || '—');
}

/* 积分变动流水：把「真实查到的余额」逐次比对后的差异列出来。
   展示用正负号区分获取与消耗；首次建基线不成行（后端已保证）。 */
async function loadCreditHistory() {
  const body = $('chBody');
  if (!body) return;
  try {
    const d = await api('credit_history?limit=200');
    const rows = d.entries || [];
    $('chNote').textContent = rows.length ? ('最近 ' + rows.length + ' 条 / 共 ' + (d.total || 0) + ' 条') : '暂无变动';
    if (!rows.length) {
      body.innerHTML = '<tr><td colspan="5" class="us-empty">还没有积分变动记录（首次查询只建基线）</td></tr>';
      return;
    }
    body.innerHTML = rows.map(e => {
      const delta = Number(e.delta || 0);
      const cls = delta > 0 ? 'ok' : (delta < 0 ? 'err' : '');
      const sign = delta > 0 ? '+' : '';
      return '<tr>' +
        '<td>' + esc(fmtEntryTime(e.time)) + '</td>' +
        '<td class="mono">' + esc(String(e.uid || '').slice(0, 12)) + '</td>' +
        '<td class="num ' + cls + '">' + sign + delta + '</td>' +
        '<td class="num">' + Number(e.before || 0) + '</td>' +
        '<td class="num">' + Number(e.after || 0) + '</td>' +
        '</tr>';
    }).join('');
  } catch (e) {
    body.innerHTML = '<tr><td colspan="5" class="us-empty">读取失败：' + esc(e.message) + '</td></tr>';
    $('chNote').textContent = '—';
  }
}

async function loadUsage() {
  const q = trangeQuery('usRange', true);
  try {
    // 倍率预热改成旁路（审查 W4F1-048）：warmUsageModelRates 内部是 api('models') ——
    // 直连上游的实时目录查询，与本次用量统计**无关**。此前 await 它，上游慢时
    // （几十秒）整页被串行阻塞、且这一页没有「查询中」占位，用户看到的是上一屏残留。
    // 失败也不影响统计（它自己已经吞异常，这里再兜一层防止未处理的 rejection）。
    warmUsageModelRates().catch(() => {});
    const d = await api('usage?' + q.toString());
    renderUsage(d);
    loadCreditHistory(); // 旁路，不阻塞用量渲染
  } catch (e) {
    // 失败时三块都要清干净：只改图表会留下上一次窗口的数字，看起来像"刷新成功"。
    usageData = null;
    $('usChart').innerHTML = '<div class="us-empty">读取用量失败：' + esc(e.message) + '</div>';
    $('usChartNote').textContent = '—';
    $('usStats').innerHTML = '';
    $('usCreditStats').innerHTML = '';
    $('usNote').textContent = '—';
    $('usCreditNote').textContent = '—';
    $('usDimNote').textContent = '—';
    $('usDimHead').innerHTML = '';
    $('usCreditHead').innerHTML = '';
    $('usDimTabs').innerHTML = usTabsHtml(US_DIM_TABS, usDim, null);
    if ($('chBody')) $('chBody').innerHTML = '<tr><td colspan="5" class="us-empty">读取失败</td></tr>';
    $('usCreditTabs').innerHTML = usTabsHtml([['account', '按账号'], ['model', '按模型']], usCreditDim, null);
    $('usDimBody').innerHTML = '<tr><td colspan="10" class="empty">读取用量失败</td></tr>';
    $('usCreditBody').innerHTML = '<tr><td colspan="9" class="empty">读取用量失败</td></tr>';
  }
}

if ($('btnUsage')) $('btnUsage').onclick = loadUsage;
// 时间范围控件绑定：任何改动（预设切换 / 自定义起止）都重新拉一次用量。
if ($('usRange')) trangeBind('usRange', loadUsage);

/* ── 积分构成 ─────────────────────────────────────────────────────── */
/* 一个账号的余额是若干积分包之和。包按来源命名（「国内运营裂变包」「拉新权益包」
   「个人体验版」…），面额从 6 到 1500 不等，且**按次发放**。所以两个任务完成度
   完全一致的账号，余额可能差上千——差别只在包里。这里把逐包明细摊开，并给每个
   包名一个稳定配色，跨账号对比时同色即同类。 */

const PK_COLORS = ['#4f8cff', '#25b08b', '#e8a33d', '#c96bd6', '#e2607a',
                   '#5aa9e6', '#8fbf3f', '#b58b5a', '#7d8fa8', '#d4785c'];
const PK_ACCOUNT_COLORS = ['#4f8cff', '#25b08b', '#e8a33d', '#c96bd6',
                           '#e2607a', '#20a4a4', '#8fbf3f', '#d4785c',
                           '#7c83db', '#c48a2f', '#b45f8c', '#5aa9e6'];

function pkColor(i) { return PK_COLORS[i % PK_COLORS.length]; }

// pkAccountColorMap 按 UID 稳定分配颜色：排序后分配，账号刷新/重排不会换色。
function pkAccountColorMap(list) {
  const uids = (list || [])
    .filter(a => a && !a.error && a.uid)
    .map(a => String(a.uid))
    .sort();
  const colors = new Map();
  uids.forEach((uid, i) => colors.set(uid, PK_ACCOUNT_COLORS[i % PK_ACCOUNT_COLORS.length]));
  return colors;
}

/* pkBySource 把包按名称归并，得到「来源 → 面额/余额/个数」。这是对比的关键视图：
   两个号的差异一定体现在某几个来源的面额上。 */
function pkBySource(packs) {
  const m = new Map();
  for (const p of packs) {
    // 分组键用 code + name，而不是只 name：上游给「首登赠送」和普通活动包用了
    // **同一个 PackageName 和同一个 PackageCode**，只按 name 会把两类混成一类，
    // 那正是当初「两个号为何差 1500」看不出来的原因。这里至少把 code 带进键里，
    // 并在卡片上显示最早的发放时间。
    const k = (p.package_code || '') + '|' + (p.name || '(未命名)');
    const e = m.get(k) || {
      key: k, name: p.name || '(未命名)', code: p.package_code || '',
      n: 0, remain: 0, size: 0, used: 0, minEnd: '', minCreated: '',
    };
    e.n += 1;
    e.remain += Number(p.remain || 0);
    e.size += Number(p.size || 0);
    e.used += Number(p.used || 0);
    const t = (p.end_time || '').slice(0, 10);
    if (t && (!e.minEnd || t < e.minEnd)) e.minEnd = t;
    const c = (p.created_at || '').slice(0, 10);
    if (c && (!e.minCreated || c < e.minCreated)) e.minCreated = c;
    m.set(k, e);
  }
  return [...m.values()].sort((a, b) => b.size - a.size);
}

const PK_DEFAULT_DETAIL_LIMIT = 5;

function pkDetailLimitValue(raw) {
  const n = Number(raw);
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : PK_DEFAULT_DETAIL_LIMIT;
}

function pkDetailLimit(cfg) {
  return pkDetailLimitValue(cfg && cfg.panel && cfg.panel.package_detail_limit);
}

const PK_DAY_MS = 24 * 3600 * 1000;

function pkExpiryMs(p) {
  const raw = Number(p && p.expires_at);
  if (Number.isFinite(raw) && raw > 0) return raw;
  const text = String((p && p.end_time) || '').trim();
  if (!text) return null;
  let iso = text.includes('T') ? text : text.replace(' ', 'T');
  // 纯日期形态（"2026-10-24"）先补时间再补时区（报告 #19）：直接拼 "+08:00" 会得到
  // "2026-10-24+08:00"，Date.parse 为 NaN → 该包被判「无到期时间」，不进到期分布/排序。
  if (/^\d{4}-\d{2}-\d{2}$/.test(iso)) iso += 'T00:00:00';
  if (!/(?:Z|[+-]\d\d:\d\d)$/.test(iso)) iso += '+08:00';
  const parsed = Date.parse(iso);
  return Number.isFinite(parsed) ? parsed : null;
}

// pkDetailCompare 只服务单账号逐包明细：正余额包先按到期时间挑选默认展示项，
// 其余正余额包与已用完包分别折叠；同一到期时间按面额降序。主键跟随视图排序
// 模式（pkSortMode，声明在本区块末尾的绑定块）：end_asc 到期升序、size_desc
// 面额降序（同面额按到期升序）。typeof 守卫：前端 harness 的区域切片求值里
// 没有该全局，回落 end_asc（= 上游原有语义，切片测试的期望序不受影响）。
function pkDetailCompare(a, b) {
  const sizeOf = p => {
    const n = Number(p && p.size);
    return Number.isFinite(n) ? n : 0;
  };
  const mode = (typeof pkSortMode === 'string' && pkSortMode) || 'end_asc';
  if (mode === 'size_desc') {
    const d = sizeOf(b) - sizeOf(a);
    if (d !== 0) return d;
  }
  const ea = pkExpiryMs(a), eb = pkExpiryMs(b);
  if (ea == null && eb != null) return 1;
  if (ea != null && eb == null) return -1;
  if (ea != null && eb != null && ea !== eb) return ea - eb;
  return sizeOf(b) - sizeOf(a);
}

function pkDetailGroups(packs, limit) {
  const active = [], used = [];
  let usedSize = 0, restSize = 0, restRemain = 0;
  for (const p of packs || []) {
    const remain = Number(p && p.remain);
    if (remain > 0) {
      active.push(p);
      continue;
    }
    used.push(p);
    const size = Number(p && p.size);
    if (Number.isFinite(size)) usedSize += size;
  }
  active.sort(pkDetailCompare);
  used.sort(pkDetailCompare);
  const visible = active.slice(0, pkDetailLimitValue(limit));
  const rest = active.slice(visible.length);
  for (const p of rest) {
    const size = Number(p && p.size);
    if (Number.isFinite(size)) restSize += size;
    const remain = Number(p && p.remain);
    if (Number.isFinite(remain)) restRemain += remain;
  }
  return { visible, rest, used, restSize, restRemain, usedSize };
}

function pkCreditOpacity(days) {
  if (days == null || !Number.isFinite(Number(days))) return 1;
  return 0.25 + 0.75 * Math.max(0, Math.min(29, Number(days) - 1)) / 29;
}

function pkExpiryText(expiresAt) {
  if (!expiresAt) return '无到期时间';
  const diff = expiresAt - Date.now();
  if (diff <= 0) return '已到期';
  const minutes = Math.max(1, Math.ceil(diff / 60000));
  if (minutes < 60) return '剩余 ' + minutes + ' 分钟';
  const hours = Math.ceil(diff / 3600000);
  if (hours < 24) return '剩余 ' + hours + ' 小时';
  return '剩余 ' + Math.ceil(diff / PK_DAY_MS) + ' 天';
}

function pkExpiryDateTime(expiresAt) {
  if (!expiresAt) return '—';
  return new Date(expiresAt).toLocaleString('zh-CN', {
    timeZone: 'Asia/Shanghai', hour12: false,
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit',
  });
}

function pkAccountSegments(a, now) {
  let balance = Math.max(0, Number(a.remain || 0));
  const out = [];
  for (const p of a.packages || []) {
    const remain = Number(p.remain || 0);
    if (!Number.isFinite(remain) || remain <= 0 || balance <= 0) continue;
    const amount = Math.min(balance, remain);
    const expiresAt = pkExpiryMs(p);
    out.push({
      amount,
      expiresAt,
      days: expiresAt == null ? null : Math.max(0, Math.ceil((expiresAt - now) / PK_DAY_MS)),
      source: p.name || '积分',
      uid: String(a.uid || ''),
      accountName: a.nickname || String(a.uid || '').slice(0, 8) || '未命名账号',
    });
    balance -= amount;
  }
  return out.sort((x, y) => {
    if (x.expiresAt == null && y.expiresAt != null) return 1;
    if (x.expiresAt != null && y.expiresAt == null) return -1;
    return (x.expiresAt || 0) - (y.expiresAt || 0);
  });
}

// summarizeCreditDays 对齐 WorkDaddy：按精确剩余天数逐行聚合，无有效到期时间的余额
// 不进入图表，也不猜测到期日。账号内先按总余额约束逐包金额，避免上游重复记录膨胀。
function summarizeCreditDays(list, now) {
  const buckets = new Map();
  let unavailable = 0;
  for (const a of list || []) {
    if (a.error || !Number.isFinite(Number(a.remain))) {
      unavailable++;
      continue;
    }
    for (const segment of pkAccountSegments(a, now)) {
      if (segment.days == null) continue;
      let row = buckets.get(segment.days);
      if (!row) {
        row = { days: segment.days, credits: 0, segments: [] };
        buckets.set(segment.days, row);
      }
      row.credits += segment.amount;
      row.segments.push(segment);
    }
  }
  const rows = [...buckets.values()].sort((a, b) => a.days - b.days);
  for (const row of rows) {
    row.segments.sort((a, b) =>
      (a.expiresAt || Infinity) - (b.expiresAt || Infinity) ||
      a.accountName.localeCompare(b.accountName) ||
      a.source.localeCompare(b.source));
  }
  return { rows, accountCount: (list || []).length, unavailable };
}

function renderExpiryDistribution(list, now) {
  const summary = summarizeCreditDays(list, now);
  const colors = pkAccountColorMap(list);
  const rows = summary.rows.map(row => {
    const total = row.credits || 1;
    const nodes = row.segments.map(segment => {
      const color = colors.get(segment.uid) || 'var(--accent)';
      const title = segment.source + '\n' + fmtTok(segment.amount) + ' 积分\n到期时间 ' +
        pkExpiryDateTime(segment.expiresAt) + '（' + pkExpiryText(segment.expiresAt) + '）\n' +
        segment.accountName;
      return '<span class="pk-expiry-seg" style="--seg-color:' + color +
        ';opacity:' + pkCreditOpacity(segment.days).toFixed(5) +
        ';flex:' + Math.max(0.008, segment.amount / total).toFixed(4) +
        ' 1 0" title="' + esc(title) + '" aria-label="' + esc(title) + '"></span>';
    }).join('');
    // 每段金额默认只在 hover 的 title 里，行尾只有该日合计（issue #294：段宽接近时
    // 27 和 30 分不出）。9px 高的色条塞不下常驻文字，故把行做成 <details>：点开
    // 该行就给全部段落的账号/来源/金额/到期，一次点击替代逐段悬停；不加按钮、不加
    // 状态，summary 由浏览器自带开关。
    const detail = row.segments.map(segment => {
      const color = colors.get(segment.uid) || 'var(--accent)';
      return '<div><i style="background:' + color + '"></i><b>' + esc(fmtTok(segment.amount)) +
        '</b><span>' + esc(segment.accountName) + ' · ' + esc(segment.source) + ' · ' +
        esc(pkExpiryDateTime(segment.expiresAt)) + '</span></div>';
    }).join('');
    return '<details class="pk-expiry-row">' +
      '<summary><span>' + esc(row.days === 0 ? '已到期' : row.days + ' 天') + '</span>' +
      '<div class="pk-expiry-track">' + nodes + '</div><b>' + esc(fmtTok(row.credits)) + '</b></summary>' +
      '<div class="pk-expiry-detail">' + detail + '</div></details>';
  }).join('');
  const foot = summary.accountCount + ' 个账号' +
    (summary.unavailable ? ' · ' + summary.unavailable + ' 个未获取余额' : '');
  const legend = (list || []).filter(a =>
    a && !a.error && a.uid && pkAccountSegments(a, now).some(s => s.days != null)
  ).map(a => '<span><i style="background:' + (colors.get(String(a.uid)) || 'var(--accent)') +
    '"></i>' + esc(a.nickname || String(a.uid).slice(0, 8)) + '</span>').join('');
  const hdr = '<div class="pk-expiry-hdr"><span>剩余天数</span><span style="text-align:center">各账号该批剩余</span><b>剩余积分</b></div>';
  $('pkExpiry').innerHTML = (rows
    ? hdr + '<div class="pk-expiry-chart">' + rows + '</div>'
    : '<div class="pk-expiry-empty">暂无可汇总积分</div>') +
    (legend ? '<div class="pk-expiry-legend">' + legend + '</div>' : '') +
    '<div class="pk-expiry-foot">' + esc(foot) + '</div>';
}

/* 账号套餐分类（后端 pool.ClassifyPlan 从包名派生）：账号的「来头」决定稳定性——
   免费版额度最小、最容易撞 6004；活动号积分全靠赠送，用完就没了；标准版有正式订阅。
   后端判定不出来的回 unknown，这里不显示标签（不猜）。 */
const PLAN_LABELS = { free: '免费版', trial: '体验版', activity: '活动号', standard: '标准版' };

function renderPackages(d, detailLimit) {
  const list = (d.accounts || []);
  const now = Date.now();
  const expiryColors = pkAccountColorMap(list);
  renderExpiryDistribution(list, now);
  if (!list.length) {
    $('pkSummary').innerHTML = '<div class="empty">没有账号</div>';
    return;
  }

  // 包名 → 稳定色号（跨账号一致，方便肉眼对齐）
  const names = [];
  for (const a of list) for (const s of pkBySource(a.packages || [])) {
    if (!names.includes(s.key)) names.push(s.key);
  }
  // 先建一次「来源 → 最大面额」索引再排序（bug-8）：原先比较器内部对每个候选
  // 重跑 pkBySource（每次遍历全部账号的全部包），账号 20+ / 包 100+ 时是
  // O(n²·log n)，手机上打开「积分构成」会明显卡顿。
  const maxSizeOf = {};
  for (const a of list) {
    for (const s of pkBySource(a.packages || [])) {
      const prev = maxSizeOf[s.key] || 0;
      if (s.size > prev) maxSizeOf[s.key] = s.size;
    }
  }
  names.sort((x, y) => (maxSizeOf[y] || 0) - (maxSizeOf[x] || 0));
  const colorOf = n => pkColor(names.indexOf(n));
  // 键 → 展示名，供卡片与明细表共用（同一来源必然同色同名）。
  const labelOf = {};
  for (const a of list) for (const s of pkBySource(a.packages || [])) labelOf[s.key] = s;

  // 用 reduce 而不是 Math.max(1, ...arr)（审查 W4F1-058，与 W4F1-009 同型）：
  // 账号数上万时展开会把整表塞进实参并抛 RangeError，renderPackages 直接中断、
  // 「积分构成」整页空白。
  const maxRemain = list.reduce((m, a) => Math.max(m, Number(a.remain || 0)), 1);

  $('pkSummary').innerHTML = list.map(a => {
    if (a.error) {
      return '<div class="pk-card"><div class="who"><span class="nm">' +
        esc((a.nickname || String(a.uid || '').slice(0, 8))) + '</span>' +
        '<span class="realm">' + esc(a.realm || '') + '</span></div>' +
        '<div class="err">查询失败：' + esc(a.error) + '</div></div>';
    }
    const srcs = pkBySource(a.packages || []);
    const total = Math.max(1, Number(a.size || 0));
    const bar = srcs.map(s =>
      '<i style="width:' + (s.size / total * 100).toFixed(2) + '%;background:' +
      colorOf(s.key) + '" title="' + esc(s.name) + ' ' + fmtTok(s.size) + '"></i>'
    ).join('');
    const legend = srcs.map(s =>
      '<span><i style="background:' + colorOf(s.key) + '"></i>' +
      esc(s.name.replace(/^CodeBuddy/, '')) + ' x' + s.n + ' · ' + fmtTok(s.size) +
      (s.minCreated ? ' · 首发 ' + esc(s.minCreated.slice(5)) : '') + '</span>'
    ).join('');
    const expiry = pkAccountSegments(a, now);
    const expiryTotal = Math.max(1, expiry.reduce((sum, s) => sum + s.amount, 0));
    const expiryColor = expiryColors.get(String(a.uid)) || 'var(--accent)';
    const expiryBar = expiry.length ? '<div class="expirybar" role="img" aria-label="积分到期分布">' +
      expiry.map(s => {
        const title = s.source + '\n' + fmtTok(s.amount) + ' 积分\n到期时间 ' +
          pkExpiryDateTime(s.expiresAt) + '（' + pkExpiryText(s.expiresAt) + '）';
        return '<i style="background:' + expiryColor +
          ';opacity:' + pkCreditOpacity(s.days).toFixed(5) +
          ';flex:' + Math.max(0.008, s.amount / expiryTotal).toFixed(4) +
          ' 1 0" title="' + esc(title) + '"></i>';
      }).join('') + '</div>' : '';
    const planTag = PLAN_LABELS[a.plan]
      ? '<span class="plan" title="' + esc(a.plan_evidence ? '判定依据：' + a.plan_evidence : '由积分包名派生') + '">' +
        PLAN_LABELS[a.plan] + '</span>' : '';
    return '<div class="pk-card">' +
      '<div class="who"><span class="nm">' + esc(a.nickname || String(a.uid || '').slice(0, 8)) + '</span>' +
      '<span class="realm">' + esc(a.realm || '') + '</span>' + planTag + '</div>' +
      '<div class="big">' + fmtTok(a.remain) + '</div>' +
      '<div class="sub">共 ' + fmtTok(a.size) + ' · ' + (a.packages || []).length +
      ' 个包 · 占最高 ' + (Number(a.remain || 0) / maxRemain * 100).toFixed(0) + '%</div>' +
      '<div class="mixbar">' + bar + '</div>' +
      expiryBar +
      '<div class="pk-legend">' + legend + '</div>' +
      '</div>';
  }).join('');

  $('pkNote').textContent = list.length + ' 个账号 · 实时查询上游';

  // 逐包明细：每个账号一个表，排序规则由视图顶部的选择器决定（默认到期近的在前）
  $('pkDetail').innerHTML = list.map(a => {
    if (a.error) return '';
    const groups = pkDetailGroups(a.packages || [], detailLimit);
    const rowOf = (p, rowGroup) => {
      const k = (p.package_code || '') + '|' + (p.name || '(未命名)');
      const sub = (p.sub_product_code || '').replace(/^sp_tcaca_codebuddyide_?/, '') ||
                  (p.package_code || '').replace(/^TCACA_/, '');
      return '<tr' + (rowGroup ? ' class="pk-hidden-row pk-' + rowGroup +
        '-row" data-pk-row="' + rowGroup + '" hidden' : '') +
        '><td class="mark" aria-hidden="true"><i style="background:' +
        colorOf(k) + '"></i></td>' +
      '<td>' + esc(p.name || '(未命名)') +
        (sub ? '<div class="note">' + esc(sub) + '</div>' : '') + '</td>' +
      '<td class="num">' + fmtTok(p.size) + '</td>' +
      '<td class="num">' + fmtTok(p.remain) + '</td>' +
      '<td class="num">' + fmtTok(p.used) + '</td>' +
      '<td class="num">' + esc((p.created_at || '').slice(0, 16).replace('T', ' ') || '—') + '</td>' +
      '<td class="num">' + esc((p.end_time || '').slice(0, 10) || '—') + '</td>' +
      '</tr>';
    };
    const groupSummary = (group, label, count, size, remain) =>
      '<tr class="pk-group-summary"><td colspan="9"><button type="button" class="pk-group-toggle"' +
      ' data-pk-group="' + group + '" data-count="' + count + '" data-size="' + size +
      '" data-remain="' + remain + '" aria-expanded="false">' + label + '，展开</button></td></tr>';
    const rows = groups.visible.map(p => rowOf(p, '')).join('');
    const restSummary = groups.rest.length
      ? groupSummary('rest', '其余未用完 ' + groups.rest.length + ' 个包（面额合计 ' +
          fmtTok(groups.restSize) + ' · 剩余 ' + fmtTok(groups.restRemain) + '）',
          groups.rest.length, groups.restSize, groups.restRemain) +
        groups.rest.map(p => rowOf(p, 'rest')).join('')
      : '';
    const usedSummary = groups.used.length
      ? groupSummary('used', '已用完 ' + groups.used.length + ' 个包（面额合计 ' +
          fmtTok(groups.usedSize) + '）', groups.used.length, groups.usedSize, 0) +
        groups.used.map(p => rowOf(p, 'used')).join('')
      : '';
    return '<div class="box"><header><h3>' +
      esc(a.nickname || String(a.uid || '').slice(0, 8)) + ' · ' + esc(a.realm || '') +
      '</h3><span class="grow"></span><span class="note">余额 ' + fmtTok(a.remain) +
      ' / 总额 ' + fmtTok(a.size) + ' · 可用 ' + (groups.visible.length + groups.rest.length) + ' 个包' +
      (groups.used.length ? ' / 已用完 ' + groups.used.length + ' 个' : '') +
      ' · 默认展示最早到期 ' + pkDetailLimitValue(detailLimit) + ' 条（' +
      esc(PK_SORT_LABELS[pkSortMode] || '') + '）</span>' +
      '</header><div class="tbl-wrap"><table class="acc"><thead><tr>' +
      '<th class="mark" aria-hidden="true"></th><th>包名 / 来源</th>' +
      '<th class="num">面额</th><th class="num">剩余</th><th class="num">已用</th>' +
      '<th class="num">发放</th><th class="num">到期</th>' +
      '</tr></thead><tbody>' + rows + restSummary + usedSummary + '</tbody></table></div></div>';
  }).join('');
}

if ($('pkDetail')) $('pkDetail').addEventListener('click', ev => {
  const btn = ev.target.closest('button[data-pk-group]');
  if (!btn) return;
  const body = btn.closest('tbody');
  if (!body) return;
  const group = btn.dataset.pkGroup;
  const expanded = btn.getAttribute('aria-expanded') === 'true';
  body.querySelectorAll('tr[data-pk-row="' + group + '"]').forEach(row => { row.hidden = expanded; });
  const count = btn.dataset.count || '0';
  const size = btn.dataset.size || '0';
  const remain = btn.dataset.remain || '0';
  btn.setAttribute('aria-expanded', String(!expanded));
  if (group === 'rest') {
    btn.textContent = expanded
      ? '其余未用完 ' + count + ' 个包（面额合计 ' + fmtTok(size) + ' · 剩余 ' +
        fmtTok(remain) + '），展开'
      : '收起其余未用完 ' + count + ' 个包';
  } else {
    btn.textContent = expanded
      ? '已用完 ' + count + ' 个包（面额合计 ' + fmtTok(size) + '），展开'
      : '收起已用完 ' + count + ' 个包';
  }
});

/* ── 逐包明细排序模式 ─────────────────────────────────────────────── */
/* 逐包明细的排序规则（选择持久化在 localStorage，跨会话记住）：
   end_asc   到期升序（默认）——快过期的包排最前，提醒优先消耗；无到期时间的
             包（上游没下发 end_time）没有可比的日期，统一垫底，不掺进日期序里；
   size_desc 面额降序——原来的展示口径，看「钱从哪来」。
   行序统一由 pkDetailCompare 实现（明细折叠分组共用同一比较器，切换模式时
   折叠组内行序同步跟随）。本块整体放在 renderPackages / renderExpiryDistribution
   之后：前端 harness 按区域切片求值（[PK_ACCOUNT_COLORS, renderExpiryDistribution)
   与 [PK_DEFAULT_DETAIL_LIMIT, renderPackages)），顶层 localStorage/$ 语句落进
   切片区会让无 DOM 桩的求值环境 ReferenceError——上游测试的切片边界不动。 */
const LS_PK_SORT = 'pkSortMode';
let pkSortMode = localStorage.getItem(LS_PK_SORT) || 'end_asc';
const PK_SORT_LABELS = { end_asc: '按到期升序 · 近的在前', size_desc: '按面额降序' };
// 排序切换时重排明细需要 detailLimit（上游折叠配置），loadPackages 拉到后缓存。
let lastDetailLimit = PK_DEFAULT_DETAIL_LIMIT;

// 排序规则控件：恢复上次选择并绑定切换。
if ($('pkSort')) {
  $('pkSort').value = pkSortMode;
  if ($('pkSort').value !== pkSortMode) {        // localStorage 里存了废弃值：回落默认
    pkSortMode = 'end_asc';
    localStorage.setItem(LS_PK_SORT, pkSortMode);   // 不用 removeItem：harness 桩无此方法
    // 必须把回落值写回 select（BUG-18）：赋一个不存在的 option 值会让 value 变成空串，
    // 只改 JS 变量的话用户看到的是「排序：空」且没有任何一项被选中。
    $('pkSort').value = pkSortMode;
  }
  $('pkSort').onchange = () => {
    pkSortMode = $('pkSort').value;
    localStorage.setItem(LS_PK_SORT, pkSortMode);
    if (lastPackages) renderPackages(lastPackages, lastDetailLimit);   // 数据在内存，直接重排
  };
}

// loadPackages 按需拉取：有缓存（上次任意入口拉到的 packages 数据）先直接渲染，
// 不再「切进积分构成页就打一次上游」——逐账号实时查询在账号多时既慢又压上游。
// 无缓存（首次进入）才自动查一次；显式刷新（force=true，点「刷新」按钮）始终实时查。
async function loadPackages(force) {
  // 请求序号（审查 W4F1-061）：btnPk（force）、go('packages')、排序切换重排、首页
  // 到期卡片的 loadExpiry 都会打 /packages。两次实时查询并发时，后完成的旧快照会
  // 写进 lastPackages/lastPackagesAt —— 首页到期卡片随后就显示旧数据。
  const seq = ++packagesSeq;
  if (!force && lastPackages) {
    // 缓存分支也要确保 limit 已解析（bug #15/#11）：先打开首页让到期卡片拉过
    // packages（写 lastPackages 但**不**写 lastDetailLimit），再切到「积分构成」时
    // 会用默认 5。而 cfgLoaded 只在打开配置页时才赋值 —— 所以这里缺配置时补拉一次，
    // 否则配置里的 panel.package_detail_limit 永远不生效。
    if (!cfgLoaded) {
      try { const c = await api('config'); if (seq !== packagesSeq) return; cfgLoaded = c && c.config ? c.config : null; } catch (e) {}
    }
    lastDetailLimit = pkDetailLimit(cfgLoaded);
    renderPackages(lastPackages, lastDetailLimit);
    const ageMin = Math.floor((Date.now() - lastPackagesAt) / 60000);
    if (ageMin > 0) $('pkNote').textContent = lastPackages.accounts.length + ' 个账号 · ' + ageMin + ' 分钟前的数据，点「刷新」更新';
    return;
  }
  $('pkSummary').innerHTML = '<div class="empty">查询中…（逐账号向上游实时查询）</div>';
  $('pkDetail').innerHTML = '';
  $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">查询中…</div>';
  try {
    const [d, c] = await Promise.all([
      api('packages'),
      api('config').catch(() => null),
    ]);
    if (seq !== packagesSeq) return;   // 旧快照：不写缓存、不渲染
    lastPackages = d;                            // 缓存供首页到期卡片与排序切换复用
    lastPackagesAt = Date.now();
    lastDetailLimit = pkDetailLimit(c && c.config);
    renderPackages(d, lastDetailLimit);
  } catch (e) {
    if (seq !== packagesSeq) return;
    $('pkSummary').innerHTML = '<div class="empty">读取失败：' + esc(e.message) + '</div>';
    $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">读取失败：' + esc(e.message) + '</div>';
  }
}

/* ── 积分到期提醒（首页卡片）────────────────────────────────────────── */
/* 积分不是永久的：签到/任务发的裂变包约一个月失效。只看「剩余积分 ÷ 日消耗」
   会系统性偏乐观——用不完的部分到期直接蒸发。这里把「最近要过期的是哪批、
   有多少、到期前每天要至少消耗多少」顶到首页，数据源与「积分构成」共用
   （lastPackages 缓存，EXP_FRESH_MS 内复用，不重复打上游）。 */

// expBatches 把某账号的包聚合成「到期日 → 该日作废积分」升序列表。
// 只统计 remain>0 且有到期时间的包——没余额/长期包到期没有任何影响。
function expBatches(packs) {
  const byDay = new Map();
  for (const p of packs || []) {
    const r = Number(p.remain || 0);
    // 日期必须按**北京时间**取（报告 #20）：后端 DeductionEndTime 是 RFC3339，
    // 直接 slice(0,10) 拿到的是它自身时区的日期串 —— 宿主在 UTC 时比 CST 到期日早一天，
    // 首页到期提醒的日期整体错位。用 pkExpiryMs 解析后按 +8 归一。
    const ms = pkExpiryMs(p);
    if (r <= 0 || !(ms > 0)) continue;
    const t = new Date(ms + 8 * 3600 * 1000).toISOString().slice(0, 10);
    byDay.set(t, (byDay.get(t) || 0) + r);
  }
  return [...byDay.entries()]
    .map(([date, remain]) => ({ date, remain }))
    .sort((a, b) => (a.date < b.date ? -1 : 1));
}

function expDaysLeft(dateStr, today) {
  // 必须按 **CST** 解析（报告 #15）：expBatches 产出的是 CST 日期串，这里若按浏览器
  // 本地时区解析，非 CST 时区的用户会看到「N 天后到期」差一天，与首页快照的
  // 本地日历日算法对不上。
  const ms = Date.parse(dateStr + 'T00:00:00+08:00');
  if (!Number.isFinite(ms)) return NaN;
  return Math.round((ms - today) / 86400000);
}

function renderExpiry(d) {
  const list = (d.accounts || []);
  const today = new Date(); today.setHours(0, 0, 0, 0);
  // 按「最近到期」升序排（issue #125）。
  //
  // 后端 /panel/api/packages 是按**余额降序**返回的，恰好把 CN 账号都排在前面、
  // global 排在末尾，看起来像"按域分组"，其实只是余额顺序。这里再排一次，让
  // "最快过期的排最前"这个唯一重要的顺序成立，且不分域。
  //
  // 排序键用最早到期批次的日期（expBatches 已按日期升序，故 [0] 即最早）。
  // 查询失败的账号、以及无未到期批次的账号没有可比较的到期时间，统一排在最后，
  // 保持它们原本的相对顺序（稳定排序）。
  const keyed = list.map(a => {
    let key = null;
    if (!a.error) {
      const bs = expBatches(a.packages).filter(b => expDaysLeft(b.date, today) >= 0);
      if (bs.length) key = bs[0].date;
    }
    return { a, key };
  });
  keyed.sort((x, y) => {
    if (x.key === y.key) return 0;
    if (x.key === null) return 1;
    if (y.key === null) return -1;
    return x.key < y.key ? -1 : 1;
  });
  let offCount = 0, pausedCount = 0;
  const rows = keyed.map(({ a }) => {
    if (a.error) {
      return '<div class="exp-row"><span class="exp-dot" style="background:var(--ink-3)"></span>' +
        '<span class="exp-nm">' + esc(a.nickname || String(a.uid || '').slice(0, 8)) + '</span>' +
        '<span class="exp-main err">查询失败：' + esc(a.error) + '</span></div>';
    }
    const bs = expBatches(a.packages).filter(b => expDaysLeft(b.date, today) >= 0);
    if (!bs.length) {
      return '<div class="exp-row"><span class="exp-dot" style="background:var(--ok)"></span>' +
        '<span class="exp-nm">' + esc(a.nickname || String(a.uid || '').slice(0, 8)) + '</span>' +
        '<span class="exp-main">无未到期积分</span></div>';
    }
    const first = bs[0];
    const days = expDaysLeft(first.date, today);
    // 三档（上游 44f8f3df）：已禁用 = 不参与选号、余额后台刷新也会跳过，积分无法消耗（日均 —）；
    // 已暂停 = 只影响派发，签到 / 保活 / 余额刷新照常，恢复选号后积分仍可在到期前使用，
    // 到期日是真实压力 —— 单列标签但照常算日均。
    const off = !!a.disabled;
    const paused = !off && !!a.paused;
    const daily = Math.ceil(first.remain / Math.max(1, days));
    const week = bs.filter(b => expDaysLeft(b.date, today) <= 7)
      .reduce((s, b) => s + b.remain, 0);
    // 危险度：≤3 天红（不抓紧就真没了）、≤7 天琥珀、更远绿；已禁用号一律弱化。
    // 上游扣包是 FEFO（按失效时刻升序，实测两号口径一致）：这些快过期批次正是
    // 被消耗得最快的，日均需耗给的是「哪怕单靠这个账号的自然流量也能对齐」的参照。
    const cls = off ? 'var(--ink-3)'
      : days <= 3 ? 'var(--bad)' : days <= 7 ? 'var(--warn)' : 'var(--ok)';
    const dayWord = days === 0 ? '今天到期' : days === 1 ? '明天到期' : days + ' 天后到期';
    const more = bs.length > 4 ? '　等 ' + bs.length + ' 批' : '';
    const rest = bs.slice(1, 4).map(b =>
      '随后 ' + esc(b.date.slice(5)) + ' · ' + fmtTok(b.remain)).join('　') + more;
    const tierBadge = off
      ? '<span class="tag mute" style="margin-left:6px" title="不参与选号，积分无法消耗；重新登录 / 解禁后可在到期前使用">已禁用·不可消耗</span>'
      : paused
        ? '<span class="tag warn" style="margin-left:6px" title="暂停只影响派发：余额仍在刷新，到期日照常计入；恢复选号后可在到期前使用">已暂停 · 暂不消耗</span>'
        : '';
    if (off) offCount++;
    if (paused) pausedCount++;
    return '<div class="exp-row"><span class="exp-dot" style="background:' + cls + '"></span>' +
      '<span class="exp-nm">' + esc(a.nickname || String(a.uid || '').slice(0, 8)) + tierBadge + '</span>' +
      '<span class="exp-main">最近到期 <b>' + esc(first.date) + '</b>（' + dayWord +
      '）· 该批 <b>' + fmtTok(first.remain) + '</b> 积分 · ' +
      (off ? '到期前日均需耗 <b>—</b>（不可消耗）' : '到期前日均需耗 ≥<b>' + fmtTok(daily) + '</b>') +
      (week > first.remain ? ' · 7 天内合计 ' + fmtTok(week) : '') +
      (rest ? '<div class="note">' + rest + '</div>' : '') +
      '</span></div>';
  }).join('');
  $('expList').innerHTML = rows || '<div class="empty">没有账号</div>';
  // 数据新鲜度透明化：走缓存时标注年龄，免得把旧数据误当实时。
  const ageMin = lastPackages ? Math.floor((Date.now() - lastPackagesAt) / 60000) : 0;
  const tierSuffix = (pausedCount ? '，' + pausedCount + ' 个已暂停（仍可恢复）' : '') +
    (offCount ? '，' + offCount + ' 个已禁用不可消耗' : '');
  $('expNote').textContent = (lastPackagesAt && ageMin > 0)
    ? list.length + ' 个账号' + (tierSuffix ? '（' + tierSuffix.slice(1) + '）' : '') + ' · ' + ageMin + ' 分钟前的数据，可点「检查」刷新'
    : list.length + ' 个账号' + (tierSuffix ? '（' + tierSuffix.slice(1) + '）' : '') + ' · 实时查询上游';
  $('expBox').hidden = false;
}

/* 快照版到期提醒：不查上游，直接用 /overview 已有的 credits_earliest_expiry /
   credits_earliest_remaining（由签到与余额后台刷新写入 state.json，默认每 5 分钟
   更新一次）。打开面板即可看到「最近哪批要过期」，成本与首页统计条相同为零。

   与 renderExpiry（逐包明细版）的差异：这里只有**最早一批**的日期与数量，没有
   后续批次、也没法算「7 天内合计」——那是 packages 接口才有的信息。因此卡片上
   保留「检查」按钮作为增强入口，用户想要完整明细再显式触发一次上游查询。 */
function renderExpirySnapshot(d) {
  const list = (d && d.accounts) || [];
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const keyed = list.map(a => {
    // 后端给的是 RFC3339 带时区；无到期信息（长期包/未刷新）的账号排在最后。
    let key = null, ms = 0;
    if (hasRealTime(a.credits_earliest_expiry)) {
      ms = new Date(a.credits_earliest_expiry).getTime();
      key = ms;
    }
    return { a, key, ms };
  });
  keyed.sort((x, y) => {
    if (x.key === null && y.key === null) return 0;
    if (x.key === null) return 1;
    if (y.key === null) return -1;
    return x.key - y.key;
  });
  let offCount = 0, pausedCount = 0;
  const rows = keyed.map(({ a, ms }) => {
    const nm = esc(a.nickname || String(a.uid || '').slice(0, 8));
    // 三档（上游 44f8f3df）：已禁用 = 不可消耗（日均 —）；已暂停 = 只影响派发，
    // 余额仍在刷新，恢复选号后积分可在到期前使用（算日均，只加标签说明）。
    const off = !!a.disabled;
    const paused = !off && !!a.paused;
    const tierBadge = off
      ? '<span class="tag mute" style="margin-left:6px" title="不参与选号，积分无法消耗；重新登录 / 解禁后可在到期前使用">已禁用·不可消耗</span>'
      : paused
        ? '<span class="tag warn" style="margin-left:6px" title="暂停只影响派发：余额仍在刷新，到期日照常计入；恢复选号后可在到期前使用">已暂停 · 暂不消耗</span>'
        : '';
    if (!ms || !a.credits_earliest_remaining) {
      if (off) offCount++; else if (paused) pausedCount++;
      return '<div class="exp-row"><span class="exp-dot" style="background:var(--ok)"></span>' +
        '<span class="exp-nm">' + nm + tierBadge + '</span>' +
        '<span class="exp-main">无近期到期批次</span></div>';
    }
    // 按**日历日差**算（bug #10）：此前 ceil((ms - 今天00:00)/一天)，今天 23:00
    // 到期会得 1 → 文案"明天到期"，日均需耗也偏小；而逐包明细版（expDaysLeft）
    // 用的是日期差，两处口径不一致。
    const d0 = new Date(today); d0.setHours(0, 0, 0, 0);
    const d1 = new Date(ms); d1.setHours(0, 0, 0, 0);
    const days = Math.max(0, Math.round((d1 - d0) / 86400000));
    const remain = Number(a.credits_earliest_remaining || 0);
    const daily = Math.ceil(remain / Math.max(1, days));
    const cls = off ? 'var(--ink-3)'
      : days <= 3 ? 'var(--bad)' : days <= 7 ? 'var(--warn)' : 'var(--ok)';
    const dayWord = days === 0 ? '今天到期' : days === 1 ? '明天到期' : days + ' 天后到期';
    // 本地格式化（bug #7）：toISOString() 输出 UTC 日期，西半球时区会比实际早一天。
    const when = (() => {
      const d = new Date(ms);
      const p2 = n => String(n).padStart(2, '0');
      return d.getFullYear() + '-' + p2(d.getMonth() + 1) + '-' + p2(d.getDate());
    })();
    if (off) offCount++;
    if (paused) pausedCount++;
    return '<div class="exp-row"><span class="exp-dot" style="background:' + cls + '"></span>' +
      '<span class="exp-nm">' + nm + tierBadge + '</span>' +
      '<span class="exp-main">最近到期 <b>' + esc(when) + '</b>（' + dayWord +
      '）· 该批 <b>' + fmtTok(remain) + '</b> 积分 · ' +
      (off ? '到期前日均需耗 <b>—</b>（不可消耗）' : '到期前日均需耗 ≥<b>' + fmtTok(daily) + '</b>') +
      '<div class="note">仅最早一批，点「检查」看全部到期批次</div>' +
      '</span></div>';
  }).join('');
  $('expList').innerHTML = rows || '<div class="empty">没有账号</div>';
  const tierNote = (pausedCount ? '，' + pausedCount + ' 个已暂停（仍可恢复）' : '') +
    (offCount ? '，' + offCount + ' 个已禁用不可消耗' : '');
  $('expNote').textContent = list.length + ' 个账号' +
    (tierNote ? '（' + tierNote.slice(1) + '）' : '') +
    ' · 快照（来自本地状态，点「检查」拉实时明细）';
  $('expBox').hidden = false;
}

async function loadExpiry(force) {
  if (!$('expBox')) return;
  if (expFetching) {
    // 上一轮还在飞：给一句反馈，别让用户以为按钮坏了（BUG-18）
    $('expNote').textContent = '上一轮查询还在进行中，请稍候…';
    return;
  }
  const fresh = lastPackages && (Date.now() - lastPackagesAt) < EXP_FRESH_MS;
  if (fresh && !force) { renderExpiry(lastPackages); return; }
  expFetching = true;
  $('expBox').hidden = false;
  if (!$('expList').children.length) $('expList').innerHTML = '<div class="empty">查询中…（逐账号向上游实时查询）</div>';
  $('expNote').textContent = '查询中…';
  try {
    const d = await api('packages');
    lastPackages = d;                            // 与「积分构成」视图共用同一份缓存
    lastPackagesAt = Date.now();
    renderExpiry(d);
  } catch (e) {
    // textContent 本身不解析 HTML，再套 esc() 会把 `<` 显示成 `&lt;`（bug #18）。
    $('expNote').textContent = '查询失败：' + e.message;
    // 列表不能停在「查询中…」（审查 W4F1-062）：renderExpiry 内部抛错时占位文案永不
    // 更新，用户看到的是一句「查询中」配一句「查询失败」，只能靠刷新页面自救。
    // 已经渲染出真实数据的旧结果保留（比清空更有用），只替换占位态。
    const box = $('expList');
    if (box && /查询中/.test(box.textContent || '')) box.innerHTML = '<div class="empty">查询失败，点「检查」重试</div>';
  }
  expFetching = false;
}

if ($('btnExp')) $('btnExp').onclick = () => loadExpiry(true);

// 「刷新」始终实时查（显式 force，不依赖事件对象真值）
if ($('btnPk')) $('btnPk').onclick = () => loadPackages(true);

// 账号备注（上游 PR #178）：委托监听，避免内联 onclick 被严格 CSP 拦掉。
document.addEventListener('click', async (ev) => {
  const btn = ev.target && ev.target.closest ? ev.target.closest('.remark-btn') : null;
  if (!btn) return;
  const uid = btn.getAttribute('data-uid');
  if (!uid) return;
  // 初值从 data-remark 取（报告 #17）：此前三元两边都是 ''，已有备注永不回填，
  // 改备注等于盲写 —— 用户看不到原内容，一不小心就把旧备注覆盖掉。
  const cur = btn.getAttribute('data-remark') || '';
  const input = prompt('给这个账号写个备注（留空 = 清除）：', cur);
  if (input === null) return;           // 取消
  try {
    await api('accounts/' + encodeURIComponent(uid) + '/remark', {
      method: 'POST',
      body: JSON.stringify({ remark: input }),
    });
    toast('备注已保存');
    loadOverview(true);
  } catch (e) {
    toast('备注保存失败：' + (e && e.message ? e.message : e), 'err');
  }
});

/* 账号身份色板（8 槽）。槽位 0 = var(--accent)（**主题主色**，浅色主题下
   自动跟随；刻意保留，因为它承载的是"第一条线=当前主题强调色"的既有语义，
   不是与状态语义撞车），槽位 1~7 走 CSS 变量 --bh-1..--bh-7，两套主题各一份。

   ── 各槽色相与选它的理由（色相为实测值） ──────────────────────────
   槽0 227°  var(--accent)   主题主色，非新增取舍
   槽1  58°  黄                语义色的 38°(warn) 与 154°(ok) 之间唯一能放的点
   槽2  96°  黄绿              离三语义色都远（≥46°），最"安全"的槽位
   槽3 135°  绿                在 warn/ok 之间的另一侧，与 58° 相距 77°
   槽4 191°  青                冷色区，与 accent(227°) 相距 36°
   槽5 247°  蓝紫              与 accent 相距 19°，靠明度/饱和度区分（见下）
   槽6 295°  品红              远离所有语义色（≥66°）
   槽7 343°  玫红              与 bad(2.6°) 相距 20°，靠低饱和暖粉区分
   相邻间距：77/40/42/42/42/42/40 度（槽1→槽7 内部链），最小 40°。

   ── 为何避开语义色 ────────────────────────────────────────────────
   绿/红/黄已被状态语义占用（--ok 可用 / --bad 失败 / --warn 限流告警）。
   账号身份色若与它们同色相，同一颜色就有两个互斥含义（"某账号" vs "状态"），
   读者必然误读 —— 这是 §十一"一个视觉通道只承载一种含义"的直接推论。
   故 1~7 槽都把色相放在距 warn/ok/bad 至少 20° 的位置（浅色主题下
   warn 37°、ok 155°、bad 3°，均已核验）。

   ⚠️ 这里有一个**已实测的取舍**，勿轻改：要求「8 色 + 相邻相差距 ≥40° +
   同时避开 全部 4 个语义色(含 accent) ±20°」三者**数学上不可同时成立** ——
   4 个禁区共占 160°，而 8 槽相邻 ≥40° 需要 320° 的弧，160+320 > 360。
   穷举求解证实：若同时避开 accent，最大可实现的相邻最小间距只有 38.5°。
   因此本色板选择：**槽位 0 复用 accent（不视为撞车）**，1~7 槽避开 warn/ok/bad
   且相邻间距 ≥40°。槽 5(247°) 与 accent 相距仅 19° 是这一取舍的唯一代价 ——
   它靠**明显不同的明度/饱和度**（accent 是高饱和靛蓝、槽5 是亮紫）来区分，
   这是 20° 色相判据之外的第二条判据，符合任务"或明度/饱和度明显不同"的允许。

   ── 两套主题（硬编码 hex 必须两套，见 index.html） ────────────────
   对比度实测（深底 #14171f / 浅底 #ffffff，WCAG 对比度）：
     槽1 13.3/4.6  槽2 14.1/4.5  槽3 13.5/4.5  槽4 11.8/4.5
     槽5  6.4/11.8 槽6  7.1/5.9  槽7  6.7/6.4   槽0(var(--accent)) 4.9/5.4
   全部达到非文本对比度 3:1 的要求，且多数 ≥4.5:1。 */
const BH_COLORS = [
  'var(--accent)', 'var(--bh-1)', 'var(--bh-2)', 'var(--bh-3)',
  'var(--bh-4)', 'var(--bh-5)', 'var(--bh-6)', 'var(--bh-7)',
];
/* 域元数据：cn = 国内（CodeBuddy），global = 国际（WorkBuddy）。
   两域的积分不同源、不可互换（连上游 base 与模型目录都不同），
   因此**跨域求和语义不成立** —— 余额趋势与模型页都必须分域展示，
   不做"国内 + 国际"的全局总计。 */
const BH_REALMS = [
  { key: 'cn', label: '国内' },
  { key: 'global', label: '国际' },
];
/* bhRealm 当前选中的域。null = 尚未初始化（首次加载时按数据自动选一个非空域）。 */
let bhRealm = null;
/* bhRealmPicked 用户是否**显式**点过域切换（审查 W4F1-065）。
   为什么需要它：loadBalance 每次响应都会跑 `!all.some(s => realmOf(s) === bhRealm)`
   来兜「记住的域已无数据」，但并发时旧响应（只有 cn 数据）回来会把用户刚点的
   global 弹回 cn —— 那一刻新域的 series 还没到。显式选过之后就不再自动改域。 */
let bhRealmPicked = false;
/* realmOf 归一化账号域：空/未知归入 'other'（不静默丢弃，让它可见）。 */
function realmOf(s) {
  const r = (s && s.realm) || '';
  return r === 'cn' || r === 'global' ? r : 'other';
}
/* pickRealm 选择默认域：优先记住的选择，其次第一个有数据的已知域。 */
function pickRealm(rows) {
  const have = {};
  rows.forEach(s => { have[realmOf(s)] = true; });
  const remembered = (function () {
    try { return localStorage.getItem('bhRealm'); } catch (e) { return null; }
  })();
  if (remembered && have[remembered]) return remembered;
  const first = BH_REALMS.find(r => have[r.key]);
  if (first) return first.key;
  return have.other ? 'other' : (BH_REALMS[0] && BH_REALMS[0].key) || 'cn';
}
/* filterRealm 取当前域的账号行。 */
function filterRealm(rows, realm) {
  return rows.filter(s => realmOf(s) === realm);
}
/* renderBalanceChart 画多账号余额折线。
   x 轴按**真实时间比例**排布（30 分钟等间隔），而非数据序号等距——
   因为"什么时候到账/掉分"本身就是这张图要回答的问题。 */
function renderBalanceChart(series) {
  const host = $('bhChart');
  const rows = (series || []).filter(s => (s.points || []).length >= 1);
  if (!rows.length) {
    host.innerHTML = '<div class="us-empty">暂无余额采样。服务每 30 分钟自动记录一点，' +
      '余额刷新后即出现（也可点上方「刷新」立即采样一次）。</div>';
    return;
  }
  let t0 = Infinity, t1 = -Infinity, lo = Infinity, hi = -Infinity;
  rows.forEach(s => s.points.forEach(p => {
    const t = Number(p.t) * 1000;
    if (t < t0) t0 = t;
    if (t > t1) t1 = t;
    const c = Number(p.c);
    if (c < lo) lo = c;
    if (c > hi) hi = c;
  }));
  if (t1 <= t0) t1 = t0 + 1;                  // 单点：给最小跨度，避免除零
  if (hi <= lo) hi = lo + 1;                  // 水平线：撑开一点，否则贴边
  // y 轴下界（20260918 用户反馈"丑"的真实根因）。
  //
  // 现象：坐标轴 1854~7499，但两条线都在 2400 以上 —— 底部一大片空白。
  // 根因：`lo = Math.max(0, lo - pad)` 把下界夹到 0。夹 0 本身是对的
  //       （§十：余额非负，不能画负刻度），但代价是最低值离 0 很远时底部全空。
  //
  // 关键区分（我一开始诊断错了）：所谓"中间空档"实测只有 440/7833 = 5.6%，
  // 不是问题；真正的浪费是 0 ~ 最低值 这段（30.6%）。
  //
  // 修法：下界取 max(0, 最低值-留白)，仅当最低值本身贴近 0（< 轴高 15%）时
  // 才贴 0（那时更符合"余额从 0 起"的直觉）。
  // 不违反 §十：下界仍是真实值域下沿，轴标签是真余额，不产出不可能的刻度。
  const pad = (hi - lo) * 0.12;
  const rawLo = Math.max(0, lo - pad);
  const dataLo = lo;
  hi += pad;
  const AXIS_ZERO_SNAP = 0.15;
  lo = (dataLo <= (hi - rawLo) * AXIS_ZERO_SNAP) ? 0 : rawLo;

  // 坐标系 1:1：W 取容器实际宽度，文字/线宽不再被 CSS 缩放（见 measureWidth 注释）。
  const W = measureWidth(host), H = 200, PL = 52, PR = 12, PT = 12, PB = 26;
  const iw = W - PL - PR, ih = H - PT - PB;
  const X = t => PL + iw * ((t - t0) / (t1 - t0));
  // Y 映射：单段线性（不压缩空档 —— 实测空档仅 5.6%，压缩反而放大它）。
  const Y = c => PT + ih - ih * ((c - lo) / (hi - lo));
  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" preserveAspectRatio="none" role="img">';
  for (let i = 0; i <= 4; i++) {              // y 轴 4 档刻度
    const v = lo + (hi - lo) * i / 4;
    const y = Y(v);
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) + '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) + '" text-anchor="end">' +
      fmtNum(Math.round(v)) + '</text>';
  }
  out += '<line class="ax" x1="' + PL + '" y1="' + (PT + ih) + '" x2="' + (W - PR) + '" y2="' + (PT + ih) + '"/>';

  // 轴不从 0 起时**必须显式标注**（§十一：口径不标注会被误读）。
  // 不标的话，读者会把"两线贴得很近/很远"按 0 基线理解，从而**高估相对差距**。
  // 这里画一个标准的"截断轴"符号（轴左下两道斜杠）+ 文字说明。
  if (lo > 0) {
    const yb = PT + ih;
    out += '<path class="axbreak" d="M' + (PL - 4) + ' ' + (yb - 3) + ' l4 -6 M' + (PL + 1) + ' ' +
      (yb - 3) + ' l4 -6" fill="none" stroke-width="1.4"/>';
    out += '<text class="tk" x="' + (PL + 9) + '" y="' + (yb - 4) + '" text-anchor="start">轴不从 0 起</text>';
  }

  const spanDays = (t1 - t0) / 86400000;      // x 轴标签：首/中/末三点
  const fmtT = t => {
    const d = new Date(t);
    const mm = String(d.getMonth() + 1).padStart(2, '0');
    const dd = String(d.getDate()).padStart(2, '0');
    if (spanDays <= 2) return mm + '-' + dd + ' ' + String(d.getHours()).padStart(2, '0') + ':00';
    return mm + '-' + dd;
  };
  // x 轴刻度：与下方「每日变化」图**用同一套刻度密度**（都按天数 / 10 取整）。
  // 为什么必须一致（设计心理学 · 格式塔相似律）：两张图上下排列、共享同一个时间窗，
  // 读者想回答「10-15 那根大绿柱对应上图的哪一段」时靠的是纵向对齐刻度；
  // 旧实现上图固定 3 点、下图按天算 8 点，两张图刻度错位，无法对照。
  const tickCount = Math.max(2, Math.min(10, Math.ceil(spanDays / 3) + 1));
  for (let i = 0; i < tickCount; i++) {
    const t = t0 + (t1 - t0) * (tickCount === 1 ? 0 : i / (tickCount - 1));
    out += '<text class="tk" x="' + X(t).toFixed(1) + '" y="' + (H - 8) +
      '" text-anchor="' + (i === 0 ? 'start' : i === tickCount - 1 ? 'end' : 'middle') + '">' + esc(fmtT(t)) + '</text>';
  }

  // 色板序号只按**健康系列**推进：失效号用灰线但不占号，避免健康号换色。
  // colorOf 顺带记下每条线**实际**用的颜色（审查 W4F1-064）：图例此前用
  // `BH_COLORS[i % ...]`（i 是含失效号的行下标），只要域里有一个失效号且不在末尾，
  // 其后的每条线都与图例错位一格 —— 用户按图例认账号会认错。
  let liveIdx = 0;
  const colorOf = new Map();
  rows.forEach((s, si) => {
    const dead = bhIsDead(s);
    const color = bhColorOf(s.uid, dead ? 0 : liveIdx++, dead);
    colorOf.set(s.uid, color);
    // 先降采样再算坐标/画曲线：保留桶内极值，尖峰不丢。
    const rawPts = decimate(s.points, Math.max(80, Math.round(iw / 3)));
    const pts = rawPts.map(p => ({ x: X(Number(p.t) * 1000), y: Y(Number(p.c)), c: Number(p.c), t: Number(p.t) * 1000, g: p.d }));
    // 平滑 <path>（monotone，不过冲 —— 见 smoothPath 注释）+ 统一线宽/线帽。
    // 线宽按**本图系列数**取档，两处折线共用同一函数，风格不会各走各的。
    out += '<path fill="none" stroke="' + color + '" stroke-width="' + lineWidthFor(rows.length) +
      '" stroke-linecap="round" stroke-linejoin="round" d="' + smoothPath(pts) + '"/>';
    // 点标记：**只标"显著变化"**，不是每个点都画圈。
    //
    // 为何改（20260918 用户反馈"丑"）：原先 delta !== 0 就画圈，151 个采样点
    // × 2 账号 ≈ 300 个绿/红圆点。折线本身已表达趋势，圆点是**重复编码**；
    // 而鲜艳小圆点是人眼**前注意加工**最易捕捉的特征 —— 结果注意力被 300 个点
    // 抓走，反而看不见"线"（想看的趋势）。且相邻点间距 ~7px、圆点直径 6px，
    // 已经糊成一条花带，退化为噪音。
    //
    // 阈值取该账号**自身跨度**的 3%（而非固定值）：水位 4000 的号与 400 的号，
    // "显著"的绝对量不同，用相对值才等价可比。跨度极小时保底 1，避免永不标记。
    const span = Math.max(1, hi - lo);
    const markMin = Math.max(1, span * 0.03);
    // 点数自适应：点数 > POINT_MARK_MAX 时不再逐点画实心小圆（见其注释），
    // 显著变化点仍然标记 —— 两者是不同用途：前者是"采样点"，后者是"事件"。
    const markAll = shouldMarkPoints(pts.length);
    pts.forEach((p, i) => {
      const prev = i > 0 ? pts[i - 1] : null;
      const delta = prev ? p.c - prev.c : 0;
      const sig = prev && Math.abs(delta) >= markMin;
      const up = delta > 0;
      const when = new Date(p.t).toLocaleString('zh-CN', { hour12: false });
      const head = (s.name || s.uid.slice(0, 8)) + '  ' + when + (p.g ? '（日粒度）' : '');
      const tip = head + '\n余额 ' + fmtNum(p.c) +
        (prev ? '\n较上一点 ' + (delta > 0 ? '+' : '') + fmtNum(delta) : '');
      if (sig) {
        // 显著变化：涨=绿、跌=红（唯一允许"借用"语义色的地方 —— 因为它
        // 表达的**就是**涨跌语义，不是账号身份）。
        out += '<circle cx="' + p.x.toFixed(1) + '" cy="' + p.y.toFixed(1) + '" r="2.6" ' +
          'fill="' + (up ? 'var(--ok)' : 'var(--bad)') + '"><title>' + esc(tip) + '</title></circle>';
      } else if (markAll) {
        out += drawPointMarker(p.x, p.y, true, color, tip);
      } else {
        // 点太密：不画圆点，但**保留透明热区**，悬停仍可查任意点。
        // 减少的是视觉噪音，不是信息量 —— 这是"降噪"与"减信息"的关键区别。
        out += drawPointMarker(p.x, p.y, false, color, tip);
      }
    });
    const last = pts[pts.length - 1];          // 末点加大命中圈，便于悬停
    out += '<circle cx="' + last.x.toFixed(1) + '" cy="' + last.y.toFixed(1) + '" r="9" fill="transparent">' +
      '<title>' + esc(s.name || s.uid.slice(0, 8)) + '  当前 ' + fmtNum(last.c) + '</title></circle>';
  });
  out += '</svg>';
  host.innerHTML = out;

  const lg = $('bhLegend');
  // 账号名加 truncate 包装：超长名（如「汪羽杰（工作相关内容不要发v）」）会挤压卡头，
  // 按 12em 截断 + 省略号，完整名放 title 悬浮可见（识别优先、完整信息可及）。
  // 取色一律复用上面的 colorOf（审查 W4F1-064）：图例与线必须是同一套颜色。
  if (lg) lg.innerHTML = rows.map((s, i) => {
    const nm = s.name || s.uid.slice(0, 8);
    const sw = colorOf.get(s.uid) || BH_COLORS[i % BH_COLORS.length];
    return '<i class="sw" style="background:' + sw + '"></i>' +
      '<span class="lg-name" title="' + esc(nm) + '">' + esc(nm) + '</span>';
  }).join(' ');
}
/* renderDailyBars 画「每日变化」分组柱状图：x = 日期，每账号一根。
   与余额折线的区别：折线看"水位随时间"，这里看"每天的净变化量"（涨跌方向 + 幅度）。
   不完整日（今日 / 服务中途启用那天）用低透明度 + 虚线描边标出 —— 否则
   「今天只涨了一点」会被误读成「今天赚得少」，其实是当天还没采完。 */
function renderDailyBars(series) {
  const host = $('bhDaily');
  if (!host) return;
  // 收集所有日期（并集，升序）
  const daySet = new Set();
  series.forEach(s => (s.daily || []).forEach(d => daySet.add(d.day)));
  const days = [...daySet].sort();
  if (!days.length) {
    host.innerHTML = '<div class="us-empty">暂无按日数据（需跨过零点后才出现第一天）。</div>';
    const lg = $('bhDailyLegend');
    if (lg) lg.innerHTML = '';
    return;
  }
  // 每个账号每天的变化值，以及是否有任一不完整
  const map = new Map(); // uid -> {day: {change, full}}
  const fullMap = new Map();
  series.forEach(s => {
    const m = {};
    (s.daily || []).forEach(d => { m[d.day] = d.change; if (!d.full) fullMap.set(s.uid + '|' + d.day, true); });
    map.set(s.uid, m);
  });
  // y 轴范围：正负分开，零轴居中
  let hi = 0, lo = 0;
  series.forEach(s => (s.daily || []).forEach(d => {
    if (d.change > hi) hi = d.change;
    if (d.change < lo) lo = d.change;
  }));
  // ⭐ 离群点裁剪（20261021）：纵轴用 P95 分位而非极值，超出者单独标记。
  // 为什么：一次 +4414 的到账（如新手礼包）会把轴拉到 ±4414，其余日常 ±500
  // 的波动被压成 2px 短线 —— 韦伯-费希纳定律：人读的是**比例**，轴被离群值
  // 撑开后，真正想看的「今天比昨天多赚多少」在视觉上消失，80% 的像素在
  // 表达「接近零」（数据墨水比极低）。
  // 做法：把 |change| 排序取 P95 作为轴范围，超出者画成贴顶的三角标记 +
  // title 标注真实值 —— 既保留离群点的存在感，又让主体数据可读。
  const absVals = [];
  series.forEach(sr => (sr.daily || []).forEach(d => {
    if (!d || typeof d.change !== 'number') return;
    if (!days.includes(d.day)) return;
    absVals.push(Math.abs(d.change));
  }));
  if (absVals.length >= 8) {
    absVals.sort((a, b) => a - b);
    const p95 = absVals[Math.floor(absVals.length * 0.95)];
    // 只用 P95 收窄「明显比主体大一个量级」的离群点；不无条件裁剪，
    // 否则数据本身就在高位时会被误裁。判据：极值 > P95 的 3 倍才启用。
    const curMax = Math.max(Math.abs(hi), Math.abs(lo));
    if (p95 > 0 && curMax > p95 * 3) {
      hi = Math.min(hi, p95 * 1.12);
      lo = Math.max(lo, -p95 * 1.12);
    }
  }

  // 上下独立缩放 + 各留 12% 余量（不再强制对称）。
  // 为什么：强制对称（hi=lo=-span）在"几乎只涨"的数据上会把下半区留成
  // 5 倍空白（实测 +1998/-393 → 轴 ±1998），视觉上又空又怪，且正柱贴顶。
  // 独立缩放让柱高比例真实反映数值比例。
  // 边界断言（§十：不得产出物理上不可能的值）：日变化可正可负，故只在
  // 该侧确有数据时才外扩；两侧都无数据时兜底 ±1 避免除零。
  if (hi > 0) hi *= 1.12;
  if (lo < 0) lo *= 1.12;
  // 单侧有数据时，给另一侧留一点呼吸空间，否则零轴贴边、柱子像被裁掉。
  if (hi > 0 && lo === 0) lo = -Math.max(1, hi * 0.15);
  if (lo < 0 && hi === 0) hi = Math.max(1, -lo * 0.15);
  if (hi === 0 && lo === 0) { hi = 1; lo = -1; }

  // 坐标系 1:1（同余额折线，见 measureWidth 注释）。
  const W = measureWidth(host), H = 180, PL = 56, PR = 12, PT = 14, PB = 34;
  const iw = W - PL - PR, ih = H - PT - PB;
  const Y = v => PT + ih - ih * ((v - lo) / (hi - lo));
  const zeroY = Y(0);

  const nAcc = Math.max(1, series.length);
  const groupW = iw / days.length;
  const bw = Math.max(2, Math.min(14, (groupW - 8 - Math.max(0, nAcc - 1)) / nAcc));

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" preserveAspectRatio="none" role="img">';
  // 网格（4 档）+ 零轴加粗
  for (let i = 0; i <= 4; i++) {
    const v = lo + (hi - lo) * i / 4;
    const y = Y(v);
    const isZero = Math.abs(v) < Math.max(hi, -lo) / 8;
    out += '<line class="' + (isZero ? 'ax' : 'gl') + '" x1="' + PL + '" y1="' + y.toFixed(1) +
      '" x2="' + (W - PR) + '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) + '" text-anchor="end">' +
      (v > 0 ? '+' : '') + fmtNum(Math.round(v)) + '</text>';
  }
  // 色板序号只按健康系列推进，与折线同一口径（见 bhColorOf 注释）——
  // 否则同一账号在两张图上颜色不同。
  const barColor = new Map();
  let barLive = 0;
  series.forEach(s => {
    const dead = bhIsDead(s);
    barColor.set(s.uid, bhColorOf(s.uid, dead ? 0 : barLive++, dead));
  });
  // 每日一组柱
  days.forEach((day, di) => {
    const gx = PL + di * groupW;
    series.forEach((s, si) => {
      const v = (map.get(s.uid) || {})[day];
      if (v === undefined) return;
      const color = barColor.get(s.uid) || 'var(--ink-3)';
      // 组内柱之间留 1px 缝：无缝隙时相邻两柱会被知觉成一个整体
      // （格式塔共边界效应），看不出"两根独立的柱"。
      const gap = nAcc > 1 ? 1 : 0;
      const x = gx + (groupW - (bw * nAcc + gap * (nAcc - 1))) / 2 + si * (bw + gap);
      const y0 = Math.min(zeroY, Y(v)), h = Math.max(1, Math.abs(Y(v) - zeroY));
      const incomplete = fullMap.get(s.uid + '|' + day);
      // <title> 必须挂在柱子自己身上（issue #289）：作为 <svg> 根的直接子节点时浏览器把
      // 它当整图说明，于是**所有柱子共用第一条**；包进空的 <g> 也没有可悬停的几何，
      // 同样不生效。token 图（renderUsageChart）早在 <rect> 里写子节点。
      const tip = '<title>' + esc(s.name || s.uid.slice(0, 8)) + '  ' + esc(day) + '\n' +
        (v > 0 ? '+' : '') + fmtNum(v) + (incomplete ? '\n⚠️ 该日采样不完整（当天未结束或中途启用）' : '') + '</title>';
      // 零值画一条中性底痕（与 buka 规范一致：0 值也要可见）
      if (v === 0) {
        out += '<rect x="' + x.toFixed(1) + '" y="' + (zeroY - 1).toFixed(1) + '" width="' + bw.toFixed(1) +
          '" height="2" fill="var(--line)" rx="1">' + tip + '</rect>';
      } else {
        // 离群点（超出裁剪后的轴范围）：柱子贴边 + 顶部三角标记，
        // 让读者一眼看出「这根比轴还高」，而不是误以为它只有这么高。
        const clippedHi = v > hi, clippedLo = v < lo;
        out += '<rect x="' + x.toFixed(1) + '" y="' + y0.toFixed(1) + '" width="' + bw.toFixed(1) +
          '" height="' + h.toFixed(1) + '" fill="' + (v > 0 ? 'var(--ok)' : 'var(--bad)') + '"' +
          (incomplete ? ' opacity=".38" stroke="' + color + '" stroke-width="1" stroke-dasharray="2 2"' : '') +
          ' rx="1.5">' + tip + '</rect>';
        if (clippedHi || clippedLo) {
          const ty = clippedHi ? PT : PT + ih;
          out += '<path d="M' + (x + bw / 2).toFixed(1) + ' ' + (clippedHi ? ty : ty - 5).toFixed(1) +
            ' l-3.5 ' + (clippedHi ? 5 : -5) + ' h7 z" fill="var(--ink-2)" opacity=".9">' +
            '<title>超出纵轴范围（已裁剪），实际 ' + (v > 0 ? '+' : '') + fmtNum(v) + '</title></path>';
        }
      }
    });
    // x 轴日期标签（稀疏）
    // 与上方「积分水位」图同一口径（天数 / 3 + 1，夹在 2~10 之间），保证可纵向对照。
    const every = Math.max(1, Math.ceil(days.length / Math.max(2, Math.min(10, Math.ceil(days.length / 3) + 1))));
    if (di % every === 0) {
      out += '<text class="tk" x="' + (gx + groupW / 2).toFixed(1) + '" y="' + (H - 12) +
        '" text-anchor="middle">' + esc(day.slice(5)) + '</text>';
    }
  });
  out += '</svg>';
  host.innerHTML = out;

  // 图例：柱色表示**涨跌**（绿=净增、红=净减），不表示账号——账号由组内
  // 左→右的位置区分（与下方表格行序一致）。故这里只说明颜色语义，
  // 再按位置列出账号顺序，避免"颜色=账号"的错误暗示。
  const lg = $('bhDailyLegend');
  if (lg) lg.innerHTML =
    '<span class="lg-key"><i class="sw" style="background:var(--ok)"></i>净增</span>' +
    '<span class="lg-key"><i class="sw" style="background:var(--bad)"></i>净减</span>' +
    '<span class="lg-sep"></span>' +
    '<span class="lg-order">组内左→右：' +
    series.map((s, i) => (i + 1) + '. ' + esc(s.name || s.uid.slice(0, 8))).join('　') +
    '</span>';
}
/* 取某账号的「今日/昨日」变化（用于表格列）。 */
function dayChangeOf(s, which) {
  const d = s.daily || [];
  if (!d.length) return null;
  if (which === 'today') return d[d.length - 1];
  return d.length >= 2 ? d[d.length - 2] : null;
}
function fmtChange(v, full) {
  if (v === null || v === undefined) return '—';
  const txt = (v > 0 ? '+' : '') + fmtNum(v);
  const color = v > 0 ? 'var(--ok)' : v < 0 ? 'var(--bad)' : 'inherit';
  // 不完整日用虚线底 + 提示，避免与完整日直接比较
  return '<span style="color:' + color + (full ? '' : '; opacity:.6') + '"' +
    (full ? '' : ' title="该日采样不完整（当天未结束或中途启用），不宜与完整日直接比较"') + '>' + txt + '</span>';
}
/* monthFlowOf 取某账号**当月**的消耗/到账合计，以及这份合计是否覆盖了整月。
   返回 { consumed, gained, covered, firstDay, today }：
     - consumed/gained：本月已发生部分的下界估计（口径同 Daily，相邻采样差值累加）；
     - covered=false 表示 s.daily 里没有当月 1 号及更早的点 → 窗口没覆盖整月，
       此时数值只是「窗口内那几天」的和，必须淡化并标注，否则会被当成整月值；
     - firstDay 是当月最早有数据的那天，用于标题说明到底从哪天算起。

   为什么不做「全年」：balance 折叠成日粒度后每账号每天只剩 1 个点，虽然
   折叠时已把当日流量写在点上（Point.Consumed/Gained），但 30 天窗口以外的
   日仍受 dayKeep 约束，且 balance_history 的 days 被钳在 30（panel.go）。
   超出窗口的月份这里拿不到数据，故只算本月、且显式标注覆盖范围。 */
function monthFlowOf(s, now) {
  const d = s.daily || [];
  const today = new Date(now || Date.now());
  const ym = today.getFullYear() + '-' + String(today.getMonth() + 1).padStart(2, '0');
  const firstOfMonth = ym + '-01';
  let consumed = 0, gained = 0, n = 0, firstDay = null;
  d.forEach(x => {
    if (!x || typeof x.day !== 'string' || x.day.slice(0, 7) !== ym) return;
    if (typeof x.consumed === 'number') consumed += x.consumed;
    if (typeof x.gained === 'number') gained += x.gained;
    n++;
    if (!firstDay || x.day < firstDay) firstDay = x.day;
  });
  return {
    consumed: consumed,
    gained: gained,
    covered: !!firstDay && firstDay <= firstOfMonth,
    firstDay: firstDay,
    days: n,
  };
}
/* fmtFlow 渲染「消耗/到账」这类恒非负的流量值。
   与 fmtChange 的区别：这些量不表示方向（消耗恒 >=0），故不用涨跌色，
   用中性色 + 弱化不完整日。0 显示为 "–"（无变化比 "0" 更易扫读）。 */
/* fmtFlow 渲染「消耗/到账」单个数值（今日或本月的一行）。
   「无数据」与「零」必须用**不同符号**（§十一 口径标注）。

   事故：原先零值用 en-dash「–」(U+2013)、无数据用 em-dash「—」(U+2014) ——
   两者都是一条横线，12px 下仅差 6px 宽，扫视时无法区分（用户看到「今日消耗 –」
   以为是"没数据"，实际是当天消耗 0）。故：零值显式写 0（灰化），无数据才「—」。
   dim=true 表示该数口径受限（不完整日 / 本月未覆盖整月），淡化 + title 说明。 */
function fmtFlow(v, dim, dimTitle) {
  if (v === null || v === undefined) return '<span class="fl-na">—</span>';
  const n = Number(v);
  // NaN 不能落进「零」分支（审查 W4F1-071）：`!n` 对 NaN 同样为真，于是「数据异常」
  // 被渲染成「确实没有消耗」—— 两个完全不同的结论共用了同一个符号。
  if (!Number.isFinite(n)) return '<span class="fl-na" title="数据异常（不是数值）">—</span>';
  if (!n) {
    return '<span class="fl-zero" title="' + (dim ? esc(dimTitle || "该日采样不完整") :
      "该区间无消耗记录（余额未下降过）") + '">0</span>';
  }
  return '<span class="fl-v' + (dim ? ' fl-dim' : '') + '"' +
    (dim ? ' title="' + esc(dimTitle || "该区间采样不完整，为下界估计") + '"' : '') + '>' +
    fmtNum(n) + '</span>';
}
/* fmtFlowCell 把「今日 / 本月」两行合成一个单元格（方案 A：不增列）。
   上行 = 今日（完整度口径同「今日」列），下行 = 本月。
   本月行有两种受限情形，都必须标注而不是静默给数字：
     - 窗口未覆盖整月（monthFlowOf().covered === false）→ 淡化 + 说明起算日；
     - bhWindow 选了「近 24 小时」→ 本月合计几乎等于今日，等于没意义，直接说明。 */
function fmtFlowCell(today, month, key, winDays) {
  const t = fmtFlow(today && today[key], !!today && !today.full,
    '该日采样不完整（当天未结束或中途启用），消耗/到账均为下界估计');
  let m;
  if (!month || !month.days) {
    m = fmtFlow(null); // 本月无任何采样
  } else if (Number(winDays) < 28) {
    // 窗口短于 28 天时「本月」必然不含全月，数字虽真但会误导 —— 只标下标不显示值。
    m = '<span class="fl-na" title="当前窗口不足以覆盖整月，切到「近 30 天」才可看本月值">—</span>';
  } else if (!month.covered) {
    m = fmtFlow(month[key], true,
      '窗口只覆盖本月 ' + String(month.firstDay || '').slice(5) + ' 起，本月值为该区间之和（下界）');
  } else {
    m = fmtFlow(month[key], false);
  }
  return '<td class="num fl" title="上行 今日 / 下行 本月">' +
    '<span class="fl-row">' + t + '</span>' +
    '<span class="fl-row fl-sub">' + m + '</span></td>';
}
function bhCard(k, v, tone) {
  return '<div class="st"><span class="k">' + esc(k) + '</span><span class="v' +
    (tone ? ' ' + tone : '') + '">' + esc(v) + '</span></div>';
}
/* renderRealmSeg 画域切换分段控件。只列出**有数据的域**（避免点了空白页），
   并在按钮上标明账号数，让"这个域有几个号"一眼可见。 */
function renderRealmSeg(all) {
  const seg = $('bhRealmSeg');
  if (!seg) return;
  const count = {};
  all.forEach(s => { const r = realmOf(s); count[r] = (count[r] || 0) + 1; });
  const items = BH_REALMS.filter(r => count[r.key]).concat(
    count.other ? [{ key: 'other', label: '其他' }] : []);
  if (!items.length) { seg.innerHTML = ''; return; }
  seg.innerHTML = items.map(r =>
    '<button type="button" aria-pressed="' + (r.key === bhRealm ? 'true' : 'false') + '" data-realm="' + esc(r.key) + '">' +
    esc(r.label) + ' · ' + count[r.key] + '</button>').join('');
  Array.prototype.forEach.call(seg.querySelectorAll('button'), function (b) {
    b.onclick = function () {
      bhRealmPicked = true;   // 用户显式选域（审查 W4F1-065）：此后不再自动改域
      bhRealm = b.getAttribute('data-realm');
      try { localStorage.setItem('bhRealm', bhRealm); } catch (e) { /* 隐私模式：忽略 */ }
      loadBalance();
    };
  });
}
/* renderBalanceFoot 画「按账号」表的合计行（**域内小计**）。
   口径纪律（§十：不得产出语义错误的数）：
     - 当前 / 净变化 / 今日 / 昨日 / 采样点 —— 可加，给出合计；
     - 最低 / 最高 —— **不可加**！各账号的低谷/高峰不在同一时刻，
       Σ最低 没有任何物理含义（会得出一个从未存在过的水位），故填 "—"。
   不做跨域总计：cn 与 global 的积分不同源、不可互换（见 BH_REALMS）。 */
// bhIsDead 该账号当前是否已失效（禁用）。暂停**不算** —— 暂停号照常保号、
// 余额仍在更新，只是暂不接流量，图上应按活号正常着色。
function bhIsDead(s) {
  const a = acctStateOf(s && s.uid);
  return !!(a && a.disabled);
}

// bhColorOf 余额趋势统一取色：失效账号一律用灰线，且**不占色板序号**。
//
// 两个要点：
//  1. 失效号用灰 —— 与表格里 bh-dead 行的去色一致，图上也不能让死号的颜色
//     和活号一样鲜；它已经不再更新，艳丽的线会误导人以为「还在跑」。
//  2. 灰线**不参与色板轮转** —— 否则某个健康号会因前面多了一个死号而换色，
//     同一账号在不同时间/不同域下颜色飘移，读者对不上。
function bhColorOf(uid, colorIndex, isDead) {
  if (isDead) return 'var(--ink-3)';
  return BH_COLORS[colorIndex % BH_COLORS.length];
}

// acctStateOf 按 uid 取该账号的最新状态（来自 overview 缓存）。无记录 → null。
// 余额趋势的「可用 N/M」用它，与账号池列表**共用同一处口径** —— 明细与合计
// 各算各的，是本仓踩过的坑。
function acctStateOf(uid) {
  const list = (overviewData && overviewData.accounts) || [];
  for (let i = 0; i < list.length; i++) {
    if (list[i].uid === uid) return list[i];
  }
  return null;
}

function renderBalanceFoot(rows, now, winDays) {
  const host = $('bhAccFoot');
  if (!host) return;
  if (!rows.length) { host.innerHTML = ''; return; }
  // 合计行的本月口径与明细行必须**同源**（同一个 now、同一个窗口），
  // 否则行与合计会在"覆盖了几天"上打架。
  const footNow = now, footDays = winDays;
  let cur = 0, chg = 0, pts = 0;
  let todaySum = 0, todayHas = false, ydaySum = 0, ydayHas = false;
  let consSum = 0, consHas = false, gainSum = 0, gainHas = false;
  // 本月合计：逐账号求和（同域绝对量可加），覆盖范围按「是否所有账号都覆盖整月」
  // 取严 —— 只要有一个账号的本月不全，合计就不全，不能当成整月值展示。
  let mcSum = 0, mgSum = 0, mHas = false, mCovered = true, mFirstDay = null;
  // 可用账号数：该域内**当前真正能干活**的账号（未禁用且未暂停）。
  // 为什么放在合计行：「合计余额」是历史水位之和，可能包含已死号的残留 ——
  // 只看余额会高估可用资源，必须并排给出「这些分有几个号在扛」。
  let usableCount = 0;
  rows.forEach(s => {
    const a = acctStateOf(s.uid);
    if (!a || (!a.disabled && !a.paused)) usableCount += 1;
  });
  rows.forEach(s => {
    cur += Number(s.current || 0);
    chg += Number(s.change || 0);
    pts += (s.points || []).length;
    const t = dayChangeOf(s, 'today'), y = dayChangeOf(s, 'yesterday');
    if (t && typeof t.change === 'number') { todaySum += t.change; todayHas = true; }
    if (y && typeof y.change === 'number') { ydaySum += y.change; ydayHas = true; }
    // 消耗/到账可跨账号相加（都是同域的绝对量），但**同为下界估计**
    if (t && typeof t.consumed === 'number') { consSum += t.consumed; consHas = true; }
    if (t && typeof t.gained === 'number') { gainSum += t.gained; gainHas = true; }
    const mo = monthFlowOf(s, footNow);
    if (mo.days) {
      mHas = true;
      mcSum += mo.consumed;
      mgSum += mo.gained;
      if (!mo.covered) mCovered = false;
      if (mo.firstDay && (!mFirstDay || mo.firstDay < mFirstDay)) mFirstDay = mo.firstDay;
    }
  });
  const num = (v, has) => has
    ? '<td class="num" style="color:' + (v > 0 ? 'var(--ok)' : v < 0 ? 'var(--bad)' : 'inherit') + '">' +
      (v > 0 ? '+' : '') + fmtNum(v) + '</td>'
    : '<td class="num na">—</td>';
  host.innerHTML = '<tr>' +
    '<td class="mark" aria-hidden="true"></td>' +
    '<td>合计（' + esc(realmLabel(bhRealm)) + '）' +
      '<span class="hint" style="margin-left:8px;color:var(--ink-3)">可用 ' + usableCount + '/' + rows.length + '</span>' +
    '</td>' +
    '<td class="num">' + fmtNum(cur) + '</td>' +
    // 最低/最高不求和——见函数头注释
    '<td class="num na" title="各账号低谷不在同一时刻，不可相加">—</td>' +
    '<td class="num na" title="各账号高峰不在同一时刻，不可相加">—</td>' +
    '<td class="num" style="color:' + (chg > 0 ? 'var(--ok)' : chg < 0 ? 'var(--bad)' : 'inherit') + '">' +
      (chg > 0 ? '+' : '') + fmtNum(chg) + '</td>' +
    num(todaySum, todayHas) + num(ydaySum, ydayHas) +
    fmtFlowCell({ consumed: consSum, gained: gainSum, full: true }, { consumed: mcSum, gained: mgSum, days: mHas ? 1 : 0, covered: mCovered, firstDay: mFirstDay }, 'consumed', footDays) +
    fmtFlowCell({ consumed: consSum, gained: gainSum, full: true }, { consumed: mcSum, gained: mgSum, days: mHas ? 1 : 0, covered: mCovered, firstDay: mFirstDay }, 'gained', footDays) +
    '<td class="num">' + fmtNum(pts) + '</td>' +
    '</tr>';
}
async function loadBalance() {
  // 请求序号（审查 W4F1-065）：btnBalHist、bhWindow change、域切换、go('balhist')、
  // refreshVisible 的每轮轮询都能并发。后返回的旧响应会覆盖新域/新窗口的数据，
  // 还会用 `!all.some(...)` 把用户刚点的域弹回去。
  const seq = ++balanceSeq;
  const host = $('bhChart');
  const days = Number(($('bhWindow') || {}).value || 30);
  try {
    const d = await api('balance_history?days=' + days);
    if (seq !== balanceSeq) return;   // 旧响应：不写图表、不写缓存、不改域
    const all = d.series || [];
    // 首次进入（或用户没显式选过、记忆的域确实无数据）时才自动定域；
    // 显式选过之后一律保持用户的选择（审查 W4F1-065）。
    if (bhRealm === null || (!bhRealmPicked && !all.some(s => realmOf(s) === bhRealm))) {
      bhRealm = pickRealm(all);
    }
    renderRealmSeg(all);
    // 失效账号（禁用）**不参与统计**，但保留记录单独列出。
    //
    // 为什么分开：禁用号的余额是历史残留（人已不能干活），混进「当前合计 / 净变化 /
    // 消耗到账」会把死钱算成活钱，运维据此判断容量必然高估。但历史曲线本身有诊断
    // 价值（能看出「哪天开始不更新」），所以不是删掉，而是移出统计区单独陈列。
    // 暂停号不受影响：它照常保号、余额仍会更新，只是暂不接流量。
    const inRealm = filterRealm(all, bhRealm);
    const rows = inRealm.filter(s => !bhIsDead(s));
    const deadRows = inRealm.filter(bhIsDead);
    renderBalanceChart(inRealm);  // 折线画全部：失效号用灰线保留历史轨迹（表格才做统计剔除）
    renderDailyBars(inRealm);     // 同上：柱子也画全，灰线/灰柱表示已失效
    // 分域小计：同域内可加（语义成立）；**不做跨域总计**——cn 与 global 的
    // 积分不同源、不可互换，相加得出的数没有意义（见 BH_REALMS 注释）。
    let total = 0, delta = 0;
    rows.forEach(s => { total += Number(s.current || 0); delta += Number(s.change || 0); });
    // 可用账号数：未禁用且未暂停（口径与合计行同源，两处必须一致）。
    let usableCount = 0;
    rows.forEach(s => {
      const a = acctStateOf(s.uid);
      if (!a || (!a.disabled && !a.paused)) usableCount += 1;
    });
    const st = $('bhStats');
    if (st) st.innerHTML =
      bhCard('账号', String(rows.length)) +
      // 可用数单列：合计余额可能包含已死号的残留，必须并排看「几个号在扛这些分」。
      bhCard('可用', String(usableCount) + '/' + String(rows.length), usableCount < rows.length ? 'bad' : '') +
      bhCard('当前合计', fmtNum(total)) +
      bhCard('窗口净变化', (delta > 0 ? '+' : '') + fmtNum(delta), delta > 0 ? 'ok' : delta < 0 ? 'bad' : '') +
      bhCard('采样点数', fmtNum(rows.reduce((a, s) => a + (s.points || []).length, 0)));
    const tb = $('bhAccBody');
    const renderRow = (s, i, dead) =>
      '<tr' + (dead ? ' class="bh-dead"' : '') + '><td class="mark"><i class="dot" style="background:' + bhColorOf(s.uid, i, dead) + '"></i></td>' +
      '<td>' + esc(s.name || s.uid.slice(0, 8)) + (function () {
        // 每行是一条历史余额曲线：账号被封后曲线停止更新但历史仍在，不标注会把
        // 「号被封」误读成「这段时间没在用」。
        const a = acctStateOf(s.uid);
        if (!a || !a.disabled) return '';
        const dk = disabledKind(a.disabled_reason);
        return ' <span class="tag ' + dk.tone + '">' + esc(dk.label) + '</span>';
      })() + '</td>' +
      '<td class="num">' + fmtNum(s.current) + '</td>' +
      '<td class="num">' + fmtNum(s.min) + '</td>' +
      '<td class="num">' + fmtNum(s.max) + '</td>' +
      '<td class="num" style="color:' + (s.change > 0 ? 'var(--ok)' : s.change < 0 ? 'var(--bad)' : 'inherit') + '">' +
        (s.change > 0 ? '+' : '') + fmtNum(s.change) + '</td>' +
      (function () {
        const t = dayChangeOf(s, 'today'), y = dayChangeOf(s, 'yesterday');
        // 本月口径：与窗口脱钩判定覆盖范围（见 monthFlowOf 注释）
        const mo = monthFlowOf(s, d.now);
        return '<td class="num">' + fmtChange(t && t.change, t && t.full) + '</td>' +
               '<td class="num">' + fmtChange(y && y.change, y && y.full) + '</td>' +
               // 消耗/到账：上行今日、下行本月（方案 A，不增列）
               fmtFlowCell(t, mo, 'consumed', days) +
               fmtFlowCell(t, mo, 'gained', days);
      })() +
      '<td class="num">' + (s.points || []).length + '</td></tr>';

    const deadHtml = deadRows.length
      ? '<tr class="bh-sep"><td colspan="11">已失效 ' + deadRows.length + ' 个（不计入上方统计，仅保留历史记录）</td></tr>' +
        deadRows.map((s, i) => renderRow(s, rows.length + i, true)).join('')
      : '';
    const liveHtml = rows.map((s, i) => renderRow(s, i, false)).join('');
    if (tb) tb.innerHTML = (rows.length + deadRows.length) ? (liveHtml + deadHtml)
      : '<tr><td colspan="11"><div class="empty"><div class="big">该域暂无采样</div>' +
        '切到其他域，或等待下一次余额刷新</div></td></tr>';
    renderBalanceFoot(rows, d.now, days);
    const note = $('bhNote');
    if (note) note.textContent = '更新于 ' + new Date(d.now).toLocaleTimeString('zh-CN', { hour12: false });
  } catch (e) {
    if (seq !== balanceSeq) return;   // 旧请求的失败别把最新一次的成功结果打回错误态
    if (host) host.innerHTML = '<div class="us-empty">读取余额趋势失败：' + esc(e.message) + '</div>';
    // 统计卡与两张表必须一起进错误态（审查 W4F1-066）：此前只清图表，页面上
    // 「读图失败」旁边还挂着上一轮的「当前合计 7499」—— 比全空更危险（会被人当真值用）。
    const st = $('bhStats'); if (st) st.innerHTML = '';
    const tb = $('bhAccBody');
    if (tb) tb.innerHTML = '<tr><td colspan="11"><div class="empty">读取失败，点「刷新」重试</div></td></tr>';
    const ft = $('bhAccFoot'); if (ft) ft.innerHTML = '';
    const lg = $('bhLegend'); if (lg) lg.innerHTML = '';
  }
}

/* ── 图表与域标签工具（迁移遗漏，20261021 补齐）── */
const CHART_FALLBACK_W = 760;

/* measureWidth 量容器内容宽（去掉 padding）。
   为什么用 clientWidth-padding 而不用 getBoundingClientRect：
   后者包含 border、且受 CSS transform 影响，算出来的坐标系
   会与 CSS 布局尺寸不一致（一个被 transform 缩放的容器会让图表
   再次被非等比拉伸）。 */
function measureWidth(el) {
  if (!el) return CHART_FALLBACK_W;
  const cs = getComputedStyle(el);
  const pl = parseFloat(cs.paddingLeft) || 0;
  const pr = parseFloat(cs.paddingRight) || 0;
  const w = el.clientWidth - pl - pr;
  return w > 40 ? Math.round(w) : CHART_FALLBACK_W;
}

/* ── 折线共用的三个渲染规则（两处折线图必须一致，故抽成共享函数） ──────
   为什么抽出来：余额趋势图与账号×模型图是**同类图形**（都是"真实时间 x
   轴 + 值 y 轴的多序列折线"）。同一类图形若各写一套线宽/平滑/点标记，
   两处必然逐渐漂移，用户看到的是"同一个面板里两种线风格" —— 这正是
   本次要修的问题本身。故把三者收敛为共享实现，两处只负责传数据。 */

/* lineWidthFor 按**系列数**给线宽：系列多时略细、少时略粗。
   为什么与系列数挂钩：线宽是"信息密度"的补偿手段。1~3 条线时线细会显得
   单薄、且单条线的视觉权重不足以承载注意力；>6 条时线越细越不糊 ——
   60px 高的绘图区里 8 条 2.0px 线会互相吃掉、趋势读不出来。
   这与既有的"点标记按点数自适应"是同一思路：**图形密度决定笔触粗细**。
   分档取整（2.0/1.8/1.5）而非连续函数，是为了让同一系列数在任何容器宽度
   下都得到同一线宽，避免"窗口一拉线宽就变"的抖动感。 */
function lineWidthFor(n) {
  if (n > 6) return 1.5;
  if (n >= 4) return 1.8;
  return 2.0;
}

/* smoothPath 用 **Monotone 三次插值（Fritsch–Carlson）** 生成平滑 <path> 的
   d 属性。入参 pts = [{x, y}, ...]（已投影到屏幕坐标，x 单调递增）。

   ⚠️ 为什么**必须**是 monotone，不能用 Catmull-Rom / 普通三次样条：
   后两者只保证**经过**控制点与一阶连续，**不保证不过冲**。在"余额/用量"
   这类统计图上，过冲会在两个真实点之间画出**数据里不存在的波峰或负值** ——
   例如余额从 4000→4100 的两点之间被样条拱到 4150，用户据此判断"当时冲到
   过 4150"，而成因只是曲线形状。这是**虚构数据**，比"线条不好看"严重得多。
   Fritsch–Carlson 的做法是：先按三点斜率算切线，再把切线限制在相邻割线
   斜率的 3 倍以内（即保证插值函数在每个子区间内单调），于是平滑段
   **始终夹在两端真实值之间**，不会产生局部极值。

   边界：点数 <2 退回直线（无插值意义）；点数 ==2 直接给一条线段
   （两点之间任何"平滑"都是凭空造的弧度）。 */
// decimate 按目标点数降采样，**每个桶保留首/尾/极值**。
//
// 为什么需要：采样是 30 分钟一点，30 天 = 1434 点；画布约 1700px，每点只占 1.19px。
// 控制点比像素还密，贝塞尔曲线根本展不开 —— 平滑算法（Fritsch–Carlson）本身是对的，
// 但输入密度超过显示能力，视觉上依然是锯齿。降采样后每点有 3px 以上空间，曲线才成形。
//
// 为什么不是「每隔 N 个取一个」：那样会**削掉尖峰**——余额突然暴涨/暴跌恰好落在被跳过
// 的点上就看不见了。余额图的价值恰恰在「异常的跳变」，丢尖峰等于丢信息。
// 故每桶保留首点、尾点、以及桶内最大/最小两个极值点。
//
// 顶点数上限 = 桶数 × 4（首尾各一 + 两极值），故实际返回 ≤ maxPts×4/2 量级；
// 传入的 maxPts 按画布宽度/3 估，结果通常落在期望区间内。
function decimate(pts, maxPts) {
  if (!pts || pts.length <= maxPts || maxPts < 4) return pts;
  const bucket = pts.length / maxPts;
  const out = [];
  for (let i = 0; i < pts.length; i += bucket) {
    const seg = pts.slice(i, Math.min(pts.length, Math.ceil(i + bucket)));
    if (!seg.length) break;
    const first = seg[0], last = seg[seg.length - 1];
    let mn = first, mx = first;
    for (const p of seg) {
      if (p.c < mn.c) mn = p;
      if (p.c > mx.c) mx = p;
    }
    out.push(first);
    // 极值点自己就是首尾时不重复 push（避免同点画两次导致切线退化）。
    if (mn !== first && mn !== last) out.push(mn);
    if (mx !== first && mx !== last && mx !== mn) out.push(mx);
    if (last !== first) out.push(last);
  }
  return out;
}
function smoothPath(pts) {
  if (!pts || pts.length < 2) return '';
  if (pts.length === 2) {
    return 'M' + pts[0].x.toFixed(1) + ' ' + pts[0].y.toFixed(1) +
      'L' + pts[1].x.toFixed(1) + ' ' + pts[1].y.toFixed(1);
  }
  const n = pts.length;
  // 1) 相邻割线斜率 d[i] = (y[i+1]-y[i]) / (x[i+1]-x[i])
  const dx = [], dy = [], d = [];
  for (let i = 0; i < n - 1; i++) {
    dx[i] = pts[i + 1].x - pts[i].x;
    dy[i] = pts[i + 1].y - pts[i].y;
    d[i] = dx[i] === 0 ? 0 : dy[i] / dx[i];
  }
  // 2) 各点切线 m[i]：端点用单侧割线，内部点用相邻割线的加权平均
  //    （Fritsch–Carlson 的标准初始化；下一步再对 m 作单调性约束）。
  const m = new Array(n);
  m[0] = d[0];
  m[n - 1] = d[n - 2];
  for (let i = 1; i < n - 1; i++) {
    if (d[i - 1] * d[i] <= 0) {
      m[i] = 0;                     // 极值点/拐点：切线必须为 0，否则必然过冲
    } else {
      m[i] = (d[i - 1] + d[i]) / 2;
    }
  }
  // 3) 单调性约束（本算法的关键）：把每点切线夹到相邻割线的 3 倍以内。
  //    这一步才是"单调保持"的来源；只做第 2 步仍会过冲。
  for (let i = 0; i < n - 1; i++) {
    if (d[i] === 0) {               // 水平段：两端切线都归零，段内恒为常数
      m[i] = 0;
      m[i + 1] = 0;
      continue;
    }
    const a = m[i] / d[i], b = m[i + 1] / d[i];
    const s = a * a + b * b;
    if (s > 9) {                    // 限制在半径 3 的圆内（Fritsch–Carlson 判据）
      const t = 3 / Math.sqrt(s);
      m[i] = t * a * d[i];
      m[i + 1] = t * b * d[i];
    }
  }
  // 4) 转成三次贝塞尔：控制点 = 端点沿切线外推 1/3 段长（与 Hermite 等价）
  let out = 'M' + pts[0].x.toFixed(1) + ' ' + pts[0].y.toFixed(1);
  for (let i = 0; i < n - 1; i++) {
    const c1x = pts[i].x + dx[i] / 3, c1y = pts[i].y + m[i] * dx[i] / 3;
    const c2x = pts[i + 1].x - dx[i] / 3, c2y = pts[i + 1].y - m[i + 1] * dx[i] / 3;
    out += 'C' + c1x.toFixed(1) + ' ' + c1y.toFixed(1) + ' ' +
      c2x.toFixed(1) + ' ' + c2y.toFixed(1) + ' ' +
      pts[i + 1].x.toFixed(1) + ' ' + pts[i + 1].y.toFixed(1);
  }
  return out;
}

/* POINT_MARK_MAX 点标记（实心小圆）的**点数上限**：超过即不画圆点。
   为什么：60 个点 × 每点一个 r=2.2 实心圆，在 ~7px 点距下糊成花带——
   圆点是前注意加工最易捕捉的特征，注意力被它抓走反而看不到"线"（趋势）。
   阈值 30 的经验来源：绘图区宽约 900px 时，30 点在 30px 间距下圆点互不
   粘连，仍能起"采样点"的作用；再多就退化为噪音。
   ⚠️ 不画圆点 ≠ 少给信息：hover 仍靠透明大热区（见 POINT_HIT_R）逐点可查，
   且"显著变化"的点在两个图上都仍然保留标记（降噪 ≠ 减信息）。 */
const POINT_MARK_MAX = 30;
/* POINT_HIT_R 无圆点时使用的**透明热区半径**：圆点不画了，但命中判定不能
   跟着消失，否则 tooltip 只能靠线宽命中、悬停极难触发（线宽仅 1.5~2px）。
   取 6px ≈ 手指/光标可稳定停留的范围，且相邻热区不重叠（点距通常 >12px）。 */
const POINT_HIT_R = 6;

/* shouldMarkPoints 是否画实心圆点（点数自适应）。
   为什么做成函数而不是各处内联比较：这条规则是**两个折线图共有的产品决策**，
   分散写会漂移；且集中一处后"阈值"只有一个真源，调整时不会漏改一处。 */
function shouldMarkPoints(n) {
  return n <= POINT_MARK_MAX;
}

/* drawPointMarker 画一个数据点的标记 + hover 文案。
   marked=true → 实心小圆（能被看见）；false → 透明大热区（不可见但可悬停）。
   两个折线图共用，保证"看不见的点同样查得到值"这一行为在两处一致。 */
function drawPointMarker(x, y, marked, color, title) {
  const r = marked ? 2.6 : 0;
  const t = esc(title);
  if (marked) {
    return '<circle cx="' + x.toFixed(1) + '" cy="' + y.toFixed(1) + '" r="' + r +
      '" fill="' + color + '"><title>' + t + '</title></circle>';
  }
  return '<circle cx="' + x.toFixed(1) + '" cy="' + y.toFixed(1) + '" r="' + POINT_HIT_R +
    '" fill="transparent"><title>' + t + '</title></circle>';
}


/* realmOf 归一化账号域：空/未知归入 'other'（不静默丢弃，让它可见）。 */

function realmLabel(key) {
  const r = BH_REALMS.find(x => x.key === key);
  return r ? r.label : '其他';
}

/* ── 数值格式化（迁移遗漏）── */
function fmtNum(v) {
  // 缺失/非数值返回「—」而不是 0（审查 W4F1-070）：`Number(v) || 0` 会把
  // NaN/undefined/null 全显示成 0 —— 余额缺失与余额为零在图上就不可区分了
  // （fmtFlow 特意区分了「0 与 —」，这里不能又混回去）。
  const n = Number(v);
  return Number.isFinite(n) ? n.toLocaleString('zh-CN') : '—';
}
/* fmtTokens 人类可读 token 量（额度评估的数量级都是"亿"）。 */
function fmtTokens(n) {
  n = Number(n) || 0;
  if (n >= 1e8) return (n / 1e8).toFixed(2) + ' 亿';
  if (n >= 1e4) return (n / 1e4).toFixed(1) + ' 万';
  return String(n);
}

/* ══ 账号备注（只写本机 localStorage；账号池 / 用量两个视图共用同一份映射）══════
   键取 uid 前 8 位——与用量账号维度、积分扣除表的 uid 前缀同源，三张表可直接 join。
   备注是纯展示层信息，不参与选号 / 计费 / 鉴权，也不写回后端。 */
const LS_REMARKS = 'wb2api.remarks.v1';
let remarksCache = null;

function remarksAll() {
  if (remarksCache) return remarksCache;
  try { remarksCache = JSON.parse(localStorage.getItem(LS_REMARKS)) || {}; }
  catch (e) { remarksCache = {}; }
  return remarksCache;
}
function remarkKey(uid) { return String(uid == null ? '' : uid).slice(0, 8); }
/* remarkOf 读备注：**服务端优先**，localStorage 回落。
   服务端 remark（Pool.SetRemark，PR #178 起的字段）是权威源 —— 换设备/换浏览器还在，
   别人也看得到。localStorage 那份是历史包袱：早先只存在本机，留着当回落，
   让用户已有的本地备注不至于一夜消失。 */
// 账号记录（服务端 overview 快照里的一条），按完整 uid 精确匹配；查不到返回 null。
function accountOf(uid) {
  const u = String(uid == null ? '' : uid);
  if (!u) return null;
  return ((overviewData && overviewData.accounts) || []).find(s => String(s.uid || '') === u) || null;
}
// 昵称（auth 文件里的 account.nickname，服务端经 overview 下发）；空 = 上游没给。
function nicknameOf(uid) {
  const acc = accountOf(uid);
  return acc ? String(acc.nickname || '').trim() : '';
}
function remarkOf(uid) {
  const u = String(uid == null ? '' : uid);
  if (!u) return '';
  const acc = accountOf(u);
  if (acc && acc.remark) return String(acc.remark);
  const k = remarkKey(u);
  return k ? String(remarksAll()[k] || '') : '';
}
/* 纯文本上下文（title / toast / confirm / option / textContent）不能塞 HTML。
   ⚠️ 本仓此前**只有调用没有定义**（3 处：任务分段标题、额度扫描行、余额曲线 title），
   一旦那些路径真的执行就会 ReferenceError。 */
function remarkText(uid, name) {
  const r = remarkOf(uid);
  return r ? r + ' ' + name : name;
}
/* 显示名的判定顺序是「备注 → 昵称 → 调用点自己拼的兜底」，判定收在这里。
   为什么收进来：账号名此前由三十多个调用点各拼一份（uid8 / '未命名' / uid / "昵称 uid8"），
   同一个账号在不同页面显示不同名字，没写备注的账号尤其明显 —— 备注只在有备注的号上生效，
   没备注的号各页面显示的是各自的兜底值。
   nameHtml 必须是已转义的 HTML。有备注时返回「备注 + 原标识（浅色虚体）」；
   没备注但有昵称时直接用昵称（不再让各页面各拼各的）。 */
function remarkName(uid, nameHtml) {
  const r = remarkOf(uid);
  if (r) return esc(r) + '<span class="rm-ghost">' + nameHtml + '</span>';
  const nick = nicknameOf(uid);
  return nick ? esc(nick) : nameHtml;
}
/* 只有一列账号标识的表（限流明细 / 额度扫描 / 用量按账号）要同时看到昵称和 uid，
   否则昵称顶掉 uid 之后定位不到是哪个号。 */
function remarkNameWithUID(uid, uidHtml) {
  if (remarkOf(uid)) return remarkName(uid, uidHtml);
  const nick = nicknameOf(uid);
  return nick ? esc(nick) + '<span class="rm-ghost">' + uidHtml + '</span>' : uidHtml;
}
// 返回是否真的落盘：localStorage 在隐私模式/配额满时会抛，吞掉就等于「界面说保存了、
// 刷新后全没了」。调用方必须把 false 报出去。
function storeRemarks(map) {
  remarksCache = map;
  try { localStorage.setItem(LS_REMARKS, JSON.stringify(map)); return true; } catch (e) { return false; }
}

/* 编辑器的行来自 overview 缓存（账号池加载过就有），另外补上「已有备注但当前列表里
   没有」的键，避免账号被移除后备注看起来凭空消失。 */
function remarkFormRows() {
  const rows = ((overviewData && overviewData.accounts) || [])
    .map(s => ({ uid: remarkKey(s.uid), who: s.nickname || remarkKey(s.uid), group: String(s.group || '') }))
    .filter(r => r.uid);
  for (const k of Object.keys(remarksAll())) {
    if (!rows.some(r => r.uid === k)) rows.push({ uid: k, who: k });
  }
  return rows;
}
/* onlyUID 非空时只渲染该账号一行（账号池行内「备注」按钮走这条），避免为改一个号
   在几十行里翻找。 */
function renderRemarkBody(onlyUID) {
  const box = $('remarkBody');
  if (!box) return;
  let rows = remarkFormRows();
  if (onlyUID) {
    const k = remarkKey(onlyUID);
    rows = rows.filter(r => r.uid === k);
  }
  box.innerHTML = rows.length
    ? rows.map(r => '<div class="rm-row"><span class="rm-who" title="' + esc(r.who) + '">' + esc(r.who) + '</span>' +
        '<input type="text" data-uid="' + esc(r.uid) + '" value="' + esc(remarksAll()[r.uid] || '') + '" placeholder="备注（留空即清除）" maxlength="24">' +
        // 分组写服务端（state.json）：与备注不同，它要跨设备、供筛选与组内批量用。
        '<input type="text" data-guid="' + esc(r.uid) + '" data-orig="' + esc(r.group || '') + '" value="' + esc(r.group || '') + '" placeholder="分组（留空即取消）" maxlength="24"></div>').join('')
    : '<div class="empty">暂无账号：先在「账号池」加载一次账号列表。</div>';
}
function openRemarks(onlyUID) {
  renderRemarkBody(typeof onlyUID === 'string' ? onlyUID : '');
  openVeil('remarkVeil');
}
function closeRemarks() { if ($('remarkVeil')) $('remarkVeil').classList.remove('on'); restoreFocus('remarkVeil'); }
function saveRemarkForm() {
  // 在现有映射上合并：单账号编辑器里只有一行，整体替换会把其它号的备注全清掉。
  const map = Object.assign({}, remarksAll());
  document.querySelectorAll('#remarkBody input[data-uid]').forEach(inp => {
    const k = inp.getAttribute('data-uid'), v = inp.value.trim();
    if (v) map[k] = v;
    else delete map[k];
  });
  const saved = storeRemarks(map);
  // 分组走服务端：**只提交真正改动的行**（几十个号逐个 PUT 是白打上游）。
  // 失败项要收集（审查 W4F1-074）：此前每项都 `.catch(() => null)`，分组**全部**
  // 失败也完全静默 —— 弹窗照关、toast 只说「备注已保存（仅本机浏览器）」，
  // 用户以为分组也存上了。现在把失败的 uid 报出来。
  const groupPuts = [], groupFails = [];
  document.querySelectorAll('#remarkBody input[data-guid]').forEach(inp => {
    const uid = inp.getAttribute('data-guid');
    const orig = inp.getAttribute('data-orig') || '';
    const v = inp.value.trim();
    if (v !== orig) groupPuts.push(api('accounts/' + encodeURIComponent(uid) + '/group',
      { method: 'POST', body: JSON.stringify({ group: v }) })
      .then(() => null, () => { groupFails.push(String(uid).slice(0, 8)); return null; }));
  });
  if (groupPuts.length) {
    Promise.all(groupPuts).then(() => {
      if (groupFails.length) {
        toast('分组保存失败 ' + groupFails.length + ' 个（' + groupFails.join('、') + '），其余已保存', 'err');
      }
      // 成败都回读一次真实状态：失败的行不能继续在界面上显示成「已改好」。
      if (view === 'accounts') loadOverview(true);
    });
  }
  closeRemarks();
  // 备注只影响本机展示，重渲染当前视图即可（审查 W4F1-072）：loadOverview 的轮询
  // 指纹只取 accounts/model_locks，备注不在载荷里 → 签名不变 → renderAccounts
  // 根本不执行 → 用户刚改的备注在账号池表格里看不到，直到下一次账号状态变化。
  // 这里先用内存里的账号列表显式重渲染一次（备注是纯前端数据，不必等后端）。
  if (view === 'accounts') {
    if (lastAccountsList.length) renderAccounts(lastAccountsList);
    loadOverview(true);
  } else if (view === 'usage' && usageData) renderUsage(usageData);
  toast(saved ? '备注已保存（仅本机浏览器）' : '备注未能写入浏览器存储（隐私模式或空间已满），刷新后会丢失', saved ? '' : 'err');
}
// 分组筛选联动（issue #159）：只重渲染，不重新拉数据。
if ($('accGroupFilter')) $('accGroupFilter').onchange = () => {
  accGroupFilter = $('accGroupFilter').value;
  renderAccounts(lastAccountsList);
};

// 组内批量（issue #159）：作用域 = **当前筛选下可见的行**，逐个打已有的单号接口，
// 不新增批量端点、也不动调度器。签到跳过企业版 / 静态 Key / 已禁用号 ——
// 它们的签到端点注定 4xx，不该算进失败数。
if ($('accGroupActions')) $('accGroupActions').onclick = async ev => {
  const btn = ev.target.closest('button[data-gact]');
  if (!btn) return;
  const act = btn.dataset.gact;
  const rows = visibleAccounts();
  if (!rows.length) return;
  const label = { checkin: '签到', pause: '暂停选号', resume: '恢复选号' }[act] || act;
  // 确认框要把作用域讲全（审查 W4F1-073）：作用域是「当前 realm 标签 ∧ 分组」的交集，
  // 只报总数会让人不知道里面有没有国际版账号。
  const gl = rows.filter(r => r.realm === 'global').length;
  const scopeTxt = '分组「' + accGroupFilter + '」' +
    (accRealmFilter === 'cn' ? '（国内版标签）' : accRealmFilter === 'global' ? '（国际版标签）' : '（全部域）') +
    ' 的 ' + rows.length + ' 个账号' + (gl ? '（其中国际版 ' + gl + ' 个）' : '');
  if (!confirm('将对' + scopeTxt + '执行「' + label + '」，继续？')) return;
  btn.disabled = true;
  let ok = 0, skipped = 0, failed = 0;
  try {
    for (const r of rows) {
      // 国际版与行内按钮同口径跳过（审查 W4F1-073 的延伸）：账号池行里国际版
      // 根本不渲染「签到」，它没有签到体系，打过去必吃上游 404/403。
      if (act === 'checkin' && (r.disabled || r.enterprise || r.api_key)) { skipped++; continue; }
      try {
        await api('accounts/' + encodeURIComponent(r.uid) + '/' + act, { method: 'POST' });
        ok++;
      } catch (e) { failed++; }
    }
    toast('组内' + label + '：成功 ' + ok + (skipped ? '，跳过 ' + skipped : '') + (failed ? '，失败 ' + failed : ''), failed ? 'err' : 'ok');
    loadOverview(true);
  } finally { btn.disabled = false; }
};

/* 选中批量（只做暂停 / 恢复选号）：逐号打已有的单号接口，不新增批量端点（与 #159 的
   组内批量同思路）。顺序执行、失败逐个记名；两种动作都影响在线请求，先确认再动手。
   作用域 = accSel（跨筛选保留的勾选集合），与「组内批量」按当前视图取目标不同。 */
const SEL_ACT = {
  pause: { verb: '暂停选号', ok: s => !s.paused && !s.disabled },
  resume: { verb: '恢复选号', ok: s => s.paused && !s.disabled },
};

async function runSelBatch(actKey, targets, question) {
  if (!targets.length) { toast('没有需要「' + SEL_ACT[actKey].verb + '」的账号', 'warn'); return; }
  if (!confirm(question)) return;
  let ok = 0;
  const bad = [];
  for (const s of targets) {
    const name = remarkText(s.uid, s.nickname || String(s.uid).slice(0, 8));
    try {
      await api('accounts/' + encodeURIComponent(s.uid) + '/' + actKey, { method: 'POST' });
      ok++;
    } catch (e) { bad.push(name + '：' + e.message); }
  }
  toast('批量' + SEL_ACT[actKey].verb + '：成功 ' + ok + ' 个' +
    (bad.length ? '，失败 ' + bad.length + ' 个（' + bad[0] + '）' : ''), bad.length ? 'warn' : 'ok');
  loadOverview(true);
}

if ($('accSelBar')) {
  $('accSelBar').addEventListener('click', async ev => {
    const b = ev.target.closest('button[data-sact]');
    if (!b) return;
    const act = b.dataset.sact;
    if (act === 'clear') { accSel.clear(); renderAccounts(lastAccountsList); return; }
    if (!accSel.size) { toast('先勾选账号', 'warn'); return; }
    const selected = lastAccountsList.filter(s => accSel.has(String(s.uid)));
    const visSet = new Set(lastVisibleAccounts.map(s => String(s.uid)));
    const outOfView = selected.filter(s => !visSet.has(String(s.uid))).length;
    const tail = outOfView ? '（其中 ' + outOfView + ' 个不在当前视图）' : '';
    if (act === 'pause' || act === 'resume') {
      const targets = selected.filter(SEL_ACT[act].ok);
      const skipped = selected.length - targets.length;
      await runSelBatch(act, targets,
        '对已选 ' + selected.length + ' 个账号执行「' + SEL_ACT[act].verb + '」' + tail + '？' +
        (skipped ? '\n其中 ' + skipped + ' 个已是目标状态或已禁用，会跳过。' : ''));
      return;
    }
    if (act === 'keep') {
      // 只留已选：把整池里其余「可选」的号全部暂停——按整池算，不看当前视图
      //（筛选只影响看得见的行，漏掉看不见的号就等于没「只留」）。
      const targets = lastAccountsList.filter(s => !accSel.has(String(s.uid)) && SEL_ACT.pause.ok(s));
      const keepLive = selected.filter(s => !s.paused && !s.disabled).length;
      if (!keepLive) {
        toast('已选账号全部处于暂停或禁用状态：再暂停其余账号，整池就没有可选账号，所有请求都会 503', 'err');
        return;
      }
      const tOut = targets.filter(s => !visSet.has(String(s.uid))).length;
      await runSelBatch('pause', targets,
        '将暂停其余 ' + targets.length + ' 个账号' + (tOut ? '（其中 ' + tOut + ' 个不在当前视图）' : '') +
        '，池内只剩 ' + keepLive + ' 个账号参与选号。' +
        '\n被暂停的号仍照常签到 / 保活 / 刷新余额，随时可勾选后点「恢复选号」撤销。确认？');
    }
  });
}

// 表头全选只管当前视图里的行：看不见的行不动（勾选集合本身跨筛选保留）。
if ($('accSelAll')) {
  $('accSelAll').addEventListener('change', ev => {
    const on = ev.target.checked;
    lastVisibleAccounts.forEach(s => {
      if (on) accSel.add(String(s.uid)); else accSel.delete(String(s.uid));
    });
    renderAccounts(lastAccountsList);
  });
}

if ($('btnRemarks')) $('btnRemarks').onclick = () => openRemarks('');
if ($('btnRemarkClose')) $('btnRemarkClose').onclick = closeRemarks;
if ($('btnRemarkClear')) $('btnRemarkClear').onclick = () => {
  // 二次确认（审查 W4F1-080）：其它破坏性操作（移除账号 / 清空归档 / 清空跳过名单）
  // 都有 confirm，只有「清空全部备注」没有 —— 一次误点就抹掉所有账号的显示名。
  if (!confirm('清空全部账号备注？只影响本机浏览器，但清掉后无法恢复。')) return;
  if (!storeRemarks({})) toast('清空未能写入浏览器存储，刷新后备注会回来', 'err');
  renderRemarkBody();
  // 账号池表格也要跟着刷新（与 W4F1-072 同源）：备注不在 overview 载荷里，
  // 光靠 loadOverview 的指纹比对不会重渲染。
  if (view === 'accounts' && lastAccountsList.length) renderAccounts(lastAccountsList);
};
if ($('btnRemarkSave')) $('btnRemarkSave').onclick = saveRemarkForm;
// >>> modelrules-app
/* ── 模型规则（黑/白名单） ────────────────────────────────────────────
   背景：贵模型只给少数账号用，其余账号只用便宜常用的——一个账号把额度打穿，
   整个池子连便宜模型都跟着不可用。逐条点 model_toggle 太慢（账号 × 模型几十上百
   个组合），所以做成「规则」：一批模型的黑/白名单，挂到账号上即刻生效。
   判定在后端 internal/pool/modelrules.go，与手动单点开关取并集，都优先于自动冷却。 */
let mrRules = [];        // [{id,name,mode,models,note,accounts}]
let mrAssign = {};       // uid -> [ruleId]
let mrCatalog = null;    // [{key,label}] 模型目录，key 带 cn:/global: 前缀
let mrEditing = null;    // 正在编辑的规则对象；null = 新建
let mrAccUid = '';       // 正在配置规则的账号
let mrPick = new Set();  // 编辑弹窗里已勾选的模型 id（带前缀）
let mrApplyRule = null;   // 「应用」弹窗正在处理的规则
let mrApplyPick = new Set(); // 应用弹窗里勾选的 uid（勾上 = 要挂这条规则）

/* 模型目录：一次拿全，**保留 cn:/global: 前缀**——两边的同名模型是两套上游、
   两拨账号，剥掉前缀就分不清「禁的是哪一个」了。失败不抛给调用方：
   规则列表仍可用（只是勾选面板为空），并给一条可见提示。 */
async function mrLoadCatalog() {
  if (mrCatalog) return mrCatalog;
  const seen = new Map();
  try {
    const d = await api('models');
    for (const m of (d.models || [])) {
      const id = String(m.id || '').trim();
      if (!id || seen.has(id)) continue;
      seen.set(id, { key: id, label: m.name || id });
    }
  } catch (e) {
    toast('模型目录读取失败：' + e.message, 'err');
    // 失败**不能**缓存成 []（审查 W4F1-075）：空数组是 truthy，函数开头的
    // `if (mrCatalog) return mrCatalog` 会让「一次失败」变成「永久空目录」——
    // 规则编辑弹窗此后一直显示「模型目录是空的，可能上游不可达」，勾不了任何模型，
    // 只能整页刷新才能恢复。保持 null，下次打开弹窗自动重试。
    return null;
  }
  mrCatalog = [...seen.values()].sort((a, b) => a.key.localeCompare(b.key));
  return mrCatalog;
}

async function loadModelRules() {
  const box = $('mrRuleList');
  // 账号列取自 overview（与「账号池」页同一份快照）；深链直接进本页时先补一次。
  if (!overviewData) { try { await loadOverview(true); } catch (e) { /* 失败就空着，下面渲染空态 */ } }
  if (!mrRules.length) box.innerHTML = '<div class="empty"><div class="big">读取中…</div></div>';
  try {
    const d = await api('model_rules');
    mrRules = d.rules || [];
    mrAssign = d.assignments || {};
  } catch (e) {
    box.innerHTML = '<div class="empty"><div class="big">读取失败</div>' + esc(e.message) + '</div>';
    return;
  }
  renderRuleList();
  renderRuleAccounts();
  mrLoadCatalog();
}

function renderRuleList() {
  const box = $('mrRuleList');
  $('mrRuleNote').textContent = mrRules.length ? mrRules.length + ' 条' : '';
  if (!mrRules.length) {
    box.innerHTML = '<div class="empty"><div class="big">还没有规则</div>新建一条，勾一批模型，再挂到账号上</div>';
    return;
  }
  box.innerHTML = mrRules.map(r => {
    const deny = r.mode !== 'allow';
    const chips = r.models.slice(0, 10).map(m => '<span class="chip">' + esc(m) + '</span>').join('');
    const more = r.models.length > 10 ? '<span class="chip mute">+' + (r.models.length - 10) + '</span>' : '';
    return '<div class="rule" data-id="' + esc(r.id) + '">' +
      '<div class="rule-hd">' +
        '<span class="tag ' + (deny ? 'bad' : 'ok') + '">' + (deny ? '黑名单' : '白名单') + '</span>' +
        '<b class="rule-nm">' + esc(r.name) + '</b>' +
        '<span class="note">' + r.models.length + ' 个模型 · ' + (r.accounts || 0) + ' 个账号</span>' +
        (r.min_credits > 0 ? '<span class="note" title="带积分线的黑名单：账号积分低于该值时才禁用这些模型，高积分的号不受影响">积分 &lt; ' + r.min_credits + ' 才生效</span>' : '') +
        '<span class="grow"></span>' +
        '<button class="xs" data-act="apply">应用</button>' +
        '<button class="xs" data-act="edit">编辑</button>' +
        '<button class="xs" data-act="del">删除</button>' +
      '</div>' +
      '<div class="chips rule-models">' + chips + more + '</div>' +
      (r.note ? '<div class="hint rule-note">' + esc(r.note) + '</div>' : '') +
    '</div>';
  }).join('');
}

function renderRuleAccounts() {
  const tb = $('mrAccBody');
  const list = ((overviewData && overviewData.accounts) || []).slice().sort((a, b) => String(a.uid).localeCompare(String(b.uid)));
  const byId = new Map(mrRules.map(r => [r.id, r]));
  $('mrAccNote').textContent = list.length ? list.length + ' 个账号' : '';
  if (!list.length) {
    tb.innerHTML = '<tr><td colspan="4"><div class="empty"><div class="big">账号池是空的</div>先到「账号池」添加账号</div></td></tr>';
    return;
  }
  tb.innerHTML = list.map(s => {
    const ids = mrAssign[s.uid] || [];
    const chips = ids.map(id => {
      const r = byId.get(id);
      if (!r) return '';
      return '<span class="tag ' + (r.mode === 'allow' ? 'ok' : 'bad') + '">' + esc(r.name) + '</span>';
    }).filter(Boolean).join(' ');
    const short = String(s.uid).length > 16 ? String(s.uid).slice(0, 16) + '…' : String(s.uid);
    const nm = remarkName(s.uid, s.nickname ? esc(s.nickname) : '<span style="color:var(--ink-3)">未命名</span>');
    // 积分余额（issue #291）：规则大多与余额挂钩，省得来回切「账号池」。口径与
    // 账号池同源（pool.Status.credits）：disabled 时是可用量 0，冻结快照在 credits_raw，
    // 故 title 里一并给出，避免「明明还有额度却显示 0」的误读。
    const cred = s.credits == null ? '—' : String(s.credits);
    const credTip = s.credits == null ? '余额未知' :
      '可用 ' + cred + (s.credits_total > 0 ? ' / 总额 ' + s.credits_total : '') +
      (s.disabled && s.credits_raw > 0 ? '\n已禁用：可用 0，冻结快照 ' + s.credits_raw : '');
    return '<tr>' +
      '<td class="who"><div class="nm">' + nm + (s.realm === 'global' ? ' <span class="realm-tag">国际版</span>' : '') + '</div>' +
        '<div class="id">' + esc(short) + '</div></td>' +
      '<td class="num" style="cursor:help" title="' + esc(credTip) + '">' + esc(cred) + '</td>' +
      '<td>' + (chips || '<span class="mr-dash">-</span>') + '</td>' +
      '<td class="num"><button class="xs" data-uid="' + esc(s.uid) + '">配置</button></td>' +
    '</tr>';
  }).join('');
}

/* 规则编辑弹窗。rule 为空 = 新建；models 预勾选。 */
async function openRuleDlg(rule) {
  mrEditing = rule || null;
  mrPick = new Set(rule ? rule.models : []);
  $('ruleTitle').textContent = rule ? '编辑规则 · ' + rule.name : '新建规则';
  $('ruleName').value = rule ? rule.name : '';
  $('ruleMode').value = rule ? (rule.mode === 'allow' ? 'allow' : 'deny') : 'deny';
  $('ruleCredits').value = rule && rule.min_credits > 0 ? String(rule.min_credits) : '';
  $('ruleQ').value = '';
  openVeil('ruleVeil', '#ruleName');
  $('rulePick').innerHTML = '<div class="empty"><div class="big">读取模型目录…</div></div>';
  await mrLoadCatalog();
  renderRulePick();
}

function renderRulePick() {
  const q = ($('ruleQ').value || '').trim().toLowerCase();
  const cat = mrCatalog || [];
  const list = q ? cat.filter(m => m.key.toLowerCase().includes(q) || String(m.label).toLowerCase().includes(q)) : cat;
  const box = $('rulePick');
  if (!list.length) {
    box.innerHTML = '<div class="empty"><div class="big">没有匹配的模型</div>' + (cat.length ? '换个关键词' : '模型目录是空的，可能上游不可达（关掉本弹窗再打开会重试）') + '</div>';
    updateRuleCount();
    return;
  }
  box.innerHTML = list.map(m => {
    const on = mrPick.has(m.key);
    return '<label class="pick' + (on ? ' on' : '') + '" data-key="' + esc(m.key) + '">' +
      '<input type="checkbox"' + (on ? ' checked' : '') + '>' +
      '<span class="pk-nm">' + esc(m.key) + '</span>' +
    '</label>';
  }).join('');
  const scope = $('pickScopeNote');
  if (scope) scope.textContent = q ? '全选/反选只作用于筛出的 ' + list.length + ' 个' : '';
  updateRuleCount();
}

function updateRuleCount() {
  const n = mrPick.size;
  $('ruleCount').textContent = n ? '已选 ' + n + ' 个模型' : '还没勾任何模型';
}

function closeRuleDlg() { $('ruleVeil').classList.remove('on'); restoreFocus('ruleVeil'); }
function closeAccRuleDlg() { $('accRuleVeil').classList.remove('on'); restoreFocus('accRuleVeil'); }
function closeAccPickDlg() { $('accPickVeil').classList.remove('on'); restoreFocus('accPickVeil'); }

async function saveRule() {
  const name = ($('ruleName').value || '').trim();
  if (!name) { toast('先给规则起个名字', 'err'); $('ruleName').focus(); return; }
  if (!mrPick.size) { toast('至少勾一个模型', 'err'); return; }
  const mode = $('ruleMode').value;
  const minCredits = Math.max(0, Math.floor(Number($('ruleCredits').value || 0)) || 0);
  if (mode === 'allow' && minCredits > 0) {
    toast('积分线只支持黑名单：白名单配积分线会变成「低分号只能用这几个」', 'err');
    return;
  }
  const body = {
    id: mrEditing ? mrEditing.id : '',
    name,
    mode,
    models: [...mrPick],
    min_credits: minCredits,
  };
  // 禁用态（审查 W4F1-081）：三个保存按钮都没有防重，连点两次会重复 POST ——
  // 新建规则时 id 为空，后端可能直接建出两条同名规则。
  const b = $('btnRuleSave');
  if (b) b.disabled = true;
  try {
    await api('model_rules', { method: 'POST', body: JSON.stringify(body) });
  } catch (e) {
    toast('保存失败：' + e.message, 'err');
    return;
  } finally {
    if (b) b.disabled = false;
  }
  closeRuleDlg();
  toast('已保存规则「' + name + '」', 'ok');
  loadModelRules();
}

/* 按规则批量挂账号（规则卡片上的「应用」）。
   勾选集合就是「这条规则要挂到哪些账号」：勾上 = 挂、取消 = 摘，
   保存时只把「变了的那部分账号」发给后端（一个请求搞定，不用逐个账号弹窗）。 */
function openAccPickDlg(rule) {
  mrApplyRule = rule;
  const picked = new Set();
  Object.keys(mrAssign || {}).forEach(uid => {
    if ((mrAssign[uid] || []).includes(rule.id)) picked.add(uid);
  });
  mrApplyPick = picked;
  $('accPickTitle').textContent = '应用规则 · ' + rule.name;
  $('accPickQ').value = '';
  openVeil('accPickVeil', '#accPickQ');
  renderAccPick();
}

function accPickRows() {
  const q = ($('accPickQ').value || '').trim().toLowerCase();
  const list = ((overviewData && overviewData.accounts) || []).slice();
  list.sort((a, b) => String(a.nickname || a.uid).localeCompare(String(b.nickname || b.uid)));
  if (!q) return list;
  return list.filter(s => String(s.uid).toLowerCase().includes(q) ||
    String(s.nickname || '').toLowerCase().includes(q) ||
    String((typeof remarkOf === 'function' && remarkOf(s.uid)) || '').toLowerCase().includes(q));
}

function renderAccPick() {
  const box = $('accPickList');
  const rows = accPickRows();
  if (!rows.length) {
    box.innerHTML = '<div class="empty"><div class="big">没有匹配的账号</div></div>';
    updateAccPickCount();
    return;
  }
  box.innerHTML = rows.map(s => {
    const on = mrApplyPick.has(s.uid);
    const nm = remarkName(s.uid, s.nickname ? esc(s.nickname) : '<span style="color:var(--ink-3)">未命名</span>');
    const realm = s.realm === 'global' ? ' <span class="realm-tag">国际版</span>' : '';
    return '<label class="pick' + (on ? ' on' : '') + '" data-uid="' + esc(s.uid) + '">' +
      '<input type="checkbox"' + (on ? ' checked' : '') + '>' +
      '<span class="pk-nm">' + nm + realm + '</span>' +
      '<span class="pk-rm">' + esc(String(s.uid).slice(0, 8)) + '</span>' +
    '</label>';
  }).join('');
  updateAccPickCount();
}

function updateAccPickCount() {
  const n = mrApplyPick.size;
  $('accPickCount').textContent = n ? '已勾 ' + n + ' 个账号' : '还没勾任何账号';
}

function bulkAccPick(mode) {
  // 用 dataset 比对代替 `querySelector('.pick[data-uid="' + uid + '"]')`（审查 W4F1-076）：
  // uid 里出现 `"` / `]` / `\` 时 querySelector 会抛 SyntaxError，批量全选**中途中断**
  // —— 前面的行已改、后面的没改，而 mrApplyPick 已经全改过，UI 与内部状态不一致，
  // 随后点保存会提交一个用户没预期的集合。
  const els = new Map();
  Array.prototype.forEach.call($('accPickList').querySelectorAll('.pick'), el => els.set(String(el.dataset.uid), el));
  accPickRows().forEach(s => {
    const on = mode === 'all' ? true : mode === 'none' ? false : !mrApplyPick.has(s.uid);
    if (on) mrApplyPick.add(s.uid); else mrApplyPick.delete(s.uid);
    const el = els.get(String(s.uid));
    if (!el) return;
    el.classList.toggle('on', on);
    const cb = el.querySelector('input');
    if (cb) cb.checked = on;
  });
  updateAccPickCount();
}

async function saveAccPick() {
  const rule = mrApplyRule;
  if (!rule) return;
  const all = ((overviewData && overviewData.accounts) || []);
  const add = [], del = [];
  all.forEach(s => {
    const had = (mrAssign[s.uid] || []).includes(rule.id);
    const want = mrApplyPick.has(s.uid);
    if (want && !had) add.push(s.uid);
    if (!want && had) del.push(s.uid);
  });
  if (!add.length && !del.length) { closeAccPickDlg(); return; }
  // 保存按钮进禁用态（审查 W4F1-081 同型）：连点两次会重复提交同一批挂载。
  const saveBtn = $('btnAccPickSave');
  if (saveBtn) saveBtn.disabled = true;
  try {
    if (add.length) {
      await api('model_rules/apply', { method: 'POST', body: JSON.stringify({ id: rule.id, uids: add, assigned: true }) });
    }
    if (del.length) {
      await api('model_rules/apply', { method: 'POST', body: JSON.stringify({ id: rule.id, uids: del, assigned: false }) });
    }
  } catch (e) {
    // 两条请求不是原子的（审查 W4F1-077）：add 成功、del 失败时挂载已**部分**生效，
    // 而 mrAssign 还是旧值 —— 用户再点一次会把已生效的那部分重发一遍。
    // 真正原子的修法是后端接受 add/del 双数组（见报告「需要后端配合」）；
    // 前端先做能做到的：回读服务端真实状态，让界面不再停留在错误的旧值上。
    toast('保存失败：' + e.message + '（已回读服务端状态，请核对后再操作）', 'err');
    loadModelRules();
    return;
  } finally {
    if (saveBtn) saveBtn.disabled = false;
  }
  closeAccPickDlg();
  toast('已应用「' + rule.name + '」：新增 ' + add.length + ' 个、移除 ' + del.length + ' 个账号', 'ok');
  loadModelRules();
}

/* 账号挂规则 */
function openAccRuleDlg(uid) {
  mrAccUid = uid;
  const s = ((overviewData && overviewData.accounts) || []).find(x => x.uid === uid) || {};
  $('accRuleTitle').textContent = '配置规则 · ' + (s.nickname || String(uid).slice(0, 16));
  openVeil('accRuleVeil');
  renderAccRulePick();
}

function renderAccRulePick() {
  const ids = new Set(mrAssign[mrAccUid] || []);
  const box = $('accRuleList');
  if (!mrRules.length) {
    box.innerHTML = '<div class="empty"><div class="big">还没有规则</div>先到左栏新建一条</div>';
    return;
  }
  box.innerHTML = mrRules.map(r => {
    const on = ids.has(r.id);
    return '<label class="pick' + (on ? ' on' : '') + '" data-id="' + esc(r.id) + '">' +
      '<input type="checkbox"' + (on ? ' checked' : '') + '>' +
      '<span class="pk-nm">' + esc(r.name) + '</span>' +
      '<span class="pk-rm">' + (r.mode === 'allow' ? '白名单' : '黑名单') + ' · ' + r.models.length + ' 模型</span>' +
    '</label>';
  }).join('');
}

async function saveAccRule() {
  const ids = [...$('accRuleList').querySelectorAll('.pick.on')].map(el => el.dataset.id);
  // 禁用态（审查 W4F1-081）：无防重时连点会重复 POST 同一份规则列表。
  const b = $('btnAccRuleSave');
  if (b) b.disabled = true;
  try {
    await api('accounts/' + encodeURIComponent(mrAccUid) + '/model_rules', {
      method: 'POST', body: JSON.stringify({ ids }),
    });
  } catch (e) {
    toast('保存失败：' + e.message, 'err');
    return;
  } finally {
    if (b) b.disabled = false;
  }
  closeAccRuleDlg();
  toast('已更新该账号的规则', 'ok');
  loadModelRules();
}

$('btnRuleNew').onclick = () => openRuleDlg(null);
$('btnRuleCancel').onclick = closeRuleDlg;
$('btnRuleSave').onclick = saveRule;
$('ruleQ').oninput = renderRulePick;
$('btnAccPickCancel').onclick = () => closeAccPickDlg();
$('btnAccPickSave').onclick = saveAccPick;
$('accPickQ').oninput = renderAccPick;
$('accPickList').addEventListener('change', e => {
  const label = e.target.closest('.pick');
  if (!label) return;
  const uid = label.dataset.uid;
  if (e.target.checked) mrApplyPick.add(uid); else mrApplyPick.delete(uid);
  label.classList.toggle('on', e.target.checked);
  updateAccPickCount();
});
Array.from(document.querySelectorAll('.rbar button[data-accpick]')).forEach(btn => {
  btn.onclick = () => bulkAccPick(btn.dataset.accpick);
});
$('btnAccRuleCancel').onclick = () => closeAccRuleDlg();
$('btnAccRuleSave').onclick = saveAccRule;

$('rulePick').addEventListener('change', e => {
  const label = e.target.closest('.pick');
  if (!label) return;
  const key = label.dataset.key;
  if (e.target.checked) mrPick.add(key); else mrPick.delete(key);
  label.classList.toggle('on', e.target.checked);
  updateRuleCount();
});

/* 全选 / 取消选择 / 反选：只作用于「当前看得见的模型」（搜索过滤后就是过滤结果），
   免得用户筛完再点全选却把没显示的也一起选中。 */
function bulkPick(mode) {
  const labels = Array.from(document.querySelectorAll('#rulePick .pick'));
  labels.forEach(label => {
    const key = label.dataset.key;
    const on = mode === 'all' ? true : mode === 'none' ? false : !mrPick.has(key);
    if (on) mrPick.add(key); else mrPick.delete(key);
    label.classList.toggle('on', on);
    const cb = label.querySelector('input');
    if (cb) cb.checked = on;
  });
  updateRuleCount();
}
Array.from(document.querySelectorAll('.pick-bar button[data-pick]')).forEach(btn => {
  btn.onclick = () => bulkPick(btn.dataset.pick);
});

$('accRuleList').addEventListener('change', e => {
  const label = e.target.closest('.pick');
  if (label) label.classList.toggle('on', e.target.checked);
});

$('mrRuleList').addEventListener('click', async e => {
  const btn = e.target.closest('button[data-act]');
  if (!btn) return;
  const card = btn.closest('.rule');
  const rule = mrRules.find(r => r.id === card.dataset.id);
  if (!rule) return;
  if (btn.dataset.act === 'apply') { openAccPickDlg(rule); return; }
  if (btn.dataset.act === 'edit') { openRuleDlg(rule); return; }
  if (btn.dataset.act === 'del') {
    if (!confirm('删除规则「' + rule.name + '」？挂了它的账号会立刻恢复按原逻辑选号。')) return;
    try {
      await api('model_rules/delete', { method: 'POST', body: JSON.stringify({ id: rule.id }) });
    } catch (err) {
      toast('删除失败：' + err.message, 'err');
      return;
    }
    toast('已删除规则「' + rule.name + '」', 'ok');
    loadModelRules();
  }
});

$('mrAccBody').addEventListener('click', e => {
  const btn = e.target.closest('button[data-uid]');
  if (btn) openAccRuleDlg(btn.dataset.uid);
});
// <<< modelrules-app

// >>> modellimits-app
/* ── 模型限流映射（配额 + 降级链） ───────────────────────────────────────────
   运营要一眼看出「哪个域哪个模型还剩多少、吃紧时降到哪」。
   数字全部来自后端 internal/ratelimit 的 View；面板只做筛选、展开与编辑，
   只碰 internal/ratelimit/README.md 里的四个端点：
   GET model_limits、POST model_limits/policy|preview|export。 */
let mrlView = null;           // 最近一次拿到的 ratelimit.View
let mrlRows = [];             // 当前渲染的行（筛选后）
let mrlExpanded = new Set();  // 展开了账号明细的行 key
let mrlShowAll = new Set();   // 明细里点过「展开全部」的行 key
let mrlRealm = 'all';         // 域过滤
let mrlQ = '';                // 搜索词
let mrlTightOnly = false;     // 仅看吃紧
let mrlManualOnly = false;    // 仅看手动
let mrlEditing = null;        // 弹窗正在编辑的行（null = 新增）
let mrlFallback = {};         // GET model_limits 返回的 fallback 路由表


// >>> modellimits-pure
/* 纯渲染函数（不碰页面状态，node+vm 可以单独跑）：
   limitRowHtml / limitDetailHtml / chainHtml / policyPayload。 */
function mrlKey(row) {
  return String((row && row.realm) || '') + '|' + String((row && row.model) || '');
}

function mrlRealmLabel(realm) {
  if (realm === 'cn') return '国内版';
  if (realm === 'global') return '国际版';
  return realm ? String(realm) : '全部';
}

function mrlWindowLabel(sec) {
  const s = Number(sec || 0);
  if (!s) return '—';
  if (s % 86400 === 0) return String(s / 86400) + ' 天';
  if (s % 3600 === 0) return String(s / 3600) + ' 小时';
  return String(s) + ' 秒';
}

/* 占用比例是 0..1 的小数（见 internal/ratelimit/README.md 的 pool.pct）：
   文本如实显示真实占比（超额就写 157.0%），进度条视觉封顶 100%；
   超过 80% 转黄、超过 95% 转红（用真实值判，超额必红）。 */
function mrlPctRaw(pct) {
  const v = Number(pct || 0);
  return Number.isFinite(v) && v > 0 ? v * 100 : 0;
}

function mrlPct(pct) {
  return Math.min(100, mrlPctRaw(pct));
}

function mrlPctClass(pct) {
  const p = mrlPctRaw(pct);
  if (p > 95) return 'bad';
  if (p > 80) return 'warn';
  return '';
}

function mrlBarHtml(pct) {
  const p = mrlPct(pct);
  const cls = mrlPctClass(pct);
  return '<div class="ml-bar' + (cls ? ' ' + cls : '') + '"><i style="width:' + p.toFixed(1) + '%"></i></div>';
}

function mrlStateTag(state, observe) {
  if (observe) return '<span class="tag mute">仅观察</span>';
  if (state === 'locked') return '<span class="tag bad">全部号满</span>';
  if (state === 'partial') return '<span class="tag warn">部分号满</span>';
  return '<span class="tag ok">正常</span>';
}

function mrlAvailabilityTag(pv, observe) {
  if (observe) return '<span class="tag mute">仅观察</span>';
  const total = Number(pv.routable_accounts || 0);
  const limited = Math.min(total, Math.max(0, Number(pv.limited_accounts || 0)));
  if (!total) return '<span class="tag bad">无可用账号</span>';
  const avail = Math.max(0, total - limited);
  if (!avail) return '<span class="tag bad">0/' + total + ' 可用</span>';
  if (limited > 0) return '<span class="tag warn">' + avail + '/' + total + ' 可用（' + limited + ' 满）</span>';
  return '<span class="tag ok">' + avail + '/' + total + ' 可用</span>';
}

function mrlChainSourceLabel(src) {
  if (src === 'manual') return '自定义链';
  if (src === 'fallback') return '路由表';
  if (src === 'auto-zero') return '免费优先';
  if (src === 'auto-cheap') return '智能兜底';
  return '直接 429';
}

function mrlChainModeLabel(mode) {
  if (mode === 'fallback') return '用路由表兜底';
  if (mode === 'zero') return '优先免费模型';
  if (mode === 'auto') return '自动挑选';
  return '不使用备用模型';
}

function mrlChainStepHtml(step) {
  const st = step || {};
  const free = !!st.zero_rate;
  const rate = free ? '免费' : (st.has_rate && st.rate !== '' && st.rate != null ? '×' + String(st.rate) : '');
  const tip = st.reason ? ' title="' + esc(String(st.reason)) + '"' : '';
  return '<span class="st' + (free ? ' free' : '') + '"' + tip + '>' + esc(String(st.model || '?')) +
    (rate ? '<b>' + esc(rate) + '</b>' : '') + '</span>';
}

/* 全满后兜底：直接 429，或一条带箭头的备用模型链；末尾标来源。 */
function chainHtml(chain, source) {
  const list = Array.isArray(chain) ? chain.filter(Boolean) : [];
  const tag = source && source !== 'none' ? '<span class="src">' + esc(mrlChainSourceLabel(source)) + '</span>' : '';
  if (!list.length) return '<span class="ml-chain"><span class="tag mute">直接返回 429</span>' + tag + '</span>';
  return '<span class="ml-chain"><span class="ar">→</span>' +
    list.map(mrlChainStepHtml).join('<span class="ar">→</span>') + tag + '</span>';
}

/* 冷却时间按本机时区显示（后端给的是 RFC3339）。 */
function mrlUntilLabel(iso) {
  const s = String(iso || '');
  if (!s) return '—';
  const d = new Date(s);
  const t = d.getTime();
  if (!Number.isFinite(t)) return esc(s);
  const p = n => String(n).padStart(2, '0');
  return p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}

/* 窗口边界这类可选时间：空就不显示；有值就转本机 HH:MM（不甩 RFC3339 原文）。 */
function mrlClockLabel(iso) {
  const s = String(iso || '');
  if (!s) return '';
  const d = new Date(s);
  const t = d.getTime();
  if (!Number.isFinite(t)) return '';
  const p = n => String(n).padStart(2, '0');
  return p(d.getHours()) + ':' + p(d.getMinutes());
}

/* 建议重试秒数 → 人话（后端只在已吃紧时才给这个值，0 表示没建议）。 */
function mrlRetryLabel(sec) {
  const n = Math.round(Number(sec || 0));
  if (!Number.isFinite(n) || n <= 0) return '';
  if (n < 60) return '建议 ' + String(n) + ' 秒后重试';
  if (n < 3600) {
    const m = Math.floor(n / 60);
    const s = n % 60;
    return '建议 ' + String(m) + ' 分' + (s ? ' ' + String(s) + ' 秒' : '') + '后重试';
  }
  const h = Math.floor(n / 3600);
  const m = Math.floor((n % 3600) / 60);
  return '建议 ' + String(h) + ' 小时' + (m ? ' ' + String(m) + ' 分' : '') + '后重试';
}

function limitRowHtml(row) {
  const r = row || {};
  const observe = !!(typeof mrlView !== 'undefined' && mrlView && mrlView.policy && mrlView.policy.only_observe);
  const free = !!r.zero_rate;
  const rateCell = free
    ? '<span class="tag ok">免费</span>'
    : (r.has_rate && r.rate !== '' && r.rate != null ? '×' + esc(String(r.rate)) : '<span class="ml-dim">未知</span>');
  const srcCell = (r.source === 'manual'
    ? '<span class="tag warn">手动</span>'
    : '<span class="tag mute">跟随上游</span>') +
    (observe ? ' <span class="tag mute">仅观察</span>' : '');
  const q = r.quota || {};
  const pool = r.pool || {};
  const quotaCell = '<span>' + esc(formatTokenCount(q.token_per_account)) + '</span>' +
    (q.inferred ? ' <span class="tag mute">推算</span>' : '');
  const poolCell = '<span>' + esc(formatTokenCount(pool.quota_tokens)) + '</span>' +
    mrlBarHtml(pool.pct) +
    '<div class="ml-bar-k">已用 ' + esc(formatTokenCount(pool.used_tokens)) +
      ' · 剩 ' + esc(formatTokenCount(pool.remaining_tokens)) +
      ' · ' + mrlPctRaw(pool.pct).toFixed(1) + '%</div>';
  const routable = Number(r.routable_accounts || 0);
  const limited = Math.min(routable, Number(r.limited_accounts || 0));
  const avail = Math.max(0, routable - limited);
  const full = routable > 0 && avail === 0;
  const state = observe ? '<span class="tag mute">仅观察</span>'
    : full ? '<span class="tag bad">全部号满</span>'
    : (limited > 0 || r.limit_state === 'partial') ? '<span class="tag warn">部分号满</span>'
    : '<span class="tag ok">正常</span>';
  const qReset = mrlClockLabel(r.quota_reset_at);
  const retry = mrlRetryLabel(r.retry_after_sec);
  const orderLabel = r.limit_order === 'model_first' ? '先换模型' : '先换号';
  const accCell = '<div class="ml-avail"><b>' + String(avail) + '/' + String(routable) + '</b> 可用' +
      (limited ? ' <span class="tag warn">' + String(limited) + ' 满</span>' : '') + '</div>' +
    '<div class="ml-sub">' + state + '</div>' +
    '<div class="ml-sub">模型限流：' + esc(orderLabel) + '</div>' +
    (qReset ? '<div class="ml-sub">最早滚出 ' + esc(qReset) + '</div>' : '') +
    (retry ? '<div class="ml-sub warn">' + esc(retry) + '</div>' : '');
  return '<tr data-key="' + esc(mrlKey(r)) + '">' +
    '<td><span class="realm-tag">' + esc(mrlRealmLabel(r.realm)) + '</span></td>' +
    '<td><div class="ml-nm">' + esc(String(r.model || '(整域)')) + '</div>' +
      (r.note ? '<div class="ml-dim">' + esc(String(r.note)) + '</div>' : '') + '</td>' +
    '<td class="num">' + rateCell + '</td>' +
    '<td>' + srcCell + '</td>' +
    '<td class="num">' + esc(mrlWindowLabel(r.window_sec || q.window_sec)) + '</td>' +
    '<td class="num">' + quotaCell + '</td>' +
    '<td>' + poolCell + '</td>' +
    '<td>' + accCell + '</td>' +
    '<td>' + chainHtml(r.chain, r.chain_source) +
      (r.degrading ? ' <span class="tag mute">降级中</span>' : '') + '</td>' +
    '<td class="c-acts"><button class="xs" data-act="edit">设限</button></td>' +
  '</tr>';
}

/* 账号行的限流来源：上游 6004 / 上游 429 / 本地配额，不能都揉成「吃紧」。 */
function mrlAccountLimitTag(acc) {
  const a = acc || {};
  const src = String(a.limit_source || '');
  const upstream = !!a.upstream_limited || src.indexOf('upstream_') === 0;
  const local = !!a.local_limited;
  const out = [];
  if (upstream) {
    out.push('<span class="tag bad">' + (src === 'upstream_6004' ? '上游 6004' : '上游 429') + '</span>');
  }
  if (local) out.push('<span class="tag warn">本地配额</span>');
  return out.length ? out.join(' ') : '<span class="tag ok">正常</span>';
}

/* 展开行：账号明细。超过 8 个默认只给前 8 个，后面点「展开全部」。 */
function limitDetailHtml(row, showAll) {
  const r = row || {};
  const list = Array.isArray(r.accounts) ? r.accounts : [];
  const cut = showAll ? list.length : Math.min(list.length, 8);
  const cells = list.slice(0, cut).map(a => {
    const acc = a || {};
    const limited = mrlAccountLimitTag(acc);
    const routable = acc.routable ? '' : ' <span class="tag mute">不可路由</span>';
    const why = acc.reason ? '<div class="ml-why">' + esc(String(acc.reason)) + '</div>' : '';
    const accReset = mrlClockLabel(acc.quota_reset_at);
    const usedCredit = Number(acc.credit_samples || 0) > 0 ? fmtCredit(acc.credits) : '—';
    return '<tr>' +
      '<td>' + esc(String(acc.uid || '')) +
        (acc.nickname ? ' <span class="ml-dim">' + esc(String(acc.nickname)) + '</span>' : '') + routable + '</td>' +
      '<td class="num">' + esc(formatTokenCount(acc.tokens)) + '</td>' +
      '<td class="num">' + esc(formatTokenCount(acc.remaining_tokens)) + '</td>' +
      '<td class="num">' + mrlPctRaw(acc.pct).toFixed(1) + '%</td>' +
      '<td>' + limited + why + '</td>' +
      '<td>' + esc(mrlUntilLabel(acc.until)) +
        (accReset ? '<div class="ml-sub">额度滚出 ' + esc(accReset) + '</div>' : '') + '</td>' +
      '<td class="num">' + esc(usedCredit) + '</td>' +
      '<td class="num">' + esc(acc.credits_left == null ? '—' : String(acc.credits_left)) + '</td>' +
    '</tr>';
  }).join('');
  const table = list.length
    ? '<table class="ml-acct"><thead><tr><th>账号</th><th class="num">已用</th><th class="num">剩余</th>' +
      '<th class="num">占比</th><th>状态</th><th>冷却至</th><th class="num">已用积分</th><th class="num">剩余积分</th></tr></thead><tbody>' +
      cells + '</tbody></table>'
    : '<div class="hint">这个模型当前没有账号明细</div>';
  const more = list.length > 8
    ? (showAll
      ? '<button class="xs" data-acc="less">收起</button>'
      : '<button class="xs" data-acc="more">展开全部 ' + String(list.length) + ' 个</button>')
    : '';
  return '<tr class="ml-det" data-det="' + esc(mrlKey(r)) + '"><td colspan="10">' + table +
    '<div class="ml-det-foot"><span class="hint">共 ' + String(list.length) + ' 个账号，其中吃紧 ' +
    String(Number(r.limited_accounts || 0)) + ' 个</span><span class="grow"></span>' + more +
    '</div></td></tr>';
}

/* 单号例外：每行 uid=token，忽略空行与注释；非法行直接丢弃，由后端校验兜底。 */
function mrlAccountOverrides(text) {
  const out = [];
  String(text || '').split(/[\n,，]+/).forEach(line => {
    const s = String(line || '').trim();
    if (!s || s.startsWith('#')) return;
    const i = s.indexOf('=');
    if (i <= 0 || i === s.length - 1) return;
    const uid = s.slice(0, i).trim();
    const tok = Math.round(Number(s.slice(i + 1).trim()));
    if (!uid || !Number.isFinite(tok) || tok <= 0) return;
    out.push({ uid: uid, token_quota: tok });
  });
  return out;
}

/* 该行是否显式覆盖了 6004 顺序；没有覆盖时，弹窗显示「跟随全局」而不是把
   当前生效值写成显式值（否则一次保存会把全局默认冻结在这一个模型上）。 */
function mrlExplicitOrder(row) {
  const p = (mrlView && mrlView.policy) || {};
  const realm = String((row && row.realm) || '').toLowerCase();
  const model = String((row && row.model) || '').toLowerCase();
  for (const o of (p.overrides || [])) {
    if (String(o.realm || '').toLowerCase() === realm && String(o.model || '').toLowerCase() === model) {
      return o.limit_order || '';
    }
  }
  return '';
}

/* 表单 → policy upsert 的 limit 体（预览与保存共用同一份口径）。 */
function policyPayload(f) {
  const src = f || {};
  const chain = String(src.chain || '').split(/[\n,，]+/).map(s => s.trim()).filter(Boolean);
  const num = (v, min) => {
    const n = Number(v || 0);
    if (!Number.isFinite(n)) return min;
    return n < min ? min : n;
  };
  const tok = Math.round(num(src.token_quota_per_account, 0));
  const pct = Math.min(100, Math.round(num(src.token_quota_pct, 0)));
  return {
    realm: String(src.realm || '').trim(),
    model: String(src.model || '').trim(),
    source: src.source === 'manual' ? 'manual' : 'follow',
    window_sec: Math.round(num(src.window_sec, 0)),
    token_quota_per_account: tok,
    token_quota_pct: pct,
    credit_quota_per_account: num(src.credit_quota_per_account, 0),
    credit_quota_per_pool: num(src.credit_quota_per_pool, 0),
    on_hit: src.on_hit || 'degrade',
    limit_order: src.limit_order || '',
    account_overrides: mrlAccountOverrides(src.account_overrides),
    chain_mode: src.chain_mode || 'off',
    chain: chain,
    note: String(src.note || '').trim(),
  };
}
/* 行排序：池级已用额度降序优先（一眼看到谁在烧钱），已用相同按剩余可用额度升序
   （与后端 sortRows 同口径）。 */
function mrlSortRows(rows) {
  return rows.slice().sort((a, b) => {
    const pa = a && a.pool || {}, pb = b && b.pool || {};
    if (Number(pa.used_tokens || 0) !== Number(pb.used_tokens || 0)) {
      return Number(pb.used_tokens || 0) - Number(pa.used_tokens || 0);
    }
    if (Number(pa.remaining_tokens || 0) !== Number(pb.remaining_tokens || 0)) {
      return Number(pa.remaining_tokens || 0) - Number(pb.remaining_tokens || 0);
    }
    return String((a && a.full_name) || (a && a.model) || '').localeCompare(String((b && b.full_name) || (b && b.model) || ''));
  });
}
// <<< modellimits-pure

/* 汇总卡：每域一张（账号 / 可路由 / 剩余积分 / 吃紧模型 / 降级中模型），
   外加一张全局卡（窗口 tokens 与请求数）。 */
function mrlStatCell(k, val, cls) {
  return '<div class="ml-sc-f"><div class="ml-sc-k">' + esc(k) + '</div><div class="ml-sc-v' +
    (cls ? ' ' + cls : '') + '">' + esc(val) + '</div></div>';
}

function mrlCredit(v) {
  const n = Number(v || 0);
  if (!Number.isFinite(n)) return '0';
  return n >= 1000 ? formatTokenCount(n) : String(Math.round(n * 10) / 10);
}

function mrlFirstWindow() {
  const rows = (mrlView && mrlView.rows) || [];
  for (let i = 0; i < rows.length; i++) {
    if (rows[i] && rows[i].window_sec) return rows[i].window_sec;
  }
  return 86400;
}

function mrlSummaryCard(realm, s) {
  const sum = s || {};
  const limited = Number(sum.limited_models || 0);
  const degrading = Number(sum.degrading_models || 0);
  return '<div class="ml-sc">' +
    '<div class="ml-sc-hd"><span class="realm-tag">' + esc(mrlRealmLabel(realm)) + '</span>' +
      '<span class="ml-sc-nm">' + String(Number(sum.models || 0)) + ' 个模型</span></div>' +
    '<div class="ml-sc-gd">' +
      mrlStatCell('可用 / 总账号', String(Number(sum.routable || 0)) + ' / ' + String(Number(sum.accounts || 0)), '') +
      mrlStatCell('剩余积分', mrlCredit(sum.credits), '') +
      mrlStatCell('受限模型', String(limited), limited ? 'warn' : '') +
      mrlStatCell('降级中', String(degrading), degrading ? 'warn' : '') +
      mrlStatCell('模型数', String(Number(sum.models || 0)), '') +
    '</div></div>';
}

function mrlTotalsCard(t) {
  const tot = t || {};
  const limited = Number(tot.limited_models || 0);
  const degrading = Number(tot.degrading_models || 0);
  return '<div class="ml-sc">' +
    '<div class="ml-sc-hd"><span class="tag mute">全局</span>' +
      '<span class="ml-sc-nm">窗口 ' + esc(mrlWindowLabel(mrlFirstWindow())) + ' · 共 ' +
      String(Number(tot.models || 0)) + ' 个模型</span></div>' +
    '<div class="ml-sc-gd">' +
      mrlStatCell('窗口 tokens', formatTokenCount(tot.tokens), '') +
      mrlStatCell('窗口请求', String(Number(tot.requests || 0)), '') +
      mrlStatCell('受限模型', String(limited), limited ? 'warn' : '') +
      mrlStatCell('降级中模型', String(degrading), degrading ? 'warn' : '') +
      mrlStatCell('可用 / 总账号', String(Number(tot.routable || 0)) + ' / ' + String(Number(tot.accounts || 0)), '') +
      mrlStatCell('剩余积分', mrlCredit(tot.credits), '') +
    '</div></div>';
}

function renderMrlSummary() {
  const box = $('mrlSummary');
  if (!box) return;
  const v = mrlView;
  if (!v) { box.innerHTML = ''; return; }
  const summary = v.summary || {};
  const realms = (v.realms && v.realms.length) ? v.realms.slice() : Object.keys(summary);
  const cards = realms.map(r => mrlSummaryCard(r, summary[r] || {}));
  cards.push(mrlTotalsCard(v.totals || {}));
  box.innerHTML = cards.join('');
}

/* 工具条：预设下拉与域过滤的选项跟着后端给的 View 走。 */
function syncMrlMode() {
  const box = $('mrlMode');
  if (!box) return;
  const observe = !!((mrlView && mrlView.policy && mrlView.policy.only_observe));
  box.querySelectorAll('button[data-mode]').forEach(btn => {
    const on = (btn.dataset.mode === 'observe') === observe;
    btn.classList.toggle('on', on);
    btn.classList.toggle('observe', on && observe);
  });
}

function syncMrlPresets() {
  const sel = $('mrlPreset');
  if (!sel) return;
  const presets = (mrlView && mrlView.presets) || [];
  const cur = String((mrlView && mrlView.policy && mrlView.policy.preset) || 'follow');
  sel.innerHTML = presets.length
    ? presets.map(p => '<option value="' + esc(String(p.id)) + '">' + esc(String(p.name || p.id)) + '</option>').join('')
    : '<option value="follow">跟随上游</option>';
  sel.value = cur;
  const hit = presets.find(p => String(p.id) === cur);
  sel.title = hit && hit.note ? String(hit.note) : '';
}

function syncMrlOrder() {
  const sel = $('mrlOrder');
  if (!sel) return;
  const def = ((mrlView && mrlView.policy && mrlView.policy.default) || {}).limit_order || 'account_first';
  sel.value = def === 'model_first' ? 'model_first' : 'account_first';
}

function syncMrlRealmOptions() {
  const sel = $('mrlRealm');
  if (!sel) return;
  const realms = (mrlView && mrlView.realms && mrlView.realms.length) ? mrlView.realms.slice() : ['cn', 'global'];
  sel.innerHTML = ['<option value="all">全部域</option>'].concat(
    realms.map(r => '<option value="' + esc(String(r)) + '">' + esc(mrlRealmLabel(r)) + '</option>')).join('');
  if (mrlRealm !== 'all' && realms.indexOf(mrlRealm) < 0) mrlRealm = 'all';
  sel.value = mrlRealm;
}

function syncMrlDlgRealms() {
  const sel = $('mrlDlgRealm');
  if (!sel) return;
  const realms = (mrlView && mrlView.realms && mrlView.realms.length) ? mrlView.realms.slice() : ['cn', 'global'];
  sel.innerHTML = realms.map(r => '<option value="' + esc(String(r)) + '">' + esc(mrlRealmLabel(r)) + '</option>').join('');
}

/* 行的筛选：域 + 搜索词 + 仅看吃紧 + 仅看手动。 */
function mrlFilteredRows() {
  const rows = (mrlView && mrlView.rows) || [];
  const q = String(mrlQ || '').trim().toLowerCase();
  const out = [];
  rows.forEach(row => {
    if (!row) return;
    if (mrlRealm !== 'all' && String(row.realm || '') !== mrlRealm) return;
    if (mrlTightOnly && !(row.degrading || row.limit_state === 'partial' || row.limit_state === 'locked' || Number(row.limited_accounts || 0) > 0)) return;
    if (mrlManualOnly && row.source !== 'manual') return;
    if (q) {
      const hay = (String(row.model || '') + ' ' + String(row.full_name || '') + ' ' + String(row.realm || '')).toLowerCase();
      if (hay.indexOf(q) < 0) return;
    }
    out.push(row);
  });
  return mrlSortRows(out);
}

function renderMrlRows() {
  const tb = $('mrlBody');
  if (!tb) return;
  const total = ((mrlView && mrlView.rows) || []).length;
  if (!mrlView) {
    tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">还没有数据</div>后端还没返回限流视图</div></td></tr>';
    return;
  }
  mrlRows = mrlFilteredRows();
  const gen = mrlView.generated ? fmtLocalDateTime(parseAPITime(mrlView.generated)) : '';
  $('mrlTblNote').textContent = (mrlRows.length === total ? String(total) + ' 个模型' : String(mrlRows.length) + ' / ' + String(total) + ' 个模型') +
    (gen ? ' · 生成于 ' + gen : '');
  if (!mrlRows.length) {
    tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">没有匹配的模型</div>换个筛选条件，或点「刷新」重新取一次</div></td></tr>';
    return;
  }
  tb.innerHTML = mrlRows.map(row => {
    const key = mrlKey(row);
    return limitRowHtml(row) + (mrlExpanded.has(key) ? limitDetailHtml(row, mrlShowAll.has(key)) : '');
  }).join('');
}

function renderMrlFoot() {
  const box = $('mrlFoot');
  if (!box) return;
  const parts = [];
  const fb = mrlFallback || {};
  const keys = Object.keys(fb);
  if (keys.length) parts.push('备用模型路由表：' + keys.map(k => k + ' → ' + fb[k]).join('，'));
  const notes = (mrlView && mrlView.notes) || [];
  notes.forEach(n => parts.push(String(n)));
  // 口径说明常驻脚注：窗口边界与额度恢复不是一回事，不写清楚就会被读成「到点就有额度」。
  parts.push('窗口口径：按整点小时桶近似；「最早滚出时间」只表示最早有多少额度离开窗口，不等于到点就恢复（上游从该号该模型第一次请求起算，滚动 24 小时）');
  box.textContent = parts.join(' · ');
}

function applyMrlView(v) {
  mrlView = v || null;
  syncMrlMode();
  syncMrlPresets();
  syncMrlOrder();
  syncMrlRealmOptions();
  renderMrlSummary();
  renderMrlRows();
  renderMrlFoot();
  renderMrlEvents();
}

/* 轮询时传 quiet=true：失败保留上一屏数字（闪成空态比过期数字更糟）。 */
async function loadModelLimits(quiet) {
  const tb = $('mrlBody');
  if (!quiet && !mrlView && tb) tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">读取中…</div></div></td></tr>';
  let d;
  try {
    d = await api('model_limits' + (quiet ? '' : '?refresh=1'));
  } catch (e) {
    if (!quiet && tb) tb.innerHTML = '<tr><td colspan="10"><div class="empty"><div class="big">读取失败</div>' + esc(e.message) + '</div></td></tr>';
    return;
  }
  mrlFallback = d.fallback || {};
  mrlEvents = Array.isArray(d.events) ? d.events : [];
  applyMrlView(d.view || null);
}

/* 找到这一行当前生效的那层限流设置（域+模型 > 域 > 模型 > 全局默认）。 */
function mrlLimitOf(realm, model) {
  const pol = (mrlView && mrlView.policy) || {};
  const list = pol.overrides || [];
  const pick = (r, m) => list.find(l => String(l.realm || '') === r && String(l.model || '') === m);
  const exact = pick(String(realm || ''), String(model || ''));
  if (exact) return { limit: exact, scope: '域+模型' };
  const byRealm = pick(String(realm || ''), '');
  if (byRealm) return { limit: byRealm, scope: '仅域' };
  const byModel = pick('', String(model || ''));
  if (byModel) return { limit: byModel, scope: '仅模型' };
  return { limit: pol.default || null, scope: '全局默认' };
}

function openMrlDlg(row) {
  mrlEditing = row || null;
  syncMrlDlgRealms();
  const realm = row ? String(row.realm || '') : (mrlRealm !== 'all' ? mrlRealm : 'cn');
  const model = row ? String(row.model || '') : '';
  const found = mrlLimitOf(realm, model);
  const lim = found.limit || {};
  $('mrlDlgTitle').textContent = row ? '设置额度与降级 · ' + (row.model || '(整域)') : '新增额度与降级';
  $('mrlDlgSub').textContent = '当前继承「' + found.scope + '」；保存后只影响「' +
    realm + (model ? ' + ' + model : ' 整域') + '」这一层。单账号配额 = 每个号各自上限；本模型号池总配额（积分）= 这个模型所有号合计。';
  $('mrlDlgRealm').value = realm;
  $('mrlDlgModel').value = model;
  $('mrlDlgSource').value = lim.source === 'manual' ? 'manual' : 'follow';
  $('mrlDlgOnHit').value = lim.on_hit || 'degrade';
  $('mrlDlgChainMode').value = lim.chain_mode || 'fallback';
  $('mrlDlgOrder').value = mrlExplicitOrder(row);
  $('mrlDlgWindow').value = lim.window_sec ? String(lim.window_sec) : '86400';
  $('mrlDlgTok').value = lim.token_quota_per_account ? String(lim.token_quota_per_account) : '0';
  $('mrlDlgTokPct').value = lim.token_quota_pct ? String(lim.token_quota_pct) : '0';
  $('mrlDlgCreditAcc').value = lim.credit_quota_per_account ? String(lim.credit_quota_per_account) : '0';
  $('mrlDlgCreditPool').value = lim.credit_quota_per_pool ? String(lim.credit_quota_per_pool) : '0';
  $('mrlDlgNote').value = lim.note || '';
  $('mrlDlgChain').value = (lim.chain || []).join('\n');
  $('mrlDlgAccOverrides').value = (lim.account_overrides || []).map(o => String(o.uid || '') + '=' + String(o.token_quota || 0)).join('\n');
  syncMrlDlgLinked();
  renderMrlDraftPreview();
  openVeil('mrlVeil', '#mrlDlgTok');
}

/* 全满选 429 = 不用备用模型：备用来源和手动链一起置灰，和后端 hold 语义一致。
   6004 顺序仍保留：它决定“单个号被限流时先换号还是先换模型”，不是全满动作。 */
function syncMrlDlgLinked() {
  const chainMode = $('mrlDlgChainMode');
  const chain = $('mrlDlgChain');
  const hold = $('mrlDlgOnHit').value === 'hold';
  const modeField = $('mrlDlgChainModeField');
  const chainField = $('mrlDlgChainField');
  if (hold) {
    if (!chain.disabled) {
      chain.dataset.holdValue = chain.value;
      chain.value = '';
    }
    chain.disabled = true;
    chain.placeholder = '已选 429，不使用备用模型';
    chainMode.disabled = true;
    if (modeField) modeField.classList.add('is-disabled');
    if (chainField) chainField.classList.add('is-disabled');
    const mf = $('mrlDlgOrderModelFirst');
    if (mf) {
      mf.disabled = true;
      if ($('mrlDlgOrder').value === 'model_first') {
        $('mrlDlgOrder').dataset.holdValue = 'model_first';
        $('mrlDlgOrder').value = 'account_first';
      }
    }
    $('mrlDlgChainModeHint').textContent = '已选择直接返回 429，因此不使用备用模型。';
    $('mrlDlgChainHint').textContent = '已选 429，不使用备用模型。';
    $('mrlDlgOrderHint').textContent = '429 不使用备用模型，6004 只能先换号。';
    syncMrlSourceHint();
    return;
  }
  if (chain.disabled && chain.dataset.holdValue != null) {
    chain.value = chain.dataset.holdValue;
    delete chain.dataset.holdValue;
  }
  chain.disabled = false;
  chain.placeholder = '例如：deepseek-v4-flash, hy4flash-free';
  chainMode.disabled = false;
  const mf = $('mrlDlgOrderModelFirst');
  if (mf) {
    mf.disabled = false;
    if ($('mrlDlgOrder').dataset.holdValue) {
      $('mrlDlgOrder').value = $('mrlDlgOrder').dataset.holdValue;
      delete $('mrlDlgOrder').dataset.holdValue;
    }
  }
  if (modeField) modeField.classList.remove('is-disabled');
  if (chainField) chainField.classList.remove('is-disabled');
  $('mrlDlgOrderHint').textContent = '仅上游 6004 生效；本地配额到顶直接跳过该号。';
  if (!chainMode.value || chainMode.value === 'off') chainMode.value = 'fallback';
  syncMrlSourceHint();
  syncMrlChainModeHint();
  syncMrlChainHint();
}

function syncMrlSourceHint() {
  const hint = $('mrlDlgSourceHint');
  if (!hint) return;
  const source = $('mrlDlgSource').value;
  const pass = $('mrlDlgOnHit').value === 'passthrough';
  if (source !== 'manual') {
    hint.textContent = '只统计，不跳过账号，也不返回本地 429。';
  } else if (pass) {
    hint.textContent = '放行：本地不跳过任何号，也不返回本地 429；右侧「全满动作」不生效。';
  } else {
    hint.textContent = '启用后，超额号在选号前被跳过；所有号都满了，再执行右侧「当所有账号都不可用时」的动作。';
  }
}

function syncMrlChainModeHint() {
  const hint = $('mrlDlgChainModeHint');
  if (!hint) return;
  const mode = $('mrlDlgChainMode').value;
  if (mode === 'fallback') {
    hint.textContent = '用 config.json 的 pool.model_fallback 路由表；本页不提供编辑，自定义顺序优先。';
  } else if (mode === 'zero') {
    hint.textContent = '自动按倍率挑：优先 0 倍率（免费）模型，自定义顺序优先。';
  } else if (mode === 'auto') {
    hint.textContent = '自动按倍率挑：优先免费，其次最便宜的付费模型；自定义顺序优先。';
  } else {
    hint.textContent = '不使用备用模型；全满或 6004 无链时直接 429。';
  }
}

function syncMrlChainHint() {
  const hint = $('mrlDlgChainHint');
  if (!hint) return;
  const chainEl = $('mrlDlgChain');
  if (chainEl.value.trim()) {
    hint.textContent = '当前生效：自定义顺序；上面的「备用模型来源」不生效。';
  } else {
    hint.textContent = '逗号或换行分隔；留空就按上面的「备用模型来源」自动匹配。';
  }
}

/* 本地草稿预览：不调后端，字段一改就更新；点「预览」时再用后端结果覆盖，
   这样用户不用先保存也能看到「保存后会怎样」。 */
function mrlRowOf(realm, model) {
  const rows = (mrlView && mrlView.rows) || [];
  return rows.find(r => String(r.realm || '') === String(realm || '') &&
    String(r.model || '').toLowerCase() === String(model || '').toLowerCase()) || null;
}

function mrlDraftPreview() {
  const f = readMrlForm();
  const row = mrlRowOf(f.realm, f.model);
  const routable = row ? Number(row.routable_accounts || 0) : 0;
  const accounts = row && Array.isArray(row.accounts) ? row.accounts : [];
  const tok = Math.max(0, Math.round(Number(f.token_quota_per_account || 0)));
  const inferred = tok <= 0;
  const pctIn = Math.min(100, Math.max(0, Math.round(Number(f.token_quota_pct || 0))));
  let base = inferred
    ? Number((row && row.quota && row.quota.token_per_account) || (f.realm === 'global' ? 100000000 : 200000000))
    : tok;
  const savedPct = Number((row && row.quota && row.quota.token_quota_pct) || 0);
  if (inferred && savedPct > 0) base = Math.round(base * 100 / savedPct);
  const per = pctIn > 0 ? Math.round(base * pctIn / 100) : base;
  const ovs = {};
  mrlAccountOverrides(f.account_overrides).forEach(o => { ovs[o.uid] = Number(o.token_quota || 0); });
  let poolQuota = 0;
  let overCount = 0;
  let excluded = 0;
  const hasOverrides = Object.keys(ovs).length > 0;
  accounts.forEach(a => {
    if (!a || !a.routable) return;
    const q = ovs[a.uid] > 0 ? ovs[a.uid] : per;
    if (ovs[a.uid] > 0) overCount++;
    if (hasOverrides) poolQuota += q;
    if (q > 0 && Number(a.tokens || 0) >= q) excluded++;
  });
  if (!hasOverrides) poolQuota = per * routable;
  if (!poolQuota) poolQuota = per * routable;
  const used = Number((row && row.pool && row.pool.used_tokens) || 0);
  const pct = poolQuota > 0 ? used / poolQuota * 100 : 0;
  const noFallback = f.on_hit === 'hold' || f.chain_mode === 'off';
  const chain = noFallback ? [] : String(f.chain || '').split(/[\n,，]+/).map(s => s.trim()).filter(Boolean);
  let chainSource = chain.length ? 'manual' : 'none';
  let steps = chain.map(m => ({ model: m }));
  if (!noFallback && !chain.length && f.chain_mode === 'fallback') {
    const key = f.realm + ':' + f.model;
    const target = (mrlFallback || {})[key] || (mrlFallback || {})[f.model];
    if (target) { steps = [{ model: target }]; chainSource = 'fallback'; }
  }
  if (!noFallback && !chain.length && (f.chain_mode === 'auto' || f.chain_mode === 'zero') && row &&
      Array.isArray(row.chain) && String(row.chain_source || '').startsWith('auto')) {
    steps = row.chain;
    chainSource = row.chain_source || 'auto';
  }
  let state = 'ok';
  if (routable > 0 && excluded >= routable) state = 'locked';
  else if (excluded > 0) state = 'partial';
  return {
    realm: f.realm, model: f.model, limit: {
      source: f.source, on_hit: f.on_hit, chain_mode: f.chain_mode,
      limit_order: f.limit_order, window_sec: Number(f.window_sec || 0),
      token_quota_per_account: tok, token_quota_pct: pctIn,
      account_overrides: Object.keys(ovs).map(uid => ({ uid: uid, token_quota: ovs[uid] })),
    },
    quota: { token_per_account: per, token_quota_pct: pctIn, inferred: inferred, window_sec: Number(f.window_sec || 0) },
    pool: { quota_tokens: poolQuota, used_tokens: used, pct: pct },
    routable_accounts: routable, limited_accounts: excluded, limit_state: state, limit_order: f.limit_order || 'account_first',
    chain: steps, chain_source: chainSource, degrading: false, _overCount: overCount,
  };
}

function renderMrlDraftPreview() {
  const box = $('mrlPreview');
  if (!box) return;
  renderMrlPreview(mrlDraftPreview());
}

function readMrlForm() {
  return {
    realm: $('mrlDlgRealm').value,
    model: $('mrlDlgModel').value,
    source: $('mrlDlgSource').value,
    on_hit: $('mrlDlgOnHit').value,
    chain_mode: $('mrlDlgChainMode').value,
    limit_order: $('mrlDlgOrder').value,
    account_overrides: $('mrlDlgAccOverrides').value,
    window_sec: $('mrlDlgWindow').value,
    token_quota_per_account: $('mrlDlgTok').value,
    token_quota_pct: $('mrlDlgTokPct').value,
    credit_quota_per_account: $('mrlDlgCreditAcc').value,
    credit_quota_per_pool: $('mrlDlgCreditPool').value,
    note: $('mrlDlgNote').value,
    chain: $('mrlDlgChain').value,
  };
}

async function saveMrlLimit() {
  const body = policyPayload(readMrlForm());
  if (!body.realm) { toast('先选域', 'err'); return; }
  let d;
  try {
    d = await api('model_limits/policy', { method: 'POST', body: JSON.stringify({ op: 'upsert', limit: body }) });
  } catch (e) {
    toast('保存失败：' + e.message, 'err');
    return;
  }
  closeVeil('mrlVeil');
  toast('已保存 ' + (body.model || body.realm + ' 整域') + ' 的限流设置', 'ok');
  if (d && d.view) applyMrlView(d.view); else loadModelLimits(true);
}

/* 恢复默认：把整份策略打回「跟随上游」（后端 op=reset）。
   动的是全部手动覆盖与手动降级链，所以先问一句——问不出来就别动。 */
async function resetMrlPolicy() {
  if (!confirm('恢复默认策略？所有手动限流覆盖与手动降级链都会被清空，回到「跟随上游」。此操作不可撤销。')) return;
  let d;
  try {
    d = await api('model_limits/policy', { method: 'POST', body: JSON.stringify({ op: 'reset' }) });
  } catch (e) {
    toast('恢复默认失败：' + e.message, 'err');
    return;
  }
  toast('已恢复默认策略', 'ok');
  if (d && d.view) applyMrlView(d.view); else loadModelLimits(true);
}

async function deleteMrlLimit() {
  const body = policyPayload(readMrlForm());
  if (!body.realm) { toast('先选域', 'err'); return; }
  if (!confirm('删除 ' + (body.model || body.realm + ' 整域') + ' 这一层的覆盖？删掉后回落到上一层（域 / 全局默认）。')) return;
  let d;
  try {
    d = await api('model_limits/policy', { method: 'POST', body: JSON.stringify({ op: 'delete', realm: body.realm, model: body.model }) });
  } catch (e) {
    toast('删除失败：' + e.message, 'err');
    return;
  }
  closeVeil('mrlVeil');
  toast('已删除覆盖', 'ok');
  if (d && d.view) applyMrlView(d.view); else loadModelLimits(true);
}

function renderMrlPreview(p) {
  const pv = p || {};
  const lim = pv.limit || {};
  const q = pv.quota || {};
  const pool = pv.pool || {};
  const globalObserve = !!((mrlView && mrlView.policy && mrlView.policy.only_observe));
  const observe = globalObserve || lim.source !== 'manual';
  const routable = Number(pv.routable_accounts || 0);
  const overCount = Number(pv._overCount != null ? pv._overCount : (lim.account_overrides || []).length);
  const per = Number(q.token_per_account || 0);
  const poolQuota = Number(pool.quota_tokens || 0);
  const used = Number(pool.used_tokens || 0);
  const pct = Number(pool.pct || 0);
  const held = lim.on_hit === 'hold';
  const pass = lim.on_hit === 'passthrough';
  const chainSteps = !held && Array.isArray(pv.chain) ? pv.chain.filter(Boolean) : [];
  const orderText = pv.limit_order === 'model_first' ? '先换模型（保持账号）' : '先换号（保持模型）';
  let whenFull;
  if (lim.on_hit === 'hold') whenFull = '直接返回 429';
  else if (lim.on_hit === 'passthrough') whenFull = '放行，不处理';
  else whenFull = chainSteps.length ? '换备用模型' : '没有备用模型，直接返回 429';
  const winSec = Number(q.window_sec || lim.window_sec || 0);
  const period = winSec === 86400 ? '24 小时' : mrlWindowLabel(winSec);
  const quotaPct = Math.round(Number(q.token_quota_pct || 0));
  const perText = '<b>' + esc(formatTokenCount(per)) + '</b> token' +
    (q.inferred
      ? (quotaPct > 0 ? '（上游 ' + String(quotaPct) + '%）' : '（按上游推算）')
      : (quotaPct > 0 ? '（×' + String(quotaPct) + '%）' : ''));
  const quotaLine = overCount
    ? '单号按各自配额合计，本模型号池 <b>' + esc(formatTokenCount(poolQuota)) + '</b>；' +
      String(routable) + ' 个可用号；本周期已用 <b>' + esc(formatTokenCount(used)) + '</b>（' + pct.toFixed(1) + '%）。'
    : '单号 <b>' + perText + '</b> × <b>' + String(routable) + '</b> 个可用号 = 本模型号池 <b>' +
      esc(formatTokenCount(poolQuota)) + '</b>；本周期已用 <b>' + esc(formatTokenCount(used)) + '</b>（' + pct.toFixed(1) + '%）。';
  const localLine = observe
    ? '只统计，不跳过账号，也不触发本地 429。'
    : pass
      ? '放行，不跳过账号，也不触发本地 429；请求按原选号逻辑继续，由上游自行判断。'
      : '单号用到 <b>' + perText + '</b> 后自动跳过；全部 <b>' + String(routable) +
        '</b> 个号都不可用时，<b>' + esc(whenFull) + '</b>。';
  const chainLine = held
    ? '<span class="tag mute">不使用（429 不使用备用模型）</span>'
    : chainSteps.length
      ? chainHtml(chainSteps, pv.chain_source)
      : '<span class="tag mute">无（直接 429）</span>';
  const chainModeLabel = held ? '不使用（429）' : mrlChainModeLabel(lim.chain_mode || 'fallback');
  const sixLine = esc(orderText) + '；备用来源：' + esc(chainModeLabel) + '；备用链：' + chainLine +
    (!held && pv.limit_order === 'model_first' && chainSteps.length ? '；链走完回原模型换下一个号' : '');
  $('mrlPreview').innerHTML =
    '<div class="ml-pv-hd">保存后会怎样 ' + mrlAvailabilityTag(pv, observe) +
      (pv.degrading ? ' <span class="tag mute">会降级</span>' : '') + '</div>' +
    '<div class="ml-pv-box">' +
      '<div class="ml-pv-line"><b>额度核算：</b>' + quotaLine + '</div>' +
      '<div class="ml-pv-line"><b>限流模式：</b>' + localLine + '</div>' +
      '<div class="ml-pv-line"><b>切换与兜底：</b>' + sixLine + '</div></div>' +
    '<ul class="ml-pv-list">' +
      '<li><b>适用：</b>' + esc(String(pv.realm || '') + (pv.model ? ' · ' + pv.model : ' · 全部模型')) + '</li>' +
      '<li><b>单号独立配额：</b>' + (overCount ? String(overCount) + ' 个号有单独上限' : '未填') + '</li>' +
      '<li><b>统计周期：</b>' + esc(period) + '</li>' +
      (held ? '<li><b>429 行为：</b>不调用上游，直接返回限流错误，并带预计恢复时间。</li>' : '') +
      '<li><b>上游模型限流时：</b>' + esc(orderText) + '</li>' +
    '</ul>';
}

async function previewMrlLimit() {
  const body = policyPayload(readMrlForm());
  if (!body.realm || !body.model) { toast('预览需要域 + 模型', 'err'); return; }
  const box = $('mrlPreview');
  box.innerHTML = '<div class="hint">推算中…</div>';
  let d;
  try {
    d = await api('model_limits/preview', { method: 'POST', body: JSON.stringify({ realm: body.realm, model: body.model, limit: body }) });
  } catch (e) {
    box.innerHTML = '<div class="hint">预览失败：' + esc(e.message) + '</div>';
    return;
  }
  renderMrlPreview(d.preview || {});
}

/* 导出：Blob + a.download，文件名带时间戳（同一分钟导出两次也不打架）。 */
function mrlStamp() {
  const d = new Date();
  const p = n => String(n).padStart(2, '0');
  return String(d.getFullYear()) + p(d.getMonth() + 1) + p(d.getDate()) + '-' +
    p(d.getHours()) + p(d.getMinutes()) + p(d.getSeconds());
}

function mrlDownload(name, text, type) {
  const blob = new Blob([text], { type: type });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 2000);
}

async function mrlExport(format) {
  let d;
  try {
    d = await api('model_limits/export', { method: 'POST', body: JSON.stringify({ format: format }) });
  } catch (e) {
    toast('导出失败：' + e.message, 'err');
    return;
  }
  const stamp = mrlStamp();
  if (format === 'markdown') {
    mrlDownload('model_limits_' + stamp + '.md', String(d.markdown || ''), 'text/markdown;charset=utf-8');
    toast('已导出 Markdown', 'ok');
    return;
  }
  mrlDownload('model_limits_' + stamp + '.json', JSON.stringify(d.bundle || {}, null, 2), 'application/json');
  toast('已导出 JSON', 'ok');
}

/* ── 事件绑定 ─────────────────────────────────────────────────────── */
$('btnMrlRefresh').addEventListener('click', () => loadModelLimits(false));
$('btnMrlNew').addEventListener('click', () => openMrlDlg(null));
$('btnMrlExportJson').addEventListener('click', () => mrlExport('bundle'));
$('btnMrlExportMd').addEventListener('click', () => mrlExport('markdown'));
$('btnMrlReset').addEventListener('click', resetMrlPolicy);
$('btnMrlCancel').addEventListener('click', () => closeVeil('mrlVeil'));
$('btnMrlSave').addEventListener('click', saveMrlLimit);
$('btnMrlDelete').addEventListener('click', deleteMrlLimit);
$('btnMrlPreview').addEventListener('click', previewMrlLimit);

$('mrlMode').addEventListener('click', async e => {
  const btn = e.target.closest('button[data-mode]');
  if (!btn) return;
  const observe = btn.dataset.mode === 'observe';
  let d;
  try {
    d = await api('model_limits/policy', { method: 'POST', body: JSON.stringify({ op: 'mode', observe: observe }) });
  } catch (err) {
    toast('切换全局模式失败：' + err.message, 'err');
    return;
  }
  toast(observe ? '已切到「仅观察」：本地不拦、不改道' : '已切到「生效」：手动限流开始工作', 'ok');
  if (d && d.view) applyMrlView(d.view); else loadModelLimits(true);
});

/* 填成固定值：把当前比例算成一个 token 数；之后不再跟随上游变化。 */
$('mrlDlgTok90').addEventListener('click', () => {
  const realm = $('mrlDlgRealm').value;
  const model = $('mrlDlgModel').value;
  const row = mrlRowOf(realm, model);
  let base = realm === 'global' ? 100000000 : 200000000;
  let savedPct = 0;
  if (row && row.quota && row.quota.inferred && Number(row.quota.token_per_account) > 0) {
    base = Number(row.quota.token_per_account);
    savedPct = Number(row.quota.token_quota_pct || 0);
    if (savedPct > 0) base = Math.round(base * 100 / savedPct);
  }
  const typed = Math.max(0, Math.round(Number($('mrlDlgTok').value || 0)));
  if (typed > 0) base = typed;
  const pct = Math.round(Number($('mrlDlgTokPct').value || 0));
  if (pct <= 0 || pct > 100) {
    toast('先在右侧填 1-100 的比例', 'err');
    return;
  }
  $('mrlDlgTok').value = String(Math.round(base * pct / 100));
  $('mrlDlgTokPct').value = '0';
  renderMrlDraftPreview();
});

['mrlDlgOnHit', 'mrlDlgChainMode', 'mrlDlgSource'].forEach(id => {
  const el = $(id);
  if (!el) return;
  const refresh = () => {
    syncMrlDlgLinked();
    renderMrlDraftPreview();
  };
  el.addEventListener('change', refresh);
  el.addEventListener('input', refresh);
});
['mrlDlgRealm', 'mrlDlgModel', 'mrlDlgOrder', 'mrlDlgWindow',
  'mrlDlgTok', 'mrlDlgTokPct', 'mrlDlgCreditAcc', 'mrlDlgCreditPool', 'mrlDlgNote',
  'mrlDlgChain', 'mrlDlgAccOverrides'].forEach(id => {
  const el = $(id);
  if (el) {
    el.addEventListener('input', () => {
      if (id === 'mrlDlgChain') syncMrlChainHint();
      renderMrlDraftPreview();
    });
    el.addEventListener('change', renderMrlDraftPreview);
  }
});

$('mrlPreset').addEventListener('change', async e => {
  const id = String(e.target.value || '');
  if (!id) return;
  const opt = e.target.options[e.target.selectedIndex];
  const label = opt ? String(opt.textContent || id) : id;
  let d;
  try {
    d = await api('model_limits/policy', { method: 'POST', body: JSON.stringify({ op: 'preset', id: id }) });
  } catch (err) {
    toast('切换预设失败：' + err.message, 'err');
    return;
  }
  toast('已切到预设「' + label + '」', 'ok');
  if (d && d.view) applyMrlView(d.view); else loadModelLimits(true);
});

$('mrlOrder').addEventListener('change', async e => {
  const order = String(e.target.value || 'account_first');
  let d;
  try {
    d = await api('model_limits/policy', { method: 'POST', body: JSON.stringify({ op: 'order', realm: '', model: '', limit_order: order }) });
  } catch (err) {
    toast('切换模型限流后的顺序失败：' + err.message, 'err');
    return;
  }
  toast(order === 'model_first' ? '默认已改为先换模型' : '默认已改为先换号', 'ok');
  if (d && d.view) applyMrlView(d.view); else loadModelLimits(true);
});

$('mrlRealm').addEventListener('change', e => {
  mrlRealm = String(e.target.value || 'all');
  renderMrlRows();
});

$('mrlQ').addEventListener('input', e => {
  mrlQ = String(e.target.value || '');
  renderMrlRows();
});

$('mrlTight').addEventListener('change', e => {
  mrlTightOnly = !!e.target.checked;
  $('mrlTightLbl').classList.toggle('on', mrlTightOnly);
  renderMrlRows();
});

$('mrlManual').addEventListener('change', e => {
  mrlManualOnly = !!e.target.checked;
  $('mrlManualLbl').classList.toggle('on', mrlManualOnly);
  renderMrlRows();
});

/* 表格里的点击：先认按钮（设限 / 展开全部），再认整行（展开明细）。 */
$('mrlBody').addEventListener('click', e => {
  const act = e.target.closest('button[data-act]');
  if (act) {
    const tr = act.closest('tr[data-key]');
    if (!tr) return;
    const row = mrlRows.find(r => mrlKey(r) === tr.dataset.key);
    if (row) openMrlDlg(row);
    return;
  }
  const accBtn = e.target.closest('button[data-acc]');
  if (accBtn) {
    const det = accBtn.closest('tr.ml-det');
    if (!det) return;
    const key = det.dataset.det;
    if (accBtn.dataset.acc === 'more') mrlShowAll.add(key); else mrlShowAll.delete(key);
    renderMrlRows();
    return;
  }
  const tr = e.target.closest('tr[data-key]');
  if (!tr) return;
  const key = tr.dataset.key;
  if (mrlExpanded.has(key)) { mrlExpanded.delete(key); mrlShowAll.delete(key); } else { mrlExpanded.add(key); }
  renderMrlRows();
});
// <<< modellimits-app

/* ── 主动额度扫描 ─────────────────────────────────────────────────── */
// 视图只读快照 + 一个手动触发按钮。扫描本身在后台跑，前端轮询即可看进度：
// 手动触发回 202 后立刻返回，running=true 期间每 3 秒刷一次，结束就停。
let qsTimer = null;
let qsRows = [];

// 状态取自后端 last_result（Result* 常量），不是前端猜的：
// 注意 last_kind 是上游原始 code/原因摘要，成功时是空串——读它会恒显「未知」（issue #342）。
//   ok=可用 / quota=额度满 / busy=上游繁忙(不算满) / transient=网络抖动 / denied=凭据失效
const QS_KINDS = {
  ok: ['<span class="tag ok">可用</span>', ''],
  quota: ['<span class="tag bad">额度满</span>', '等重置窗口'],
  busy: ['<span class="tag">上游繁忙</span>', '不算额度满'],
  transient: ['<span class="tag">抖动</span>', '下次重试'],
  denied: ['<span class="tag bad">凭据失效</span>', '该号需重新登录'],
};

function qsState(row) {
  if (!row.last_try) return ['<span class="tag">未扫过</span>', ''];
  return QS_KINDS[row.last_result] || ['<span class="tag">未知</span>', ''];
}

function renderQuotaScan(d) {
  qsRows = d.rows || [];
  const en = !!d.enabled;
  const note = $('qsNote');
  if (note) {
    if (!en) note.textContent = '未启用（配置 pool.quota_scan_enabled）';
    else if (d.running) note.textContent = '扫描中…';
    else if (d.last_run) note.textContent = '上次手动扫描：' + ago(d.last_run) + '，发出 ' + (d.last_sent || 0) + ' 条';
    else note.textContent = '周期 ' + (d.interval || 0) + ' 分钟 / 每轮 ' + (d.batch || 0) + ' 条';
  }
  const btn = $('btnQuotaScan');
  if (btn) {
    btn.disabled = !en || !!d.running;
    btn.textContent = d.running ? '扫描中…' : '立即扫描一次';
  }
  const st = $('qsStats');
  if (st) {
    const total = qsRows.length;
    const ok = qsRows.filter(r => r.last_result === 'ok').length;
    const blocked = qsRows.filter(r => r.last_result === 'quota').length;
    st.innerHTML =
      '<div class="st"><span class="k">配额线</span><b>' + total + '</b></div>' +
      '<div class="st"><span class="k">可用</span><b>' + ok + '</b></div>' +
      '<div class="st"><span class="k">已满</span><b>' + blocked + '</b></div>';
  }
  const q = (($('qsQ') || {}).value || '').trim().toLowerCase();
  const rows = !q ? qsRows : qsRows.filter(r =>
    String(r.uid || '').toLowerCase().includes(q) || String(r.model || '').toLowerCase().includes(q));
  const tb = $('qsBody');
  if (!tb) return;
  if (!rows.length) {
    tb.innerHTML = '<tr><td colspan="9" class="hint">' +
      (en ? '还没有扫描记录——点右上角「立即扫描一次」，或等下一个周期。' : '功能未启用。') + '</td></tr>';
    return;
  }
  tb.innerHTML = rows.map(r => {
    const [tag, why] = qsState(r);
    return '<tr>' +
      '<td>' + remarkName(r.uid, '<code>' + esc(String(r.uid || '').slice(0, 12)) + '</code>') + '</td>' +
      '<td>' + esc(r.model || '') + '</td>' +
      '<td>' + esc(r.realm || '—') + '</td>' +
      '<td>' + tag + '</td>' +
      '<td>' + ago(r.last_try) + '</td>' +
      '<td>' + ago(r.last_ok) + '</td>' +
      '<td>' + (r.next_due ? ago(r.next_due).replace('前', '后') : '—') + '</td>' +
      '<td>' + (r.fails || 0) + '</td>' +
      '<td class="hint">' + esc(why || r.last_result || '') + '</td>' +
    '</tr>';
  }).join('');
}

async function loadQuotaScan() {
  try {
    const d = await api('quotascan');
    renderQuotaScan(d);
    // 只在扫描中才继续轮询：扫描一次要几十秒，无限轮询只是白耗请求。
    if (d.running) {
      clearTimeout(qsTimer);
      qsTimer = setTimeout(loadQuotaScan, 3000);
    }
  } catch (e) {
    const note = $('qsNote');
    if (note) note.textContent = '读取失败：' + (e.message || e);
  }
}

async function runQuotaScan() {
  const btn = $('btnQuotaScan');
  if (btn) { btn.disabled = true; btn.textContent = '启动中…'; }
  try {
    await api('quotascan/run', { method: 'POST' });
    await loadQuotaScan();
  } catch (e) {
    // 409 = 已在跑（多标签/双击），刷新一次让按钮回到正确状态即可，不当错误报。
    if (e.status === 409) { await loadQuotaScan(); return; }
    const note = $('qsNote');
    if (note) note.textContent = '触发失败：' + (e.message || e);
    if (btn) { btn.disabled = false; btn.textContent = '立即扫描一次'; }
  }
}

/* 一键解除 11140 风控连坐暂停（域级）。后端幂等：本来没暂停就回空 map。 */
async function releaseRestriction() {
  const btn = $('btnRestrictRelease'), note = $('restrictNote');
  if (btn) btn.disabled = true;
  try {
    const r = await api('restriction/release', { method: 'POST' });
    const rel = r.released || {};
    const names = { cn: '国内版', global: '国际版' };
    const realms = Object.keys(rel);
    if (note) note.textContent = realms.length
      ? '已解除：' + realms.map(k => (names[k] || k) + '（原剩余 ' + rel[k] + '）').join('、')
      : '当前没有域处于暂停';
  } catch (e) {
    if (note) note.textContent = '解除失败：' + (e.message || e);
  } finally {
    if (btn) btn.disabled = false;
  }
}

/* 事件绑定放在本块末尾：前端测试会按函数边界切片跑 node 校验，
   绑定写在别人切片里会引用到尚未定义的函数（实测 packages 用例 ReferenceError）。 */
if ($('btnRestrictRelease')) $('btnRestrictRelease').onclick = releaseRestriction;
if ($('btnQuotaScan')) $('btnQuotaScan').onclick = runQuotaScan;
if ($('qsQ')) $('qsQ').oninput = () => renderQuotaScan({ rows: qsRows, enabled: true });

/* ── 客户端接入 ───────────────────────────────────────────────────── */
/* 只向服务端要「路径 + 片段」，不写盘：面板可能在容器里，碰不到客户端机器。
   密钥由服务端从当前生效配置里取，这里不落 localStorage、不进 URL。 */
let acClients = [];

async function loadAgentConfig() {
  const note = $('acNote');
  try {
    if (!acClients.length) {
      const d = await api('agent_config');
      acClients = d.clients || [];
      const sel = $('acClient');
      if (sel && !sel.options.length) {
        sel.innerHTML = acClients.map(c =>
          '<option value="' + esc(c.id) + '">' + esc(c.label) + '（' + esc(c.protocol) + '）</option>'
        ).join('');
      }
    }
    await genAgentConfig();
  } catch (e) {
    if (note) note.textContent = '读取失败：' + (e.message || e);
  }
}

async function genAgentConfig() {
  const note = $('acNote');
  const sel = $('acClient');
  const client = sel ? sel.value : '';
  if (!client) return;
  let q = 'client=' + encodeURIComponent(client);
  const base = $('acBase') ? $('acBase').value.trim() : '';
  const model = $('acModel') ? $('acModel').value.trim() : '';
  if (base) q += '&base_url=' + encodeURIComponent(base);
  if (model) q += '&model=' + encodeURIComponent(model);
  if (note) note.textContent = '生成中…';
  try {
    const d = await api('agent_config?' + q);
    renderAgentConfig(d.result);
    if (note) note.textContent = '';
  } catch (e) {
    if (note) note.textContent = '生成失败：' + (e.message || e);
  }
}

function renderAgentConfig(res) {
  const out = $('acOut');
  if (!out) return;
  if (!res) { out.innerHTML = ''; return; }
  const files = (res.files || []).map((f, i) =>
    '<div class="box"><header><h3>' + esc(f.path) + '</h3>' +
    '<span class="note">' + esc(f.format) + ' · ' + esc(f.mode === 'merge' ? '并入现有文件' : f.mode) + '</span>' +
    '<span class="grow"></span>' +
    '<button type="button" class="xs" data-ac-copy="' + i + '">复制</button></header>' +
    '<div class="pad"><pre class="ac-pre" id="acPre' + i + '">' + esc(f.content) + '</pre></div></div>'
  ).join('');
  const notes = (res.notes || []).map(n => '<li>' + esc(n) + '</li>').join('');
  out.innerHTML =
    '<div class="box"><header><h3>连接信息</h3><span class="grow"></span>' +
    '<span class="note">' + esc(res.label || res.client) + '</span></header>' +
    '<div class="pad">' +
    '<div class="grid2">' +
    '<label class="fld"><span class="lb">根地址（不带 /v1）</span>' +
    '<input readonly value="' + esc(res.root_url) + '"></label>' +
    '<label class="fld"><span class="lb">OpenAI 兼容地址</span>' +
    '<input readonly value="' + esc(res.base_url) + '"></label>' +
    '</div>' +
    (res.key_included ? '' : '<div class="hint">网关未启用鉴权，片段里的密钥是占位符，可原样保留。</div>') +
    (notes ? '<ul class="hint">' + notes + '</ul>' : '') +
    '</div></div>' + files;
  out.querySelectorAll('[data-ac-copy]').forEach(btn => {
    btn.onclick = () => copyAgentFile(btn.dataset.acCopy);
  });
}

async function copyAgentFile(i) {
  const pre = $('acPre' + i);
  if (!pre) return;
  try {
    await navigator.clipboard.writeText(pre.textContent);
    toast('已复制');
  } catch (e) {
    // 本仓 toast 的 CSS 类叫 err（没有 .bad）。
    toast('复制失败：' + (e.message || e), 'err');
  }
}

if ($('btnAcGen')) $('btnAcGen').onclick = () => genAgentConfig();
if ($('acClient')) $('acClient').onchange = () => genAgentConfig();

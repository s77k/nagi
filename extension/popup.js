import { ext, call } from './modules/ext.mjs';
import { SITES, LABELS, matchesDomain, siteOf } from './modules/sites.mjs';
import { netscapeText } from './modules/cookie_format.mjs';
import { getAllCookies, cookiesForUrl } from './modules/get_all_cookies.mjs';
import { grabStream } from './modules/grab_stream.mjs';
import saveToFile from './modules/save_to_file.mjs';

const PORTS = Array.from({ length: 10 }, (_, i) => 8765 + i);

// 页面分三类，按钮的承诺跟着变（长得能点就是承诺）：
//   grab=抄播放器数据，抄不到再收网络嗅探到的媒体地址；
//   live=把地址递给 nagi 解析并入队（直播要走 nagi 的登录态、主播名与躲
//        PCDN 那一套，扩展只递地址，不抢它的活）；
//   open=在 nagi 取材页打开（图文与其它站点，那边有图片勾选那条路）。
const KIND_LABEL = { grab: '发给 nagi 下载', live: '交给 nagi 录制', open: '在 nagi 中打开' };
const KIND_NOTE = {
  grab: '视频 · 从播放器或页面请求取流',
  live: '直播 · nagi 解析后入队录制',
  open: '带链接去 nagi 取材页',
};

function pageKind(url, site) {
  if (!url || !site) return null;
  let host = '';
  let path = '';
  try {
    const u = new URL(url);
    host = u.hostname.toLowerCase();
    path = u.pathname;
  } catch {
    return null;
  }
  const cleanPath = path.replace(/\/+$/, '').toLowerCase();
  if (site === 'youtube') return 'grab';
  if (site === 'bilibili') {
    if (host === 'live.bilibili.com') return 'live';
    if (host === 't.bilibili.com' || /^\/(?:opus|read|dynamic)(?:\/|$)/.test(cleanPath)) return 'open';
    return 'grab';
  }
  // 抖音的抽取器被挑战页挡死（yt-dlp "Fresh cookies"），但播放器拉流的 CDN
  // 直链会被后台嗅探抓到 —— 走 grab，嗅探兜底把直链交给 nagi 直下。
  if (site === 'douyin') return 'grab';
  if (site === 'twitch') {
    if (host === 'clips.twitch.tv') return 'open';
    const segs = cleanPath.split('/').filter(Boolean);
    const reserved = new Set([
      'videos', 'directory', 'settings', 'downloads', 'jobs', 'turbo', 'p',
      'search', 'following', 'inventory', 'wallet', 'subscriptions', 'drops', 'store', 'about',
    ]);
    return segs.length === 1 && !reserved.has(segs[0]) ? 'live' : 'open';
  }
  if (site === 'twitter') {
    return /\/i\/broadcasts\//i.test(url) || /\/live$/.test(cleanPath) ? 'live' : 'open';
  }
  if (site === 'tiktok') {
    return /^\/@[^/]+\/live$/.test(cleanPath) ? 'live' : 'open';
  }
  if (site === 'niconico') {
    return /^\/watch\/lv\d+/.test(cleanPath) ? 'live' : 'open';
  }
  return 'open';
}

const $ = (id) => document.getElementById(id);
const ui = {
  conn: $('conn'),
  banner: $('banner'),
  host: $('host'),
  siteCount: $('siteCount'),
  sites: $('sites'),
  streamNote: $('streamNote'),
  status: $('status'),
};

let appBase = '';
let tabUrl = '';
let tabId = 0;
let busy = false;

/* ---------- 连接 ---------- */

function setConn(kind, text) {
  ui.conn.className = 'conn ' + kind;
  ui.conn.lastElementChild.textContent = text;
}

async function pingPort(port) {
  const ctl = new AbortController();
  // 450ms 太紧了：nagi 冷启动要拉 WebView2、起 yt-dlp 环境自检，刚双击那几秒
  // 端口已在 listen 但首个响应可能要 1 秒开外 —— 那样会被误判成「未启动」，
  // 用户明明开着却看到横幅。放宽到 1200ms，判不出的代价（多等一会）远小于
  // 误报的代价（人以为程序没开，去双击第二次）。
  const timer = setTimeout(() => ctl.abort(), 1200);
  try {
    const res = await fetch(`http://127.0.0.1:${port}/api/ping`, {
      signal: ctl.signal,
      cache: 'no-store',
    });
    if (!res.ok) return null;
    const data = await res.json();
    return data && data.app === 'nagi' ? port : null;
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

let discovering = false;

// 扫一遍所有候选端口。first=true 时是首次探测：没扫到就隔 700ms 再扫一次 ——
// 用户常常是「先打开弹窗、再双击 nagi」，第一次扫的时候服务还没起来。
async function scanPorts() {
  const hits = await Promise.all(PORTS.map(pingPort));
  return hits.find(Boolean) || null;
}

async function discover() {
  if (discovering) return; // 连点/重试不会并行扫端口
  discovering = true;
  try {
    setConn('checking', '检测中');
    let port = await scanPorts();
    if (!port) {
      await new Promise((r) => setTimeout(r, 700));
      port = await scanPorts();
    }
    appBase = port ? `http://127.0.0.1:${port}` : '';
    ui.banner.hidden = Boolean(port);
    ui.conn.title = port ? '点击打开 nagi' : '';
    setConn(port ? 'ok' : 'fail', port ? `已连接 :${port}` : '未启动');
    syncButtons();
  } finally {
    discovering = false;
  }
}

function setStatus(text, kind = '') {
  ui.status.textContent = text;
  ui.status.className = 'status' + (kind ? ' ' + kind : '');
}

function syncButtons() {
  document.querySelectorAll('[data-app]').forEach((b) => {
    b.disabled = busy || !appBase;
  });
  document.querySelectorAll('[data-local]').forEach((b) => {
    b.disabled = busy || !tabUrl;
  });
  // 「导出全部」不吃当前标签页（它读整个 cookie 罐），所以不能跟着 data-local
  // 一起灰掉 —— 挂在新标签页 / chrome:// 上时它本来是能用的。
  document.querySelectorAll('[data-any]').forEach((b) => {
    b.disabled = busy;
  });
}

// fetch 失败的统一处置：重置连接态、亮横幅、给人话。所有对 nagi 的请求都走
// 这条路，别再各写一份。
function connectionLost(err, timeoutMs) {
  appBase = '';
  ui.conn.title = '';
  setConn('fail', '未启动');
  ui.banner.hidden = false;
  // 超时（AbortError）和断连是两件事，处置也完全不同：断连要重开程序，
  // 超时只要再等等（nagi 可能正卡在解析/下载里没回话）。以前一律说
  // 「可能刚被关掉」，人明明开着却被告知要重开，会去双击第二个实例。
  // 认 name 而不是 instanceof：老一点的浏览器里 AbortError 未必是标准的
  // DOMException 实例，判 instanceof 会漏；而name 是两份实现都给出的。
  // TimeoutError 是少数浏览器对同一个 abort 的另一种叫法，一并认下。
  const name = err && err.name;
  if (name === 'AbortError' || name === 'TimeoutError') {
    return new Error(`nagi ${Math.round((timeoutMs || 30000) / 1000)} 秒没回话，它可能正忙，稍后再试`);
  }
  return new Error('连不上nagi，可能刚被关掉；重开后再试');
}

// 统一的 JSON POST：超时（nagi 挂住时不许把 busy 永久占死）、连不上重置、
// 服务端 detail/error 两种错误形状的归一。cookie 导入是 text/plain，另走 sendText。
async function postnagi(path, body, opts = {}) {
  const { timeoutMs = 30000, text = false } = opts;
  if (!appBase) throw new Error('还没连上nagi');
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), timeoutMs);
  let res;
  try {
    res = await fetch(`${appBase}${path}`, {
      method: 'POST',
      headers: text
        ? { 'Content-Type': 'text/plain;charset=UTF-8', 'X-nagi': '1' }
        : { 'Content-Type': 'application/json', 'X-nagi': '1' },
      body: text ? body : JSON.stringify(body),
      signal: ctl.signal,
    });
  } catch (err) {
    throw connectionLost(err, timeoutMs);
  } finally {
    clearTimeout(timer);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.detail || data.error || `nagi 没收（${res.status}）`);
  return data;
}

// cookie 导入走 text/plain，回包只要 sites 那一份。
async function sendText(text) {
  const data = await postnagi('/api/cookies/import', text, { text: true });
  return data.sites || {};
}

async function run(btn, task) {
  if (busy) return;
  busy = true;
  btn.classList.add('working');
  syncButtons();
  try {
    await task();
  } catch (err) {
    setStatus(err.message, 'bad');
  } finally {
    busy = false;
    btn.classList.remove('working');
    syncButtons();
  }
}

/* ---------- 站点识别 ---------- */

function cookiesOf(all, site) {
  return all.filter((c) => matchesDomain(c.domain, site.domains));
}

function summary(sites) {
  const parts = Object.entries(sites).map(
    ([key, n]) => `${LABELS[key] || key} ${n} 条`,
  );
  return parts.length ? parts.join('、') : '没有匹配的站点';
}

function renderSites(all) {
  ui.sites.innerHTML = '';
  SITES.forEach((site) => {
    const n = cookiesOf(all, site).length;
    const chip = document.createElement('span');
    chip.className = 'site' + (n ? ' on' : '');
    const dot = document.createElement('i');
    const name = document.createElement('b');
    name.textContent = site.label;
    const count = document.createElement('span');
    count.textContent = n ? `${n} 条` : '无';
    chip.append(dot, name, count);
    ui.sites.append(chip);
  });
}

/* ---------- 启动 ---------- */

// 当前标签页是会过期的：弹窗开着的时候用户可能已经切了页。动作发生的那一刻
// 再查一次，别拿开弹窗那瞬间的旧答案。
async function refreshTab() {
  try {
    const [tab] = await call(ext.tabs, 'query', { active: true, currentWindow: true });
    tabId = tab?.id ?? null;
    tabUrl = tab?.url && /^https?:/i.test(tab.url) ? tab.url : '';
  } catch { /* 查不到就沿用打开时的值 */ }
}

async function init() {
  try {
    const ver = ext.runtime && typeof ext.runtime.getManifest === 'function'
      ? (ext.runtime.getManifest().version || '') : '';
    const verEl = $('ver');
    if (verEl && ver) verEl.textContent = 'v' + ver;
  } catch { /* 版本号只是附注，读不到不影响主流程 */ }
  try {
    await refreshTab();
    const site = siteOf(tabUrl);
    const kind = pageKind(tabUrl, site);
    ui.streamNote.textContent = KIND_NOTE[kind] || '在 nagi 取材页打开这个链接';
    const grab = $('grabStream');
    grab.hidden = !kind;
    if (kind) grab.textContent = KIND_LABEL[kind];
    try {
      ui.host.textContent = tabUrl ? new URL(tabUrl).hostname : '当前标签页不可用';
      ui.host.title = tabUrl;
    } catch {
      ui.host.textContent = '当前标签页不可用';
    }
    syncButtons();

    const all = await getAllCookies();
    renderSites(all);

    if (!tabUrl) {
      ui.siteCount.textContent = '无';
      setStatus('这个页面没有可读取的 cookie，换到要登录的网站页面再打开');
      await discover();
      return;
    }

    const mine = await cookiesForUrl(tabUrl);
    ui.siteCount.textContent = `${mine.length} 条 cookie`;
    if (!mine.length) setStatus('当前页面还没有 cookie；先在该网站登录');
  } catch (err) {
    setStatus('初始化失败：' + err.message, 'bad');
  }
  await discover();
}

/* ---------- 动作 ---------- */

$('sendSite').addEventListener('click', (e) =>
  run(e.currentTarget, async () => {
    await refreshTab();
    if (!tabUrl) throw new Error('这个页面没有可读取的 cookie');
    const list = await cookiesForUrl(tabUrl);
    if (!list.length) throw new Error('当前页面没有 cookie');
    const sites = await sendText(netscapeText(list));
    setStatus('已发送：' + summary(sites), 'ok');
  }),
);

$('sendAll').addEventListener('click', (e) =>
  run(e.currentTarget, async () => {
    const all = await getAllCookies();
    const wanted = all.filter((c) => SITES.some((s) => matchesDomain(c.domain, s.domains)));
    if (!wanted.length) throw new Error('没有识别到已支持站点的 cookie');
    const sites = await sendText(netscapeText(wanted));
    setStatus('已发送：' + summary(sites), 'ok');
  }),
);

$('exportSite').addEventListener('click', (e) =>
  run(e.currentTarget, async () => {
    await refreshTab();
    if (!tabUrl) throw new Error('这个页面没有可导出的 cookie');
    const list = await cookiesForUrl(tabUrl);
    if (!list.length) throw new Error('当前页面没有 cookie');
    const name = new URL(tabUrl).hostname.replace(/[^\w.-]/g, '_');
    await saveToFile(netscapeText(list), `${name}_cookies.txt`);
    setStatus('已导出到浏览器下载目录', 'ok');
  }),
);

$('copySite').addEventListener('click', (e) =>
  run(e.currentTarget, async () => {
    await refreshTab();
    if (!tabUrl) throw new Error('这个页面没有可复制的 cookie');
    const list = await cookiesForUrl(tabUrl);
    if (!list.length) throw new Error('当前页面没有 cookie');
    await navigator.clipboard.writeText(netscapeText(list));
    setStatus('已复制 cookies 文本', 'ok');
  }),
);

$('exportAll').addEventListener('click', (e) =>
  run(e.currentTarget, async () => {
    const all = await getAllCookies();
    const wanted = all.filter((c) => SITES.some((s) => matchesDomain(c.domain, s.domains)));
    if (!wanted.length) throw new Error('没有识别到已支持站点的 cookie');
    await saveToFile(netscapeText(wanted), 'cookies.txt');
    setStatus('已导出到浏览器下载目录', 'ok');
  }),
);

/* ---------- 取流：三类页面三条路 ---------- */

// 无论成败都发给 nagi：失败时服务端要留一条「页面当时到底给了什么」，
// 不然「点了按钮但没下来」永远只能靠猜（server/handoff.go 同一条注释）。
async function postHandoff(body) {
  return postnagi('/api/handoff', body);
}

// 直播递地址就好：nagi 解析后自己入队（默认最高档，直播本来不套兼容档）。
async function sendLiveTonagi(url) {
  // 与后端 probeBudget 对齐（非图文站 240 秒）：直播解析可能远超 60 秒，
  // 提前 abort 只会谎报「没回话」，后端那一轮还在白跑。
  const d1 = await postnagi('/api/parse', { url }, { timeoutMs: 250000 });
  if (d1.ok === false) throw new Error(d1.error || 'nagi 没解析出这条链接');
  const p = d1.preview || {};
  const body = {
    url: p.source_url || url, preset: 'best', playlist: false, from_start: false,
    preview: {
      title: p.title, creator: p.creator, platform: p.platform, duration: p.duration,
      duration_sec: p.duration_sec, published: p.published, source_url: p.source_url,
      id: p.id, window: p.window, thumbnail: p.thumbnail,
      webpage_url: p.webpage_url || url,
      is_live: !!p.is_live, live_status: p.live_status || '', live_cap: p.live_cap || '',
      pot_skip: !!p.pot_skip, split_tracks: !!p.split_tracks, manifest: p.manifest || '',
    },
  };
  await postnagi('/api/tasks', body, { timeoutMs: 60000 });
  setStatus(`已交给 nagi 录制：${p.title || ''}`, 'ok');
}

// 嗅探结果按承诺排序：m3u8 清单 > 画面+声音对。没有可用的回 null。
//
// ⚠ 别把这里和 grab_stream.mjs 里 pickStream 的 performance 兜底合并 ——
// 看着像同一套「按 clen 取最大的 video/audio」，但它们跑在两个世界：
// pickStream 是被序列化后**注入页面主世界**执行的，必须自包含、不能 import，
// 而且只认 googlevideo.com；这里在 popup 里跑，处理的是后台嗅探到的任意域名。
// 硬抽成一个函数反而要往注入脚本里塞跨环境分支，得不偿失。
function bestSniff(hits) {
  const m3u8 = hits.find((h) => /\.m3u8/i.test(h.url));
  if (m3u8) return { hls: m3u8.url };
  const byMime = hits.map((h) => {
    // 必须先 new URL 再取 searchParams：URLSearchParams 吃整条 URL 时会把
    // 「协议://主机/路径?首个参数」并进第一个键，mime/clen 恰在首位就永远取不到。
    try {
      const q = new URL(h.url).searchParams;
      return { url: h.url, mime: q.get('mime') || '', clen: Number(q.get('clen')) || 0 };
    } catch {
      return null;
    }
  }).filter(Boolean);
  const v = byMime.filter((x) => /^video\//.test(x.mime)).sort((a, b) => b.clen - a.clen)[0];
  const a = byMime.filter((x) => /^audio\//.test(x.mime)).sort((a, b) => b.clen - a.clen)[0];
  if (v) return { progressive: [{ itag: 0, height: 0, bitrate: v.clen, mime: v.mime, url: v.url, audioUrl: a ? a.url : null }] };
  return null;
}

$('grabStream').addEventListener('click', (e) =>
  run(e.currentTarget, async () => {
    await refreshTab();
    if (!tabId || !tabUrl) throw new Error('拿不到当前标签页');
    const kind = pageKind(tabUrl, siteOf(tabUrl));
    if (kind === 'live') return sendLiveTonagi(tabUrl);
    if (kind === 'open') {
      if (!appBase) throw new Error('还没连上本机 nagi，先打开 nagi.exe 再试');
      await call(ext.tabs, 'create', { url: `${appBase}/?url=${encodeURIComponent(tabUrl)}` });
      return setStatus('已在 nagi 打开这个链接，取材页里接着选', 'ok');
    }
    const site = siteOf(tabUrl);
    const got = await grabStream(tabId, tabUrl).catch((err) => ({ _err: err.message }));
    if (got && got._err) {
      // 注入失败是浏览器版本问题，本地原话比服务端通用提示准；上报照发落日志。
      await postHandoff({ site, pageUrl: tabUrl, title: '', status: 'INJECT_FAIL', reason: got._err }).catch(() => {});
      throw new Error(got._err);
    }
    const body = got || { site, pageUrl: tabUrl, title: '', status: 'NO_PLAYER_DATA' };
    if (!body.hls && !body.dash && !(body.progressive || []).length) {
      const hits = await call(ext.runtime, 'sendMessage', { type: 'media-hits', tabId })
        .then((r) => (r && r.hits) || []).catch(() => []);
      const pick = bestSniff(hits);
      if (pick) Object.assign(body, pick);
    }
    const data = await postHandoff(body);
    // 任务 JSON 的标题在 meta 里（顶层没有 title）；页面没给标题时服务端
    // 生成的「站点 取流 [id]」落在 meta.out_name，两处都取不到才回落 body.title。
    const meta = (data.task && data.task.meta) || {};
    setStatus(`已交给 nagi：${meta.title || meta.out_name || body.title || ''}`, 'ok');
  })
);

// 已连接时点连接状态直接打开 nagi 页面，省一次切窗口/找书签。
$('conn').addEventListener('click', async () => {
  if (!appBase) return;
  await call(ext.tabs, 'create', { url: `${appBase}/` }).catch(() => {});
});

$('retry').addEventListener('click', async (e) => {
  const btn = e.currentTarget;
  if (discovering) return;
  btn.disabled = true;
  try {
    await discover();
  } finally {
    btn.disabled = false;
  }
});

init();

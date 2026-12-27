// 媒体请求嗅探（思路参考 cat-catch，只监听不拦截）。
//
// 为什么要有这一层：直播的 m3u8/flv、YouTube 的 videoplayback 都是播放器发请求
// 那一刻才出现的地址，抄页面变量不一定抄得到；而只要网络里走一遍，这里一定看
// 得到。按标签页缓存最近 24 条，弹窗点「发给 nagi 下载」时来取。
// MV3 的 service worker 会被系统休眠，内存缓存随之蒸发——所以缓存镜像进
// storage.session（SW 重启不丢、关浏览器自动清、不落盘）。休眠期间错过的请求
// 仍由页面自己的 performance 兜底（grab_stream.mjs），两条路互补。
const MEDIA = /\.(m3u8|mpd|flv|m4s|mp4|ts)(\?|$)/i;
// douyinvod 是抖音的拉流域名：直链不带 .mp4 后缀、靠 mime 参数标类型，
// 不进 HINT 就永远抓不到（2026-10-31 用户实测 yt-dlp 抽取器被挑战页挡死）。
const HINT = /videoplayback|bilivideo|googlevideo|ttvnw\.net|douyinvod/i;
const hits = new Map(); // tabId → [{url, ts}]，新的在前

// SW 被唤醒的那一刻先restore，再对外服务——弹窗的取数请求会等这个 promise。
// ⚠ 还原时一定要把 key 转回数字：Object.fromEntries 存进 storage 时，Map 的
// 数字 tabId 会被 JSON 序列化成字符串键（"37"）。而下面 hits.get(msg.tabId)
// 用的是数字 37 —— 不转回来的话，SW 一旦被系统休眠再唤醒，内存缓存从字符串
// 键里恢复，之后**所有查询都永久查不到**（"37" !== 37），嗅探等于静默失效，
// 而且旧键永不删除、storage 会一直膨胀。
const restored = chrome.storage.session
  .get('sniff')
  .then((d) => {
    for (const [k, v] of Object.entries(d.sniff || {})) {
      const tabId = Number(k);
      if (Number.isInteger(tabId) && tabId >= 0) hits.set(tabId, v);
    }
  })
  .catch(() => {});

let saveTimer = 0;
function scheduleSave() {
  clearTimeout(saveTimer);
  saveTimer = setTimeout(() => {
    chrome.storage.session.set({ sniff: Object.fromEntries(hits) }).catch(() => {});
  }, 800);
}

chrome.webRequest.onBeforeRequest.addListener(({ tabId, url }) => {
  if (tabId < 0 || tabId === undefined) return;
  if (!MEDIA.test(url) && !HINT.test(url)) return;
  const ts = Date.now();
  // 与查询、关闭事件共用恢复顺序，防止旧快照覆盖新请求。
  restored.then(() => {
    const list = (hits.get(tabId) || []).filter((h) => h.url !== url);
    list.unshift({ url, ts });
    hits.set(tabId, list.slice(0, 24));
    scheduleSave();
  });
}, { urls: ['<all_urls>'] });

chrome.tabs.onRemoved.addListener((tabId) => {
  restored.then(() => {
    if (hits.delete(tabId)) scheduleSave();
  });
});

chrome.runtime.onMessage.addListener((msg, _sender, reply) => {
  if (msg && msg.type === 'media-hits') {
    restored.then(() => reply({ hits: hits.get(msg.tabId) || [] }));
    return true; // 异步 reply：等 restore 完成
  }
  return false;
});

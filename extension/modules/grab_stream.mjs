/**
 * 从页面自己的播放器数据里取"已经授权好的流地址"。
 *
 * 为什么要这一条：YouTube 的机器人校验认的是浏览器会话本身 —— Google 按请求下发
 * 的 botguard 挑战，加上那个 Profile 的 cookie 历史。同一个 URL、同一台机器、同一
 * 个代理入口下，真 Chrome 能播，而最新版 yt-dlp + Chrome 的 TLS 指纹 + PO token +
 * tv 客户端五档组合全部被拒。让浏览器把它已经拿到的流地址交给本机，nagi 只负责
 * 下载，是剩下的诚实路径。
 *
 * MAIN world 注入是 Chromium 102+ 的能力；更老的浏览器会明确报错，不会静默失败。
 */
import { ext, call } from './ext.mjs';
import { siteOf } from './sites.mjs';

// 只有这两个站点的播放器数据抄得到（别家播放器挂 window 上的变量各不相同）。
// ⚠ 这是「能抄播放器」的集合，**不等于** sites.mjs 里「支持下载」的 8 个站点 ——
// 后者靠 cookie + yt-dlp，前者靠页面变量，两回事，别合并成一个表。
// 以前这里还带一个 label 字段，但本模块从不用它（显示名一直由 sites.mjs 的
// LABELS 提供），留着就是两份会各自漂移的真相。
const SUPPORTED = ['youtube', 'bilibili'];

const supported = new Set(SUPPORTED);

/**
 * 在页面主世界里执行。这个函数会被序列化后送进目标页面，所以必须自包含 ——
 * 闭包里的任何 import 到了那边都不存在。
 */
function pickStream() {
  const host = location.hostname.toLowerCase().replace(/^www\./, '');
  const out = {
    site: null,
    pageUrl: location.href,
    title: (document.title || '').trim(),
    live: false,
    hls: null,
    dash: null,
    progressive: [],
    expires: null,
    status: null,
    reason: null,
  };

  if (host.endsWith('youtube.com') || host === 'youtu.be') {
    out.site = 'youtube';
    let pr = window.ytInitialPlayerResponse;
    if (!pr) {
      try {
        const raw = window.ytplayer?.config?.args?.player_response;
        if (raw) pr = JSON.parse(raw);
      } catch {
        pr = null;
      }
    }
    if (!pr) return out;
    const sd = pr.streamingData || {};
    // 页面缩略图一起带走：handoff 任务没有解析环节，nagi 的封面缓存（thumbs）
    // 只能靠这条递过去，成品旁边的 jpg 封面才有源（#142 口径）。
    const thumbs = (pr.videoDetails && pr.videoDetails.thumbnail && pr.videoDetails.thumbnail.thumbnails) || [];
    out.thumb = thumbs.length ? thumbs[thumbs.length - 1].url : null;
    const ps = pr.playabilityStatus || {};
    out.status = ps.status || null;
    out.reason = ps.reason || null;
    // live 是 handoff 契约的一部分：服务端 handoff.go 读它写日志、定 is_live
    // 与 live_status（直播防撞也靠它），不是没接线的口。
    out.live = !!(pr.videoDetails && pr.videoDetails.isLiveContent);
    out.hls = sd.hlsManifestUrl || null;
    out.dash = sd.dashManifestUrl || null;
    // 播放器给的是相对秒数（expiresInSeconds），不是绝对时刻；服务端的过期闸
    // 认的是 Unix 秒，在这里换算——原样透传等于永远不过期，闸形同虚设。
    out.expires = sd.expiresInSeconds
      ? Math.floor(Date.now() / 1000) + Number(sd.expiresInSeconds)
      : null;
    // formats 是整片直出，adaptiveFormats 才是分离轨。这里只带直出做保底，
    // 画质优先走 manifest —— manifest 由浏览器签好，我们不用再解任何东西。
    out.progressive = (sd.formats || [])
      .filter((f) => typeof f.url === 'string')
      .map((f) => ({
        itag: f.itag,
        height: f.height || 0,
        bitrate: f.bitrate || 0,
        mime: f.mimeType || '',
        url: f.url,
      }))
      .sort((a, b) => (b.bitrate || 0) - (a.bitrate || 0))
      .slice(0, 3);
    // 直出地址如今多加密成 signatureCipher，页面上抄不到明文。但播放器真正取过
    // 的分片地址已经解好签，performance 资源条目里都有 —— 这才是"浏览器已经
    // 授权好"的那份。画面、声音各取内容量最大的一条，交给 nagi 合并。
    if (!out.hls && !out.dash && !out.progressive.length) {
      let v = null;
      let a = null;
      for (const e of performance.getEntriesByType('resource')) {
        if (!/^https:\/\/[^/]*googlevideo\.com\/videoplayback\?/.test(e.name)) continue;
        let q;
        try {
          q = new URL(e.name).searchParams;
        } catch {
          continue;
        }
        const cand = {
          itag: Number(q.get('itag')) || 0,
          mime: q.get('mime') || '',
          clen: Number(q.get('clen')) || 0,
          url: e.name,
        };
        if (/^video\//.test(cand.mime)) { if (!v || cand.clen > v.clen) v = cand; }
        else if (/^audio\//.test(cand.mime)) { if (!a || cand.clen > a.clen) a = cand; }
      }
      if (v) {
        out.progressive = [{ itag: v.itag, height: 0, bitrate: v.clen, mime: v.mime, url: v.url, audioUrl: a ? a.url : null }];
      }
    }
    return out;
  }

  if (host.endsWith('bilibili.com')) {
    out.site = 'bilibili';
    const pi = window.__playinfo__;
    if (!pi) return out;
    out.status = pi.code === 0 ? 'OK' : String(pi.code);
    // B站 的封面在页面 meta 里（itemprop=image），__playinfo__ 不带它。
    const og = document.querySelector('meta[itemprop="image"], meta[property="og:image"]');
    out.thumb = og ? og.content : null;
    const d = (pi.data || {}).dash;
    // 字段名坑：新版是 baseUrl/base_url，同时存在的 url 是空串。
    const addr = (x) => (x && (x.baseUrl || x.base_url || x.url)) || null;
    if (d) {
      const aud = (d.audio || [])
        .map((a) => ({ bitrate: a.bandwidth || 0, url: addr(a) }))
        .filter((a) => a.url)
        .sort((a, b) => b.bitrate - a.bitrate)[0];
      out.progressive = (d.video || [])
        .map((v) => ({
          itag: v.id,
          height: v.height || 0,
          bitrate: v.bandwidth || 0,
          mime: v.codecs || '',
          url: addr(v),
          audioUrl: aud ? aud.url : null,
        }))
        .filter((v) => v.url)
        .sort((a, b) => b.bitrate - a.bitrate)
        .slice(0, 3);
    }
    const du = ((pi.data || {}).durl || []).filter((x) => x && x.url);
    if (!out.progressive.length && du.length) {
      out.progressive = [{ url: du[0].url }];
    }
    return out;
  }

  return out;
}

/** 抓取当前标签页的流地址；站点不支持时不注入，直接返回 null。 */
export async function grabStream(tabId, pageUrl) {
  const site = siteOf(pageUrl);
  if (!supported.has(site)) return null;
  if (!ext.scripting || typeof ext.scripting.executeScript !== 'function') {
    throw new Error('这个浏览器不支持读取播放器数据（需要 Chrome/Edge/Chromium 102+）');
  }
  let inject;
  try {
    inject = await call(ext.scripting, 'executeScript', {
      target: { tabId },
      world: 'MAIN',
      func: pickStream,
    });
  } catch (e) {
    throw new Error(`这个浏览器版本不支持主世界注入，取不到播放器数据（${e.message}）`);
  }
  const res = inject && inject[0] && inject[0].result;
  if (!res || res.site !== site) return null;
  return res;
}

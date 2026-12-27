// One list for every supported site. Keep this order/domain set in sync with
// nagi/internal/cookies/cookies.go; the extension only sends cookies the app
// already knows how to file.
export const SITES = [
  { key: 'niconico', label: 'ニコニコ', domains: ['nicovideo.jp', 'dwango.jp', 'nicochannel.jp'] },
  { key: 'youtube', label: 'YouTube', domains: ['youtube.com', 'google.com', 'youtu.be'] },
  { key: 'bilibili', label: '哔哩哔哩', domains: ['bilibili.com', 'b23.tv'] },
  { key: 'douyin', label: '抖音', domains: ['douyin.com', 'iesdouyin.com'] },
  { key: 'tiktok', label: 'TikTok', domains: ['tiktok.com', 'tiktokv.com'] },
  { key: 'twitter', label: 'X', domains: ['x.com', 'twitter.com', 't.co'] },
  { key: 'instagram', label: 'Instagram', domains: ['instagram.com'] },
  { key: 'twitch', label: 'Twitch', domains: ['twitch.tv'] },
];

export const LABELS = Object.fromEntries(SITES.map((s) => [s.key, s.label]));

export function siteOf(url) {
  let host = '';
  try {
    host = new URL(url).hostname.toLowerCase();
  } catch {
    return '';
  }
  for (const s of SITES) {
    if (s.domains.some((d) => host === d || host.endsWith('.' + d))) return s.key;
  }
  return '';
}

export function matchesDomain(domain, domains) {
  const d = String(domain || '').replace(/^\./, '').toLowerCase();
  return domains.some((x) => d === x || d.endsWith('.' + x));
}

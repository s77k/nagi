/**
 * Netscape cookie serialization.
 * Adapted from Get cookies.txt LOCALLY (MIT, © 2023 kairi).
 */

/**
 * @param {chrome.cookies.Cookie} cookie
 * @returns {string}
 */
// Netscape 用 \t 分列、\n 分行：值里混进这两个字符会顶歪整张表。RFC 6265
// 不许它们上线，但扩展 API 能造出来——见到就剥掉，宁缺毋滥。
const clean = (v) => String(v).replace(/[\t\n\r]/g, '');

const row = ({ domain, expirationDate, path, secure, httpOnly, name, value }) => {
  const includeSub = domain?.startsWith('.') ? 'TRUE' : 'FALSE';
  const expiry = expirationDate ? Math.floor(expirationDate) : 0;
  // HttpOnly 用 #HttpOnly_ 前缀表达（上游同款约定）：丢了它，重新导入时
  // yt-dlp 拿到的就都是普通 cookie，httpOnly 语义永久丢失。
  const lead = httpOnly ? '#HttpOnly_' : '';
  return [
    lead + clean(domain),
    includeSub,
    clean(path || '/'),
    secure ? 'TRUE' : 'FALSE',
    expiry,
    clean(name),
    clean(value),
  ].join('\t');
};

/**
 * @param {chrome.cookies.Cookie[]} cookies
 * @returns {string}
 */
export const netscapeText = (cookies) =>
  [
    '# Netscape HTTP Cookie File',
    '# 由「nagi 助手」生成，请勿提交到仓库',
    '',
    ...cookies.map(row),
    '',
  ].join('\n');

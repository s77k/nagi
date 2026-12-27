/**
 * Cookie collection helpers.
 * Adapted from Get cookies.txt LOCALLY (MIT, © 2023 kairi).
 */
import { ext, call } from './ext.mjs';

/** @returns {Promise<chrome.cookies.Cookie[]>} every cookie in the default store */
export const getAllCookies = () => call(ext.cookies, 'getAll', {});

/**
 * Cookies visible to one tab, including those partitioned by top-level site.
 * @param {string} url
 * @returns {Promise<chrome.cookies.Cookie[]>}
 */
export async function cookiesForUrl(url) {
  const plain = await call(ext.cookies, 'getAll', { url }).catch(() => []);
  let partitioned = [];
  try {
    const origin = new URL(url).origin;
    // Chrome/Edge < 119 throws here; the plain list is the compatibility path.
    partitioned = await call(ext.cookies, 'getAll', {
      url,
      partitionKey: { topLevelSite: origin },
    });
  } catch {
    partitioned = [];
  }
  const seen = new Set();
  return [...plain, ...partitioned].filter((c) => {
    // partitionKey 必须进键：同名同域同路径的普通 cookie 与分区 cookie（CHIPS）
    // 是两条不同的登录态，漏了它分区那份会被静默丢掉；两次查询真重复时键仍相同。
    const id = `${c.storeId}|${c.domain}|${c.path}|${c.name}|${JSON.stringify(c.partitionKey || null)}`;
    if (seen.has(id)) return false;
    seen.add(id);
    return true;
  });
}

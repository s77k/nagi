// Chrome/Edge expose `chrome.*` with callbacks (and promises on newer builds);
// Firefox exposes `browser.*` with promises. Using one wrapper keeps the popup
// code identical and avoids "works in Chrome, breaks in Edge" callback drift.
export const ext = globalThis.browser ?? globalThis.chrome;

const nativePromise = Boolean(globalThis.browser);

export function call(target, method, ...args) {
  if (!target || typeof target[method] !== 'function') {
    return Promise.reject(new Error(`浏览器不支持 ${method}；请用 Chrome/Edge 102+`));
  }
  if (nativePromise) return target[method](...args);
  return new Promise((resolve, reject) => {
    let settled = false;
    const done = (value) => {
      if (settled) return;
      settled = true;
      const err = ext.runtime && ext.runtime.lastError;
      if (err) reject(new Error(err.message));
      else resolve(value);
    };
    let ret;
    try {
      ret = target[method](...args, done);
    } catch (e) {
      reject(e);
      return;
    }
    if (ret && typeof ret.then === 'function') {
      ret.then(
        (value) => { if (!settled) { settled = true; resolve(value); } },
        (e) => { if (!settled) { settled = true; reject(e); } },
      );
    }
  });
}

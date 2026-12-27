/**
 * Save text as a download. Chrome/Edge use the downloads API; if a browser
 * build lacks it (or blocks it), fall back to a normal blob link so the
 * popup still works instead of failing halfway.
 * Adapted from Get cookies.txt LOCALLY (MIT, © 2023 kairi).
 */
import { ext, call } from './ext.mjs';

export default async function saveToFile(text, filename) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain' }));
  try {
    if (ext.downloads && typeof ext.downloads.download === 'function') {
      const id = await call(ext.downloads, 'download', { url, filename, saveAs: false });
      /** @param {chrome.downloads.DownloadDelta} delta */
      const onChange = (delta) => {
        if (delta.id === id && delta.state && delta.state.current !== 'in_progress') {
          ext.downloads.onChanged.removeListener(onChange);
          URL.revokeObjectURL(url);
        }
      };
      ext.downloads.onChanged.addListener(onChange);
      return;
    }
  } catch {
    // fall through to the anchor
  }
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

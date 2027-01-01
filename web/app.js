/* nagi前端 —— 零依赖、零构建，整个文件夹拷走即用 */
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];
const state = {
  preset: "best",
  // 直播从开播那一刻录，还是从点开始的那一刻录。只有站点真能回溯才有意义。
  fromStart: false,
  tasks: new Map(),
  order: [],
  presets: {},
  pipeline: [],
  env: null,
  quitting: false,
  paused: false,
  // 「结束并保存」要点 90 秒才回话，这期间进度推送会重建变化的那张卡，
  // 得知道这条任务还在忙，否则按钮会被冲回可点状态，看着像没生效就再点一次。
  libCat: "",
  // 素材库文本搜索：按标题 / 发布者 / 平台的子串过滤，纯前端。
  libQuery: "",
  libRecords: [],
  libRequest: 0,
  finishing: new Set(),
  // 日志按需推送：SSE 连接的 id（hello 给的）+ 我们这边当前是否声明了"在看日志"。
  // 至少一张卡片的日志面板展开时才声明 —— 没人看的日志后端就不推（§13 的 /api/log-watch）。
  sseID: "",
  logWatchOn: false,
  // 首屏启动流程已经拉过一次 env 与任务；首次 hello 只挂连接，不重复全量同步。
  sseConnected: false,
  bootEnvFailed: false,
};

const ACTIVE_STATUS = ["queued", "running"];
const isActiveTask = t => !!t && ACTIVE_STATUS.includes(t.status);

/* 外部数据一律先过协议白名单：source_url 来自 yt-dlp 的返回值、thumb 来自站点页面，
   直接塞进 href 的话 javascript: 这类协议就成了一颗能点到本机浏览器里的按钮。
   只放 http/https（thumb 额外放同源 /api/ 相对路径，那是后端自己拼的预览地址）。 */
function safeHref(u) {
  if (typeof u !== "string") return "";
  const v = u.trim();
  return /^https?:\/\/\S/i.test(v) ? v : "";
}

// 封面/缩略图的取图地址：解析结果面板与素材库卡原来各拼了一遍。
// 调用前必须先过 safeHref 的白名单（两处调用都是），这里只负责拼查询串。
const thumbURL = u => `/api/thumb?url=${encodeURIComponent(u)}`;

function safeImgSrc(u) {
  if (typeof u !== "string") return "";
  const v = u.trim();
  return /^\/api\//.test(v) || /^https?:\/\/\S/i.test(v) ? v : "";
}

function api(path, opts = {}) {
  const headers = { "Content-Type": "application/json", "X-nagi": "1", ...(opts.headers || {}) };
  // Let the browser set the multipart boundary instead of forcing JSON.
  if (typeof FormData !== "undefined" && opts.body instanceof FormData) delete headers["Content-Type"];
  return fetch(path, { ...opts, headers }).then(async res => {
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { throw new Error(`服务返回异常（${res.status}）`); }
    if (!res.ok) {
      const m = data && (data.detail || data.error);
      throw new Error(typeof m === "string" ? m : `请求失败 ${res.status}`);
    }
    return data;
  });
}

function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text != null) n.textContent = text;
  return n;
}

function toast(msg, kind = "") {
  const n = el("div", "toast" + (kind ? " " + kind : ""), msg);
  $("#toaster").append(n);
  setTimeout(() => n.remove(), 4200);
}

/* 在页面内确认，替代原生 confirm —— 中文 Windows 下弹窗样式很突兀，
   而且危险操作值得把后果写清楚再让人点。
   onExpire：超时自动消失时的善后。只有"这个决定不能就这么算了"的调用才传，
   例如退出——定时器不能把兜底写成删素材。 */
function askChoices(title, detail, buttons, onExpire) {
  // 双开防抖：确认框堆叠是真实发生过的事（退出/删除都能连点），两层各自计时
  // 各自有效，最坏情况是同时挂着两个"退出后台程序"。
  $("#toaster").querySelectorAll(".toast.confirm").forEach(n => {
    // 旧框不能只摘 DOM：它那个 60 秒的 timer 与捕获阶段的 Esc 监听还挂着，
    // 60 秒后会照常跑 onExpire（退出那条会替人做一次决定）。走它自己的
    // close 才能把计时器/监听/已关闭标记一并收干净，且不触发 onExpire。
    if (n._nagiClose) n._nagiClose(); else n.remove();
  });
  const n = el("div", "toast confirm");
  n.setAttribute("role", "dialog");
  n.setAttribute("aria-modal", "true");
  n.setAttribute("aria-label", title);
  n.append(el("div", "tc-title", title));
  if (detail) {
    if (typeof detail === "string") n.append(el("div", "tc-sub", detail));
    else n.append(detail);
  }
  const row = el("div", "tc-row");
  let dismissed = false;
  let timer = 0;
  const close = () => {
    if (dismissed) return;
    dismissed = true;
    document.removeEventListener("keydown", onKey, true);
    clearTimeout(timer);
    n.remove();
  };
  n._nagiClose = close;
  const onKey = (e) => {
    if (e.key === "Escape") { e.stopPropagation(); close(); }
  };
  document.addEventListener("keydown", onKey, true);
  for (const b of buttons) {
    const node = el("button", b.cls || "btn sm", b.label);
    node.onclick = () => { close(); if (b.onClick) b.onClick(); };
    row.append(node);
  }
  n.append(row);
  $("#toaster").append(n);
  // 焦点落在中性选项上（通常是"先不退出"），键盘顺手按回车不会执行破坏性动作。
  const safe = [...row.children].find((c) => (c.className || "").includes("ghost")) || row.firstElementChild;
  if (safe) safe.focus();
  // 三个选项比一个是"要不要"难读，别在人家读到一半时把弹窗收走。
  timer = setTimeout(() => {
    if (dismissed) return;
    close();
    if (onExpire) onExpire();
  }, 60000);
  return n;
}

function askConfirm(title, detail, onYes, yesLabel = "确认") {
  askChoices(title, detail, [
    { label: yesLabel, cls: "btn sm danger", onClick: onYes },
    { label: "取消", cls: "btn ghost sm" },
  ]);
}

/* ---------- 视图 ---------- */
// 切视图的唯一实现：侧栏 tab 与顶栏胶囊跳转都走这里。返回设置/维护页拉环境的 Promise，
// 跳转方要等页面渲染完再滚动聚焦（否则落点还不在 DOM 里）。
function activateView(name) {
  const btn = $(`.tab[data-view="${name}"]`);
  if (!btn) return Promise.resolve();
  $$(".tab").forEach(t => {
    t.classList.toggle("active", t === btn);
    // 当前视图不能只靠底色区分（读屏里三个 tab 长得一模一样）。
    if (t === btn) t.setAttribute("aria-current", "page");
    else t.removeAttribute("aria-current");
  });
  $$(".view").forEach(v => v.classList.toggle("active", v.id === `view-${name}`));
  syncBatchA11y();
  reportTitleReserve(); // 换页可能改变滚动条与顶栏宽度
  // 图片选择器内嵌在取材页的结果区里。人已经走了，预览缓存没理由继续占着磁盘，
  // 所以离开这一页就回收（closePicker 会顺手调 /api/images/cancel）。
  if (name !== "grab" && pickerState) closePicker();
  if (name === "library") loadLibrary();          // 自己兜失败
  // 「维护」页（工具更新 + 三处清理）与设置页吃同一份 /api/env：环境检查、
  // 版本号、更新列表都来自那里，所以进这两页都要拉一次；否则从侧栏直接点
  // 「维护」会看到空的更新列表和"待扫描"。
  if (name === "settings" || name === "maint") {
    // 内层用 err：外层可能是 MouseEvent，这里拿到的是 Error，别同名误导。
    return loadEnv().catch(err => toast((name === "maint" ? "维护页" : "设置页") +
      "没读到：" + err.message, "bad"));
  }
  return Promise.resolve();
}

$("#tabs").addEventListener("click", e => {
  const btn = e.target.closest(".tab");
  if (!btn) return;
  activateView(btn.dataset.view);
});

function goView(name) {
  return activateView(name);
}

/* 顶栏胶囊的跳转落点：切到设置页 → 展开目标卡片 → 缓动滚到要处理的那一格并高亮聚焦。
   顶栏不许只摆读数：看到「待处理 / 空间不足 / 代理不可用」时必须能一步走到要改的地方。 */
const reduceMotion = () => {
  try { return matchMedia("(prefers-reduced-motion: reduce)").matches; } catch { return false; }
};

// 自定义缓动滚动：原生 smooth 的时长与曲线不可控，跨页跳转时收尾偏硬。
// easeInOutCubic 起步与收尾都柔和；系统要求减少动态效果时直接到位。
// 新的滚动会作废上一轮动画（scrollAnim 代号），连点两个胶囊不会两段滚动互相抢。
let scrollAnim = 0;
function smoothScrollTo(target) {
  if (!target) return Promise.resolve();
  const sc = document.scrollingElement || document.documentElement;
  const rect = target.getBoundingClientRect();
  const viewH = window.innerHeight || document.documentElement.clientHeight || 0;
  const want = rect.top + rect.height / 2 - viewH / 2;
  const max = Math.max(0, sc.scrollHeight - viewH);
  const from = sc.scrollTop;
  const to = Math.max(0, Math.min(max, from + want));
  const dist = to - from;
  const id = ++scrollAnim;
  if (Math.abs(dist) < 2 || reduceMotion()) {
    sc.scrollTop = to;
    return Promise.resolve();
  }
  const dur = Math.min(620, Math.max(280, 240 + Math.abs(dist) * 0.28));
  const ease = t => (t < 0.5 ? 4 * t * t * t : 1 - Math.pow(-2 * t + 2, 3) / 2);
  return new Promise(resolve => {
    const t0 = performance.now();
    const step = now => {
      if (id !== scrollAnim) { resolve(); return; }
      const p = Math.min(1, (now - t0) / dur);
      sc.scrollTop = from + dist * ease(p);
      if (p < 1) requestAnimationFrame(step);
      else resolve();
    };
    requestAnimationFrame(step);
  });
}

function flashTarget(target) {
  if (!target) return;
  const native = /^(BUTTON|INPUT|SELECT|TEXTAREA|A)$/.test(target.tagName) || target.hasAttribute("tabindex");
  if (!native) target.setAttribute("tabindex", "-1");
  try { target.focus({ preventScroll: true }); } catch { target.focus(); }
  // 输入框本身已有聚焦环：高亮打在包着它的 label 行上，避免两圈描边叠在一起。
  const glow = target.matches && target.matches("input,select,textarea")
    ? (target.closest("label") || target) : target;
  glow.classList.remove("flash");
  void glow.offsetWidth; // 重排一次，连续跳同一处也能重放高亮动画
  glow.classList.add("flash");
  setTimeout(() => glow.classList.remove("flash"), 2000);
}

async function revealTarget(target, seq) {
  if (!target) return;
  await smoothScrollTo(target);
  // 滚动途中被新的跳转顶掉时，不许再去聚焦/高亮旧落点（会把焦点抢回去）。
  if (seq != null && seq !== jumpSeq) return;
  flashTarget(target);
}

// 连续点胶囊时只让最后一次跳转生效：旧的那次滚动/高亮不能把新的落点抢回去。
let jumpSeq = 0;
async function jumpToSetting(cardId, focusSel, rowSel, opts = {}) {
  const seq = ++jumpSeq;
  const active = !!($("#view-settings") && $("#view-settings").classList.contains("active"));
  if (opts.reload || !active) {
    await activateView("settings");
  } else if (!$("#checks").children.length) {
    await loadEnv().catch(() => {});
  }
  if (seq !== jumpSeq) return;
  const card = $(cardId);
  if (card && "open" in card) card.open = true;
  const target = (rowSel && card ? card.querySelector(rowSel) : null) || $(focusSel) || card;
  if (!target) return;
  // 等两帧：details 展开后的布局（含卡片入场动画）就位再量位置，滚动不抖。
  await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
  if (seq !== jumpSeq) return;
  await revealTarget(target, seq);
}

// 顶栏可点的胶囊统一走这里：button 语义（键盘可达、焦点环走全局 button 规则）。
function chipJump(cls, dot, label, title, onClick) {
  const b = el("button", "chip jump" + (cls ? " " + cls : ""));
  b.type = "button";
  if (dot) b.append(el("i", "dot " + dot));
  b.append(document.createTextNode(label));
  if (title) {
    b.title = title;
    // 读屏不读 title 的细节：可及名补上去处（title 最后一行是「点击…」）。
    const where = title.split("\n").filter(Boolean).pop() || "";
    b.setAttribute("aria-label", where ? `${label}，${where}` : label);
  }
  b.onclick = onClick;
  return b;
}

/* ---------- 界面偏好：文件为准，localStorage 只是首屏缓存 ----------
   存在 localStorage 里的东西有三桩麻烦：清一次浏览数据就没了、换台机器带
   不走、而且只有这个浏览器自己看得见（想看看自己选了什么都没处看）。
   所以改成：**文件（data/ui-prefs.json）是权威**，localStorage 只留一份
   用于开屏那一瞬 —— 页面比网络快，先按本地那份上色，免得深色用户闪一下白。
   ⚠ 退出偏好不在这里，它另有权威（后端 close_action），别凑成三份真相。 */
const PREF_KEY = "nagi-ui-prefs";
let uiPrefs = {};
try { uiPrefs = JSON.parse(localStorage.getItem(PREF_KEY) || "{}"); } catch { uiPrefs = {}; }

function pref(k) { return uiPrefs[k]; }

function setPref(k, v) {
  uiPrefs[k] = v;
  localStorage.setItem(PREF_KEY, JSON.stringify(uiPrefs)); // 首屏 / 断网时兜底
  api("/api/ui-prefs", {
    method: "POST", body: JSON.stringify({ prefs: uiPrefs })
  }).catch(() => {}); // 写盘失败也不影响眼前：本地那份已经生效
}

// 拉文件里的那份校正本地缓存（换机器、清过数据、或别人改过文件时靠它）
async function loadPrefs() {
  try {
    const d = await api("/api/ui-prefs");
    // 服务端这份就是全部真相：文件在 → 返回整份对象；文件没了 / 坏掉 → 返回 prefs:{}。
    // 所以这里**替换**而不是合并 —— 合并（旧写法 { ...uiPrefs, ...d.prefs }）会让
    // 在 data/ui-prefs.json 里被删掉、或归零后带 omitempty 消失的键从 localStorage
    // 复活，下一次 setPref 还把整份写回盘，等于本地那份反过来覆盖了权威。
    // localStorage 只负责首屏那一瞬（见上面的 applyPrefs），响应到了就该让位。
    if (d && d.prefs && typeof d.prefs === "object") {
      uiPrefs = { ...d.prefs };
      localStorage.setItem(PREF_KEY, JSON.stringify(uiPrefs));
      applyPrefs();
    }
  } catch { /* 读不到就沿用本地那份，不影响使用 */ }
}

/* 主题按钮的可及状态跟着当前生效的深浅走：aria-pressed 说现在是深还是浅，
   标签里也写清当前是哪套，读屏才不会只念「切换深浅色」却不知道会切到哪边。
   没有手动 theme 时按系统偏好算，与 syncWindowTheme 同一口径。 */
function syncThemeA11y() {
  const b = $("#btnTheme");
  if (!b) return;
  const dark = (document.documentElement.dataset.theme ||
    (matchMedia("(prefers-color-scheme:dark)").matches ? "dark" : "light")) === "dark";
  b.setAttribute("aria-pressed", String(dark));
  b.setAttribute("aria-label", dark ? "切换深浅色，当前深色" : "切换深浅色，当前浅色");
}

function applyPrefs() {
  const t = pref("theme");
  applyRail(pref("rail") === true);
  if (t === "dark" || t === "light") {
    document.documentElement.dataset.theme = t;
    syncWindowTheme();
  } else if (document.documentElement.dataset.theme) {
    // 服务端那份里没有 theme（文件被删或键被清掉）时不能留着首屏染上的色：
    // 那是 localStorage 的旧值，不是真相。默认回浅色（11-22 他定的口径：
    // 不再跟随系统深色——浅色是这套界面的基准）。
    document.documentElement.dataset.theme = "light";
    syncWindowTheme();
  }
  syncThemeA11y(); // 首屏与 loadPrefs 校正后都对一次账
}
$("#btnTheme").onclick = () => {
  const cur = document.documentElement.dataset.theme ||
    (matchMedia("(prefers-color-scheme:dark)").matches ? "dark" : "light");
  const next = cur === "dark" ? "light" : "dark";
  // 先切视觉再落盘：顺序反不了 —— setPref 只管存，切颜色是这一步的事。
  // （11-01 改存文件时漏过一次这一行，结果点了按钮只写文件、界面纹丝不动。）
  document.documentElement.dataset.theme = next;
  setPref("theme", next); // 主题走文件：清浏览数据、换机器都还在
  syncWindowTheme();
  syncThemeA11y();
};
// 开屏先按本地缓存上色（页面比网络快，免得深色用户闪一下白），
// 之后再拿文件里那份校正 —— 见 loadPrefs。
applyPrefs();

/* 侧栏收起：和主题一样"文件为准"（data/ui-prefs.json 的 rail 键）。
   ⚠ 不并进 settings.json —— 那份是后端设置，动一次会走整套自动保存与
   代理重探；界面偏好本来就有自己的落盘路，别混进去。
   收起态里文字只是藏起来（CSS 裁剪），读屏与 Ctrl+F 仍能拿到"取材/队列/…"。 */
function applyRail(on) {
  document.body.classList.toggle("rail", !!on);
  // 收起态里文字只剩悬停这一条路：给五颗入口补 title，展开时再摘掉 ——
  // 平时标签就写在旁边，挂一条重复的悬停提示就是两份同一个信息。
  $$(".tab").forEach(t => {
    const name = (t.querySelector(".tab-t") || {}).textContent || "";
    if (on) t.title = name.trim();
    else t.removeAttribute("title");
  });
  const b = $("#btnRail");
  if (!b) return;
  const word = on ? "展开侧栏" : "收起侧栏";
  // 箭头的指向交给 CSS（body.rail 里 rotate(180deg)）：这里只管可及名。
  b.title = word;
  b.setAttribute("aria-label", word);
  b.setAttribute("aria-expanded", on ? "false" : "true");
  reportTitleReserve(); // 侧栏宽窄变了，顶栏右侧交互区跟着重量一次
}
$("#btnRail").onclick = () => {
  const on = !document.body.classList.contains("rail");
  applyRail(on); // 先切视觉再落盘：与主题那颗同一套顺序，反了会只写文件不动界面
  setPref("rail", on);
};
// 开屏同步一次：窗口比页面先活，它得知道现在该用哪套颜色。
syncWindowTheme();


/* ---------- 环境 ---------- */

// 只跟"有没有独立窗口"有关的控件按模式收放。
// 现在只剩两块：× 偏好（有 × 才有意义）与顶栏三键（有窗口才有意义）。
// 「退出后台程序」那颗键已删 —— 独立窗口下关窗口就是退出，它永远不显示。
function syncWindowOnlyRows(inWindow) {
  // 「点 × 时」整张卡只在真有 × 可点时才有意义：浏览器回落模式里没有窗口、
  // 没有 ×、也没有托盘。收起的是卡片本身 —— 留一张空卡等于空头承诺。
  const closeCard = $("#closeCard");
  if (closeCard) closeCard.hidden = !inWindow;
  // 顶栏这三颗在非窗口模式下是假的 —— 没有窗口可最小化/最大化/关闭，
  // 留着就是三个点了没反应的按钮，不如收起来。主题切换那颗仍有用，留着。
  ["#btnMin", "#btnMax", "#btnClose"].forEach(sel => {
    const b = $(sel);
    if (b) b.hidden = !inWindow;
  });
  nativeWindow = !!inWindow;
  reportTitleReserve(); // 窗口键显隐改变了顶栏右侧占位
}

/* 顶栏右侧交互区上报：胶囊与窗口键都要能点，而 Go 侧 WM_NCHITTEST 默认把顶栏
   当拖窗口区。这里量出实际占用的宽度报给后端，让出整块给点击、其余顶栏仍可拖。
   内容/侧栏/窗口键任何一处变宽变窄都要重量（loadEnv、resize、侧栏收起）。 */
// 用 var 而不是 let：applyPrefs() 在脚本前段同步调 applyRail() → reportTitleReserve()，
// 那时这行 let 还没执行，let 会落在暂时性死区里抛 ReferenceError。
// nativeWindow 为假（浏览器回落模式）时不上报：没有原生顶栏要划命中区，别白发请求。
var titleZoneTimer = 0;
var nativeWindow = false;
function reportTitleReserve() {
  clearTimeout(titleZoneTimer);
  titleZoneTimer = setTimeout(() => {
    if (!nativeWindow) return;
    const bar = $(".tb-right");
    if (!bar) return;
    // 用 innerWidth（含滚动条）对齐 Go 侧 GetClientRect 的宽度：clientWidth 会把
    // 竖向滚动条那 10px 扣掉，报少了右边一截，最右侧按钮/胶囊仍会落进拖拽区。
    const vw = window.innerWidth || document.documentElement.clientWidth || 0;
    if (!vw) return;
    let left = vw;
    for (const c of bar.children) {
      if (!(c instanceof HTMLElement) || c.hidden) continue;
      const r = c.getBoundingClientRect();
      if (r.width > 0 && r.height > 0 && r.left < left) left = r.left;
    }
    const width = Math.max(0, Math.ceil(vw - left) + 8);
    api("/api/window", { method: "POST", body: JSON.stringify({ action: "title-reserve", width }) }).catch(() => {});
  }, 80);
}
window.addEventListener("resize", reportTitleReserve);

async function loadEnv() {
  await loadPrefs(); // 先校正偏好（主题），再渲染其余
  const d = await api("/api/env");
  state.env = d;
  state.presets = d.presets;
  state.pipeline = d.pipeline;
  state.paused = !!(d.queue && d.queue.paused);

  const strip = $("#envStrip");
  strip.innerHTML = "";
  const bad = d.checks.filter(c => c.status !== "ready");
  strip.append(...[spaceChip(d.space), proxyChip(d.proxy)].filter(Boolean));
  if (bad.length) {
    const c = chipJump("warn", "warning", `${bad.length} 项待处理`,
      bad.map(x => `${x.label}：${x.detail}${x.hint ? "（" + x.hint + "）" : ""}`).join("\n") +
      "\n点击前往「设置 → 环境与登录」逐项处理",
      () => jumpToSetting("#envCard", null, ".check[data-bad='1']"));
    strip.append(c);
  }
  if (state.paused) {
    const p = chipJump("pause", "warning", "队列已暂停", "点击前往队列继续",
      () => {
        const seq = ++jumpSeq;
        activateView("queue").then(() => requestAnimationFrame(() => revealTarget($("#btnPause"), seq)));
      });
    strip.append(p);
  }
  reportTitleReserve(); // 胶囊增减会改变顶栏右侧交互区的宽度

  $("#workerInfo").textContent = `并发下载 ${d.workers} 个 · ${d.browser_channel.available ? "浏览器通道可用" : "浏览器通道不可用"}`;
  // 两块控件的去留取决于"这次是不是跑在独立窗口里"：
  //   点 × 时的偏好 —— 只有真有 × 可点才有意义；
  //   顶栏三键 —— 没有实体窗口就无可最小化 / 最大化 / 关闭。
  // 「退出后台程序」那颗键 11-01 已经删了（§7.11 与 §9 那条"前后台一体"）：页面这边只剩 × 那一条退出路，
  // 收尾统一是停任务 → 清残留，这里别再把它摆回去。
  // 读不到 env 时按"非窗口"处理 —— 宁可少摆一颗，也不留点了没反应的键。
  syncWindowOnlyRows(!!(d && d.in_window));
  // 环境与更新那张卡：进来就把五件的当前版本亮出来（后台跑，不挡首屏）。
  api("/api/updates").then(d => renderUpdates(d.components)).catch(err => {
    // 失败也别静默吞：留一行人话；切一次页签会重拉（goView 的 loadEnv 路径）。
    renderUpdates([]);
    const box = $("#updatesList");
    if (box) box.append(el("div", "hint", "更新列表没读到：" + err.message));
  });
  $("#outPath").textContent = d.output_dir;
  $("#rootPath").textContent = d.root;
  syncPauseButton();
  // 重刷设置页要保住他正在敲的那一格（见 preserveFormFocus / F-2）。
  if ($("#view-settings").classList.contains("active")) preserveFormFocus(() => renderSettings(d));
  renderWelcomeSites(d);
  return d;
}

function proxyChip(px) {
  // 按他 11-01 的口径：探测到代理就是「代理可用」，探测不到就是「代理不可用」。
  // 不再写「直连可用」——那句话让人以为它在和「代理可用」二选一，其实不是同一层。
  // 没探测到代理时不做红：直连也是能出网的，那不是故障，只是没走代理。
  const has = !!px.proxy;
  // 红 = 这件事要人看一眼（11-01 他的口径：这两颗都该红）。
  // 代理不可用走 error：境外站点基本取不到，是要出事的；空间不足 <5G / 超预算
  // 同样是（见 spaceChip）。绿 = 可用/充足。没有第三档。
  const lines = [px.note];
  // 这里只说"走的是哪条通道"，绝不说"出口 IP 是 X"：同一个手填地址在代理客户端里
  // 换节点后字符串不变、实际出口却换了，而不同域名还可能被分到不同出口（§7.9 实测）。
  // 以前写成"出口：xxx"，换完节点仍被拦就会被当成"程序没认出新出口"。
  if (px.egress) lines.push("出口通道：" + px.egress +
    "（换节点后这条地址不变，实际出口 IP 会变；不同域名也可能走不同出口）");
  if (px.vpn) lines.push("虚拟网卡：" + px.vpn);
  if (px.bypass) lines.push("绕过表：" + px.bypass);
  lines.push(egressIPText(px));
  lines.push("点击前往「设置 → 下载与网络」查看或修改代理");
  return chipJump(has ? "ok" : "error", has ? "ready" : "missing",
    has ? "代理可用" : "代理不可用", lines.join("\n"),
    () => jumpToSetting("#netCard", "#setProxy"));
}

// spaceChip 是顶栏那颗「空间」胶囊：项目 + 已下载对着设置里的预算比。
// 剩余不足 5G 或已超预算 → 红字（口径由用户 10-30 定），充足 → 绿。
// 点击直接跳到「设置 → 下载与网络」的空间预算输入框。
function spaceChip(sp) {
  if (!sp || sp.state === "off") return null;
  const bad = sp.state === "low" || sp.state === "over";
  const title = (sp.detail || "第一次数一遍文件夹要一两秒") +
    "\n点击前往「设置 → 下载与网络」调整空间预算";
  return chipJump(bad ? "error" : sp.state === "ok" ? "ok" : "",
    bad ? "missing" : "ready", sp.label || "空间统计中…", title,
    () => jumpToSetting("#netCard", "#setBudget"));
}

// 实测出口 IP。手填地址在代理客户端里换节点后字符串不变，只有实测值能分清新旧出口；
// 而不同域名还可能被分到不同出口（§7.9），所以按域名各报一条。
// 还没测完时先说"还在统计"—— 说成"没有出口"会被当成代理挂了。
function egressIPText(px) {
  const ips = px.egress_ips || [];
  if (!ips.length) return "实测出口 IP：还在统计，下次刷新就有";
  return "实测出口 IP：" + ips.map(x => x.ip
    ? `${x.label}=${x.ip}` : `${x.label}：${x.error || "没答上"}`).join(" · ");
}

function proxyNote(d) {
  const px = d.proxy || {};
  const uniq = [...new Set(((px.egress_ips || []).map(x => x.ip)).filter(Boolean))];
  // 这行用户只需要核对两件事：通没通、出口 IP 是谁。来源 / 候选数 / 走的哪条
  // 地址是排障信息——自检行与顶栏胶囊的悬停提示里都有，不再复读
  // （11-22 修改单 P1-5）。没通过时这行是失败原因唯一的去处，note 留给那个分支。
  const bits = [px.checked ? "已验证" : "未通过"];
  if (!px.checked && px.note) bits.push(px.note);
  bits.push(`${((px.elapsed_ms || 0) / 1000).toFixed(1)} 秒`);
  if (uniq.length) {
    bits.push(uniq.length > 1 ? `出口 IP ${uniq.join(" / ")}` : `出口 IP ${uniq[0]}`);
  }
  return bits.join(" · ");
}

/* ---------- 取材页引导 ---------- */
function renderWelcomeSites(d) {
  const box = $("#welcomeSites");
  if (!box) return;
  box.innerHTML = "";
  (d.sites || []).forEach(s => {
    const chip = el("span", "wchip");
    chip.append(el("b", "", s.label));
    box.append(chip);
  });
  const has = $("#grabResult").children.length > 0;
  $("#grabWelcome").hidden = has;
}

/* ---------- 设置 ---------- */
/* 自检项的状态不能只靠那颗色点表达（走查 P2-2）：色点旁边补两个字，
   读屏和色觉障碍的人都能看到「就绪 / 待处理 / 缺失」。 */
const CHECK_STATE = { ready: "就绪", warning: "待处理", missing: "缺失" };

// preserveFormFocus 在整表重刷时保住"他正在敲的那一格"。
// 为什么需要：SSE 每重连一次（hello）都会 loadEnv 一趟，而 loadEnv 结尾会按
// 服务端重刷设置页 —— 他半敲的保存路径 / 命名模板会被瞬间冲掉（11-03 体检 F-2）。
// 直接跳过整次重刷也不行（那样别的数据就停在旧值上），所以只把**有焦点的那个
// 输入框**连光标位置一起还原回去。
function preserveFormFocus(fn) {
  const a = document.activeElement;
  const typing = a && $("#view-settings").contains(a) &&
    (a.tagName === "INPUT" || a.tagName === "TEXTAREA") && a.type !== "checkbox" && a.type !== "radio";
  if (!typing) { fn(); return; }
  const snap = { id: a.id, v: a.value, s: a.selectionStart, e: a.selectionEnd };
  fn();
  const b = snap.id ? document.getElementById(snap.id) : null;
  if (!b) return;
  if (document.activeElement !== b) b.focus();
  if (b.value !== snap.v) {
    b.value = snap.v;
    try { b.setSelectionRange(snap.s, snap.e); } catch { /* number/date 格不支持选区 */ }
  }
}

function renderSettings(d) {
  const box = $("#checks");
  box.innerHTML = "";
  d.checks.forEach(c => {
    const row = el("div", "check");
    // 顶栏「N 项待处理」跳到第一行非就绪项；没有标记就只能滚到清单顶部。
    if (c.status !== "ready") row.dataset.bad = "1";
    const st = el("span", "st");
    st.append(el("i", `dot ${c.status}`), document.createTextNode(CHECK_STATE[c.status] || c.status));
    row.append(st);
    row.append(el("span", "nm", c.label));
    const mid = el("div");
    mid.append(el("div", "dt", c.detail));
    if (c.hint) mid.append(el("div", "hint", "处置：" + c.hint));
    row.append(mid);
    row.append(el("span", "ver", c.version || ""));
    box.append(row);
  });

  renderCookieSites(d.cookies || {});
  loadBrowsers();

  const s = d.settings || {};
  // 十三颗控件的灌值走同一张表（见 SET_FIELDS）—— 以前这里一份、collectPatch 一份。
  for (const f of SET_FIELDS) {
    const e = $("#" + f.id);
    if (e) e[f.to] = f.put(s[f.key]);
  }
  $("#proxyNote").textContent = proxyNote(d);
  // 表单刚按服务端渲染完 —— 此刻的内容就是"已保存"的那一份。记下它，防抖那边
  // 才不会把同一份内容再存一次（每次保存都会触发一次代理重探）。
  // 用 sigOf：与 flushSave 算的是同一个形状，不然两边永远对不上（F-1）。
  lastSavedBody = sigOf(collectPatch());
  settingsReady = true;
  saveUI.errors.general = "";
  renderSaveStatus();
  // 高级设置的 6 个进阶键不走这张表：4 个可写键有自己那条独立提交路径，
  // 2 个只读键连补丁都不收。灌值同样是纯赋值，不会触发 input/change 事件。
  renderAdvanced(s);
}

/* 高级设置：只灌值，不进 SET_FIELDS / collectPatch / sigOf / lastSavedBody。
   后端 config.Patch 认的是 *int / *string / *[]string / *bool，所以类型由
   saveAdvanced() 一处收口；这里只负责把服务端值变成控件里的文本和勾选。
   长值另外灌一份 title，免得只读框被裁掉后连内容都看不全。 */
function renderAdvanced(s) {
  // loadEnv 有 6 个调用点（含 cookies 导入那一路），每次都会重灌这 4 只控件。
  // 800ms 防抖还没落地时，旧服务端值会把刚敲的编辑盖掉，定时器再 POST 旧值
  // —— 表现为"刚敲的编辑丢了"。有脏值就先撤掉定时器立即提交：saveAdvanced
  // 是 async，但在第一个 await 之前已把 patch 序列化进请求体，之后灌值不冲突。
  // 灌的是「这次服务端值 + 刚提交的值」，编辑既不丢也不会显示成旧值。
  const dirty = advDiff();
  if (dirty) {
    clearTimeout(advTimer);
    advTimer = 0;
    saveAdvanced(dirty).catch(() => {});
    s = Object.assign({}, s, dirty);
  }
  const put = (id, v) => { const e = $("#" + id); if (e) { e.value = v; e.title = v; } };
  put("advAutoRetry", String(s.auto_retry == null ? 1 : s.auto_retry));
  put("advCookieMode", s.cookie_mode === "none" ? "none" : "file");
  // ytdlp_cmd 是 []string：界面上按空格拼成一行，发回去前再切回数组。
  put("advYtdlpCmd", Array.isArray(s.ytdlp_cmd) ? s.ytdlp_cmd.join(" ") : "");
  const clean = $("#advAutoCleanTemp");
  if (clean) clean.checked = s.auto_clean_temp !== false;
  put("advFfmpegProxy", s.ffmpeg_proxy || "");
  // 端口可能被 listen() 顺延过（main.go 的 chosen），settings.port 只是期望值；
  // 页面实际挂在哪颗端口上以 location.port 为准。
  put("advPort", location.port);
  // 有脏值时指纹由 saveAdvanced 的成功路径推进；失败就留着差异，下次改动或
  // 下次重灌都会重试，不会把没存住的值记成"已保存"。
  if (!dirty) advLastBody = advBodyFromDOM();
}

/* 设置项的**唯一一张表**：往控件里灌（renderSettings）与从控件里收（collectPatch）
   都走它。以前是两份镜像 —— 加一个键要改两处，漏一处的表现就是"改了不生效"或
   "存出去是空值"（F-1 那次指纹两边形状不一致，也是同一类病）。
   put = 服务端值 → 控件该显示什么；get = 控件 → 该发出去的补丁值。
   to 决定灌进 .value 还是 .checked。
   ⚠ 顺序 = 发出去的 JSON 键序，别随手挪动：sigOf 的"没改就别发"是按字符串比的。 */
const SET_FIELDS = [
  { id: "setProxy", key: "proxy", to: "value", put: v => v || "", get: e => e.value.trim() },
  { id: "setOut", key: "output_dir", to: "value", put: v => v || "media", get: e => e.value.trim() || "media" },
  { id: "setConc", key: "concurrent", to: "value", put: v => String(v || 2), get: e => Number(e.value) },
  { id: "setAutoProxy", key: "auto_proxy", to: "value", put: v => (v === false ? "0" : "1"), get: e => e.value === "1" },
  { id: "setFallback", key: "browser_fallback", to: "value", put: v => v || "on", get: e => e.value },
  { id: "setFfmpeg", key: "ffmpeg_path", to: "value", put: v => v || "", get: e => e.value.trim() },
  { id: "setNameTemplate", key: "name_template", to: "value", put: v => v || "", get: e => e.value.trim() },
  { id: "setLimitRate", key: "limit_rate", to: "value", put: v => v || "", get: e => e.value.trim().toUpperCase() },
  { id: "setRetry", key: "retry_limit", to: "value", put: v => v || "20", get: e => e.value },
  // 预算填 0＝顶栏不显示那颗胶囊；清空输入框也按 0 走（不是"没改"）。
  { id: "setBudget", key: "disk_budget_gb", to: "value", put: v => String(v == null ? 20 : v), get: e => Math.max(0, Math.floor(Number(e.value) || 0)) },
  { id: "setLiveSplit", key: "live_split_min", to: "value", put: v => String(v == null ? 0 : v),
    get: e => { const raw = e.value.trim(); const n = raw === "" ? 0 : Number(raw); return Number.isFinite(n) ? n : 0; } },
  { id: "setAfterFinish", key: "after_finish", to: "value", put: v => v || "none", get: e => e.value },
  // 没这个键的老设置按"开"走（PO token 是后来加的，缺省值不能是 false）。
  { id: "setPoToken", key: "po_token", to: "checked", put: v => v !== false, get: e => e.checked },
];

function collectPatch() {
  const p = {};
  for (const f of SET_FIELDS) {
    const e = $("#" + f.id);
    if (e) p[f.key] = f.get(e);
  }
  return p;
}

/* ---------- 登录态站点 ---------- */
function renderCookieSites(cookies) {
  const box = $("#cookieSites");
  box.innerHTML = "";
  (state.env && state.env.sites ? state.env.sites : []).forEach(site => {
    const st = cookies[site.key] || {};
    const chip = el("div", "sitechip" + (st.exists ? " on" : ""));
    chip.append(el("i", "dot " + (st.exists ? "ready" : "missing")));
    chip.append(el("b", "", site.label));
    chip.append(el("span", "", st.exists ? `${st.entries} 条` : "未导入"));
    // live 是三态："dvr" 可从开播回溯 / "live" 只能从当前时刻起录 / "" 不支持。
    // 措辞由后端给，别在前端另写一套，免得能力和说法对不上。
    if (site.live_label) {
      const tag = el("em", "live " + (site.live === "dvr" ? "live-dvr" : "live-only"), site.live_label);
      tag.title = site.live === "dvr"
        ? "正在播的可以录，且能补回开播以来的内容"
        : "可以录，但只从点开始的那一刻录，前面播过的不补";
      chip.append(tag);
    }
    chip.title = st.exists
      ? `${st.entries} 条 cookie · ${st.age_days} 天前更新`
      : "没有登录态；匿名能下的内容不需要";

    // 每个站点自带小操作：去登录页 / 只清这一个。
    const ops = el("span", "scops");
    const go = el("button", "btn sm ghost", "去登录");
    go.type = "button";
    go.title = `在浏览器打开 ${site.label} 登录页`;
    go.addEventListener("click", async ev => {
      ev.stopPropagation();
      try {
        await api("/api/open-url", { method: "POST", body: JSON.stringify({ url: site.login_url }) });
      } catch (e) { toast(e.message, "bad"); }
    });
    ops.append(go);

    if (st.exists) {
      const clr = el("button", "btn sm ghost danger", "清除");
      clr.type = "button";
      clr.title = `只清除 ${site.label} 的登录态，其它站点不受影响`;
      clr.addEventListener("click", async ev => {
        ev.stopPropagation();
        askConfirm(
          `只清除 ${site.label} 的登录态？`,
          `只清除 ${site.label} 的登录态（${st.entries} 条）。其它站点的登录态会保留。`,
          async () => {
            try {
              const d = await api(`/api/cookies/clear?site=${encodeURIComponent(site.key)}`, { method: "POST" });
              toast(`${site.label} 登录态已清除（${d.files} 个文件）`);
              await loadEnv();
            } catch (e) { toast(e.message, "bad"); }
          },
          "清除");
      });
      ops.append(clr);
    }
    chip.append(ops);
    box.append(chip);
  });
}

/* ---------- 浏览器与扩展引导 ---------- */

// /api/browsers 的答案基本是静态的（装了哪些浏览器、扩展目录在哪），但设置页
// 渲染引导区和「复制扩展路径」各自拉了一遍。缓存同一份 promise：
// 先到先拉，后到直接等它；拉失败就把缓存清掉，下次调用还能重试。
let browsersPromise = null;
const browsersData = () => browsersPromise || (browsersPromise = api("/api/browsers").catch(e => {
  browsersPromise = null;
  throw e;
}));

// loadBrowsers asks the backend which browsers are installed and renders one
// row per browser with its own two shortcuts.
// 这里装的是「装了哪些浏览器、怎么加载扩展」，和设置页维护区的通道进程列表
// 不是一个东西——两处以前共用一个 id，够选到先出场的那个。
async function loadBrowsers() {
  const box = $("#browserList");
  if (!box) return;
  box.innerHTML = "";
  let d;
  try {
    d = await browsersData();
  } catch (e) {
    box.append(el("div", "ec-empty", "检测浏览器失败：" + e.message));
    return;
  }
  const list = (d.found && d.found.length ? d.found : []);
  if (!list.length) {
    box.append(el("div", "ec-empty", "没检测到已安装的 Chrome / Edge / Firefox，可先装一个再回来。"));
    return;
  }
  const extDir = d.ext_dir || "";
  list.forEach(b => box.append(browserRow(b, extDir)));
}

function browserRow(b, extDir) {
  const row = el("div", "bcard");
  row.append(el("span", "bname", b.label));
  row.append(el("span", "bpath", b.kind === "firefox" ? "Gecko 内核" : "Chromium 内核"));

  const ops = el("span", "bops");

  // 打开扩展管理页：装自带扩展走这条路，数据不出本机。
  const ext = el("button", "btn sm", "打开扩展页");
  ext.type = "button";
  ext.title = `在 ${b.label} 里打开 ${b.ext_page}，然后开「开发者模式」→「加载已解压的扩展程序」`;
  ext.addEventListener("click", async () => {
    // 先把路径放进剪贴板，再去开浏览器：焦点一旦跑到那个窗口，页面就写不动剪贴板了。
    // 这正是以前 /api/browser/open 里那条 clipboard 分支存在的理由 —— 现在前端自己就能做。
    const copied = extDir ? await copyText(extDir) : false;
    try {
      await api("/api/browser/open", {
        method: "POST",
        body: JSON.stringify({ key: b.key, target: "extensions" }),
      });
      toast(`已在 ${b.label} 打开扩展管理页`);
      if (copied) toast("extension 文件夹路径已复制，粘贴到选择框即可");
    } catch (e) { toast(e.message, "bad"); }
  });
  ops.append(ext);

  // 商店兜底：想用第三方通用导出扩展时走这条。
  const store = el("button", "btn sm ghost", "去商店找");
  store.type = "button";
  store.title = "打开应用商店并搜索 cookie 导出扩展";
  store.addEventListener("click", async () => {
    try {
      await api("/api/browser/open", {
        method: "POST",
        body: JSON.stringify({ key: b.key, target: "store" }),
      });
      toast("已打开商店搜索页，搜 cookies.txt 即可");
    } catch (e) { toast(e.message, "bad"); }
  });
  ops.append(store);

  row.append(ops);
  return row;
}

/* ---------- 流水线 ---------- */
function pipeEl(task) {
  const node = el("div", "pipe");
  const key = task.stage_key;
  const idx = state.pipeline.findIndex(s => s.key === key);
  const spans = task.stage_spans || {};
  state.pipeline.forEach((s, i) => {
    if (i) node.append(el("span", "sep", "›"));
    // 同一组实参在这一轮里要用三次，先算一次 —— 每张卡的每个阶段节点都会走
    // 这段代码，重复调用是白白的开销。
    const sc = stepClass(task, idx, i);
    const step = el("span", "step" + (sc ? " " + sc : ""));
    step.append(el("span", "n", sc === "done" ? "✓" : String(i + 1)), s.label);
    const ms = el("span", "ms");
    if (typeof spans[s.key] === "number" && spans[s.key] > 0.1) {
      ms.textContent = `${spans[s.key]}s`;
    } else if (sc === "now" && spans[s.key + "_t0"]) {
      ms.textContent = "进行中";
    }
    step.append(ms);
    node.append(step);
  });
  return node;
}

function stepClass(task, idx, i) {
  if (task.status === "finished") return "done";
  if (idx < 0) return "";
  if (i < idx) return "done";
  // 状态优先：终态任务里只有真正走完的阶段打勾，卡住的那一段不再给
  // 「进行中」样式 —— 剩下的交给状态标签说话。
  //
  // 2026-11-01 核实：后端恢复（internal/engine 的 load，engine.go:1542）现在
  // 自己就把 stage_key 清成空了，所以这里其实是**双保险**。上面那句旧注释
  // 「后端只清 stage、没清 stage_key，所以要前端补偿」已经不成立。
  // 逻辑留着不动：它无害，而且万一后端哪天又漏清，这里还能兜住。
  if (!isActiveTask(task)) return "";
  if (i === idx) return "now";
  return "";
}

function pipeFakeDone() {
  const done = el("span", "step done");
  const n = el("span", "n", "✓");
  const rest = (state.pipeline.slice(1).map(s => s.label).join(" › ")) || "排队 › 取流 › 下载 › 合并 › 归档";
  const next = el("span", "step", rest);
  const sep = el("span", "sep", "›");
  done.append(n, state.pipeline[0]?.label || "解析");
  return [done, sep, next];
}

/* ---------- 解析与预览 ---------- */
$("#btnParse").addEventListener("click", () => parse());
$("#url").addEventListener("keydown", e => { if (e.key === "Enter") parse(); });

let parsing = false;

async function parse() {
  const url = $("#url").value.trim();
  if (!url) { $("#url").focus(); return; }  // 空着不是没反应：焦点弹回输入框
  // 单飞闸：生放送的 wss 握手要 10-40 秒，期间再点一次解析/回车就是两个
  // 后端握手 + 结果区互相覆盖。第二击直接忽略（输入框里的值还在）。
  if (parsing) { toast("已经在解析中，等这一轮出来", ""); return; }
  parsing = true;
  const box = $("#grabResult");
  // 旗标一旦立起来就必须落下：下面这几步（请选择器回 body、写结果区、收掉欢迎卡）
  // 全在 try 里，任何一步抛了都由 finally 收尾 —— 漏一次，之后每次点解析都会被
  // 自己这道单飞闸拦回去，只能刷新页面。
  try {
    // 上一次解析可能把选择器节点搬进了结果区，必须先请它回到 body：
    // 否则下面这行清空容器的动作会把它连同容器里的东西一起删掉，
    // 之后就再也点不出图片选择器了。
    // 重新扫描就等于放弃上一轮的挑选，所以这里顺手把上一份预览缓存也回收掉，
    // 不能只在点「关闭」时才回收（旧写法每次重扫都留一叠 data\\imgscan 在盘上）。
    closePicker();
    box.innerHTML = `<div class="busy"><span class="spin"></span>解析中…</div>`;
    $("#grabWelcome").hidden = true;
    const d = await api("/api/parse", { method: "POST", body: JSON.stringify({ url, accept_images: true }) });
    if (d.ok && d.items) {
      box.replaceChildren();
      openImagePicker({ sid: d.sid, url: d.url || url, title: d.title, items: d.items, host: box });
      return;
    }
    if (!d.ok) {
      // 取不到视频是条寻常结果，不是故障：图片链接和没在播的直播间都走
      // 提示卡，红色留给真需要人动手的错误（登录态、地区、DRM）。
      if (d.kind === "notice") renderNotice(box, d);
      else renderFail(box, d);
      // yt-dlp 直接拒绝「有图无视频」的链接（X 图文推、B站图文动态），
      // 这类自动转 gallery-dl 把帖子里的图片抽出来，不让人卡在一句英文报错上。
      // resolved_url 是后端从跳转后拿到的规范帖子地址（如 Instagram /share/ → /p/）。
      if (d.code === "no_video") await startImagePicker(d.resolved_url || url, box);
      return;
    }
    renderPreview(box, d.preview);
  } catch (e) { renderFail(box, { error: e.message, advice: "检查服务是否在运行" }); }
  finally { parsing = false; }
}

// 提示卡：中性底，无 [code] 前缀。原始报错折起来，排障时还找得到。
function renderNotice(box, d) {
  const n = el("div", "noticebox");
  n.append(el("div", "notice-line", d.error || "未找到视频"));
  if (d.advice) n.append(el("div", "advice", d.advice));
  if (d.raw) {
    const det = el("details");
    det.append(el("summary", "", "原始报错"));
    det.append(el("pre", "", d.raw));
    n.append(det);
  }
  box.innerHTML = "";
  box.append(n);
}

function renderFail(box, d) {
  const n = el("div", "failbox");
  // 结论行不再挂 [code] 前缀（人话口径）；码并进报错原文首行，排障时仍找得到。
  n.append(el("h3", "", d.error || "解析失败"));
  if (d.advice) n.append(el("div", "advice", "处置：" + d.advice));
  if (d.raw) n.append(el("pre", "", d.code ? `[${d.code}]\n${d.raw}` : d.raw));
  box.innerHTML = "";
  box.append(n);
}

function renderPreview(box, p) {
  const node = $("#tplPreview").content.cloneNode(true).firstElementChild;
  const ref = n => node.querySelector(`[data-ref="${n}"]`);
  ref("title").textContent = p.title;
  ref("creator").textContent = p.creator;
  ref("duration").textContent = p.duration || "未知";
  ref("published").textContent = p.published || "—";
  ref("extid").textContent = p.id || "—";
  ref("platform").textContent = p.platform;
  // 来源地址是 yt-dlp 返回的外部数据，什么协议都可能：只放行 http/https，
  // 其余的不给它一颗能点的链接（javascript: 点下去就是在本地页面里执行脚本）。
  const src = ref("src");
  const srcURL = safeHref(p.source_url);
  if (srcURL) {
    src.href = srcURL;
  } else {
    src.removeAttribute("href");
    src.setAttribute("aria-disabled", "true");
    src.textContent = "原页面地址不可用";
    src.title = "解析结果里的地址不是 http/https 链接，已拦下";
  }
  const img = ref("thumb");
  const thumb = safeHref(p.thumbnail);
  if (thumb) {
    img.src = thumbURL(thumb);
    img.onerror = () => img.remove();
  } else img.remove();

  const win = ref("window");
  const w = p.window || {};
  win.textContent = w.note || "未判定";
  if (w.complete === false) win.classList.add("warn");
  if (w.checked === false && w.complete === null) win.classList.add("warn");

  // 流水线：解析这一段已完成
  // 直播间的主动作是「开始录制」，不是「取这一期」（这一期是点播的量词）。
  if (p.is_live) ref("dl").textContent = "开始录制";
  ref("pipe").append(...pipeFakeDone());

  const gates = ref("gating");
  (p.gating || []).forEach(g => {
    // 只有带 action 的才做成能点的：`login` 那颗跳设置页，其余（如 quality_locked）
    // 是一句说明，以前也渲染成 button，结果长得能点、点了没反应。
    const clickable = g.action === "login";
    const b = el(clickable ? "button" : "div", "gate" + (g.code === "quality_locked" ? " info" : ""), g.text);
    b.title = g.advice || "";
    if (clickable) b.onclick = () => goView("settings");
    gates.append(b);
  });

  const presets = p.presets || state.presets || {};
  if (!presets[state.preset]) state.preset = "best";
  const pills = ref("presets");
  Object.entries(presets).forEach(([k, label]) => {
    const b = el("button", "preset" + (k === state.preset ? " on" : ""), label);
    b.type = "button";
    // 画质档是"选一档"的按下态，底色之外要说出来（与 langchip 同一条纪律）。
    b.setAttribute("aria-pressed", String(k === state.preset));
    b.title = k === "best" ? "这条链接能取到的最高画质" :
      k === "audio" ? "只取音轨" : `最高 ${label}，4K 源也能降到这一档`;
    b.onclick = () => {
      state.preset = k;
      $$("button[aria-pressed]", pills).forEach(x => x.setAttribute("aria-pressed", "false"));
      b.setAttribute("aria-pressed", "true");
      $$(".preset", pills).forEach(x => x.classList.toggle("on", x === b));
    };
    pills.append(b);
  });

  const fmts = ref("formats");
  (p.formats || []).forEach(f => {
    const row = el("div", "fmt");
    row.append(el("span", "", f.label || f.format_id));
    row.append(el("span", "", `${f.detail}${f.size && f.size !== "—" ? " · " + f.size : ""}`));
    fmts.append(row);
  });
  const fmtBtn = ref("fmtBtn");
  const syncFmtAria = () => fmtBtn.setAttribute("aria-expanded", String(!fmts.hidden));
  fmtBtn.onclick = () => { fmts.hidden = !fmts.hidden; syncFmtAria(); };
  syncFmtAria();   // 折叠态是 HTML 里定的，这里跟着算一次，别写死
  const pl = ref("playlist");
  pl.checked = !!p.playlist;
  ref("plRow").hidden = !(p.playlist_count > 1);
  // 直播起点：能回溯到开播那一刻的站点才给「从开头」这个按钮；取不到的站点
  // 不摆假按钮，只写清楚会录到哪一段，免得以为前面漏掉的能补上。
  const liveRow = ref("liveRow");
  if (p.is_live) {
    liveRow.hidden = false;
    const dvr = p.live_cap === "dvr";
    const pw = p.window || {};
    const rewind = pw.rewind || "";
    const lsStart = ref("lsStart");
    const lsNow = ref("lsNow");
    const mode = ref("lsMode");
    const note = ref("liveNote");
    // 「从开头」这颗按钮按**这条流的清单证据**给，不给兑现不了的选项：
    //   yes  清单序号还接近 0（或已经 ENDLIST）→ 窗口够得到开播那一刻
    //   no   序号已经很大 → 开头那段滚出回放窗口了
    //   ""   清单里根本没有 MEDIA-SEQUENCE 这一行 / 没取到清单 → 不知道
    // 不知道的时候也只给实时录制：猜"能"的后果是重下一整段从没要的内容，
    // 猜错的成本由用户付；站点能力表只说明"这类站支持回溯"，不能替这条流做主。
    if (dvr && rewind === "yes") {
      const pick = v => {
        state.fromStart = v;
        lsStart.classList.toggle("on", v);
        lsNow.classList.toggle("on", !v);
      };
      lsStart.onclick = () => pick(true);
      lsNow.onclick = () => pick(false);
      pick(true);
      mode.hidden = true;
      // Twitch 的「从开头」靠本场回放（VOD），不是清单窗口序号；说明照实写。
      note.textContent = p.platform === "Twitch"
        ? "能从开头补录（走本场回放；回放未生成时会自动从现在起录）"
        : "清单显示窗口够得到开播那一刻，能从开头补全";
    } else {
      lsStart.hidden = true;
      lsNow.hidden = true;
      state.fromStart = false;
      mode.hidden = false;
      if (!dvr) {
        // 原话是「这个站点只能从点开始的那一刻录」—— "从点开始"读起来就像
        // "从开头"，10-30 他就据此以为实时录制没了。文案要说"从现在这一刻起"。
        // 已结束的 Space 回放不是"从当下起"：整场都在，直接说清录的是完整回放。
        note.textContent = (p.gating || []).some(g => g.code === "space_replay")
          ? "这场已经结束，录的是完整回放，会从头录到尾"
          : "这个站点录不到已经播过的部分，只会存下从现在起的内容";
      } else if (rewind === "no") {
        note.textContent = `开头已经滚出回放窗口（约 ${pw.seq || 0} 段之前），只能从现在这一刻起录`;
      } else {
        note.textContent = "没能从清单确认能不能回到开播，先只给实时录制";
      }
    }
    // 画面和声音分成两条流的直播（niconico 生放送）：以前中途结束只能拿到无声
    // 画面，必须入队前说清楚（10-30 实测 lv351698550）。现在走"ffmpeg 直吃
    // master 清单"的第二条通路把两轨同时录下来（§7.1），这条提示改成说明现状：
    // 两轨会一起录，密钥要该站登录态，没 cookies 时会失败而不是悄悄无声。
    if (p.split_tracks) {
      note.textContent += "｜这场的画面与声音是两条分开的流，会按站点最高档同时录下两条（选「仅音频」就只录声音）；录制要用这站的登录态，没导入 cookies.txt 时会录不动";
    }
  } else {
    state.fromStart = false;
  }

  const dl = ref("dl");
  dl.onclick = async () => {
    if (dl.disabled) return;
    // 「取这一期」以前没有 catch：同一场直播重复入队时后端回 409，中文原因就在
    // 响应里，但页面只表现为按钮按下去没反应。现在把那句话送到人眼前，
    // 并在等待期间锁住按钮，免得手快连点两次。
    const label = dl.textContent;
    dl.disabled = true;
    dl.textContent = "入队中…";
    try {
      await submit(p, pl.checked, state.fromStart);
    } catch (e) {
      toast(e.message, "bad");
    } finally {
      dl.disabled = false;
      dl.textContent = label;
    }
  };
  box.innerHTML = "";
  box.append(node);
}

async function submit(p, playlist, fromStart) {
  const body = {
    url: p.source_url, preset: state.preset, playlist: !!playlist,
    from_start: !!fromStart && !!p.is_live,
    preview: {
      title: p.title, creator: p.creator, platform: p.platform, duration: p.duration,
      duration_sec: p.duration_sec, published: p.published, source_url: p.source_url,
      id: p.id, window: p.window, thumbnail: p.thumbnail,
      // 防撞的另一半判据：LiveCollision 按 id 或规范化页面地址认同一场直播，
      // 漏传 webpage_url 时 id 为空的直播就只剩一条判据（RequeueLive 一直带着它）。
      webpage_url: p.webpage_url || "",
      // 这三项以前都没传，后果有两个：队列里认不出这是直播（只能显示一个永远
      // 不动的百分比），以及靠 PO token 才解析成功的链接在下载时丢掉救援参数，
      // 表现成「明明解析出来了，一下载就报要登录」。
      is_live: !!p.is_live, live_status: p.live_status || "",
      live_cap: p.live_cap || "", pot_skip: !!p.pot_skip,
      // 分轨直播的两个判据必须一起回传：engine 的 ffmpeg 通路只看任务自己的
      // Meta，不重新解析。漏了就会退回 yt-dlp 的 bv*+ba/b，直播里音频那一步
      // 永远轮不到，最后只剩无声画面（10-30 13:14 实测 lv351695531）。
      split_tracks: !!p.split_tracks, manifest: p.manifest || "",
    },
  };
  const d = await api("/api/tasks", { method: "POST", body: JSON.stringify(body) });
  upsert(d.task);
  goView("queue");
}

/* ---------- 批量入队 ---------- */
// 面板的开合状态要写进 aria-expanded：读屏里这两颗「批量粘贴」按钮得说得出
// 「已展开 / 未展开」，不然按下去只是屏幕上多出一块，听不出发生了什么。
function syncBatchA11y() {
  const open = !$("#batchPanel").hidden;
  ["#btnBatchOpen", "#btnBatchOpen2"].forEach(s => {
    const b = $(s);
    if (!b) return;
    b.setAttribute("aria-expanded", open ? "true" : "false");
  });
}

// 批量面板有两个入口：队列工具条那颗「批量粘贴」和取材页那句「批量粘贴多个链接」。
// 以前一个只开不合、一个开关切换 —— 同一件事两种行为，点过一次就会记住"那颗关不掉"。
// 现在共用一个 toggle，两处行为一致（aria-expanded 由 syncBatchA11y 统一刷）。
function toggleBatch() {
  const p = $("#batchPanel");
  if (!p.hidden) {
    p.hidden = true;
    syncBatchA11y();
    return;
  }
  p.hidden = false;
  goView("queue");
  $("#batchText").focus();
  syncBatchA11y();
}
$("#btnBatchOpen").addEventListener("click", toggleBatch);
$("#btnBatchOpen2").addEventListener("click", toggleBatch);
$("#btnBatchClose").addEventListener("click", () => { $("#batchPanel").hidden = true; syncBatchA11y(); });

$("#btnBatchSubmit").addEventListener("click", async () => {
  const text = $("#batchText").value;
  const lines = text.split(/\r?\n/).map(s => s.trim()).filter(Boolean);
  if (!lines.length) { toast("先粘贴链接", "bad"); return; }
  // 去重：UI 承诺过"重复会被忽略"（index.html），后端却照单全收——同一条链接
  // 粘两次就是两个下载。保序去重，数量对不上从源头就杜绝。
  const seen = new Set();
  const uniq = lines.filter(l => { const k = l.toLowerCase(); if (seen.has(k)) return false; seen.add(k); return true; });
  const btn = $("#btnBatchSubmit");
  btn.disabled = true;
  try {
    const d = await api("/api/tasks/batch", {
      method: "POST", body: JSON.stringify({ urls: uniq, preset: state.preset })
    });
    (d.tasks || []).forEach(upsert);
    const rejected = d.rejected || [];
    const parts = [`入队 ${(d.tasks || []).length} 条`];
    // 被拒的行要说清是哪条、为什么——只报数量等于让人挨个猜。正文至少点出第一条，
    // 完整清单留在悬停提示里（行数一多正文放不下）。
    if (rejected.length) parts.push(`跳过 ${rejected.length} 条（第一条：${rejected[0]}）`);
    if (seen.size !== lines.length) parts.push(`去重 ${lines.length - seen.size} 条`);
    if (d.truncated) parts.push(`超出上限，只收了前 ${d.tasks.length + rejected.length} 条`);
    $("#batchNote").textContent = parts.join("，");
    if (rejected.length) {
      $("#batchNote").title = rejected.join("\n");
    } else {
      $("#batchNote").removeAttribute("title");
    }
    $("#batchText").value = "";
    renderTasks();
  } catch (e) {
    $("#batchNote").textContent = e.message;
  }
  btn.disabled = false;
});

/* ---------- 队列 ---------- */
function upsert(t) {
  if (!state.tasks.has(t.id)) state.order.unshift(t.id);
  state.tasks.set(t.id, t);
  renderTasks();
}

let raf = 0;
/* 每张卡片记住它上次渲染时的数据指纹。
   下载中每 2 秒就有一条进度 SSE 进来，旧写法无差别地把整个列表推倒重建：
   台账最多留 400 条，那就是每 2 秒重建 400 张卡片、上万 DOM 节点，
   而且把人家正展开的「看日志」和折叠着的路径一起收回 —— 展开两秒就自己关上。
   数据没变的卡片直接复用原节点，只有真变了的那张才重画。 */
const cardCache = new Map();
// 卡片上由用户控制的开合状态。存在这里，节点被重画时才还得回去。
const cardUI = new Map();

function uiOf(id) {
  let u = cardUI.get(id);
  if (!u) { u = { log: false, dest: false }; cardUI.set(id, u); }
  return u;
}

/* 日志按需推送的客户端信号：后端只给"声明了在看"的那条 SSE 连接推 log 事件。
   声明跟卡片的真实开合走 —— 开关切换、卡片被清掉（prune/清空）都要对一遍账。
   展开时顺手拉一次 /api/tasks：没订阅的那段时间里错过的日志尾巴得补回来。 */
function logWatchDesired() {
  for (const u of cardUI.values()) if (u.log) return true;
  return false;
}
async function syncLogWatch() {
  const on = logWatchDesired();
  if (on === state.logWatchOn || !state.sseID) return;
  state.logWatchOn = on;
  try {
    await api("/api/log-watch", { method: "POST", body: JSON.stringify({ id: state.sseID, on }) });
  } catch { state.logWatchOn = !on; }
}

function renderTasks() {
  const box = $("#tasks");
  const list = state.order.map(id => state.tasks.get(id)).filter(Boolean);
  // 队列空的时候不显示那颗 "0" —— 一个恒为 0 的计数是噪音，不是信号。
  // 有活儿才亮，亮起来才是"进去看看"的理由。
  const actN = list.filter(isActiveTask).length;
  const qc = $("#queueCount");
  qc.textContent = actN;
  qc.hidden = actN === 0;
  if (!list.length) {
    cardCache.clear();
    // 空态文案与 index.html 的静态那份保持同一句（含下一步指引）——第一次
    // renderTasks 就会把它顶掉，两处不同步的话指引永远显示不出来（11-04 实测）。
    box.replaceChildren(el("div", "empty", "还没有任务。去「取材」粘贴一条链接开始。"));
    return;
  }
  const empty = box.querySelector(":scope > .empty");
  if (empty) empty.remove();

  const live = new Set();
  list.forEach((t, i) => {
    live.add(t.id);
    const m = t.meta || {};
    const sig = [
      t.status, t.stage, t.progress, t.recorded_sec, t.bytes, t.bytes_done,
      t.images_total, t.images_done, t.speed, t.eta,
      t.error_code, t.error_text, t.via, t.advice, t.dest, t.duration_sec,
      t.duration, t.live, m.live, t.updated_at, t.log_count,
      Array.isArray(t.log) ? t.log.length : 0,
      m.title, m.cover, m.uploader, t.format_note, t.preset, t.selector
    ].join("\x1f");
    let hit = cardCache.get(t.id);
    if (!hit || hit.sig !== sig) {
      hit = { sig, node: taskCard(t) };
      cardCache.set(t.id, hit);
    }
    const at = box.children[i];
    if (at === hit.node) return;
    if (at && at.classList.contains("task")) box.insertBefore(hit.node, at);
    else box.append(hit.node);
  });
  // 后端删掉的那几条（prune / 删除记录 / 清空列表）连节点带缓存一起摘走。
  cardCache.forEach((hit, id) => {
    if (!live.has(id)) { hit.node.remove(); cardCache.delete(id); }
  });
  while (box.children.length > list.length) box.lastElementChild.remove();
  cardUI.forEach((_, id) => { if (!live.has(id)) cardUI.delete(id); });
  syncLogWatch();
}

function statusLabel(t) {
  return { queued: "排队中", running: "进行中", finished: "已完成", error: "失败",
           canceled: "已取消", interrupted: "被中断", need_attention: "需处理" }[t.status] || t.status;
}

/* ---------- 卡片共用的三件小东西（11-03 去重）----------
   以前六张卡各抄一遍"拼一行元信息"、两张卡各抄一遍错误行、两张库卡各抄一遍路径行。
   抄得多 = 改一处要记得改六处，历史上"单位不统一""缺失文案不一致"都是这么来的。
   ⚠ 这三个函数只搬"怎么拼"，不碰任何 class、顺序与文本 —— DOM 快照逐字节比过。 */

// metaRow：一行元信息。传字符串或 {text, strong} 都吃，空值自动跳过，项之间点一颗 ·。
function metaRow(box, bits) {
  const list = (bits || []).filter(Boolean).map(b => (typeof b === "string" ? { text: b, strong: false } : b))
    .filter(b => b.text);
  list.forEach((b, i) => {
    if (i) box.append(el("span", "", "·"));
    box.append(b.strong ? el("b", "", b.text) : el("span", "", b.text));
  });
  return box;
}

// barEl：进度条。图片集没有字节分母，不确定态看的是"有没有张数"；其余看 progress。
function barEl(t) {
  const noDenom = t.kind === "images" ? !t.images_total : !t.progress;
  const bar = el("div", "bar" + (t.status === "running" && noDenom ? " indet" : ""));
  const fill = el("i");
  fill.style.width = `${t.progress || 0}%`;
  bar.append(fill);
  return bar;
}

// errlineEl：错误两层 —— 结论一行、处置一行。红字里不放 yt-dlp 原文的英文错误码。
function errlineEl(t) {
  if (!t.error_text) return null;
  const e = el("div", "errline");
  e.append(el("div", "why", t.error_text));
  if (t.advice) {
    const fix = el("div", "fix");
    fix.append(el("b", "", "处置："), document.createTextNode(t.advice));
    e.append(fix);
  }
  return e;
}

// libPathEl：库卡底部的路径行。缺失时是一句提示语（不套 <code>，等宽字体难看），
// 图片集那一张说的是"文件夹"，视频那一张说的是"文件"。
function libPathEl(r, missText) {
  const path = el("div", "libpath" + (r.exists ? "" : " miss"));
  if (r.exists) {
    path.append(el("code", "libpath-text", r.output || ""));
  } else {
    const miss = el("span", "libmiss");
    miss.append(el("i", "mi", "!"));
    miss.append(el("span", "mt", missText));
    path.append(miss);
  }
  path.title = r.output || "";
  path.onclick = () => path.classList.toggle("open");
  if (r.output) path.append(pathButtons(r.output));
  return path;
}

// 队列卡「删除记录」按钮：图片集卡与视频卡原来各写了一份，合成一个助手。
// noun 是确认文案里的存货名词（"图片" / "文件"）—— 两份文案唯一会跟着变的词；
// 端点同为 POST /api/tasks/{id}/remove（只从队列移除记录，已存的文件不动）。
// margin-left:auto 把它顶到操作区右端。
function queueDeleteBtn(t, noun) {
  const del = el("button", "btn ghost sm danger", "删除记录");
  del.style.marginLeft = "auto";
  del.title = `从队列移除这条记录（已${noun === "图片" ? "存" : "下载"}的${noun}不受影响）`;
  del.onclick = (e) => {
    e.stopPropagation(); // 视频卡上它并进了路径行，别连带展开/收起路径
    askConfirm(
    "删除这条任务记录？",
    `只从队列列表里移除这条记录，已经${noun === "图片" ? "存下" : "下载完成"}的${noun}不会动。若还在下载，会一并停掉。`,
    () => api(`/api/tasks/${t.id}/remove`, { method: "POST" })
      .then(() => { toast("记录已删除"); refreshTasksOnce().catch(() => {}); })
      .catch(e => toast(e.message, "bad")),
    "删除");
  };
  return del;
}

// 图片集的队列卡：和视频卡同一件外衣（.task / .taskhead / .bar / .tmeta），
// 只是进度按张数算、没有日志与"结束并保存"（图片没有子进程，取消就是不再开下一张）。
function imageSetCard(t) {
  const el2 = el("div", "task");
  el2.dataset.id = t.id;

  const head = el("div", "taskhead");
  head.append(el("span", "t", (t.meta && t.meta.title) || t.url || "图片集"));
  head.append(el("span", `status ${t.status}`, statusLabel(t)));

  const total = t.images_total || 0;
  const done = t.images_done || 0;
  const meta = el("div", "tmeta");
  metaRow(meta, [
    { text: total ? `图片 ${done}/${total}` : "图片", strong: true },
    t.bytes_done ? humanBytes(t.bytes_done) : "",
  ]);

  el2.append(head, barEl(t), meta);

  const imgErr = errlineEl(t);
  if (imgErr) el2.append(imgErr);

  if (t.dest) {
    const d = el("div", "dest open");
    d.append(el("span", "dest-text", t.dest));
    d.title = t.dest;
    d.append(pathButtons(t.dest));
    el2.append(d);
  }

  const acts = el("div", "taskacts");
  if (isActiveTask(t)) {
    const cancel = el("button", "btn ghost sm", "取消");
    cancel.title = "不再下载后面的图；已经存下的保留";
    cancel.onclick = () => api(`/api/tasks/${t.id}`, { method: "DELETE" })
      .then(() => toast("已取消剩下的图片"))
      .catch(e => toast(e.message, "bad"));
    acts.append(cancel);
  }
  // 删除记录与视频卡同一套（只从队列移除，已存的文件不动）。
  acts.append(queueDeleteBtn(t, "图片"));
  if (acts.children.length) el2.append(acts);
  return el2;
}

function taskCard(t) {
  if (t.kind === "images") return imageSetCard(t);
  const el2 = el("div", "task");
  el2.dataset.id = t.id;

  const head = el("div", "taskhead");
  const title = el("span", "t", (t.meta && t.meta.title) || t.url);
  head.append(title);
  if (t.via) {
    const v = el("span", "via", "浏览器通道");
    v.title = "下载失败后自动改用浏览器重试";
    head.append(v);
  }
  const st = el("span", `status ${t.status}`, statusLabel(t));
  head.append(st);

  const live = !!(t.meta && t.meta.live);
  const meta = el("div", "tmeta");
  // 「下载中」与右侧「进行中」胶囊同一句话——重复表态（11-22 运行卡实测）；
  // 其余阶段（正在合并/转封装/结束保存）是胶囊说不了的新信息，保留。空 stage 不占位。
  const bits = [];
  // 直播的忙态阶段是「录制中」，与「下载中」同款重复——一并挡掉。
  if (t.stage && !(t.status === "running" && (t.stage === "下载中" || t.stage === "录制中"))) {
    bits.push({ text: t.stage, strong: true });
  }
  if (t.status !== "queued") {
    if (live) {
      // 直播没有分母，百分比永远不动 —— 直接把「录了多久、落盘多少」写在最前面。
      // 刚起的一两秒两个数都还是 0，那会儿不显示，免得闪一个「已录 0 秒 · 0 B」。
      if (t.recorded_sec > 0 || t.bytes_done > 0) {
        bits.push({ text: `已录 ${humanDur(t.recorded_sec)} · ${humanBytes(t.bytes_done)}`, strong: true });
      }
      // 有终点的直播（已结束的 X Space 回放等）带总时长，progress 是真进度；
      // 还在播的直播没有分母，progress 恒为 0，这里不显示。
      if (t.progress > 0 && t.status !== "finished") {
        bits.push({ text: `${t.progress.toFixed(1)}%`, strong: false });
      }
      // 磁盘预估：直播没有终点，唯一能提前知道的是"照这个码率一小时吃多少"。
      // 头 30 秒样本太小，算出来的 G/小时会离谱地上蹿下跳，那会儿先不显示。
      if (t.recorded_sec > 30 && t.bytes_done > 0 && t.status === "running") {
        const perHour = t.bytes_done / t.recorded_sec * 3600;
        bits.push({ text: `≈ ${(perHour / 1e9).toFixed(1)} G/小时`, strong: false });
      }
    } else {
      // 生放送外置下载器有时拿不到分母，硬写 0.0% 会让人以为卡住了。
      // 已完成的卡不写百分比：满格绿条 + 「已完成」胶囊已说过两次（11-22 卡片审查）。
      if (t.status !== "finished") {
        bits.push({ text: t.progress ? `${t.progress.toFixed(1)}%` : "百分比未知", strong: false });
      }
      if (t.bytes_done) bits.push({ text: humanBytes(t.bytes_done), strong: false });
    }
  }
  // 已完成的卡不再显示速度与「剩 00:00」——完结后的无用信息（11-22 用户口径：
  // 卡片信息一眼不麻烦）。
  if (t.speed && t.status !== "finished") bits.push({ text: t.speed, strong: false });
  if (t.eta && t.status !== "finished") bits.push({ text: `剩 ${t.eta}`, strong: false });
  if (t.meta && t.meta.duration) bits.push({ text: `片长 ${t.meta.duration}`, strong: false });
  if (t.verify_note && (t.stage || "").includes("手动")) bits.push({ text: t.verify_note, strong: false });
  if (t.attempt > 1) bits.push({ text: `第 ${t.attempt} 次尝试`, strong: false });
  metaRow(meta, bits);

  el2.append(head, pipeEl(t), barEl(t), meta);

  const taskErr = errlineEl(t);
  if (taskErr) el2.append(taskErr);
  let destRow = null;
  if (t.dest) {
    // 路径文本单独一层做省略，按钮固定在行尾 —— 以前按钮排在文本流里，
    // 路径一长就被 overflow 连着省略号一起吃掉，复制入口直接消失。
    const d = el("div", "dest");
    destRow = d;
    d.append(el("span", "dest-text", t.dest));
    d.title = t.dest + "（点击展开/收起）";
    const ui = uiOf(t.id);
    if (ui.dest) d.classList.add("open");
    d.onclick = () => {
      d.classList.toggle("open");
      ui.dest = d.classList.contains("open");
    };
    d.append(pathButtons(t.dest));
    el2.append(d);
  }

  const acts = el("div", "taskacts");
  if (isActiveTask(t)) {
    // 直播录制需要的是「到此为止，把录下来的留下」，而不是「取消」。
    // 取消只停进程，半成品还是 .part，既不能播也不会进素材库。
    const fin = el("button", "btn primary sm", "结束并保存");
    fin.title = live
      ? "停止录制，把已录下的片段转成可播放的文件并留在素材库（不做完整重编码）"
      : "停止下载，把已写下的片段转成可播放的文件保留下来";
    // 后端最多等 90 秒（FinishAndWait 的预算）才回话，这期间进度推送会重建
    // 变化的那张卡。所以"正在结束"必须记在 state.finishing 里，而不是只写在这颗
    // 按钮上：重建出来的新按钮照它 repaint 成禁用态，人才不会以为没生效又点一次。
    // 「继续录制」与它共用同一份忙态：保存进行中再点续录同样没意义（§7.4）。
    // 这颗只对直播存在：点播的"接着下"由「重试」负责，以前在这里白造一颗
    // 再在 1031 行丢掉，等于每次重画都新建一个没人用的按钮对象。
    let cont = null;
    if (live) {
      cont = el("button", "btn sm", "继续录制");
      cont.title = "先保存这一段（转成 mp4），然后马上从现在起录下一段 标题-p2";
      cont.onclick = () => {
        if (state.finishing.has(t.id)) return;
        state.finishing.add(t.id);
        paintBusy();
        api(`/api/tasks/${t.id}/continue`, { method: "POST" })
          .then(d => {
            if (d.ok) toast("已保存这一段，下一段开始录了");
            else if (d.pending) toast(d.note || "这一段还在转封装，稍后再点「继续录制」", "warn");
            else toast(d.note || d.error || "没能保存这一段", "bad");
          })
          .catch(e => toast(e.message, "bad"))
          .finally(() => {
            state.finishing.delete(t.id);
            refreshTasksOnce().catch(() => {});
          });
      };
    }
    const paintBusy = () => {
      const busy = state.finishing.has(t.id);
      fin.disabled = busy;
      fin.textContent = busy ? "正在结束…" : "结束并保存";
      if (cont) {
        cont.disabled = busy;
        cont.textContent = busy ? "正在保存…" : "继续录制";
      }
    };
    paintBusy();
    fin.onclick = () => {
      if (state.finishing.has(t.id)) return;
      state.finishing.add(t.id);
      paintBusy();
      api(`/api/tasks/${t.id}/finish`, { method: "POST" })
        .then(d => {
          if (d.ok) toast(d.note || "已结束并保存");
          else toast(`${d.error || "没能保存"}${d.note ? " ｜ " + d.note : ""}`, "bad");
        })
        .catch(e => toast(e.message, "bad"))
        .finally(() => {
          state.finishing.delete(t.id);
          refreshTasksOnce().catch(() => {});
        });
    };
    // 「停止」与「停止并清残留」合成一颗。两件事的差别只有"半成品留不留"，而这在
    // 确认框里说一次就懂了；常驻两颗长得很像的按钮（其中一颗还是红色，看着像主
    // 操作）只会让人先点错再后悔。焦点默认落在「先不停」上（askChoices 认 ghost）。
    const cancel = el("button", "btn ghost sm", "停止");
    cancel.title = "停掉下载；半成品留不留，点下去会问你一句";
    const stopOnly = () => api(`/api/tasks/${t.id}`, { method: "DELETE" })
      .then(() => {
        toast("已停止下载，半成品保留");
        refreshTasksOnce().catch(() => {});
      })
      .catch(e => toast(e.message, "bad"));
    const stopAndClean = () => api(`/api/tasks/${t.id}/cancel-clean`, { method: "POST" })
      .then(d => toast(d.removed ? `已停止，清理 ${d.removed} 个残留` : "已停止，没有需要清理的残留"))
      .catch(e => toast(e.message, "bad"));
    cancel.onclick = () => askChoices(
      "停止这条任务？",
      "已完成的成品不受影响。半成品（.part 与分片）留着还是删掉由你选：留着下次同一条链接还能续传。",
      [
        { label: "停止，保留半成品", cls: "btn sm", onClick: stopOnly },
        { label: "停止，删掉半成品", cls: "btn sm danger", onClick: stopAndClean },
        { label: "先不停", cls: "btn ghost sm" },
      ]);
    acts.append(fin, ...(cont ? [cont] : []), cancel);
  } else {
    if (["error", "canceled", "interrupted"].includes(t.status)) {
      const retry = el("button", "btn primary sm", "重试");
      retry.title = "用同样的画质设置重新取一次，不必重新解析";
      retry.onclick = (e) => {
        e.stopPropagation(); // 并入路径行后，点重试别连带展开/收起路径
        api(`/api/tasks/${t.id}/retry`, { method: "POST" })
          .then(() => toast("已重新入队"))
          .catch(e => toast(e.message, "bad"));
      };
      acts.append(retry);
    }
    // 断流后自动保存的卡片（need_attention）和已结束/已取消的直播卡片，正事都是
    // "接着往下录"，走的是同一个 /again，所以共用一颗按钮、一个名字。
    // 以前需处理那张叫「继续录制」，而那是进行中卡片上另一颗按钮（切一刀再开下一段，
    // 走 /continue）的名字 —— 两个动作挤在一个词上，最容易点错。
    if (t.status === "need_attention" ||
      (live && ["finished", "canceled", "interrupted"].includes(t.status))) {
      acts.append(againButton(t));
    }
  }
  // 日志相关合成一颗：卡片上常驻「看日志」+「导出日志」两颗按钮，其实导出只在
  // 排障的那几次里用得上。现在展开面板里再给导出与复制，卡片上只留一个开关。
  // 看日志对进行中的任务同样有用 —— 排障恰恰发生在录制和下载中，不再只留给已结束
  // 的卡片。展开状态记在 cardUI 上：下载中的卡片每 2 秒就要重画一次，只写节点属性
  // 的话，人刚点开日志就被一次进度刷新关回去了。
  if ((t.log || []).length) {
    const tg = el("button", "btn ghost sm", "日志");
    const ui = uiOf(t.id);
    const box = el("div", "logbox");
    box.hidden = !ui.log;
    // 别叫 bar —— 上面那个进度条已经占了这名字，同名遮蔽出过事，改名分清楚
    const logbar = el("div", "logbar");
    const exp = el("button", "btn ghost sm", "导出 .log");
    exp.title = "把这条任务的完整输出存成 .log 文件，方便排障";
    exp.onclick = () => exportLog(t);
    const cp = el("button", "btn ghost sm", "复制");
    cp.onclick = async () => {
      if (await copyText((t.log || []).join("\n"))) toast("日志已复制");
    };
    logbar.append(exp, cp);
    box.append(logbar, el("div", "log", t.log.join("\n")));
    tg.textContent = ui.log ? "收起日志" : "日志";
    tg.setAttribute("aria-expanded", String(ui.log)); // 读屏要能报这颗开关的开合
    tg.onclick = (e) => {
      e.stopPropagation(); // 并入路径行后，点日志别连带触发路径展开
      ui.log = !ui.log;
      box.hidden = !ui.log;
      tg.textContent = ui.log ? "收起日志" : "日志";
      tg.setAttribute("aria-expanded", String(ui.log));
      syncLogWatch();
      // 必须带 catch：日志面板刚展开、服务又正好断开时，这里是未捕获的 rejection
      if (ui.log) refreshTasksOnce().catch(() => {});
    };
    acts.append(tg);
    el2.append(box);
  }

  // 只有排队中的任务能拖动，正在下载的重排没有意义。
  if (t.status === "queued") {
    el2.draggable = true;
    el2.classList.add("draggable");
    // 光靠 `cursor:grab` 没人看得出这里能拖（10-30 用户原话：「没有一个卡片能拖拽，
    // 我不知道是什么拖拽」）。排队卡片上要有一个看得见的把手和一句话。
    const grip = el("span", "grip", "⠿ 拖动改顺序");
    grip.title = "排队中的任务：按住拖到另一张排队卡片上，可以改下载顺序（正在下载的不能拖）";
    el2.prepend(grip);
    el2.addEventListener("dragstart", () => { state.dragID = t.id; el2.classList.add("dragging"); });
    el2.addEventListener("dragend", () => { state.dragID = ""; el2.classList.remove("dragging"); });
    el2.addEventListener("dragover", e => { e.preventDefault(); el2.classList.add("drop-target"); });
    el2.addEventListener("dragleave", () => el2.classList.remove("drop-target"));
    el2.addEventListener("drop", e => {
      e.preventDefault();
      el2.classList.remove("drop-target");
      const from = state.dragID;
      if (!from || from === t.id) return;
      api("/api/tasks/reorder", {
        method: "POST", body: JSON.stringify({ ids: [from, t.id] })
      }).then(() => refreshTasksOnce()).catch(err => toast(err.message, "bad"));
    });
  }

  // 单项删除：从队列移除这条记录，构造与图片集卡共用 queueDeleteBtn。
  acts.append(queueDeleteBtn(t, "文件"));

  // 动作挂载分两态（11-22 卡片审查）：完成/取消/中断 = 并入产物路径行
  // （没有主操作，省一行）；运行/出错/需处理的主操作（结束保存/重试/再录一段）
  // 要显眼，留独立动作行。没有产物路径的回落独立行。
  const inlineActs = !isActiveTask(t) && !!t.dest &&
    ["finished", "canceled", "interrupted"].includes(t.status);
  if (!inlineActs) {
    if (acts.children.length) el2.append(acts);
  } else {
    destRow.append(...acts.children);
  }
  return el2;
}

function exportLog(t) {
  const stamp = (t.created_at || "").replace(/[: ]/g, "-");
  const lines = [`# ${t.meta && t.meta.title ? t.meta.title : t.id}`, `# 链接：${t.url}`,
    `# 提交：${t.created_at || "—"}　结束：${t.finished_at || "—"}`,
    `# 状态：${statusLabel(t)}　档位：${t.selector}${t.via ? "　通道：浏览器" : ""}`, ""];
  if (t.error_code) lines.push(`# 错误码：${t.error_code}`, `# 说明：${t.error_text || ""}`, `# 处置：${t.advice || ""}`, "");
  lines.push(...(t.log || []));
  const blob = new Blob([lines.join("\n")], { type: "text/plain;charset=utf-8" });
  const a = el("a");
  a.href = URL.createObjectURL(blob);
  a.download = `取材日志_${t.id}${stamp ? "_" + stamp : ""}.log`;
  a.click();
  setTimeout(() => URL.revokeObjectURL(a.href), 5000);
  toast("日志已导出");
}

// 剪贴板只走这一条路。页面在后台时 navigator.clipboard 会拒绝，所以调用方要么
// 在还持有焦点时点（正常操作就是这样），要么接受 false 自己决定怎么说。
async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch (e) {
    toast("复制失败：" + ((e && e.message) || "浏览器拒绝了剪贴板访问"), "bad");
    return false;
  }
}

function openFolder(path) {
  api("/api/open-folder", { method: "POST", body: JSON.stringify({ path }) })
    .catch(err => toast(err.message, "bad"));
}

function pathButtons(path) {
  const wrap = el("span", "pathbtns");
  const cp = el("button", "copy", "复制路径");
  cp.onclick = e => {
    e.stopPropagation();
    // 以前这句 .then 之后就没有然后了：成功了「已复制」永远挂在那儿不恢复。
    copyText(path).then(ok => {
      if (!ok) return;
      cp.textContent = "已复制";
      setTimeout(() => { if (cp.isConnected) cp.textContent = "复制路径"; }, 1800);
    });
  };
  const of = el("button", "copy", "打开所在文件夹");
  of.onclick = e => { e.stopPropagation(); openFolder(path); };
  wrap.append(cp, of);
  return wrap;
}

// 「再录一段」= 拿原来那次解析的结果直接再开一路录制，不重粘链接。之所以不让他
// 重粘：重新解析恰恰是最容易被 "Sign in to confirm you're not a bot" 挡下来的那
// 一步 —— 刚录完一场却因为解析被挡而接不上，最亏。
// 卡片上它是唯一的动作时才用实心；旁边还站着「重试」就退回幽灵按钮，两颗实心
// 并排会让人不知道先点哪个。
function againButton(t) {
  const solo = t.status === "need_attention" || t.status === "finished";
  const b = el("button", (solo ? "btn primary" : "btn ghost") + " sm", "再录一段");
  b.title = "用原来那次解析的结果直接再开一路录制，不再重新解析链接；已保存的片段不受影响";
  b.onclick = (e) => {
    e.stopPropagation(); // 并入路径行后，点「再录一段」别连带展开/收起路径
    api(`/api/tasks/${t.id}/again`, { method: "POST" })
    // 后端失败一律 writeErr（409 / 队列满 429，见 handleRecordAgain）→ 走 catch
    // 显示服务端的 detail；200 时 ok 恒为 true，原先那个失败文案的分支不可达。
    .then(() => toast("已重新入队，接着录"))
    .catch(e => toast(e.message, "bad"))
    .finally(() => refreshTasksOnce().catch(() => {}));
  };
  return b;
}

/* ---------- 队列操作 ---------- */
// 「清除已结束」和「清空列表」以前并排放：后者是前者的超集，站在按钮前分不清该点
// 哪个。合成一颗，进来先选粒度 —— 原来也是点一下再过一次确认，点击数没变。
$("#btnClearRows").addEventListener("click", () => {
  askChoices(
    "清除列表里的条目？",
    "两种都不动已下载的文件，正在下载的任务两种都保留。",
    [
      { label: "只清已结束", cls: "btn sm", onClick: pruneRows },
      { label: "连排队一起清", cls: "btn sm danger", onClick: clearRows },
      { label: "取消", cls: "btn ghost sm" },
    ]);
});

async function pruneRows() {
  try {
    const d = await api("/api/tasks/prune", { method: "POST" });
    await refreshTasksOnce();
    toast(`已清除 ${d.removed} 条，保留 ${d.kept} 条`);
  } catch (e) { toast(e.message, "bad"); }
}

async function clearRows() {
  try {
    const d = await api("/api/tasks/clear", { method: "POST" });
    state.tasks.clear();
    state.order = [];
    await refreshTasksOnce();
    toast(d.kept ? `已清空 ${d.removed} 条，保留 ${d.kept} 条正在下载` : `已清空 ${d.removed} 条`);
  } catch (e) { toast(e.message, "bad"); }
}

function syncPauseButton() {
  const b = $("#btnPause");
  if (!b) return;
  b.textContent = state.paused ? "继续队列" : "暂停队列";
}

$("#btnPause").addEventListener("click", async () => {
  const path = state.paused ? "/api/tasks/resume" : "/api/tasks/pause";
  try {
    const d = await api(path, { method: "POST" });
    state.paused = !!d.paused;
    syncPauseButton();
    // 顶栏「队列已暂停」胶囊与状态必须跟着变：以前只在下次进设置/维护页 loadEnv
    // 才刷新，在队列页点继续之后旧胶囊还挂着，看起来像没恢复。
    loadEnv().catch(() => {});
    toast(state.paused ? "队列已暂停，正在下载的不受影响" : "队列已继续");
  } catch (e) { toast(e.message, "bad"); }
});

/* ---------- 素材库 ---------- */
// 一条目一文件夹之后，成品自己的路径就是分类：<根>/图|纯视频|直播录制/<站点>/<标题> [id]/文件。
// 所以分组不另存一份索引 —— 从路径读，读到什么就是什么，不会出现"索引和磁盘不一致"。
const LIB_CATS = ["图", "纯视频", "直播录制"];

function libCategory(p) {
  const parts = (p || "").split(/[\\/]+/).filter(Boolean);
  for (let i = parts.length - 2; i >= 0; i--) if (LIB_CATS.includes(parts[i])) return parts[i];
  return "";
}

// libGroupKey 返回成品所在的条目目录；返回空表示"不分组"。
//
// 判据是目录名带 [id]（视频/直播的条目夹）或在 图 分类之下（图片夹本来就是一条目一夹）。
// 老形状（文件直接躺在输出根或分类夹下）一律不分组 —— 把一堆互不相关的旧成品塞进
// 同一张"未命名"卡，比不分组更糟。
function libGroupKey(p) {
  const parts = (p || "").split(/[\\/]+/).filter(Boolean);
  const cat = libCategory(p);
  if (!cat || parts.length < 2) return "";
  const dir = parts[parts.length - 2];
  if (LIB_CATS.includes(dir)) return "";
  if (cat === "图") return parts.slice(0, -1).join("/");
  return /\[[^\]]+\]$/.test(dir) ? parts.slice(0, -1).join("/") : "";
}

// libPartNo 从文件名读片号（标题-p2.mp4 → 2），读不到回 0。
// 先剥掉扩展名再锚定结尾：直接拿 `[^.]*$` 去试会被 `.mp4` 里那个点卡死（写过一次，
// 结果所有分片都读成 0、折叠卡上的 p1–p6 那行直接变成"分片"）。
function libPartNo(p) {
  const name = ((p || "").split(/[\\/]+/).pop() || "").replace(/\.[^.]*$/, "");
  const m = /-p(\d+)$/.exec(name);
  return m ? Number(m[1]) : 0;
}

// 切页、手动刷新、任务完成可能重叠，只让最新请求更新列表或报错。
async function loadLibrary() {
  const request = ++state.libRequest;
  try {
    const d = await api("/api/files");
    if (request !== state.libRequest) return;
    state.libRecords = d.records || [];
    state.libTotal = d.total ?? state.libRecords.length;
    renderLibrary();
  } catch (e) {
    if (request !== state.libRequest) return;
    state.libRecords = [];
    state.libTotal = 0;
    renderLibrary();
    const box = $("#library");
    // 停在"加载中…"最骗人：他会以为还在转。给一句实话说读不到（F-5）。
    if (box) box.replaceChildren(el("div", "empty", "素材库没读到：" + e.message));
    toast("素材库没读到：" + e.message, "bad");
  }
}

function renderLibrary() {
  const box = $("#library");
  const records = state.libRecords || [];
  const cnt = $("#libraryCount");
  if (cnt) cnt.textContent = state.libTotal > records.length
    ? `共 ${state.libTotal} 条出处记录，当前仅显示和搜索最近 ${records.length} 条`
    : `${records.length} 条出处记录`;
  renderLibFilter(records);
  if (!records.length) {
    box.innerHTML = '<div class="empty">还没有成品。在「取材」入队的下载完成后会出现在这里。</div>';
    return;
  }
  const shown = records.filter(r => {
    // 归一要和计数处（renderLibFilter）一致：无分类记录进「其他」，裸 libCategory
    // 返回 ""，永远比不中 "其他"，点「其他 N」chip 会得到一个空列表。
    if (state.libCat && (libCategory(r.output) || "其他") !== state.libCat) return false;
    const q = (state.libQuery || "").toLowerCase();
    if (!q) return true;
    // 子串匹配、大小写不敏感：标题 / 发布者 / 平台，哪个字段含都算命中。
    return [r.title, r.creator, r.platform].some(v => (v || "").toLowerCase().includes(q));
  });
  if (!shown.length) {
    box.innerHTML = `<div class="empty">${state.libQuery ? "没有匹配这个关键词的成品。" : "这一类下还没有成品。"}</div>`;
    return;
  }
  // 按后端给的顺序（取用时间倒序）走一遍，同一目录的分片收进同一组；组在它第一片
  // 出现的位置展开，不会把时间序打乱。
  const groups = new Map();
  const order = [];
  shown.forEach(r => {
    const key = libGroupKey(r.output || "");
    if (!key) { order.push({ key: "", recs: [r] }); return; }
    let g = groups.get(key);
    if (!g) { g = { key, recs: [] }; groups.set(key, g); order.push(g); }
    g.recs.push(r);
  });
  box.innerHTML = "";
  order.forEach(g => {
    if (g.key && g.recs.length >= 3) {
      // 他定的口径：三片起才折叠，两片的卡多一次点击纯属添堵。
      const parts = g.recs.slice().sort((a, b) => libPartNo(a.output) - libPartNo(b.output));
      box.append(libSeriesCard(g.key, parts));
    } else {
      g.recs.forEach(r => box.append(r.kind === "images" ? libImageCard(r) : libCard(r)));
    }
  });
}

// 素材库搜索框：节点常驻、只建一次 —— renderLibrary 每次都会走到
// renderLibFilter，要是跟着重建，打一个字焦点和光标就丢一次。
let libSearchEl = null;

function libSearchBox() {
  if (libSearchEl) return libSearchEl;
  libSearchEl = el("input", "langchip");
  libSearchEl.type = "search";
  libSearchEl.placeholder = "搜标题 / 发布者 / 平台…";
  libSearchEl.setAttribute("aria-label", "按标题、发布者或平台筛选素材库");
  // langchip 是给 chip 按钮的手感，借它的边框圆角；指针与宽度按输入框自己的来。
  libSearchEl.style.cursor = "text";
  libSearchEl.style.width = "min(230px, 100%)";
  let libSearchTimer = null;
  libSearchEl.oninput = () => {
    state.libQuery = libSearchEl.value.trim();
    clearTimeout(libSearchTimer);
    libSearchTimer = setTimeout(() => renderLibrary(), 150);
  };
  return libSearchEl;
}

function renderLibFilter(records) {
  const bar = $("#libFilter");
  if (!bar) return;
  // 正在这个框里打字时整行跳过重建：chips 计数只跟分类有关、与搜索词无关，
  // 重建纯属捣乱（搜索框是常驻节点，见 libSearchBox）。
  if (libSearchEl && document.activeElement === libSearchEl) { bar.hidden = false; return; }
  const counts = new Map();
  records.forEach(r => {
    const c = libCategory(r.output) || "其他";
    counts.set(c, (counts.get(c) || 0) + 1);
  });
  const cats = [...LIB_CATS, "其他"].filter(c => counts.has(c));
  // 只清 chip，不动搜索框。有记录就摆搜索框（哪怕只有一类、没有 chip 可摆，
  // 按标题搜照样有用）；一条记录都没有时整行才收。
  for (const n of [...bar.children]) if (n !== libSearchEl) n.remove();
  if (cats.length < 2 && !records.length) { bar.hidden = true; return; }
  bar.hidden = false;
  if (cats.length >= 2) {
    const chip = (label, cat) => {
      const on = state.libCat === cat;
      const b = el("button", "langchip" + (on ? " on" : ""),
        cat ? `${label} ${counts.get(cat) || 0}` : `全部 ${records.length}`);
      b.type = "button";
      b.setAttribute("aria-pressed", String(on));
      b.onclick = () => { state.libCat = cat; renderLibrary(); };
      bar.append(b);
    };
    chip("全部", "");
    cats.forEach(c => chip(c, c));
  }
  bar.append(libSearchBox());
}

// 「原页面」链接（P2-1）：出处记录里存的取材链接（r.source，见 provenance 的写账）。
// 外部数据先过 safeHref 白名单，空就返回 null 让调用方不渲染 —— 摆一颗点不动的
// 「原页面」是空头承诺。三张库卡（视频 / 图片集 / 折叠系列）共用。
function libSourceLink(r) {
  const u = safeHref(r.source);
  if (!u) return null;
  const a = el("a", "link", "原页面");
  a.href = u;
  a.target = "_blank";
  a.rel = "noreferrer";
  return a;
}

function libSeriesCard(key, parts) {
  const head = parts[0];
  const card = el("div", "libcard");
  card.append(libThumbEl(head));

  const body = el("div", "libbody");
  body.append(el("h4", "", head.title || head.source || "（无题）"));

  const bytes = parts.reduce((s, r) => s + (r.bytes || 0), 0);
  const secs = parts.reduce((s, r) => s + (r.duration_sec || 0), 0);
  const nums = parts.map(r => libPartNo(r.output)).filter(Boolean);
  const range = nums.length ? `p${Math.min(...nums)}–p${Math.max(...nums)}` : "分片";
  const kv = el("div", "libkv");
  metaRow(kv, [
    `${parts.length} 片（${range}）`,
    secs ? `共 ${humanDur(secs)}` : "",
    bytes ? humanBytes(bytes) : "",
    head.platform || "",
  ]);
  body.append(kv);

  const sub = el("div", "libsub");
  sub.append(el("span", "", `首个分片取于 ${(head.recorded_at || "—").replace(/:\d\d$/, "")}`));
  body.append(sub);

  const dir = (head.output || "").replace(/[\\/][^\\/]*$/, "");
  const open = el("button", "copy", "打开这个条目的文件夹");
  open.onclick = () => openFolder(dir);

  const list = el("div", "libparts");
  list.hidden = true;
  parts.forEach(r => {
    const row = el("div", "libpart");
    const n = libPartNo(r.output);
    row.append(el("span", "lp-no", n ? `p${n}` : "分片"));
    row.append(el("span", "lp-meta", [
      r.duration ? `录了 ${r.duration}` : "",
      r.bytes ? humanBytes(r.bytes) : "",
      r.quality ? `画质 ${r.quality}` : "",
    ].filter(Boolean).join(" · ") || "—"));
    row.append(pathButtons(r.output));
    if (r.task_id) row.append(libDeleteBtn(r));
    list.append(row);
  });
  const toggle = el("button", "btn ghost sm", `展开这 ${parts.length} 片`);
  // aria-expanded 与 textContent 同步赋值：读屏要能报这颗开关的开合（P1-2）。
  toggle.setAttribute("aria-expanded", "false"); // list 初始 hidden
  toggle.onclick = () => {
    list.hidden = !list.hidden;
    toggle.textContent = list.hidden ? `展开这 ${parts.length} 片` : "收起";
    toggle.setAttribute("aria-expanded", String(!list.hidden));
  };
  const ops = el("div", "libops");
  const src = libSourceLink(head); // 链接取首片的出处；「展开 / 打开文件夹」位置不动
  if (src) ops.append(src);
  ops.append(toggle, open);
  body.append(ops, list);

  card.append(body);
  return card;
}

function libThumbEl(r) {
  const thumb = el("div", "libthumb");
  // 占位符：封面两级都落空时的"◇"。单函数里原本手抄了三遍，收成一个小闭包。
  const noThumb = () => { thumb.classList.add("nothumb"); thumb.append(el("span", "ph", "◇")); };
  // 封面优先级：成品旁的同名 jpg（#142 口径，/api/cover 按出处记录供图，
  // 批量任务也有）→ 站点缩略图（解析时缓存的那张）→ 占位符。
  const img = el("img");
  img.loading = "lazy";
  img.alt = "";
  // r.thumbnail 是站点页面里读出来的原始地址，和解析结果那张封面同一个口径：
  // 先过 safeHref 的 http/https 白名单，再交给 /api/thumb 去取（见 renderPreview）。
  // 后端 /api/thumb 自己也有 thumbAllow，但前端不能把没过滤的串拼进查询参数。
  const thumbSrc = safeHref(r.thumbnail);
  const fallbackThumb = thumbSrc ? thumbURL(thumbSrc) : "";
  const recId = r.id || r.task_id;
  if (recId) {
    img.src = `/api/cover?id=${encodeURIComponent(recId)}`;
    img.onerror = () => {
      if (fallbackThumb) {
        img.src = fallbackThumb;
        img.onerror = noThumb;
      } else {
        noThumb();
      }
    };
    thumb.append(img);
  } else if (fallbackThumb) {
    img.src = fallbackThumb;
    img.onerror = noThumb;
    thumb.append(img);
  } else {
    noThumb();
  }
  // 平台角标：有封面时叠在暗角上，无封面时用柔和强调底色
  if (r.platform) thumb.append(el("span", "libbadge", r.platform));
  return thumb;
}

// 图片集：一个目录 N 张图，封面取第一张（/api/cover 对目录有专门分支）。
// 外衣与视频卡相同，kv 行换成"张数 · 大小 · 平台"。
function libImageCard(r) {
  const card = el("div", "libcard");
  card.append(libThumbEl(r));

  const body = el("div", "libbody");
  body.append(el("h4", "", r.title || "图片集"));

  const kv = el("div", "libkv");
  metaRow(kv, [
    r.count ? `${r.count} 张` : "",
    // 图片集通常只有几 MB，写 0.1 MB 看不出东西；统一走 humanBytes（<1 MB 给 KB）。
    r.bytes ? humanBytes(r.bytes) : "",
    r.platform || "",
  ]);
  body.append(kv);

  const sub = el("div", "libsub");
  metaRow(sub, [`取于 ${(r.recorded_at || "—").replace(/:\d\d$/, "")}`, r.source ? "图文来源页" : ""]);
  body.append(sub);

  body.append(libPathEl(r, "文件夹已不在原位置"));

  const ops = el("div", "libops");
  const src = libSourceLink(r);
  if (src) ops.append(src);
  // 故意没有「重新取这份」：图片记录的 source 是扫描页地址，重取得走取材页的
  // 图片识别，不能进 yt-dlp 视频通道（图片集想再取一次得走取材页；libRetakeBtn 里有同款闸）。
  ops.append(libDeleteBtn(r));
  body.append(ops);

  card.append(body);
  return card;
}

function libCard(r) {
  const card = el("div", "libcard");
  const thumb = libThumbEl(r);

  const body = el("div", "libbody");
  body.append(el("h4", "", r.title || r.source || "（无题）"));

  const kv = el("div", "libkv");
  metaRow(kv, [
    r.creator ? `发布者 ${r.creator}` : "",
    r.duration ? `片长 ${r.duration}` : "",
    // 以前这里手写 `bytes/1e6 + " MB"`：一个 3.2 G 的成品会写成"3200.0 MB"。
    // 统一走 humanBytes（十进制，≥1000 MB 进 G）。
    r.bytes ? humanBytes(r.bytes) : "",
    // 画质是成品实测出来的（1080p60 / 4K60）；老记录里没有这个字段时退回档位串。
    r.quality ? `画质 ${r.quality}` : (r.quality_probed ? "" : (r.selector ? `档位 ${r.selector}` : "")),
    // 电台类：这场流里只有声音，画面是用节目封面从头发到尾的一帧静图（§16.2）。
    // 不写这行，人只会以为"这素材本来就是一张图"，不知道动过手。
    r.still_frame ? "画面是节目封面静帧（这条流只有声音）" : "",
    // 反过来那种更要命：有画面没声音。对声优节目来说这种素材是废的，
    // 悄悄交付一次，人就要等到回头补看才发现（§12 本轮 niconico 那条）。
    r.no_audio ? "这条没有声音轨（这场的画面与声音是两条流，中途结束只录到画面）" : "",
    // 反方向：只有声音、也没能补上静帧（§7.4 承诺过"没有画面要明说"）。
    r.audio_only ? "这条只有声音，没拿到节目封面，所以没补画面" : "",
    // 两条轨长度不一样 = 播出时"音画不同步"的那种半截产物（§12 #110）。
    typeof r.av_gap_sec === "number"
      ? (r.av_gap_sec < 0
        ? `画面比声音短 ${Math.abs(r.av_gap_sec).toFixed(1)} 秒（这条流没录全）`
        : `声音比画面短 ${r.av_gap_sec.toFixed(1)} 秒（这条流没录全）`)
      : "",
  ]);
  body.append(kv);

  const sub = el("div", "libsub");
  metaRow(sub, [
    r.platform || "",
    // 通道（yt-dlp / 浏览器通道）不写在卡片上：那是给排查用的，写在出处记录里就够，
    // 用户看到的只会是一行看不懂的英文（10-30 他问"显示 yt-dlp 是什么意思"）。
    `取于 ${(r.recorded_at || "—").replace(/:\d\d$/, "")}`,
  ]);
  body.append(sub);

  const w = r.window || {};
  if (w.complete === false) {
    const warn = el("div", "libwarn", "当时窗口不完整（清单仍在增长）");
    // 黄签只说了"不完整"，没说还能不能补救——title 把出口给出去（11-22 修改单 P1-9）。
    warn.title = "录到的是当时能拿到的部分；想要更完整的版本，等直播结束后用同一条链接重新取";
    body.append(warn);
  }

  body.append(libPathEl(r, "文件已不在原位置"));

  // 操作区：链接有出处才摆（P2-1），「删除记录」仍只在有 task_id 时出现 ——
  // 这颗按钮的可见性不因本轮改动而变。「重新取这份」跟着出处链接走：
  // retake 里的 safeHref 过滤比这里更严，没有 source 时它自己就不摆。
  const src = libSourceLink(r);
  if (r.task_id || src) {
    const ops = el("div", "libops");
    if (src) ops.append(src);
    const retake = libRetakeBtn(r);
    if (retake) ops.append(retake);
    if (r.task_id) ops.append(libDeleteBtn(r));
    body.append(ops);
  }

  card.append(thumb, body);
  return card;
}

// libDeleteBtn 抽出来是为了折叠卡展开后的每一片也能删单条记录 —— 每条出处记录
// 本来都有这颗按钮，分片并成一张卡之后要是没有它，等于把老功能删了。
function libDeleteBtn(r) {
  const del = el("button", "copy danger", "删除记录");
  del.title = "只删出处记录，不动已下载的文件";
  del.onclick = () => askConfirm(
    "删除这条出处记录？",
    "只删除这条素材记录，文件本身不会被删。删除后可以重新取同一链接。",
    () => api(`/api/files/${r.id || r.task_id}`, { method: "DELETE" })
      .then(() => { toast("记录已删除"); loadLibrary(); })
      .catch(err => toast(err.message, "bad")),
    "删除");
  return del;
}

// 「重新取这份」：拿出处记录里的取材链接再开一单。链接先过 safeHref，
// 没有（或不是 http/https）就不摆这颗钮 —— 和「原页面」同一条纪律：摆一颗
// 点不动的按钮是空头承诺。台账里还记着这条（之前下过）的时候，第一次点击会
// 得到一张「已在台账中」的错误卡；那张卡的处置建议本身就写明了清掉台账再重提，
// 钮上的提示也交代一句，免得他以为按钮是坏的。
function libRetakeBtn(r) {
  // 图片记录不摆这颗钮：它的 source 是扫描页地址，直接喂给 /api/tasks 会走
  // yt-dlp 视频通道而不是图片识别 —— 按钮文案承诺的是"重新取这份"，行为却是
  // 跑错管道，这是红线。图片集想再取一次，把链接贴进取材页。
  if (r.kind === "images") return null;
  const u = safeHref(r.source);
  if (!u) return null;
  const b = el("button", "copy", "重新取这份");
  b.type = "button";
  b.title = "用这条记录的取材链接重新入队。如果它之前下载过，第一次会提示已下载过——按提示处理后再点就能重新下载";
  b.onclick = async () => {
    try {
      await api("/api/tasks", { method: "POST", body: JSON.stringify({ url: u, preset: "best" }) });
      toast("已入队。如果之前下载过，队列里会有一张写着怎么办的卡片");
    } catch (err) { toast("没能重新入队：" + err.message, "bad"); }
  };
  return b;
}

// 素材库这颗「刷新」把队列也一起刷，并且**跑一次对账**（用户 10-30 23:45：
// 「需要刷新也跑一次」）。两页说的是同一批文件：他在资源管理器里删了素材夹之后，
// 点一下就该把点不开的卡片清掉，不必为了这个重启程序。对账只删两本账里的记录，
// 媒体文件一个字不碰；跑的是开机那同一套逻辑（/api/files/reconcile）。
// 先前这里写的「只刷状态、不做开机对账那类事」已作废。
async function refreshBoth() {
  let rep = null;
  try { rep = await api("/api/files/reconcile", { method: "POST" }); }
  catch (e) { toast(e.message, "bad"); }
  await Promise.allSettled([loadLibrary(), refreshTasksOnce()]);
  if (!rep) return;
  const gone = (rep.records || 0) + (rep.tasks || 0);
  const held = rep.unreachable || 0;
  if (rep.skipped) {
    // 保存目录整个访问不到：一条都没动，不能报「已刷新」——那会让人以为清理跑过了。
    toast("刷新跳过：" + rep.skipped + "，一条记录都没动", "bad");
  } else if (gone > 0) {
    toast(`刷新：清掉 ${gone} 条点不开的记录（队列 ${rep.tasks || 0} · 素材库 ${rep.records || 0}）` +
      (held ? `，另有 ${held} 条暂时访问不到，原样保留` : ""));
  } else if (rep.added > 0 || rep.repaired > 0) {
    toast(`刷新：补登记 ${rep.added || 0} 条 · 改正 ${rep.repaired || 0} 处` +
      (held ? `，另有 ${held} 条暂时访问不到，原样保留` : ""));
  } else if (held > 0) {
    toast(`已刷新，另有 ${held} 条暂时访问不到（盘离线或权限不足），原样保留`);
  } else {
    toast("已刷新，记录与盘上对得上");
  }
}
$("#btnRefreshFiles").addEventListener("click", refreshBoth);
$("#btnOpenMedia").addEventListener("click", () => openFolder(""));
$("#btnClearLibrary").addEventListener("click", () => {
  askConfirm(
    "清空素材库记录？",
    "只删除素材库里的记录，已经下载的文件不会被删。" +
    "记录清掉就找不回来，想重建只能把链接重新取一遍。",
    async () => {
      try {
        const d = await api("/api/files/clear", { method: "POST" });
        toast(`已清空 ${d.removed} 条记录`);
        await loadLibrary();
      } catch (e) { toast(e.message, "bad"); }
    });
});

/* ---------- 维护区：一颗扫描、一颗执行 ---------- */
// 三处各有各的粒度：残留后端按 paths 删，能逐条挑；缓存和通道窗口的接口只有
// "全清"，所以它们各自一颗整段勾选。并成一颗按钮不等于并成一次无差别删除。
const cleanState = { items: [], checked: new Set(), cache: 0, procs: 0 };

function humanBytes(v) {
  if (!v) return "0 B";
  // 十进制单位。最大一档写 `G` 不写 `GB` —— 顶栏那颗胶囊、空间预算都是这个写法，
  // 他定的口径是"结论词后面直接跟数，单位照我写的 G"。旧写法按 1024 除却写 MB，
  // 同一个 223.1 MB 文件在队列卡上会变成 212.8 MB。
  const units = ["B", "KB", "MB", "G"];
  let n = v;
  for (const u of units) {
    if (n < 1000 || u === "G") return u === "B" ? `${Math.round(n)} B` : `${n.toFixed(1)} ${u}`;
    n /= 1000;
  }
  return "—";
}

// humanDur spells a duration out in 小时/分/秒. A live card has to be readable
// at a glance across a three hour recording, which "1:23:45" is not.
function humanDur(sec) {
  const s = Math.max(0, Math.round(sec || 0));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60);
  const p = n => String(n).padStart(2, "0");
  if (h) return `${h} 小时 ${p(m)} 分`;
  if (m) return `${m} 分 ${p(s % 60)} 秒`;
  return `${s} 秒`;
}

async function scanFrags() {
  try {
    const d = await api("/api/cleanup/scan");
    cleanState.items = (d.report && d.report.items) || [];
    cleanState.checked = new Set(cleanState.items.map(i => i.path));
    renderFrags(cleanState.items, "");
    return cleanState.items.length
      ? `${cleanState.items.length} 项 · ${humanBytes(d.report.total_bytes)}`
      : "没有残留";
  } catch (e) {
    cleanState.items = [];
    cleanState.checked = new Set();
    renderFrags([], e.message);
    return "";
  }
}

function renderFrags(items, err) {
  const box = $("#cleanupList");
  box.innerHTML = "";
  if (err) {
    box.classList.add("empty");
    box.append(el("div", "cs-state bad", "残留扫描失败：" + err));
    return;
  }
  if (!items.length) {
    box.classList.add("empty");
    box.append(el("div", "cs-state", "没有发现残留碎片。"));
    return;
  }
  box.classList.remove("empty");
  items.forEach(it => {
    const row = el("label", "cleanrow");
    const cb = el("input");
    cb.type = "checkbox";
    cb.className = "cbx";
    cb.checked = cleanState.checked.has(it.path);
    row.classList.toggle("on", cb.checked);
    cb.onchange = () => {
      if (cb.checked) cleanState.checked.add(it.path);
      else cleanState.checked.delete(it.path);
      // 勾上之后整行上色：只有一个小方框在变的话，扫出十几条时根本看不出
      // 自己到底选了哪几条（破坏性操作，选错了代价很大）。
      row.classList.toggle("on", cb.checked);
      syncCleanBtn();
    };
    const main = el("span", "cr-main");
    main.append(el("code", "", it.name));
    // 副信息按「类型 · 大小 · 时间」排，缺哪段就省掉，不留空的分隔符
    main.append(el("span", "cr-sub",
      [kindLabel(it.kind), humanBytes(it.size), it.mod_time].filter(Boolean).join(" · ")));
    row.append(cb, main);
    box.append(row);
  });
}

function kindLabel(k) {
  return { [undefined]: "", fragment: "半成品", scratch: "临时目录", thumbnail: "封面缓存" }[k] || k;
}

/* 三处里「整段勾选」那两组的表态。没东西可清时**不画那个方框**：画一个点不动的
   勾选框就是空头承诺（项目老规矩：长得能点就是承诺），而 11-02 报上来的症状
   「选择选不上」正是这个 —— 扫出 0 字节时框还在，只是永远 disabled，谁也不知道
   为什么点不动。返回值是写在右边那一栏的原因。 */
function setSectionPick(ck, has, whyEmpty) {
  const sec = ck.closest(".cleansec");
  ck.hidden = !has;
  ck.disabled = !has;
  if (!has) {
    ck.checked = false;
    sec.classList.remove("on"); // 上一轮的选中态不能留着，否则框没了卡上还亮着
  }
  sec.classList.toggle("nada", !has);
  return has ? "" : whyEmpty;
}

// 数字只从后端拿：路径由项目根 + 白名单派生，前端不拼路径，也就删不到会话文件。
async function scanCache() {
  const ck = $("#ckCache");
  try {
    // 同一个接口：不带 confirm 就只算不删，所以不用再开一条 GET 路由。
    const d = await api("/api/cleanup/browser-cache", {
      method: "POST", body: JSON.stringify({ confirm: false })
    });
    cleanState.cache = d.total_bytes || 0;
    renderCache(d.report);
    // 三处汇总统一成「N 项 · 大小」，别一处一种说法
    if (cleanState.cache > 0) {
      setSectionPick(ck, true, "");
      const n = ((d.report && d.report.items) || []).filter(i => i.present && i.size > 0).length;
      return `${n} 项 · ${humanBytes(cleanState.cache)}`;
    }
    return setSectionPick(ck, false,
      "不用勾 · " + (d.report && d.report.exists ? "没什么可清的" : "还没用过浏览器通道"));
  } catch (e) {
    cleanState.cache = 0;
    renderCache(null, e.message);
    return setSectionPick(ck, false, "扫描失败");
  }
}

function renderStaticRows(box, rows, errText, emptyText) {
  box.innerHTML = "";
  box.classList.remove("empty");
  if (errText) {
    box.append(el("div", "hint", errText));
    return;
  }
  if (!rows.length) {
    box.classList.add("empty");
    box.append(el("div", "cs-state", emptyText));
    return;
  }
  rows.forEach(([label, sub]) => {
    const row = el("div", "cleanrow static");
    const main = el("span", "cr-main");
    main.append(el("code", "", label));
    main.append(el("span", "cr-sub", sub));
    row.append(main);
    box.append(row);
  });
}

function renderCache(rep, err) {
  const items = ((rep && rep.items) || []).filter(i => i.present && i.size > 0);
  renderStaticRows($("#browserCacheList"),
    items.map(i => [i.label, `${humanBytes(i.size)} · ${i.files} 个文件`]),
    err && "缓存扫描失败：" + err, "没有可回收的缓存。");
}

async function scanProcs() {
  const ck = $("#ckProcs");
  try {
    const d = await api("/api/cleanup/browsers");
    cleanState.procs = (d.procs || []).length;
    renderProcs(d.procs || [], "");
    if (cleanState.procs > 0) {
      setSectionPick(ck, true, "");
      return `${cleanState.procs} 个窗口`;
    }
    return setSectionPick(ck, false, "不用勾 · 没有残留窗口");
  } catch (e) {
    cleanState.procs = 0;
    renderProcs([], e.message);
    return setSectionPick(ck, false, "扫描失败");
  }
}

function renderProcs(procs, err) {
  renderStaticRows($("#browserProcs"),
    (procs || []).map(p => [`PID ${p.pid}`, p.exe || "浏览器"]),
    err && "窗口检查失败：" + err, "没有残留的通道窗口。");
}

function cleanSel() {
  return {
    paths: [...cleanState.checked],
    cache: $("#ckCache").checked && cleanState.cache > 0,
    procs: $("#ckProcs").checked && cleanState.procs > 0,
  };
}

function syncCleanBtn() {
  const s = cleanSel();
  const btn = $("#btnCleanSel");
  const parts = [];
  if (s.paths.length) parts.push(`${s.paths.length} 项残留`);
  if (s.cache) parts.push(`缓存约 ${humanBytes(cleanState.cache)}`);
  if (s.procs) parts.push(`${s.procs} 个窗口`);
  btn.disabled = !parts.length;
  // 不可撤销的操作，点之前就该知道会动多少东西 —— 不是等到确认框里才说。
  btn.textContent = parts.length ? `清理选中 · ${parts[0]}` : "清理选中";
  btn.title = parts.join(" + ") || "";
}

async function scanAll() {
  const btn = $("#btnScanAll");
  btn.disabled = true;
  $("#cleanNote").textContent = "扫描中…";
  // 三处都先摆成「扫描中」，否则等待那几秒里看到的还是上一轮的旧结果
  ["#cleanupList", "#browserCacheList", "#browserProcs"].forEach(sel => {
    const b = $(sel);
    b.innerHTML = "";
    b.append(el("div", "cs-state", "扫描中…"));
  });
  const [frags, cache, procs] = await Promise.all([scanFrags(), scanCache(), scanProcs()]);
  $("#fragsNote").textContent = frags;
  $("#cacheNote").textContent = cache;
  $("#procNote").textContent = procs;
  $("#cleanNote").textContent = "勾好要处理的，再点「清理选中」";
  btn.disabled = false;
  syncCleanBtn();
}

$("#btnScanAll").addEventListener("click", scanAll);
// 整段勾选的两组：勾上时让整段（不止那个小方框）也跟着表态
[["#ckCache", "#browserCacheList"], ["#ckProcs", "#browserProcs"]].forEach(([ck, body]) => {
  $(ck).addEventListener("change", () => {
    $(body).closest(".cleansec").classList.toggle("on", $(ck).checked);
    syncCleanBtn();
  });
});
// 一次都没扫之前**不给看方框**：这会儿连"有没有东西可清"都不知道，画出来就是一个
// 点不动的承诺。右边那一栏写着「待扫描」，扫过之后由 setSectionPick 决定画不画。
setSectionPick($("#ckCache"), false, "");
setSectionPick($("#ckProcs"), false, "");

$("#btnCleanSel").addEventListener("click", () => {
  const s = cleanSel();
  if (!s.paths.length && !s.cache && !s.procs) return;
  // 一次确认里把三类动作逐条讲清楚：勾了什么就说什么，不让人猜"清理"到底包含啥。
  const detail = el("div", "tc-sub");
  if (s.paths.length) {
    detail.append(el("div", "", `删 ${s.paths.length} 项残留（半成品、临时目录、封面缓存）`));
  }
  if (s.cache) {
    detail.append(el("div", "", `清缓存（浏览器通道 + 独立窗口），约 ${humanBytes(cleanState.cache)}：cookies、登录数据、本地存储一个都不碰`));
  }
  if (s.procs) {
    detail.append(el("div", "", `结束 ${cleanState.procs} 个通道窗口：只关nagi自己启动的`));
  }
  detail.append(el("div", "", "已下载完成的成品文件不在这一列，不会被删。"));
  askConfirm("按勾选清理？", detail, async () => {
    const done = [];
    const bad = [];
    const skipped = [];
    if (s.paths.length) {
      try {
        const d = await api("/api/cleanup/temp", { method: "POST", body: JSON.stringify({ paths: s.paths }) });
        done.push(`删了 ${d.removed} 项（${humanBytes(d.freed)}）`);
        (d.errors || []).forEach(t => bad.push(t));
      } catch (e) { bad.push("残留：" + e.message); }
    }
    if (s.cache) {
      try {
        const d = await api("/api/cleanup/browser-cache", {
          method: "POST", body: JSON.stringify({ confirm: true })
        });
        done.push(`回收缓存 ${humanBytes(d.freed || 0)}`);
        (d.notes || []).forEach(t => skipped.push(t));
      } catch (e) { bad.push("缓存：" + e.message); }
    }
    if (s.procs) {
      try {
        const d = await api("/api/cleanup/browsers", { method: "POST" });
        done.push(`结束 ${d.killed} 个窗口`);
      } catch (e) { bad.push("窗口：" + e.message); }
    }
    $("#ckCache").checked = false;
    $("#ckProcs").checked = false;
    await scanAll();
    const extra = [...bad, ...skipped].length ? `（${[...bad, ...skipped].join("；")}）` : "";
    const head = done.length ? `已处理：${done.join(" · ")}` : "什么都没处理";
    toast(head + extra, bad.length ? "warn" : (done.length ? "ok" : "warn"));
  }, "清理");
});

/* ---------- 设置动作 ---------- */
// 路径比较：Windows 上大小写、正反斜杠、尾部斜杠都不算区别。
function sameDir(a, b) {
  const n = v => String(v || "").trim().replace(/[\\/]+$/, "").replace(/\//g, "\\").toLowerCase();
  return n(a) === n(b);
}

// 换产物目录时的三选一：一起搬 / 只改路径 / 取消。返回哪个，就照哪个办。
function askMove(pv) {
  return new Promise(resolve => {
    const mask = $("#moveMask");
    $("#moveSub").textContent =
      `旧目录 ${pv.old} 里有 ${pv.files} 个文件（${humanBytes(pv.bytes)}），` +
      `要一起搬到 ${pv.new} 吗？` +
      // 上提一层（旧目录本来就在新目录里面）时把结果说完：搬到 D:\ 这种，
      // 分类夹会直接摊在盘根上 —— 只报"62 个文件"看不出这一点（11-03 他截图）。
      (pv.outer && (pv.top_dirs || []).length
        ? ` 搬过去会把 ${pv.top_dirs.join(" / ")} ${pv.top_dirs.length > 1 ? "这几个夹子" : "这个夹子"}直接摊在 ${pv.new} 下面。` : "") +
      (pv.busy ? " 现在有任务在跑，等它结束后再回来把文件搬过去。" : "");
    // busy 时不摆「一起搬」：服务端此刻必拒（409），摆出来就是一颗点了必失败的键 ——
    // 与嵌套分支同一条口径（摆了三选一，就别放一项假话在里面）。
    $("#moveYes").hidden = !!pv.busy;
    mask.hidden = false;
    ($("#moveYes").hidden ? $("#moveNo") : $("#moveYes")).focus();
    const finish = v => {
      mask.hidden = true;
      $("#moveYes").hidden = false;   // 下次打开默认还是三颗
      $("#moveYes").onclick = $("#moveNo").onclick = $("#moveCancel").onclick = null;
      document.removeEventListener("keydown", onKey);
      // 弹框一关焦点别掉 body：接下来最该看的就是那个（多半刚被还原的）路径格。
      $("#setOut").focus();
      resolve(v);
    };
    const onKey = e => {
      if (e.key === "Escape") finish("cancel");
      else if (e.key === "Enter") finish(pv.busy ? "path" : "move");
    };
    $("#moveYes").onclick = () => finish("move");
    $("#moveNo").onclick = () => finish("path");
    $("#moveCancel").onclick = () => finish("cancel");
    document.addEventListener("keydown", onKey);
  });
}

/* ---------- 设置：改完自动保存 ----------
   他的口径（11-03）：不要保存按钮，输完就存。写法直接照搬仓库里现成的那套 ——
   extension/background.js 的 scheduleSave（clearTimeout → setTimeout 800ms → 落盘），
   连同 800ms 这个数都是那边的。这也是网络上的标准做法：trailing debounce
   （lodash.debounce 的语义），只是我们不引库 —— 前端零依赖是硬约束。

   在这个骨架之上，设置页比扩展多两件事：
   ① 内容没变就不发（每次保存服务端都会重探一次代理，白跑很贵）；
   ② 换产物目录另走一条：先问搬不搬，再存。 */
const AUTO_SAVE_MS = 800;
let saveTimer = 0;
let saving = false;
let saveQueued = false;
let lastSavedBody = "";
// 设置表单**按服务端渲染过**才允许自动保存。没渲染时各输入框都是空的，
// 一次 change 就会把 proxy / output_dir 这些字段清成空串（11-03 实测：
// 他的手填代理就是这么被写没的，之后走自动探测）。
let settingsReady = false;

// 保存状态条的统一模型：主表单与高级设置两条保存链只改这里的字段，由
// renderSaveStatus 按优先级统一渲染。以前两条链各写 #saveNote，主表单保存失败
// 后紧接着高级设置保存成功会把红字盖成绿字，失败提示被吞掉；防抖等待期也
// 没有任何反馈。现在错误按管线分别保留，直到该管线下次保存成功才清除。
const saveUI = {
  pending: false,
  moving: false,
  errors: { general: "", main: "", adv: "" },
  lastSavedAt: null,
  note: "",
};

function clockHM(d) {
  return d.toLocaleTimeString("zh-CN", { hour12: false, hour: "2-digit", minute: "2-digit" });
}

function renderSaveStatus() {
  const n = $("#saveNote");
  if (!n) return;
  const err = saveUI.errors.general || saveUI.errors.main || saveUI.errors.adv;
  let text, kind = "", title = "";
  if (saveUI.moving) {
    text = "正在搬文件…";
    kind = "saving";
  } else if (err) {
    text = err;
    kind = "bad";
  } else if (saving || advSaving) {
    text = "正在保存…";
    kind = "saving";
  } else if (saveUI.pending) {
    text = "待保存…";
    kind = "pending";
  } else if (saveUI.lastSavedAt) {
    text = saveUI.note ? `已保存 · ${saveUI.note}` : `已保存 · ${clockHM(saveUI.lastSavedAt)}`;
    kind = "ok";
    title = `自动保存于 ${saveUI.lastSavedAt.toLocaleTimeString("zh-CN", { hour12: false })}`;
  } else {
    text = "改动自动保存";
    kind = "idle";
  }
  n.textContent = text;
  n.className = "autosave" + (kind ? " " + kind : "");
  n.title = title;
}

function scheduleSave(delay) {
  clearTimeout(saveTimer);
  saveUI.pending = true;
  renderSaveStatus();
  saveTimer = setTimeout(() => {
    saveTimer = 0;
    saveUI.pending = false;
    flushSave().catch(() => {});
  }, delay || AUTO_SAVE_MS);
}

// sigOf 是"这一份表单里**除了产物目录之外**的内容"指纹。产物目录走 commitDir
// 那条单独的路（要先问搬不搬），所以它不参与"什么都没改就别发"的判断。
// renderSettings 与 flushSave 都调这一个函数算 —— 以前一边含 output_dir、一边
// 不含，两个串永远不相等，于是每进一次设置页，第一次改动必然白跑一趟 POST；
// 而每次保存服务端都要重探一次代理（F-1）。
function sigOf(p) {
  const copy = Object.assign({}, p);
  delete copy.output_dir;
  return JSON.stringify(copy);
}

// flushSave 把当前表单存一次。extra 给"这次要顺便换目录"用。
async function flushSave(extra) {
  saveUI.pending = false;
  if (!settingsReady) {
    // 表单还没按服务端渲染出来，这时候存出去的是空值（会把 proxy / output_dir
    // 清成空串）。但**不能一声不吭地 return** —— 界面写着"改动会自动保存"，
    // 他勾了东西却什么都没发生，那比报错更坏（F-4）。
    saveUI.errors.general = "设置还没读出来，改动没保存——点开最上面「环境与登录」卡，按「重新自检」，然后重新填一遍刚才的改动";
    renderSaveStatus();
    return false;   // 换目录的调用方靠这个还原输入格
  }
  if (saving) { saveQueued = true; renderSaveStatus(); return false; }  // 一次只发一个，其余排队（这次没发出去）
  // 高阶键那条独立保存管线在飞时先让路，避免两路 POST /api/settings 并发回写。
  if (advSaving) { scheduleSave(200); return false; }
  const patch = collectPatch();
  const dirChange = !!(extra && extra.dir_change);  // 换目录是明说的，不走指纹判断
  const key = sigOf(patch);
  // 契约：false = 这次没发出去。换目录的调用方靠返回值还原输入格，
  // 「什么都没改」同样没发出去，不能让它落到裸 return 变成 undefined。
  if (!dirChange && key === lastSavedBody) { renderSaveStatus(); return false; }  // 什么都没改，别白跑一趟
  const body = Object.assign(patch, extra || {});
  // 产物目录**只由 commitDir 提交**：那里要先问"搬不搬"。普通改动把它一起带上，
  // 会绕过确认框直接改掉路径（先敲新路径、没失焦就去勾别的开关，就是这么中招的）。
  delete body.dir_change;
  if (!dirChange) delete body.output_dir;
  saving = true;
  const moving = !!body.move_files;
  saveUI.moving = moving;
  renderSaveStatus();
  try {
    const r = await api("/api/settings", { method: "POST", body: JSON.stringify(body) });
    // 只记"别的字段"的指纹：换目录那一次不参与比较，成功后也不该把指纹形状改掉。
    if (!dirChange) lastSavedBody = key;
    if (state.env) state.env.settings = Object.assign({}, state.env.settings, r);
    // name_template / limit_rate 服务端会静默清洗（config.Apply 里的 Sanitize*）：
    // 存完把这两框归一成响应里的**生效值**，输入框里留着他打的原文，他会以为
    // 生效的就是那串。只动这两键，别整表重刷（会冲掉别的输入）；框上正持焦点
    // 时跳过 —— 他可能正在打字，灌值会打断。
    for (const [k, id] of [["name_template", "setNameTemplate"], ["limit_rate", "setLimitRate"]]) {
      const e = $("#" + id);
      if (!e || document.activeElement === e) continue;
      const f = SET_FIELDS.find(x => x.key === k);
      if (f) e[f.to] = f.put(r[k]);
    }
    $("#outPath").textContent = r.output_dir;
    saveUI.lastSavedAt = new Date();
    saveUI.note = r.moved_files ? `搬了 ${r.moved_files} 个文件（${humanBytes(r.moved_bytes)}）` : "";
    if (r.rebase_failed) {
      // 出处记录没改全 = 下次开机对账会少条目，必须说给他听，不能吞（N-2）。
      saveUI.errors.main = `已保存，但有 ${r.rebase_failed} 条素材记录没改成新路径 —— 先别刷新素材库`;
      renderSaveStatus();
      toast(`有 ${r.rebase_failed} 条素材记录的路径没改成，新版界面会把它们报成"文件不见了"`, "bad");
    } else {
      saveUI.errors.main = "";
      renderSaveStatus();
    }
    if (r.move_note) { $("#dirNote").textContent = r.move_note; }
    return true;
  } catch (e) {
    saveUI.moving = false;
    saveUI.errors.main = "没存住：" + e.message;
    renderSaveStatus();
    toast("设置没保存：" + e.message, "bad");
    return false;
  } finally {
    saving = false;
    saveUI.moving = false;
    if (saveQueued) { saveQueued = false; scheduleSave(200); }
    else if (advDiff()) { scheduleAdvanced(200); }
    else renderSaveStatus();
  }
}

// 换产物目录：先问搬不搬，再存。取消就把输入框还原成真正生效的那个值。
// dirBusy：一次只走一个换目录流程 —— 回车与失焦会各触发一次 commitDir，叠起来
// 就是两次 dir-preview、两个确认框，而 askMove 直接覆盖按钮的 onclick，前一个
// Promise 永远挂在那儿（F-3）。
let dirBusy = false;

async function commitDir() {
  if (dirBusy) return;
  const target = $("#setOut").value.trim() || "media";
  const cur = (state.env && state.env.settings && state.env.settings.output_dir) || "";
  if (sameDir(target, cur)) {
    $("#setOut").value = cur || target;
    $("#dirNote").textContent = "这就是当前正在用的目录，没改动。";
    return;
  }
  let move = false;
  let nested = false;
  dirBusy = true;
  try {
    try {
      const pv = await api(`/api/settings/dir-preview?path=${encodeURIComponent(target)}`);
      if (pv && pv.same) {
        // 同一个目录的另一种写法（`media` 与 `D:\Work\Nagi\media`）。输入格那一眼
        // 看不出来，服务端按解析后的绝对路径说"是同一个" ⇒ 什么都不做，把格子
        // 归回设置里那个写法并说一句"没改动"。以前这种情况会一路走到 MoveTree，
        // 把每个条目改名到它自己所在的位置、假报"搬了 N 个文件"、还把 14 条出处
        // 记录的 mtime 全刷一遍（11-03 18:22 实测现场）。
        $("#setOut").value = cur || pv.old;
        $("#dirNote").textContent = "这就是当前正在用的目录，没改动。";
        return;
      }
      if (pv && pv.files > 0) {
        if (pv.nested) {
          // 新目录就落在旧目录里面：搬不成（旧目录要搬进它自己肚子里）。
          // 那就别摆"搬不搬"的确认框 —— 摆了三选一也只有一项是真话。
          // 直接只改保存位置，并把为什么没搬说在目录那一行旁边（N-1）。
          nested = true;
        } else {
          const choice = await askMove(pv);
          if (choice === "cancel") { $("#setOut").value = cur; return; }
          move = choice === "move";
        }
      }
    } catch (e) {
      toast("没读到旧目录的情况：" + e.message, "bad");
      return;
    }
    $("#setOut").value = target;
    // 排队检测要在调用前抓：saving 为真 ⇒ 这次只会排队（排队重发剥掉 output_dir，
    // 目录改动必丢）。排队分支自己不写状态行，在飞那次保存收尾会写"已自动保存"。
    const queued = saving;
    // 失败（409 有任务在跑 / 断网 / 什么都）就把输入格还原成生效值：存没存成只有
    // flushSave 知道，别让格子显示新路径而设置里还是旧目录 —— 下一眼看着像换成了。
    const ok = await flushSave({ dir_change: true, move_files: move });
    if (!ok) {
      $("#setOut").value = cur;
      // 排队是唯一"没话"的失败分支（409/断网有 catch 的"没存住：…"，没就绪有指路那句）。
      // 这句不能上状态行 —— 会被在飞那次保存的"已自动保存"盖回去，静默窗口又开了；
      // 写进目录那一行，紧挨着被弹回的格子。
      if (queued) $("#dirNote").textContent = "目录这次没存住（有保存正在进行），请再提交一次。";
    } else if (queued && !move) {
      // 重提交成功后把上次的排队话收掉，不然"目录这次没存住"挂在一个
      // 已经存成了的目录行上（E5，对抗测试 11-04）。真搬了文件的响应自带
      // move_note 会整句重写，不归这里管。
      const note = $("#dirNote");
      if (note.textContent.startsWith("目录这次没存住")) note.textContent = "";
    }
    if (nested) {
      // 注脚跟着保存结果说：存成了才谈"已只改保存位置"；没存住时路径已经还原，
      // 再那么写就是说假话。
      $("#dirNote").textContent = ok
        ? "新目录在旧目录里面，文件没法跟着搬（会搬进它自己）。已只改保存位置，旧的素材留在原地。"
        : "没存住，输入格已还原成原目录，稍后再试一次。";
    }
  } finally {
    // 「取消」与「读不到」那两条早退路也要放开这把闸 —— 忘了它就等于
    // 他取消一次，之后换目录永远没反应。
    dirBusy = false;
  }
}

// 一处监听盖住整页：文本框打完结防抖再存，下拉/勾选立刻存。
// ⚠ 必须只认**设置项那 13 颗控件**（名单直接从 SET_FIELDS 推，不抄第二份）。以前是
// "整页 change 都算一次设置改动"，而 cookies 导入 #cookieFile 就长在 #view-settings
// 里 —— 选个文件也会冒泡成一次 POST /api/settings。那时服务端每次保存都无条件
// 重探代理、忘掉 PO 救援结论，等于替他按了「重置出口判定」（11-03 体检 F-1）。
// 清理那三颗勾选框（#ckCache/#ckProcs）11-03 已经整块搬到「维护」页，物理上就
// 不在这里了；名单照旧留着 —— 以后往设置页塞非设置控件时别再踩同一个坑。
const SET_IDS = new Set(SET_FIELDS.filter(f => f.id).map(f => f.id));

$("#view-settings").addEventListener("input", e => {
  if (!SET_IDS.has(e.target.id)) return;
  if (e.target.id === "setOut") return;   // 路径每敲一个字都不是一个合法目录
  scheduleSave();
});
$("#view-settings").addEventListener("change", e => {
  if (!SET_IDS.has(e.target.id)) return;
  if (e.target.id === "setOut") { commitDir().catch(() => {}); return; }
  scheduleSave(250);
});

/* ---------- 高级设置：一条独立的提交路径 ----------
   这 4 个键不进 SET_FIELDS：ytdlp_cmd 是 *[]string、auto_retry 是 *int，
   塞进 value/字符串那套 get 会让 decodeBody 回 400，还会把 collectPatch 的
   13 键语义扩成 17 键。所以只发这 4 键、类型在这里一次收口；主保存链的
   SET_IDS / sigOf / lastSavedBody / flushSave 一概不动。 */
const ADV_IDS = new Set(["advAutoRetry", "advCookieMode", "advYtdlpCmd", "advAutoCleanTemp"]);
const ADV_KEYS = ["auto_retry", "cookie_mode", "ytdlp_cmd", "auto_clean_temp"];
const ADV_SAVE_MS = 800;   // 与主链 AUTO_SAVE_MS 同口径
let advTimer = 0;
var advSaving = false; // var：renderSaveStatus 在文件更早处读取它，避免 TDZ
// 4 键「服务端值 → DOM 规范化值」的指纹，与 sigOf 同口径（按 JSON 串比）。
// 归一（ytdlp_cmd 的 join/split、cookie_mode 的 file/none）是有损的：只发与
// 指纹不同的键，才不会在勾一下 auto_clean_temp 时把另 3 键的归一值写回去。
let advLastBody = null;

function advBodyFromDOM() {
  const v = $("#advYtdlpCmd").value.trim();
  const n = Number($("#advAutoRetry").value);
  return {
    auto_retry: Number.isFinite(n) ? Math.min(10, Math.max(0, Math.floor(n))) : 0,
    cookie_mode: $("#advCookieMode").value,
    ytdlp_cmd: v ? v.split(/\s+/) : [],
    auto_clean_temp: $("#advAutoCleanTemp").checked,
  };
}

function advDiff() {
  if (!advLastBody) return null;
  const cur = advBodyFromDOM();
  const patch = {};
  for (const k of ADV_KEYS) {
    // 数组要逐键 stringify 才比得出内容差异，口径与 sigOf 一致。
    if (JSON.stringify(cur[k]) !== JSON.stringify(advLastBody[k])) patch[k] = cur[k];
  }
  return Object.keys(patch).length ? patch : null;
}

function scheduleAdvanced(delay) {
  clearTimeout(advTimer);
  saveUI.pending = true;
  renderSaveStatus();
  advTimer = setTimeout(() => {
    advTimer = 0;
    saveUI.pending = false;
    saveAdvanced().catch(() => {});
  }, delay || ADV_SAVE_MS);
}

async function saveAdvanced(forced) {
  saveUI.pending = false;
  // 与 flushSave 的 F-4 同一条规矩：表单没按服务端渲染前，存出去的会是默认值。
  if (!settingsReady) {
    saveUI.errors.general = "设置还没读出来，改动没保存——点开最上面「环境与登录」卡，按「重新自检」，然后重新填一遍刚才的改动";
    renderSaveStatus();
    return;
  }
  if (advSaving || saving) { scheduleAdvanced(200); return; }
  const patch = forced || advDiff();
  if (!patch) { renderSaveStatus(); return; }   // 没改就别发，省掉 config.Save / envcheck.ResetCache / SetConcurrency
  advSaving = true;
  renderSaveStatus();
  try {
    const r = await api("/api/settings", { method: "POST", body: JSON.stringify(patch) });
    // 与 :2493 同口径：响应里的生效值并回 env.settings。
    // 不碰 lastSavedBody —— 主链的指纹里本来就没有这 4 个键，独立路径不该改写它。
    if (state.env) state.env.settings = Object.assign({}, state.env.settings, r);
    // 只推进这次真正发出去的键；在飞的 POST 期间敲的新编辑下次仍会被 advDiff 抓到。
    advLastBody = Object.assign({}, advLastBody, patch);
    saveUI.errors.adv = "";
    saveUI.lastSavedAt = new Date();
    saveUI.note = "";
    renderSaveStatus();
  } catch (e) {
    // 指纹不推进 ⇒ 差异仍在，下次改动/重灌会重试；不会把没存住的值记成已保存。
    saveUI.errors.adv = "没存住：" + e.message;
    renderSaveStatus();
    toast("高级设置没保存：" + e.message, "bad");
  } finally {
    advSaving = false;
    renderSaveStatus();
  }
}

// 单独一组委托监听：只读的 advFfmpegProxy / advPort 是 disabled，不在这里，
// 也不会被 SET_IDS 认到。input 与 change 同时到达时由防抖合成一次 POST。
$("#view-settings").addEventListener("input", e => {
  if (!ADV_IDS.has(e.target.id)) return;
  scheduleAdvanced();
});
$("#view-settings").addEventListener("change", e => {
  if (!ADV_IDS.has(e.target.id)) return;
  scheduleAdvanced(250);
});

// 回车也算"输完了"—— input 的 change 只在失焦时发，敲完直接按回车很常见。
$("#setOut").addEventListener("keydown", e => {
  if (e.key === "Enter") { e.preventDefault(); commitDir().catch(() => {}); }
});


$("#btnForgetRescue").addEventListener("click", async () => {
  const btn = $("#btnForgetRescue");
  if (btn.disabled) return;
  btn.disabled = true;
  try {
    const d = await api("/api/rescue/forget", { method: "POST" });
    toast(d.note || "已重置出口判定，之后重新来", "ok");
  } catch (e) {
    toast(e.message, "bad");
  } finally {
    btn.disabled = false;
  }
});

$("#btnRecheck").addEventListener("click", async (ev) => {
  // 按钮现在长在 <summary> 里面，点击默认会冒泡上去把整张卡折叠/展开。
  ev.preventDefault();
  ev.stopPropagation();
  const btn = $("#btnRecheck");
  btn.disabled = true;
  const old = btn.textContent;
  btn.textContent = "自检中…";
  try {
    const d = await api("/api/env?force=1");
    state.env = d;
    // 重刷表单要保住他正在敲的那一格（与 loadEnv 同一条规矩）：自检多半发生在他
    // 正填东西的时候，不包一层就会把半敲的路径/模板冲掉。
    preserveFormFocus(() => renderSettings(d));
    const bad = (d.checks || []).filter(c => c.status !== "ready").length;
    toast(bad ? `自检完成，${bad} 项待处理` : "自检完成，全部就绪");
  } catch (e) {
    toast("自检失败：" + e.message, "bad");
  } finally {
    btn.textContent = old;
    btn.disabled = false;
  }
});

// 按住焦点再点这颗键：按钮默认会把焦点从 #setOut 抢走，那一下 blur 先触发
// change → commitDir（拿的还是他刚敲的那个值），紧跟着 click 里又 commitDir 一次
// —— 两次 dir-preview、两个确认框。preventDefault 落在 mousedown 上就把整条
// 焦点切换掐掉了，click 照常发（F-3）。
$("#btnDirMedia").addEventListener("mousedown", e => e.preventDefault());

$("#btnDirMedia").addEventListener("click", () => {
  $("#setOut").value = "media";
  commitDir().catch(() => {});
});

// 系统的「选目录」框。选完自动保存；旧目录里有文件会先问搬不搬。
// ⚠ 这个请求会挂到人选完为止（原生模态框），所以这里不许加超时、也不许重试。
$("#btnDirPick").addEventListener("click", async () => {
  const btn = $("#btnDirPick");
  if (btn.disabled) return;
  btn.disabled = true;
  btn.textContent = "在选择框里等…";
  const note = $("#dirNote");
  try {
    const d = await api("/api/pick-dir", { method: "POST" });
    if (d && d.ok && d.path) {
      $("#setOut").value = d.path;
      const cur = (state.env && state.env.settings && state.env.settings.output_dir) || "";
      if (sameDir(d.path, cur)) {
        $("#setOut").value = cur || d.path;
        note.textContent = "这就是当前正在用的目录，没改动。";
      } else {
        note.textContent = "";
        commitDir().catch(() => {});
      }
    } else {
      note.textContent = (d && d.why ? d.why : "没选成") + "；也可以直接在左边那一格手填路径。";
    }
  } catch (e) {
    note.textContent = "开不了系统选择框：" + e.message + "；直接在左边那一格手填路径一样能用。";
  } finally {
    btn.disabled = false;
    btn.textContent = "选择目录…";
  }
});

/* ---------- 环境与更新 ---------- */

let updatesTimer = null;

// 结论词后面直接跟数：状态行里凡是说得出数字的都带上。行样式与自检那张表共用。
function renderUpdates(comps) {
  const box = $("#updatesList");
  box.innerHTML = "";
  if (!(comps || []).length) {
    // 空列表也要有一句话：原来整盒空白，看着像坏了（11-29 审查）。
    box.append(el("div", "hint", "没有列出任何组件。"));
    return;
  }
  for (const c of comps) {
    const row = el("div", "check");
    row.append(el("span", "nm", c.label));
    const mid = el("div");
    // ⚠ 别给 el() 传第四个实参：它只有 (tag, cls, text) 三个形参，
    // 多传的那个会被静默丢掉 —— 「· 最新 X」就是这么永远不显示的。
    const missing = !c.version;
    mid.append(el("div", "dt",
      (c.version ? `当前 ${c.version}` : "未安装") +
      (c.latest ? ` · 最新 ${c.latest}` : "")));
    // 用 stateText 而不是 state：顶层那个 state 是整个应用的核心状态对象，
    // 这里只是一句给升级状态看的提示文字，同名会在这个函数里把全局遮掉。
    const stateText = c.state === "applying" ? (missing ? "下载安装中…" : "升级中…")
      : c.state === "checking" ? "检查中…"
      : c.state === "ok" ? "已完成" + (c.note ? ` · ${c.note}` : "")
      : c.state === "failed" ? (c.note || "失败")
      : missing && c.url ? "可下载安装"
      : missing ? "未安装，点按钮自动查最新版并下载"
      : c.latest && !c.version.startsWith(c.latest) ? "有新版" : "已是最新";
    mid.append(el("div", "hint", stateText));
    row.append(mid);
    const manual = c.name === "pot";
    const btn = el("button", "btn sm ghost", manual ? "手动" : missing ? "下载" : "升级");
    btn.type = "button";
    // 「已完成」也要能再点：升级成功后状态停在 ok，不放开的话想再升一次得先点一遍
    // 「检查更新」——那一步对已经升过的人毫无意义。缺失组件不要求先检查：后端会现查
    // 下载地址再安装。
    btn.disabled = manual || (c.state !== "idle" && c.state !== "failed" && c.state !== "ok") || (!missing && !c.url);
    btn.addEventListener("click", async () => {
      btn.disabled = true;
      btn.dataset.pending = "1";
      // 先置忙：若安装在下一次轮询（2s）前就结束，靠「从忙变闲」判断的收尾
      // 刷新会漏掉，自检与顶栏就停在旧状态。
      updatesBusy = true;
      try {
        await api("/api/updates/apply", { method: "POST", body: JSON.stringify({ name: c.name }) });
        pollUpdates();
      } catch (e) { updatesBusy = false; toast(e.message, "bad"); btn.disabled = false; delete btn.dataset.pending; }
    });
    row.append(btn);
    box.append(row);
  }
}

let updatesPollFails = 0;
let updatesBusy = false;
function pollUpdates() {
  clearTimeout(updatesTimer);
  const delay = updatesPollFails > 0 ? Math.min(2000 * (2 ** updatesPollFails), 10000) : 2000;
  updatesTimer = setTimeout(async () => {
    try {
      const d = await api("/api/updates");
      updatesPollFails = 0;
      const busy = (d.components || []).some(c => c.state === "checking" || c.state === "applying");
      const settled = updatesBusy && !busy;
      updatesBusy = busy;
      renderUpdates(d.components);
      if (busy) pollUpdates();
      else if (settled) loadEnv().catch(() => {}); // 下载/升级完成后刷新自检与顶栏
    } catch (e) {
      updatesPollFails++;
      if (updatesPollFails <= 2) {
        pollUpdates();
        return;
      }
      updatesPollFails = 0;
      toast("更新状态查询失败，请稍后重试", "bad");
      // 轮询断线时放开刚点过升级、还没等到状态刷新的按钮，免得永久禁用；
      // 后端的 applying 闸仍兜住重复提交。
      document.querySelectorAll("button[data-pending]").forEach(b => {
        b.disabled = false;
        delete b.dataset.pending;
      });
    }
  }, delay);
}

$("#btnCheckUpdates").addEventListener("click", async (ev) => {
  ev.preventDefault();
  ev.stopPropagation();
  const btn = $("#btnCheckUpdates");
  btn.disabled = true;
  try {
    await api("/api/updates/check", { method: "POST" });
    toast("正在查五个组件的最新版");
    pollUpdates();
  } catch (e) {
    toast(e.message, "bad");
  }
  setTimeout(() => { btn.disabled = false; }, 3000);
});

/* ---------- cookie 导入 ---------- */
const dropzone = $("#dropzone");
const cookieFile = $("#cookieFile");
const importNote = $("#importNote");

function setNote(text, kind = "") {
  importNote.className = "dz-note" + (kind ? " " + kind : "");
  importNote.textContent = text;
}

async function importCookies(file) {
  if (!file) return;
  if (file.size > 8 << 20) { setNote("文件超过 8 MB，不像是 cookies.txt", "bad"); return; }
  setNote("导入中…");
  const fd = new FormData();
  fd.append("file", file);
  try {
    // X-nagi 触发预检，服务端据此只放行浏览器扩展的跨域调用
    const d = await api("/api/cookies/import", { method: "POST", body: fd });
    const got = Object.entries(d.sites || {});
    const text = got.map(([k, n]) => `${(state.env && state.env.sites || []).find(s => s.key === k)?.label || k} ${n} 条`).join("、");
    setNote("已导入：" + text, "ok");
    toast("cookie 已导入");
    await loadEnv();
  } catch (e) {
    setNote(e.message, "bad");
  }
}

dropzone.addEventListener("click", () => cookieFile.click());
dropzone.addEventListener("keydown", e => {
  if (e.key === "Enter" || e.key === " ") { e.preventDefault(); cookieFile.click(); }
});
let dragDepth = 0;
dropzone.addEventListener("dragenter", e => {
  e.preventDefault();
  dragDepth++;
  dropzone.classList.add("over");
});
dropzone.addEventListener("dragover", e => {
  e.preventDefault();
  e.dataTransfer.dropEffect = "copy";
});
dropzone.addEventListener("dragleave", () => {
  if (--dragDepth <= 0) { dragDepth = 0; dropzone.classList.remove("over"); }
});
dropzone.addEventListener("drop", e => {
  e.preventDefault();
  dragDepth = 0;
  dropzone.classList.remove("over");
  const f = e.dataTransfer.files && e.dataTransfer.files[0];
  if (f) importCookies(f);
});
cookieFile.addEventListener("change", e => {
  const f = e.target.files && e.target.files[0];
  importCookies(f);
  e.target.value = "";
});

$("#btnClearCookies").addEventListener("click", () => {
  askConfirm(
    "清除所有登录态？",
    "会删掉已导入的全部 cookies，以及 nagi 自带浏览器的登录数据（如果存在）。之后重新导入 cookies.txt 即可恢复。",
    async () => {
      try {
        const d = await api("/api/cookies/clear", { method: "POST" });
        setNote(d.profile_cleared
          ? `已清除 ${d.files} 个 cookie 文件，浏览器登录数据也已删除`
          : `已清除 ${d.files} 个 cookie 文件；浏览器登录数据没删掉：${d.profile_note || ""}`, "ok");
        toast("登录态已清除");
        await loadEnv();
      } catch (e) { setNote(e.message, "bad"); }
    },
    "清除");
});

$("#btnOpenExt").addEventListener("click", async () => {
  try {
    await api("/api/open-extension", { method: "POST" });
    toast("已在资源管理器中打开 extension 文件夹");
  } catch (e) { toast(e.message, "bad"); }
});

// 复制路径是为了让「加载已解压的扩展程序」这一步不用手打，粘贴即可。
$("#btnCopyExtPath").addEventListener("click", async () => {
  // 复用 browsersData 的缓存：引导区多半已经拉过一次，没拉过才真的发请求。
  const d = await browsersData().catch(() => null);
  const dir = d && d.ext_dir;
  if (!dir) { toast("拿不到 extension 文件夹路径", "bad"); return; }
  if (await copyText(dir)) toast("已复制 extension 文件夹路径");
});

/* ---------- 退出 ---------- */
function bye(text) {
  const box = el("div", "bye");
  box.append(el("h2", "", text), el("p", "", "要再次使用，请双击文件夹里的 nagi.exe。"));
  document.body.replaceChildren(box);
}

// 退出有三条路：保留素材、删除素材、先不退。
// 这里以前只有一条「停任务 → 清碎片 → 退进程」，理由是"留着 .part 半成品从来没人
// 想要"——那是只有视频下载时的结论。直播录到一半必须中断是常态，那几十分钟拿不
// 回来，所以得让人自己选，而不是替他决定删。
// 只判断"进程还在不在"，所以故意不走 api()：它把 5xx 也抛成 Error，而这里
// 任何失败都只能当成"已经退出了"，两者必须分开。
async function nagiAlive() {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), 1200);
  try {
    return (await fetch("/api/ping", { signal: ctl.signal, cache: "no-store" })).ok;
  } catch {
    return false;
  } finally {
    clearTimeout(timer);
  }
}

async function doQuit(mode) {
  state.quitting = true;
  let answered = false;
  try {
    await api("/api/quit", { method: "POST", body: JSON.stringify(mode ? { mode } : {}) });
    answered = true; // 还在答话 = 压根没退成
  } catch { /* 进程已走，请求断开属正常 */ }
  if (state.es) state.es.close();
  if (answered && await nagiAlive()) {
    state.quitting = false;
    connect();
    toast("nagi 没有退出（可能正被别的任务占着），稍后再试", "bad");
    return;
  }
  bye("nagi 已退出");
}

function quitSummary(tasks) {
  const box = el("div", "tc-sub");
  box.append(el("div", "", `正在进行的任务 ${tasks.length} 个：`));
  const ul = el("ul", "tc-list");
  for (const t of tasks.slice(0, 4)) {
    const bits = [t.status === "queued" ? "排队中" : (t.stage || "进行中")];
    if (t.live && t.recorded_sec) bits.push(`已录 ${humanDur(t.recorded_sec)}`);
    if (t.bytes) bits.push(humanBytes(t.bytes));
    const li = el("li");
    li.textContent = `${bits.join(" · ")} —— ${t.title}`;
    ul.append(li);
  }
  box.append(ul);
  if (tasks.length > 4) box.append(el("div", "", `另有 ${tasks.length - 4} 个未列出`));
  box.append(el("div", "tc-note", "「保留素材」只停下载，不删任何已经写下的字节；已归档的成品在哪种选择下都不会动。"));
  return box;
}

// 退出口只有这一条路：× 确认框里选「退出」、Alt+F4 / 系统菜单关窗口（Go 侧回调
// __nagiAskClose 弹的是同一个框）、设置页「点 × 时」选退出 —— 三处最后都汇到这里。
// 别绕开它直接 POST /api/quit：有在途任务时拿不到 need_confirm，页面会切成
// "已退出"而进程还活着。收尾也只有一套：先停任务，再清残留。
async function requestQuit() {
  let res = null;
  try {
    // 空 body = 先问一句；没有在途任务时服务端直接按清理退出处理。
    res = await api("/api/quit", { method: "POST", body: "{}" });
  } catch {
    // 走到这里多半是进程已经没了（请求发不出去）。没经过选择的路不删：
    // keep 与 delete 只差"清不清未写完的片段"，进程真死时两者等效。
    return doQuit("keep");
  }
  if (!res || !res.need_confirm) return doQuit();
  // 问句 60 秒自己消失。如果这期间后台已经退出，定时器不能再落到
  // doQuit("delete") —— 那等于用一次"没看清提示"换掉几十分钟直播素材。
  askChoices(`还有 ${res.tasks.length} 个任务在跑，退出 nagi？`, quitSummary(res.tasks), [
    { label: "保留素材并退出", cls: "btn sm", onClick: () => doQuit("keep") },
    { label: "清掉未完成片段并退出", cls: "btn sm danger", onClick: () => doQuit("delete") },
    { label: "先不退出", cls: "btn ghost sm" },
  ], async () => {
    if (await nagiAlive()) {
      state.quitting = false;
      toast("退出没有生效，nagi 还在运行", "bad");
    } else {
      bye("nagi 已退出");
    }
  });
}

/* ---------- SSE ---------- */
let sseTimer = null;
function connect() {
  clearTimeout(sseTimer);
  sseTimer = null;
  if (state.es) {
    try { state.es.close(); } catch {}
    state.es = null;
  }
  const es = new EventSource("/api/events");
  state.es = es;
  es.onmessage = ev => {
    let msg;
    try { msg = JSON.parse(ev.data); } catch { return; }
    if (!msg || typeof msg !== "object") return;
    if (msg.kind === "hello") { setOffline(false);
      state._sseDelay = 3000;
      // 断线重连换了新的 SSE 连接：重新认领日志订阅，再全量同步一次。
      // 环境也要跟着补（暂停态/空间/代理芯片在 hello 之前全是旧的——后端
      // 可能刚重启过，离线横幅描述的正是这个场景）。
      state.sseID = msg.id || "";
      state.logWatchOn = false;
      syncLogWatch();
      if (!state.sseConnected) {
        state.sseConnected = true; // 首屏由启动流程负责，只记连接不重拉
        if (!state.bootEnvFailed) return;
      }
      loadEnv().catch(() => {});
      return void refreshTasksOnce().catch(() => {});
    }
    if (msg.kind === "cleared") return void refreshTasksOnce().catch(() => {});
    const task = msg.task && typeof msg.task === "object" ? msg.task : null;
    if (msg.kind === "log") {
      if (!task || !task.id) return;
      const t = state.tasks.get(task.id);
      if (t && Array.isArray(task.log)) {
        t.log = task.log;
        const card = $(`.task[data-id="${t.id}"] .log`);
        if (card && !card.hidden) card.textContent = t.log.join("\n");
      }
      return;
    }
    if (msg.kind === "finished" && task) {
      toast("任务完成：" + ((task.meta || {}).title || task.id || ""));
      // 成品落进素材库：人正开着素材库等录制收尾时，卡片要自己长出来——
      // 原来只更新队列卡，停在素材库页就永远看不到新成品（11-29「刷新不出来」实测）。
      if ($(".view.active")?.id === "view-library") loadLibrary();
    }
    if (msg.kind === "failed" && task) toast("任务失败：" + (task.error_text || task.error_code || ""), "bad");
    if (task && task.id) upsertLive(task);
  };
  es.onerror = () => {
    es.close();
    if (state.es === es) state.es = null;
    setOffline(true);
    if (!state.quitting) {
      const delay = state._sseDelay || 3000;
      state._sseDelay = Math.min(delay * 2, 30000);
      clearTimeout(sseTimer);
      sseTimer = setTimeout(connect, delay);
    }
  };
}

function upsertLive(t) {
  // 事件可能先于列表到达（别的标签页提交的任务），不补进 order 就永远看不见
  if (!state.tasks.has(t.id)) state.order.unshift(t.id);
  // 整条替换，不做字段合并：后端发的是 publicCopy 的完整任务，而带 omitempty 的
  // 字段归零时根本不在 JSON 里（recorded_sec 就是其一）。合并会把上一轮的
  // 「已录 14 分 08 秒」留在卡片上 —— 重试后新进程一个字节没写，卡片却显示已经录了一半。
  // 进度/阶段事件不再带日志（日志有自己的通道，重复发等于每小时上百 MB 白推），
  // 但这里是整条替换，不带 log 就会把已经收到的日志抹掉。日志是只增的，
  // 保留旧值不会留下"上一轮的假数字" —— 那条风险只针对 recorded_sec 这类会归零的字段。
  const prev = state.tasks.get(t.id);
  if (prev && prev.log && !t.log) t.log = prev.log;
  state.tasks.set(t.id, t);
  if (!raf) raf = requestAnimationFrame(() => { raf = 0; renderTasks(); });
}

/* 列表的唯一真相是后端这次返回的 d.tasks：照它的顺序重建 order，并把后端
   已经删掉的那几条（prune / 删除记录 / 清空列表都会发 cleared 事件）一并摘掉。
   旧写法只增不删、又逐个 unshift，结果是刷新一次顺序翻一次，
   再留下点一下就去敲 404 的幽灵卡片。 */
/* 服务真的没了的时候，页面其它地方都只会"点不动"——至少让人看得见原因。 */
function setOffline(on) {
  const box = $("#offline");
  if (box) box.hidden = !on;
  // .offline 是 fixed（不占流、pointer-events:none）：红条那 36px 会盖住侧栏
  // 品牌行和主区标题行，而底下的控件看不见却还能点。给 body 挂状态类，让
  // .sidebar 与 main 各自多让出 36px 顶部内距（见 style.css 的 .offline-on）。
  document.body.classList.toggle("offline-on", !!on);
}

async function refreshTasksOnce() {
  const d = await api("/api/tasks");
  const list = (d && d.tasks) || [];
  const seen = new Set();
  list.forEach(t => {
    // 与 upsertLive 同一口径：整条替换，但日志是只增的，事件里不带 log 时
    // 保留已经收到的那份 —— 否则每 30 秒一次校准就把正打开着的日志面板清空了。
    const prev = state.tasks.get(t.id);
    if (prev && prev.log && !t.log) t.log = prev.log;
    seen.add(t.id); state.tasks.set(t.id, t);
  });
  [...state.tasks.keys()].forEach(id => { if (!seen.has(id)) state.tasks.delete(id); });
  [...state.finishing].forEach(id => { if (!seen.has(id)) state.finishing.delete(id); });
  state.order = list.map(t => t.id);
  renderTasks();
}

// 打开页面就把两本账的状态拉一遍：队列靠 SSE 推，素材库只读一次目录 ——
// 不先拉的话，切到素材库之前那边一直是上次留下的旧内容。
// 启动首拉要兜底：/api/env 挂了也不能让队列和素材库停在空白——catch 里照样拉。
// 顶栏别等慢自检：/api/env 要等环境/代理/空间三件探测（预热没跑完最多再等
// 5 秒），全挂在它后面，开屏那几秒右上角就只剩主题键。/api/ping 不跑探测，
// 拿到 in_window 先把窗口三键同步到位；环境条摆一颗占位，loadEnv 回来会清掉。
api("/api/ping").then(p => syncWindowOnlyRows(!!(p && p.in_window))).catch(() => {});
$("#envStrip").append(el("span", "chip", "自检中…"));
// 开屏先按非窗口收起，/api/env 成功后再由 loadEnv 按 in_window 放开；只执行一次。
// 不能放进 loadEnv：切页/重新自检/cookie 导入/SSE hello 重连都会调它，顶栏三键会反复闪。
syncWindowOnlyRows(false);
loadEnv()
  .catch(e => {
    state.bootEnvFailed = true;
    const s = $("#envStrip");
    if (s) s.replaceChildren(chipJump("warn", "warning", "自检未就绪",
      "点击重试并前往「设置 → 环境与登录」",
      () => jumpToSetting("#envCard", "#checks", ".check[data-bad='1']", { reload: true })));
    reportTitleReserve();
    toast("自检失败：" + e.message, "bad");
  })
  .finally(() => refreshTasksOnce().catch(() => {}));
connect();

/* 兜底校准。SSE 那条通道的缓冲写满时，后端是直接丢事件的（engine 的 emit 走
   default 分支，慢标签页不许拖住下载），finished 一旦丢掉，卡片就永远停在
   "进行中"。所以只在「有任务在跑」且「页面确实开着」时每 30 秒对一次表；
   没有活干就一个请求都不发 —— 本地单机程序，安静优先。 */
const CALIBRATE_MS = 30000;
setInterval(() => {
  if (state.quitting) return;
  if (document.visibilityState !== "visible") return;
  if (!state.order.some(id => isActiveTask(state.tasks.get(id)))) return;
  refreshTasksOnce().catch(() => {});
}, CALIBRATE_MS);

// 切回这个标签页时补一次：断掉的那段时间里发生的事 SSE 一条都没送过来。
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible") refreshTasksOnce().catch(() => {});
});

/* ---------- 图片选择器 ----------
   有些链接只有图没有视频：X 的图文推、B站的图文动态。
   yt-dlp 对这类直接报 "No video could be found"，所以这里换浏览器读页面，
   把取到的图摊开让人自己勾 —— 自动猜哪张是正文图，不如让人一眼挑出来。 */

const KIND_LABEL = { content: "正文", avatar: "头像", decor: "装饰" };
let pickerState = null;

// 图文内容不再弹独立窗口：直接在取材页的结果区里原地长出来，
// 上面的报错卡片压成一行，焦点交给图片本身。
async function startImagePicker(url, box) {
  const tip = el("div", "picker-tip", "这条链接取不到视频，正在读取帖子里的图片…");
  box.append(tip);
  try {
    const d = await api("/api/images/scan", { method: "POST", body: JSON.stringify({ url }) });
    tip.remove();
    if (!d.ok) {
      box.append(el("div", "picker-tip bad", "图片识别没成功：" + d.error));
      return;
    }
    // 图片在下面铺开后，提示卡退成一行：原因要留着，但不该再占半屏。
    const fb = box.querySelector(".failbox,.noticebox");
    if (fb) fb.classList.add("compact");
    openImagePicker({ sid: d.sid, url: d.url || url, title: d.title, items: d.items, host: box });
  } catch (e) {
    tip.className = "picker-tip bad";
    tip.textContent = "图片识别失败：" + e.message;
  }
}

function detachPicker() {
  const p = $("#imgPicker");
  p.hidden = true;
  p.classList.remove("inline");
  if (p.parentNode && p.parentNode !== document.body) document.body.appendChild(p);
}

function openImagePicker(st) {
  // 默认把正文图全勾上：大多数时候这正是想要的，剩下只是删减。
  st.selected = new Set(st.items.filter(i => i.kind === "content").map(i => i.url));
  pickerState = st;
  $("#pickerSub").textContent = `${st.title || "未命名"} · 共 ${st.items.length} 张`;
  $("#pickerAll").checked = false;
  $("#pickerInc").checked = false;
  // 单帖扫描已经把头像/装饰滤掉了，这个开关点了也不会多出东西；
  // 没得选就别摆一个能点的承诺。
  $("#pickerIncWrap").hidden = !st.items.some(i => i.kind !== "content");
  renderPickerGrid();
  const p = $("#imgPicker");
  // 纯图预扫与视频回落共用取材页内嵌选择器。
  p.classList.add("inline");
  st.host.append(p);
  p.hidden = false;
  p.scrollIntoView({ behavior: "smooth", block: "nearest" });
}

function visibleItems() {
  const st = pickerState;
  const inc = $("#pickerInc").checked;
  return st.items.filter(it => inc || it.kind === "content");
}

function renderPickerGrid() {
  const st = pickerState;
  if (!st) return;
  const grid = $("#pickerGrid");
  grid.innerHTML = "";
  const list = visibleItems();
  const hasExtra = !$("#pickerIncWrap").hidden;
  if (!list.length) {
    grid.append(el("div", "pick-empty", hasExtra
      ? "这页没有正文图片。勾上顶部「含头像 / 装饰」看看有没有想要的。"
      : "这页没有正文图片。"));
    updatePickerFoot();
    return;
  }
  list.forEach(it => {
    const card = el("label", "pick");
    card.classList.toggle("on", st.selected.has(it.url));
    const cb = el("input");
    cb.type = "checkbox";
    cb.checked = st.selected.has(it.url);
    cb.onchange = () => {
      if (cb.checked) st.selected.add(it.url);
      else st.selected.delete(it.url);
      card.classList.toggle("on", cb.checked);
      updatePickerFoot();
    };
    const img = el("img");
    img.loading = "lazy";
    img.alt = "";
    // thumb 实际是后端自己拼的同源预览地址（/api/images/thumb?sid=…&u=…），
    // 但整份 items 是从站点页面里读出来的，仍按白名单过一遍：非同源 /api/ 也不是
    // http/https 的一律不加载，直接留占位（实测当前返回里没有 data:image 这类内联图）。
    const src = safeImgSrc(it.thumb);
    if (src) {
      img.src = src;
      img.onerror = () => img.classList.add("broken");
    } else img.classList.add("broken");
    const meta = el("div", "pick-meta");
    // gallery-dl 抽的全是正文，kind 徽章在清一色正文时是噪声；只有混进头像/
    // 装饰（未来接别的源）才亮出来。空行整行不渲染，不留一条细缝。
    if (hasExtra) {
      meta.append(el("span", "pick-kind", KIND_LABEL[it.kind] || it.kind));
    }
    if (it.width && it.height) meta.append(el("span", "pick-size", `${it.width}×${it.height}`));
    // X 的预览是 small；原图与预览相同时复用同源地址。
    const full = safeImgSrc(it.full || it.thumb);
    if (full) {
      const a = el("a", "link", "看原图");
      a.href = full;
      a.target = "_blank";
      a.rel = "noreferrer";
      a.title = "在新标签页打开这张原图";
      a.style.fontSize = "inherit";
      a.style.marginLeft = "auto";
      a.onclick = ev => ev.stopPropagation();
      meta.append(a);
    }
    card.append(cb, img, meta);
    grid.append(card);
  });
  updatePickerFoot();
}

function updatePickerFoot() {
  const st = pickerState;
  if (!st) return;
  const n = st.selected.size;
  // 只在这里说一次"选了几张、存到哪"；头部只说总数，避免两处数字对不上。
  $("#pickerFoot").textContent = n
    ? `已选 ${n} 张 · 存进「${st.title || "未命名"}」文件夹`
    : "一张都没选。点图片即可勾选。";
  $("#pickerGo").disabled = st.downloading || n === 0;
  $("#pickerGo").textContent = st.downloading ? "下载中…" : "下载选中";
  // 「全选」框是状态回显，不是只进不出的开关：可见项（按 visibleItems 的口径，
  // 「含头像/装饰」开关收窄集合时跟着变）全被选中才打勾，勾掉一张就收 —— 不然
  // 框上挂着假勾，再点一下不是全选而是全清。
  const vis = visibleItems();
  $("#pickerAll").checked = vis.length > 0 && vis.every(it => st.selected.has(it.url));
}

// 关掉时把这次预览的缓存一并扔掉，避免堆在前台数据目录里。
function closePicker() {
  const st = pickerState;
  detachPicker();
  pickerState = null;
  if (st && st.sid) {
    api("/api/images/cancel", { method: "POST", body: JSON.stringify({ sid: st.sid }) }).catch(() => {});
  }
}

$("#pickerClose").onclick = closePicker;
// 内嵌形态没有「点空白关闭」：picker 长在页面上，误点一下就把选好的图清掉。
document.addEventListener("keydown", e => {
  if (e.key !== "Escape" || e.defaultPrevented || $("#imgPicker").hidden) return;
  if ($("#quitMask") && !$("#quitMask").hidden) return;
  closePicker();
});

$("#pickerInc").onchange = () => renderPickerGrid();

$("#pickerAll").onchange = () => {
  const st = pickerState;
  if (!st) return;
  const on = $("#pickerAll").checked;
  visibleItems().forEach(it => {
    if (on) st.selected.add(it.url);
    else st.selected.delete(it.url);
  });
  renderPickerGrid();
};

$("#pickerGo").onclick = async () => {
  const st = pickerState;
  if (!st || st.downloading) return;
  const items = [...st.selected];
  if (!items.length) return toast("还没有勾选图片", "bad");
  st.downloading = true;
  updatePickerFoot();
  try {
    const d = await api("/api/images/download", {
      method: "POST",
      body: JSON.stringify({ sid: st.sid, url: st.url, title: st.title, items }),
    });
    const canceled = d.status === "canceled";
    let msg = `${canceled ? "下载已取消，" : ""}已保存 ${d.saved} 张`;
    if (d.failed) msg += `，失败 ${d.failed} 张`;
    if (d.skipped) msg += `，未下载 ${d.skipped} 张`;
    const tone = canceled ? "" : d.status === "error" ? "bad" : d.failed ? "" : "ok";
    toast(msg, tone);
    if (pickerState === st) {
      pickerState = null; // 服务端下载完已自行清掉预览缓存
      detachPicker();
      st.host.append(el("div", `picker-tip ${tone}`, msg + (d.saved && d.dir ? ` → ${d.dir}` : "")));
    }
    // 图片收尾只发 progress；离开素材库时不预拉列表。
    if (d.saved && $(".view.active")?.id === "view-library") loadLibrary();
  } catch (e) {
    toast(e.message, "bad");
  } finally {
    st.downloading = false;
    if (pickerState === st) updatePickerFoot();
  }
};

/* ---------- 标题栏染色：告诉窗口现在该用哪套深浅 ----------
   页面换深浅，窗口那边不会自己跟着换 —— 得显式发一次 /api/window theme。
   这一发只管深浅：拖拽由 Go 侧窗口过程的 WM_NCHITTEST 接管（命中顶栏回
   HTCAPTION，拖动与贴边分屏都归 Windows），最小化 / 最大化 / 关闭由下面的
   顶栏按钮发 /api/window。 */
function syncWindowTheme() {
  const t = document.documentElement.dataset.theme ||
    (matchMedia("(prefers-color-scheme:dark)").matches ? "dark" : "light");
  api("/api/window", {
    method: "POST",
    body: JSON.stringify({ action: "theme", dark: t === "dark" }),
  }).catch(() => {}); // 浏览器里没有实体窗口，失败无所谓
}

/* ---------- 顶栏：拖窗口 + 最小化 / 最大化 / 关闭 ----------
   系统标题栏已被摘掉（他要的是整体融合，不是给那条杠上色），所以这三件事
   只能由页面发起。拖拽反而不归页面：Go 侧窗口过程接 WM_NCHITTEST，命中顶栏
   就回 HTCAPTION，Windows 自己接管拖动、双击最大化与贴边分屏。
   早期那套（页面 mousedown 发 /api/window drag、Go 侧再合成 WM_NCLBUTTONDOWN）
   已经作废 —— 从 HTTP goroutine 直接调 Win32 静默失效，11-01 第一版就是这么
   拖不动的；Go 那侧现在也没有 WS_SYSMENU，Alt+Space 菜单不在。 */
(function () {
  const bar = $(".titlebar");
  if (!bar) return; // 浏览器里打开时没有实体窗口，整段跳过
  const send = action =>
    api("/api/window", { method: "POST", body: JSON.stringify({ action }) }).catch(() => {});
  // 顶栏的拖拽由 Go 侧窗口过程的 WM_NCHITTEST 接管（返回 HTCAPTION），
  // 这里不再发 /api/window drag —— 那是旧方案，从 HTTP goroutine 调 Win32
  // 根本不生效。留下 preventDefault 只为别在拖顶栏时选中文字。
  bar.addEventListener("mousedown", e => {
    if (e.button !== 0 || e.target.closest("button")) return;
    e.preventDefault();
  });
  // 双击顶栏最大化/还原：Windows 窗口的肌肉记忆，不补这条会觉得少点什么。
  bar.addEventListener("dblclick", e => {
    if (e.target.closest("button")) return;
    send("max");
  });
  const on = (sel, action) => { const b = $(sel); if (b) b.onclick = () => send(action); };
  on("#btnMin", "min");
  on("#btnMax", "max");

  // ---------- 退出偏好：设置页那个滑动选择器 ----------
  // 为什么非有这一块不可：确认框里的「以后都这样」一旦勾上，框就不再弹，而
  // **框本身就是当时唯一能改的地方** —— 偏好就此锁死，想改只能去手编
  // window-state.json（11-01 他发现的）。这里就是给它留的退路：不管选了什么，
  // 随时能回到设置页改，包括退回「每次问」重新弹框。
  //
  // ⚠ 偏好存了**两份**，改动必须两边都写：
  //   localStorage  —— 点 × 那条路走的快速路径（不联网也能立刻生效）
  //   后端 close_action —— 权威。Alt+F4 / 系统菜单关窗口不经过网页，只看它
  // 确认框勾「以后都这样」也算一条改动路：它的 pick() 只写 localStorage + 后端，
  // 这颗选择器不会自己跟着动 —— 所以下面把 load 挂给外层引用，pick() 记住成功后
  // 叫它重读一遍（P1-3）。
  let reloadCloseSeg = () => {};
  (() => {
    const box = $("#segClose");
    if (!box) return; // 只在有设置页的版本里挂
    const LS = "nagi-close";

    const paint = (v) => {
      const opts = [...box.querySelectorAll(".seg-opt")];
      const i = Math.max(0, opts.findIndex((o) => o.dataset.v === v));
      opts.forEach((o, k) => {
        o.classList.toggle("on", k === i);
        o.setAttribute("aria-checked", k === i ? "true" : "false");
        // role=radio 的一组里只让选中那颗进 Tab 序，其余靠方向键 —— ARIA 的标准
        // 做法；以前三颗 button 各带 aria-checked 是无效状态（读屏念不出"选中"）
        // （11-03 体检 G-1）。
        o.tabIndex = k === i ? 0 : -1;
      });
      box.style.setProperty("--i", i); // 滑块靠这个变量平移，不用量像素
    };
    const syncLocal = (v) => {
      if (v === "ask") localStorage.removeItem(LS);
      else localStorage.setItem(LS, v);
    };
    const load = async () => {
      let v = "ask";
      try {
        const d = await api("/api/close-action");
        if (d && (d.action === "quit" || d.action === "tray")) v = d.action;
      } catch {
        /* 读不到就按「每次问」摆 —— 点 × 时仍会弹框兜底，不会走错 */
      }
      paint(v);
      syncLocal(v); // 以后端为准，顺手把本地那份校正过来，避免两份漂移
    };
    reloadCloseSeg = load; // 挂给外层：确认框「以后都这样」记住后要叫它重读（见上）

    box.querySelectorAll(".seg-opt").forEach((o) => {
      o.onclick = async () => {
        const v = o.dataset.v;
        paint(v);   // 先动，别让人等网络
        syncLocal(v);
        try {
          await api("/api/close-action", { method: "POST", body: JSON.stringify({ action: v }) });
          toast(v === "ask"
            ? "以后每次点 × 都会再问一次"
            : `以后点 × 直接${v === "tray" ? "收托盘" : "退出"}，不再询问`);
        } catch (e) {
          toast(e.message, "bad");
          load(); // 没写成就回弹到服务器上的真值，别留一个假状态
        }
      };
    });

    // 方向键在这三档里移动（配合上面的 roving tabindex）。点一下走的是同一条
    // onclick：改盘 + 写 localStorage + 给一句确认，所以这里只管移动焦点再按下它。
    box.addEventListener("keydown", e => {
      const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1
        : (e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0);
      if (!step) return;
      const opts = [...box.querySelectorAll(".seg-opt")];
      const i = opts.findIndex(o => o.tabIndex === 0);
      if (i < 0) return;
      e.preventDefault();
      const nxt = opts[(i + step + opts.length) % opts.length];
      nxt.focus();
      nxt.click();
    });
  })();

  // ---------- 关闭：先问一句 ----------
  // 这个确认框是网页自己画的，不用 Windows 原生对话框 —— 原生那条不跟主题走，
  // 跟界面不是一套风格，而且它能不能弹出来还得看 comctl32 v6 的激活结果。
  const mask = $("#quitMask");
  const run = (how) => {
    mask.hidden = true;
    if (how === "quit") {
      // 走 requestQuit，而不是直接 mode:delete —— 那边会先 POST 空 body 问一句，
      // 有在途任务时给出「保留素材并退出 / 清掉未完成片段并退出 / 先不退出」三选。
      // 直接 delete 等于替人决定删掉几十分钟的录制（11-01 定的口径：
      // 凡是没有经过选择的路径，一律走 keep）。
      requestQuit();
      return;
    } else {
      api("/api/window", { method: "POST", body: JSON.stringify({ action: "tray" }) }).catch(() => {});
    }
  };
  const pick = (how) => {
    if ($("#quitRemember").checked) {
      localStorage.setItem("nagi-close", how);
      // 同步给后端：Alt+F4 / 系统菜单关窗口不经过网页，得让它也按这个偏好走。
      // 写成功后叫设置页那颗三档选择器重读一遍，别让它停在旧值（P1-3）。
      api("/api/window", {
        method: "POST",
        body: JSON.stringify({ action: "remember", value: how }),
      }).then(() => reloadCloseSeg()).catch(() => {});
    }
    run(how);
  };
  $("#quitOptQuit").onclick = () => pick("quit");
  $("#quitOptTray").onclick = () => pick("tray");
  $("#quitCancel").onclick = () => { mask.hidden = true; };
  // 点遮罩空白处、按 Esc，都等于取消。
  mask.addEventListener("click", (e) => { if (e.target === mask) mask.hidden = true; });
  addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !mask.hidden) mask.hidden = true;
  });
  // Alt+F4 / 任务栏右键关闭这些路不经过网页，Go 侧拿到 WM_CLOSE 时会先调这个
  // 钩子 —— 让网页弹**同一个**确认框。原因有两条：原生对话框不跟主题走，而且
  // 它给不出「保留素材 / 删除素材」这道选择（那条会替人决定删掉在途物料）。
  window.__nagiAskClose = () => {
    if (!mask.hidden) return; // 已经在问了，别再叠一层
    $("#quitRemember").checked = false;
    mask.hidden = false;
    $("#quitOptTray").focus(); // 默认落在安全的一侧：收托盘，而不是退出
  };
  // 这个 GET 同时是给 Go 侧的就绪信号：__nagiAskClose 已定义，× 可以交给网页；
  // 页面没跑到这一行就关窗时，Go 侧仍走原生确认框兜底。
  reloadCloseSeg();

  const btnClose = $("#btnClose");
  if (btnClose) btnClose.onclick = () => {
    // 用 closePref：顶层的 pref(k) 是偏好读取函数，这里只是一个关闭动作字符串。
    const closePref = localStorage.getItem("nagi-close");
    if (closePref === "quit" || closePref === "tray") return run(closePref); // 记住过就不再问
    $("#quitRemember").checked = false;
    mask.hidden = false;
    $("#quitOptTray").focus(); // 默认落在安全的一侧：收托盘，而不是退出
  };
})();

/* 扩展的「在 nagi 中打开」走 ?url= 预填：链接直接进解析，少一次复制粘贴。
   ⚠ 位置钉在整份脚本的最后，不能往前挪：parse() 一上来就同步调 closePicker()，
   而 closePicker 读的 pickerState 是图片选择器那一段的 let 声明 —— 在声明之前
   调它就是在暂时性死区里取值，脚本加载时当场抛 ReferenceError。parse() 是
   async，这个错只会变成一个没人 catch 的拒绝：链接静默失灵，界面上一点动静
   都没有（11-02 之前它就落在 loadEnv 那段后面、声明之前，正是这个状态）。 */
{
  const u = new URLSearchParams(location.search).get("url");
  if (u && /^https?:/i.test(u)) { $("#url").value = u; goView("grab"); parse(); }
}

// 首屏自检的旗标（index.html 里那段看门狗在看它）：
// 立在**整份脚本同步跑完**的地方，不等任何网络请求 —— 看门狗要判断的是
// 「脚本有没有崩 / 资源有没有加载」，不是「数据有没有回来」。
// 立早了没意义（崩在后面照样白屏），立晚了（比如等 /api/env）会在自检慢的
// 机器上被误判成失败、白白重载一次。
window.__nagiBooted = true;

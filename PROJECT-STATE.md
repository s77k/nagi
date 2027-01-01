# Nagi 项目维护手册

> 本文件是 Nagi 唯一的主维护入口：接手、构建、改代码、查故障、定计划，都以本文为准。查历史提交用 `git log`，不要把旧聊天或盘外报告当作现状。本次为全量重写：章节结构沿用，所有问题条目重新编号并按领域划分（见 §3.3 与 §16.2）。

当前快照时间：2026-12-27。版本：**0.1.4**（基准提交：`974bd9168bb3264a59d930ff8ee607f5abcbabd5` / `974bd91`）。当前程序：`nagi/nagi.exe`。本轮完成：各站图文/视频/直播链接形态与分享短链展开、后端连接池与路由复用优化、前端任务卡轻量指纹与 SSE 指数退避、浏览器扩展升级至 **0.1.4**、清理 7 个 `_MEI*` 残留目录、全量回归与重建、文档更新及纯净版打包（`nagi-v0.1.4`）。**未经用户要求不提交 Git。**

---

## 1. 启动、构建与交接

### 1.1 接手顺序

1. 先看 §3 的构建指纹、验证边界与未提交清单；再看 §8 的近期修改计划与 §9 的发展计划。
2. 查现象从 §5「从症状找到源码」和 §11「排障顺序」进入，不要从零散提交信息反推现状。
3. 动直播、对账、路径、图片任务、扩展后台之前，先读 §7 对应小节；这些地方都有反复踩过的边界。
4. 本轮代码仍是未提交状态。追溯某个 exe 对应哪个提交，只认 `go version -m nagi.exe` 的 `vcs.revision`，不要只信文档里的提交号。
5. 有正在录制的直播时不要重启进程；先执行「结束并保存」，确认成品落地，再动 exe 或配置。

### 1.2 构建

```bash
# 设置 Go 工具链与缓存（按本机环境调整）
gofmt -l internal/ main.go
go vet ./...
go test ./... -count=1 -timeout 300s
go build -trimpath -ldflags "-s -w -H=windowsgui" -o nagi.exe .
```

- Go 工具链：实际版本 Go 1.27.3（需要 Go 1.27+，与 `go.mod` 一致）。
- `CGO_ENABLED=0`，目标为 Windows amd64。本机无 gcc，`go test -race` 不可用；并发正确性靠确定性测试和共享状态快照，不靠竞态检测器。
- `rsrc.syso` 与 `nagi.ico` 是图标构建输入，已入库。缺失时构建不会报错，但 exe 会静默没有图标。
- `web/` 通过 `go:embed` 内嵌。改任何前端文件都必须重建 exe；`index.html` 中的资源版本占位符在运行时替换，不能直接与磁盘文件逐字节比较。比对静态资源时应取 `/static/app.js`、`/static/style.css`，并确认与磁盘 md5 一致。
- Markdown 文档不进入 `go:embed`。仅修改 `PROJECT-STATE.md` 或 `extension/README.md` 不需要重建程序，也不会改变 exe 哈希。
- `-H=windowsgui` 不能删，否则启动会弹黑框。
- `-no-open` 表示只起本地服务、不开原生窗口；不是节能模式，也不是后台服务模式。
- `go:embed` 只内嵌前端。Go 依赖通过 `vendor/` 随项目管理；yt-dlp、ffmpeg、ffprobe、Node.js、gallery-dl、bgutil-pot 等外部程序放在 `bin/`，不嵌入 exe。
- 浏览器扩展在 `extension/`，独立于 exe；改完要在浏览器扩展管理页重新加载，重建 exe 不会更新已加载的扩展。

### 1.3 本地服务与实例约束

- 服务只监听 `127.0.0.1`，默认端口 8765。端口被其它程序占用时，最多向后尝试 10 个端口，即 8765–8774。
- 浏览器扩展固定查找 8765–8774；端口设到范围外时，桌面端能启动不代表扩展能发现。
- 同一项目根目录通过 Windows 命名互斥量限制实例。已有实例时再次双击优先唤起窗口，唤不到才打开浏览器。
- 写接口必须带 `X-nagi` 头，Origin 必须为本机或放宽后的扩展来源；这是为了防止跨站请求写入 `ytdlp_cmd` 这类会被执行的设置。
- 启动会执行环境预热、任务对账和残留清理。预热里的出口探测**会联网**：`proxy.Detect` 加 `proxy.EgressSnapshot` 会去 cloudflare trace / ipify 实测出口 IP（后台异步，不挡首屏）；不联网的只是 `main.go` 自己那一段。设置页仍是当前出口的权威显示位置。

---

## 2. 不改变的产品边界

1. **单人、单用户、单 Windows 机器。** Windows 11、150% 缩放是主要环境；中文单语界面，无账号体系，无多人并发，不做非 Windows 版本。
2. **便携自包含。** `bin/`、`data/`、`media/`、`logs/`、`web/`、`extension/`、`plugins/` 都在项目根下，一个文件夹拷走即用。不注册服务、不写注册表、不依赖安装包。
3. **默认不发起真实下载。** 需要真实站点下载、直播录制或收费内容验证时，必须先取得用户明确许可。
4. **登录态只来自用户主动导出的 Netscape cookies 文件。** 不驱动用户登录，不读取日常 Chrome/Edge 的 cookie 库；相关尝试已确认不可行。
5. **不碰 DRM。** 加密档只提示，不绕过。
6. **用户数据不外发。** `data/cookies/`、`data/browser-profile/`、`data/webview/`、`logs/`、`media/`、完整媒体地址和未脱敏日志不得随问题反馈外发。
7. **能跑的代码不乱重构。** 优化要先给出 `file:line`、收益和代价；明确缺陷应先在旧实现上验证会失败，再修复并回归。
8. **不给用户加重试冷却。** 用户撞到登录或风控问题后会自己换节点并立即重跑；不增加拦住手动重试的计时器、限速器或冷却窗口。
9. **不新增依赖和框架。** Wails/WebView2 是已批准的窗口层例外；不引 Vue/Vite、图标库、第二套前端或第二份数据索引。
10. **队列、素材库、下载台账是三本不同的账。** 清除素材库记录、取消任务、清理残留、结束并保存是不同语义，不能混成一个按钮。
11. **空间信息只出现在顶栏、设置预算和自检项。** 不做磁盘到线自动收尾，不在任务卡上写剩余空间。
12. **不做素材库轮询或文件系统监听。** 用户要的“实时”就是启动时对账一次、手动刷新时对账一次。
13. **同一项目根只许一个实例。** 端口探测失败时只重试，不为绕过互斥而另起一份共用 `data/` 的进程。
14. **前后台一体。** 托盘图标从程序打开就常驻（不是点 × 收托盘才出现）；关闭时选择真退出或收托盘，并可记住偏好；程序不会自己退出，托盘“退出”就是真退出。
15. **界面纪律。** 长得能点就必须有动作；没有动作的块不要用按钮样式。结论后面直接跟数字，单位沿用用户口径。提示、错误和警告融入版面，不甩大色块。
16. **用户可见面禁用实现术语与内部路径。** 内部目录/文件名、台账、边车、开发备注不得出现在界面、错误卡、提示、toast 里，改成行为描述；可自助排障的技术名词（yt-dlp/ffmpeg/cookies、HTTP 状态码、校验等）按需保留。排障日志面板与“原始报错”折叠区除外。
17. **默认行为固定。** 字幕默认不生成；封面、元数据、章节默认内嵌；X/YouTube 点播默认 H.264+AAC 兼容档；直播默认站点最高档；画质选择不做持久化记忆。
18. **外部工具不自动更新，但缺失可手动下载安装。** yt-dlp、gallery-dl、ffmpeg、node 缺失时在「环境与更新」点「下载」从官方发布页取最新版并落到项目 `bin/`；已有程序仍由人工点击升级，升级后必须真机复验。
19. **素材只认指定保存目录里实际存在的东西。** 素材库只按出处记录显示盘上还在的条目；启动与手动刷新都会对账一次。只剩封面的条目目录视为用户自行挪走，不清理、不报错、也不为它单独记一条记录。

产品主体：粘贴链接 → 解析标题/档位 → 入队 → 下载或录制 → 成品归档 → 写出处记录 → 素材库查看与检索。旁路两条：纯图帖走 gallery-dl 勾选下载；直播录制中可「结束并保存」把已写片段转正。

---

## 3. 当前交付与验证边界

### 3.1 当前构建指纹

| 项目 | 当前值 |
|---|---|
| 程序 | `nagi/nagi.exe`（15,474,688 字节） |
| SHA-256 | `76a4a3a4271cccb54aa8d1f196e88b71b133dc87eb5d0be4f10391b18ad3545d` |
| Go 版本 | `go1.27.3` |
| 模块 | `nagi v0.0.0-20261213054432-974bd9168bb3+dirty` |
| VCS | `git`，`vcs.revision=974bd9168bb3264a59d930ff8ee607f5abcbabd5`，`vcs.time=2026-12-13T05:44:32Z`，`vcs.modified=true` |
| 构建标志 | `-trimpath=true`、`CGO_ENABLED=0`、`GOOS=windows`、`GOARCH=amd64`、`GOAMD64=v1`、`-H=windowsgui` |
| 主要依赖 | `github.com/wailsapp/wails/v3 v3.0.0`、`golang.org/x/sys v0.48.0`、`github.com/adrg/xdg v0.5.3`、`github.com/go-ole/go-ole v1.3.0`、`github.com/mattn/go-colorable v0.1.14`、`github.com/mattn/go-isatty v0.0.20` |

`+dirty` 来自未提交的工作区改动，不是构建失败。要消除它，顺序只能是「提交 → 重建 exe → 之后不再修改会改变构建输入的文件」。本轮按用户要求保留未提交状态。

### 3.2 当前规模与静态口径

| 项目 | 当前口径 |
|---|---|
| Go 包 | 26 个，含根包；25 个 `internal` 包 |
| 有测试的 Go 包 | 25 个；`internal/power` 没有测试文件 |
| HTTP 路由注册 | 62 处 `mux.Handle*` |
| 业务方法与路径组合 | 56 个 GET/POST/DELETE；另有 4 个 OPTIONS 预检、首页与静态资源入口各 1 处 |
| Settings 键 | 26 个 |
| Patch 可修改键 | 24 个；`port` 与 `ffmpeg_proxy` 不接受普通设置补丁 |
| 素材库接口返回 | 最近最多 300 条，并回传真实 `total` |
| 任务历史 | 通常保留最近 400 条；运行中或排队中的任务不裁剪 |
| 扩展版本 | 0.1.4，Manifest V3 |
| 扩展每标签页缓存 | 去重后最多 24 条媒体请求记录 |
| 主页面静态 ID | 114 个，无重复 |
| 扩展弹窗静态 ID | 15 个，无重复 |

### 3.3 已修复问题台账（按领域重新编号）

> 旧版连续编号 `1–42` 已废止。现按领域重新划分：`D` 数据与对账、`I` 图文与图片、`S` 接口与安全、`P` 解析与升级、`W` 窗口与进程、`U` 界面与扩展。历史提交里的旧编号不再与本文对应，按现象查 §5、按时间查 `git log`。

**D · 数据、对账与存储**

- **D-01** 对账改成三态判定：`pathState` 区分「在 / 明确没了 / 暂时访问不到」；判「没了」必须同时满足 `fs.ErrNotExist` 与所在卷可达；保存目录本身不可达时整轮跳过，一条记录都不动。
- **D-02** `SweepReport` 增加 `unreachable` 与 `skipped`，`/api/files/reconcile` 回包与前端 toast 照实显示跳过与保留条数，不把跳过报成「已刷新」。
- **D-03** `repairDests` / `repairSizes` / `dropStaleTasks` 的磁盘 I/O 全部移出 `e.mu`（锁内取快照 → 锁外 stat → 锁内按结果改），离线盘不阻塞进度、SSE 与 `/api/tasks`。
- **D-04** 对账判定口径收成一份 `staleTask`（三态），生产路径与测试共用；空路径与进行中任务返回 `pathPresent`。
- **D-05** 卷可达判定留测试缝 `volumeReachableFn`，三态对账测试不再依赖本机盘符环境。
- **D-06** `SweepStale` 先修 Dest 再修字节数；`dropStaleRecords` 复用 `provenance.Each`，大写 `.JSON` 标题回退统一去后缀。
- **D-07** 素材库列表稳定排序（`recorded_at` 倒序 + 记录编号次级键）；拒绝过期响应，显示真实总数与 300 条范围提示；取消隐藏的启动预加载。
- **D-08** 图片集成品夹的 `_src.txt` 改为追加（一行一个来源），同名不同来源不再互相覆盖出处。
- **D-09** 出处记录 ID 统一去 `.json`/`.JSON` 后缀，列表、封面、删除共用同一口径（`provenance.Each` + `config.ProvenanceFile`）。
- **D-10** `Engine.save()` 的取快照与写盘收进同一把 `saveMu`（锁序 `saveMu → e.mu`），并发保存不会因落盘倒挂把 `tasks.json` 回退一步。
- **D-11** `ReconcileRecords` 与 `SweepStale` 共用 `reconcileMu`，开机对账与素材库手动刷新不会边补边删或补出重复出处。

**I · 图文与图片通道**

- **I-01** 图片保存目录不可用时返回 HTTP 500，不再静默写到项目根；普通视频、直播和双轨任务在启动前统一检查输出目录，失败写 `output_dir` 错误卡。
- **I-02** 图片保存目录只裁剪末级标题，不截断用户父路径；逼近 Windows 260 字符上限时同样只缩末级标题。
- **I-03** 图片序号续编支持四位数以上，同时排除日期式文件名的误判。
- **I-04** 图片处理异常不再计为成功；进度回调 panic 时释放互斥锁，工作线程不再永久阻塞。
- **I-05** 图片选择器状态隔离（`pickerState === st`）、重复提交防护（`st.downloading`）、取消回显与原图入口（`full` 字段）。
- **I-06** `/api/images/thumb` 能力校验：会话必须真实存在，且 `u` 必须在这次扫描写下的 `_items.json` 白名单里。
- **I-07** `/api/images/download` 与 `/api/images/thumb` 共用会话白名单：逐项校验勾选地址，拒绝伪造会话与清单外 URL，也不再借 `body.SID` 删除别的识别会话缓存。
- **I-08** Instagram `/p/` 纯图帖 12 秒受控预扫；超时但已解析出条目时保留清单（不标纯图），视频探测确认 `no_video` 后直接复用，避免二次扫描。
- **I-09** 图片任务取消时 `EndImageSet` 在锁内复核取消状态并返回实际最终状态，迟到完成回调不能覆盖取消。
- **I-10** Instagram `/share/<码>` 短链识别：已接入 `gallerydl.InstagramPost`（预扫）与 `Scannable` 门槛；预扫返回纯图时直接进选图器，混合或未决时继续视频探测。yt-dlp 展开成规范 `/p/<短码>/` 后因无视频退出非零时，`resolvedURLFromStdout` 从 stdout JSON 取规范 `webpage_url`（`ProbeError.ResolvedURL`），`handleParse` 在 `no_video` 时优先复用已扫清单或用规范地址补扫，不接收图片的请求回 `resolved_url`，选图器响应带 `url`，前端与保存出处都用规范地址。

**S · 接口与安全**

- **S-01** `GET /api/updates` 与 `GET /api/env?force=1` 要求 `X-nagi` 头，挡住跨站 `<img>` 触发子进程探测。
- **S-02** 本机写闸统一收在 `localWriteGuard`：写请求必须带 `X-nagi`，Origin 只放行本机与扩展来源（`chrome-extension://`、`moz-extension://`），`null` 不放行。
- **S-03** `cleanup.Cleanable` / `Remove` 对 `data/tmp` 下受保护资产（`bgutil-pot`、`updates`）的任意子路径——目录与文件一视同仁——一律拒绝，堵住精确路径绕过整目录保护。
- **S-04** 素材库删除与封面接口对记录编号做字符闸（禁止 `/ \ . : * ? " < > |`），路径由服务端推导，不接受调用方传路径。
- **S-05** 写接口统一 body 上限：超限回 413 并说明上限，坏 JSON 回 400；空 body 放行的接口走 `decodeLooseBody`。

**P · 解析、下载与升级**

- **P-01** FFmpeg 自检只验证实际会被任务选中的程序（`config.FfmpegExe`），不再用备用版本掩盖故障；落盘缓存代际提升到 2。
- **P-02** 升级链路在运行下载来的二进制之前先比 SHA-256（yt-dlp 的 `SHA2-256SUMS`、nodejs.org 的 `SHASUMS256.txt`）；清单地址与下载地址同目录同版本（yt-dlp 钉 `releases/download/<tag>/`）；校验清单只接受 64 位十六进制哈希；失败话术区分「没法校验」与「没通过完整性校验」；没有清单的来源照实记成未做完整性校验。
- **P-03** 升级暂存目录 `data/tmp/updates` 进受保护名单；`sweepStaleStages` 只清不在升级中的组件暂存，升级途中点清理不会删掉下载中的包。
- **P-04** 「升级」按钮在 `ok` 状态也放开；轮询失败时恢复按钮可点状态。
- **P-05** yt-dlp 升级从 `config.YtdlpCmd` 解析实际在用路径，拒绝替换项目目录之外的程序；升级入口检查 `Engine.Working()`，有任务在下载或录制时直接 409；替换成功后删除 `.bak`；只跑一次 `probeVersion` 复验。
- **P-06** yt-dlp 版本探测按整组命令前缀后接 `--version`（与 `envcheck.checkYtdlp` 同口径）；自动升级遇到首段为解释器（python/node/deno/bun/cmd/powershell/pwsh/sh/bash）的自定义前缀明确拒绝并说明原因，不再覆盖解释器。
- **P-07** 批量入队 `POST /api/tasks/batch` 与 `/api/parse`、`/api/tasks` 单条口同序幕：先 `ytdlp.CanonicalURL` 再校验，抖音 `modal_id`、radiko 分享链接不再落成 yt-dlp 不认的壳地址。
- **P-08** `registrySettings` 区分「探测失败」与「系统确实没配代理」：失败只缓存 5 秒并记日志，不再把空表缓存 60 秒冒充确认。
- **P-09** 下载器参数与路径：`buildArgs` / `liveTracksArgs` / `handoffPairArgs` 改用 `config.OutputPath`（不建目录），目录统一由启动前检查创建；`yt-dlp.conf` 保持纯 ASCII，不加回 `--no-warnings`。
- **P-10** 图片/缩略图 HTTP 连接复用：`proxy.ClientFor` 改为按归一化代理串缓存共享 `http.Transport`（`ForceAttemptHTTP2`、`MaxIdleConnsPerHost=8`、`IdleConnTimeout=90s`），每个 client 仍独立持有 timeout；同一 CDN 连续取图不再每张重做 TCP+TLS 握手，不同代理/直连不串用连接。
- **P-11** 下载启动分阶段计时（只写内部诊断字段，界面不读）：`StageSpans` 追加 `spawn`（进入 open → 子进程启动）、`extract`（启动 → 首个下载/进度标记）、`first_byte`（Destination → 首条进度）、`transfer`（首条进度 → 离开 download）；`startChild`、`parseLine` 与 `spawnFFmpeg` 打点，仅保留首次值，兼容旧 `tasks.json`。
- **P-12** B 站直播主播名预取与 yt-dlp 探测并行：探测启动前对 `live.bilibili.com` 房间并发请求房间接口（`prefetchBiliCreator`，随探测 ctx 取消、缓冲 channel 回收），yt-dlp 返回后仅在「B 站 + 直播 + 名字缺失」时采用结果；不再在探测结束后串行多等最多 5 秒，非 B 站直播 URL 不发请求。
- **P-13** X Space 回放总时长与进度百分比：X 的 `/status/<id>` 直播链接由 yt-dlp 解析成 `twitter:spaces`（`was_live` 回放，音频档 `protocol=m3u8` 无 duration）。`CheckWindow` 对 `twitter:spaces`/`TwitterSpaces` 读音频档 m3u8 清单（`EXTINF` 总和 + `ENDLIST`），回放时填 `Window`/`DurationSec`/`Duration`，正在播的 Space 不造片长；`xSpaceLive` 对已结束回放同样从清单读总时长。引擎 `parseLine` 对无百分比进度行在 `DurationSec>0` 时按已录时钟算百分比（yt-dlp 委托 ffmpeg 的 `size=… time=…` 与直播进度行两条路），无分母直播保持只显示已录时长/字节；前端直播卡在 `progress>0` 且未完成时显示百分比；原生 Space 回放的起点提示改为「录的是完整回放」。
- **P-14** 抖音点播详情接口 403 修复（2026-12-27）：根因是抖音 `aweme/v1/web/aweme/detail/` 前的 ArgusSecurityPlugin 要求精确小写请求头 `x-tt-argus: 1` 与 `uifid: <cookie UIFID/UIFID_TEMP>`，而 yt-dlp 的 urllib 栈把头名规范成 `X-Tt-Argus`，被网关判成 `Signature Not Found`。新增项目自带 yt-dlp 插件 `plugins/douyin-argus/yt_dlp_plugins/extractor/douyin_argus.py`（私有子类覆盖 `DouyinIE`，用 `http.client` 发送原始小写头；`baseArgs` 仅对 `site == "douyin"` 传 `--plugin-dirs`）。该问题只属于抖音，不改其它站点或全局请求头。插件失败（cookies 缺失/过期或其它 HTTP 状态）时保持既有 `Fresh cookies` / 原始报错分类，抖音处置话术改为提示补含 `UIFID` 的 cookies，仍失败再用扩展「发给 nagi 下载」。
- **P-15** Twitch 直播卡片规范化：`BuildPreview` 的平台显示名改用 `cookies` 站点表的显示名（`TwitchStream` → `Twitch`，与自研直播的站点口径一致，未识别站点才回退提取器键）；`CheckWindow` 识别 `twitch:stream`/`TwitchStream`，按 Twitch「从开头」走本场回放（VOD）的语义给出可回溯结论与提示，不再套用 YouTube 式 HLS 序号判据（Twitch 清单序号从开播累计，会被误判成开头已滚出）；前端录制起点提示按 Twitch 回放语义显示；`RequeueLive` 重建续录任务时补齐 `platform`、`published`、`thumbnail`、`duration`、`live_cap`、`live_status`、`window` 等元数据，第二段录制卡与素材库条目不再丢平台/封面。
- **P-16** 缺失工具的程序内下载安装（2026-12-27）：`resolveLatest` 统一检查与直接下载的版本/地址解析；`gallery-dl` 加入组件列表，tag 从 Codeberg `releases/latest` 跳转取得（GitHub 仓库只发源码），展示版本去掉 `v` 前缀。组件缺失时页面显示「未安装」与「下载」按钮，不必先点「检查更新」，后端现查同版本地址后复用下载、SHA-256 校验、落位、复验与回滚链路；`planUpdateTargets` 区分「替换项目内已有文件」与「首次安装到项目 `bin/`」，拒绝替换系统 PATH 程序与解释器型自定义 `yt-dlp` 命令；`placeFiles` / `restoreFiles` 支持无 `.bak` 的首次安装回滚；安装完成后前端自动刷新自检与环境状态。`bgutil-pot` 因资产名不固定仍需手动放置。
- **P-17** 抖音图文帖识别与取图（2026-12-28）：根因是 `gallery-dl` 1.32.21 没有抖音提取器、`yt-dlp` 的 `DouyinIE` 对 `media_type=2` 图文帖只把 `video.play_addr` 的 `.mp3` 背景音乐当视频吐出（或对 `/note/<id>` 报 `Unsupported URL`），正文图在详情接口 `aweme_detail.images` 里。新增 `internal/gallerydl/douyin.go`：帖子级门槛 `/note/<id>`、`/video/<id>`，按 `plugins/douyin-argus` 同一套协议请求 `aweme/v1/web/aweme/detail/`（Go 的 `Header.Set` 会规范化头名，必须直接写 `req.Header["x-tt-argus"]` 与 `["uifid"]` 小写键），把 `images[].url_list` 优先挑 jpeg 直链与宽高折成图片通道 `Result`，不依赖 `bin/gallery-dl.exe`；`errorsx.KnownImageOnly` 短路 `/note/<id>`、`ImageCapable` 纳入 `douyin.com`，`/api/parse` 直接提示「已改为识别图片」，`/api/images/scan` 门槛与文案同步放行。实测 `https://www.douyin.com/note/7721336434518725499` 抽出 2 张 jpeg（2166×2160、2160×2876），直链带本站 cookies 下载 HTTP 200 / `image/jpeg`。**同日追加 `/video/<id>` 形态**：网页地址栏与 `modal_id` 折规范后都是 `/video/`，yt-dlp 对它会“解析成功”并只产出背景音乐 mp3（实测成品为 29 秒 `.mp3`）；`handleParse` 在 `KnownImageOnly` 之后、Instagram 预扫之前对 `DouyinPost && !DouyinNote` 先调 `scanPost` 做图文预判，`PureImages` 时 `AcceptImages` 直接进勾选器、否则回 `no_video` 提示，详情接口失败则记录日志并继续正常视频探测（不阻断）。真机 `/api/parse` 对 `https://www.douyin.com/video/7721336434518725499` 返回 `ok:true`、2 张图、标题「长安安安（求关注版） · 7721336434518725499」；单测 `internal/server/douyin_parse_test.go` 覆盖图文直达、纯视频、扩展请求、预判失败四种分流。**同日全平台识别审计补充**：① 抖音单音频 `douyin.com/music/<id>`（原声/音乐页）：yt-dlp 无适配器、页面无 `RENDER_DATA` 音乐详情，改由插件新增 `DouyinMusicIE`（普通插件提取器，不能用 override 子类改 `_VALID_URL`——yt-dlp 按基类 `DouyinIE` 的 `/video/` 分派，override 只替换方法不换匹配）请求 `/aweme/v1/web/music/detail/` 取 `music_info.play_url`，回单条 mp3 info；`DouyinNoteIE` 对 `/note/<id>` 给出「走图片通道」的明确 expected 错误；② `BuildPreview` 在 `formats` 为空且 info 自带 `url` 时用 `info` 自身补一条格式（Kind 按 `vcodec/acodec` 判出 `audio`），否则原声页预览卡没有档位行；③ `CanonicalURL` 把 `iesdouyin.com/share/note|slides/<id>` 折成主站 `/note/<id>`（实测 302 目标），`ExternalIDOf` 认 `/note/`、`/music/`；④ TikTok 图集 `tiktok.com/@user/photo/<id>`：yt-dlp 只认 `/video/`，gallery-dl 有 `TiktokPostExtractor`，`KnownImageOnly` / `ImageCapable` 精确到 `/photo/`、`gallerydl.Scannable` 放行 `ttPhotoRe`，视频帖与主页照旧不放行；⑤ 真机 `/api/parse` 验证：`music/7717695908791470882` → `ok:true` 预览（抖音、29 秒、1 条 `audio` 档、presets `best/audio`），`video/7721336434518725499` → 2 张图，`note/...` 与 `iesdouyin.com/share/note/...` → `no_video` → `/api/images/scan` 2 张图，真实视频 `video/7696107398611717403` → 84 个格式（未受影响）。
- **P-18** 识别判据一致化与图片保存并发加固（2027-01-01）：① `errorsx` 的 TikTok 图集判定原先用 `strings.Contains(path, "/photo/")`，比 `gallerydl.ttPhotoRe` 宽（`/@u/video/1/photo/1` 会被判成「已改识图」而图片门槛拒绝，用户只看到一次没有后续的失败）；统一为同形状的 `tiktokPhotoPathRe`（`^/@[a-z0-9_.-]+/photo/[0-9]+/?$`），`KnownImageOnly` 与 `ImageCapable` 共用。② `/api/images/scan` 拒绝文案补上 TikTok 图集，并把「四种」改为「五种」。③ 同标题夹的并发图片保存：包级 `imageNumberMu` 只在锁内完成编号预留（`reserveImageNumbers` / `releaseImageNumbers`，同夹在途批次全部结束才回收槽位），下载本身不持锁，修复 §8 P1 遗留的并发重号/覆盖问题，同时不让不同标题夹的保存互相阻塞；新增 `fetchPictureFn` 测试接缝、`TestConcurrentImageDownloadsDoNotReuseNumbers`（两帖同标题并发，断言 001/002 不重复）与 `TestImageDownloadsInDifferentFoldersDoNotSerialize`（一个请求卡在下载时，另一个不同标题的保存必须能完成）。④ 审查修正：`errorsx.ImageCapable` 的抖音判据从整站收窄到帖子级 `/video|note/<id>`（主页、直播间失败不再被改判 `no_video`，探测预算保持 240 秒）；`/api/images/scan` 的缺 gallery-dl 判定移到短链展开与规范化之后（`iesdouyin` 分享页折成 `/note/` 后不再误报 503）；更新面板点「下载/升级」前置忙标记，安装快速完成也能触发一次自检与顶栏刷新。

**W · 窗口、进程与退出**

- **W-01** 窗口关闭确认改为「前端就绪才交给网页」：前端在 `__nagiAskClose` 定义完成后通过 `GET /api/close-action` 置位 `pageCloseReady`，冷启动立即点 ×/Alt+F4 时回落原生确认框。
- **W-02** Wails 懒创建 HWND 时，`waitForWindow` 在拿到句柄后补应用窗口位置与最大化状态，不再把 `SetPosition` 打在 0 上。
- **W-03** `main.go` 先 `setupLog()` 再 `config.LoadErr()`，坏设置解析错误写入 `logs/server.log`，不再因 `-H=windowsgui` 无控制台而静默丢失。
- **W-04** 退出收尾单一路径（`QuitNow` + `quitOnce`）：停任务 → 视模式清碎片（有在途素材则保留）→ 关辅助进程 → 回收缓存 → 退出；窗口侧三条原生路径一律 `keep`。
- **W-05** 原生关闭框按钮文案改为「停掉在跑的任务，保留未完成片段」，与 `keep` 行为一致（原写「清理残留」）。
- **W-06** 原生窗口底色 `windowBg` 对齐 CSS `--bg`：浅色 `#dbd2e9`、深色 `#17131f`，与首屏 `theme-color` 同值。
- **W-07** 托盘图标改为启动即常驻：`hookWindow` 挂上子类化后添加（`addTrayIcon` 去重）；`restoreFromTray` 不再移除图标，只有 `startQuit` 才摘除。点托盘图标/菜单「打开 nagi」时按窗口状态分流：最小化 `SW_RESTORE`、隐藏（收托盘）`SW_SHOW`（保持隐藏前的最大化状态）、已可见（普通/最大化）只置前不改变窗口状态（`trayRestoreCmd`），避免把最大化窗口还原成普通大小。处理 `TaskbarCreated` 广播：explorer.exe 重启清空托盘图标后重置 `trayAdded` 并重新添加，图标不会就此消失。

**U · 界面、文案与扩展**

- **U-01** 托盘退出菜单文案精简为「退出」。
- **U-02** 前端两套设置自动保存管线（主表单与高级键）互相让路并串行；静态行渲染抽公共函数。
- **U-03** 浏览器扩展后台在缓存恢复完成后按序处理新增记录与标签关闭，避免旧快照覆盖新状态。
- **U-04** `extension/README.md` 全量重写，并随本轮扩展改动更新（版本、权限、行为）。
- **U-05** 用户可见文案清理：内部路径（`data\cookies`、`data\provenance`、`data\archive.txt`、`bin\…`、`plugins\…`）、内部叫法（台账、对账、边车、预览会话、主通道、字符串数组、参考项目、`bgutil:cli`、`botguard_snapshot.bin` 等）全部退出界面与错误卡；可自助排障的技术名词（yt-dlp/ffmpeg/cookies、HTTP 状态码、SHA-256、HLS/fmp4/SABR 等）保留。
- **U-06** 浏览器扩展 0.1.4：清单补 `clipboardWrite` 权限（Firefox 扩展页复制需要），去除冗余 `http://127.0.0.1/*` 声明；弹窗底部显示扩展版本号；已连接时点击连接状态直接打开 nagi；补齐 B 站图文动态、Twitch 保留路径/片段、TikTok 与 niconico 直播及尾斜杠识别；嗅探与取流 URL 解析加 `try/catch` 容错；弹窗底色对齐主程序；文案改为「已复制 cookies 文本」「从播放器或页面请求取流」。
- **U-07** 代码瘦身：GitHub 三组件检查表驱动、预热与 `/api/env` 共用 `collectEnv`、补 `config.ProvenanceFile` / `ScanSessionDir` 统一路径拼接、删除只写不读字段与同义函数。
- **U-08** SSE 卡片列表级增量渲染（按任务指纹复用节点，展开状态保留在 `cardUI`）；运行中卡片内部增量更新仍列在 §8。
- **U-09** 顶栏胶囊全部可操作：`N 项待处理` → 设置「环境与登录」卡片并滚到第一行待处理项；`空间` → 「下载与网络」的空间预算输入框；`代理可用/不可用` → 代理地址输入框；`队列已暂停` → 队列页暂停键；`自检未就绪` → 重试并定位到环境清单。胶囊改为 `<button>`（键盘可达，`aria-label` 含去处），悬停提示写明去处，落点展开卡片、缓动滚动、聚焦并柔和高亮。页面实测顶栏右侧交互区宽度后经 `POST /api/window`（`action=title-reserve`）上报，Go 侧 `hitDragBar` 动态让出整块给点击（此前写死的 190 逻辑像素只罩住窗口三键，胶囊会落进拖拽区被 HTCAPTION 吃掉点击），其余顶栏仍可拖窗口、窄窗至少保留 `dragMinPx` 可拖。跳转滚动用自定义 easeInOutCubic（280–620ms，减少动态效果时直达），高亮用 outline 颜色淡入淡出，卡片展开带入场动画；连续点击只让最后一次跳转生效（`jumpSeq` + `scrollAnim`，滚动中途被顶掉时不抢焦点）；浏览器回落模式不上报命中区（`nativeWindow`）。
- **U-10** 界面与后端一致性复查修复：队列页暂停/继续后立即刷新顶栏「队列已暂停」胶囊（以前要等下次进设置/维护页 `loadEnv` 才消失）；「设置还没读出来」提示里的卡片名统一为「环境与登录」；顶栏胶囊区留 3px 内边距（负外边距抵回）避免键盘焦点环被滚动容器裁掉；输入框跳转高亮落在包着它的 `label` 行；`/api/window` 的 `title-reserve` 动作补服务端测试。
- **U-11** 设置页自动保存状态条改为统一状态模型：主表单与高级设置两条保存链只更新 `saveUI`，由 `renderSaveStatus` 按「搬文件中 → 错误 → 保存中 → 待保存 → 已保存 → 空闲」优先级渲染；错误按管线分别保留，不会被另一条管线保存成功覆盖；防抖等待期立即显示「待保存…」；成功显示 `已保存 · HH:MM`（悬停 title 显示完整时间），换目录仍显示搬了文件数与大小；状态条带 `role="status" aria-live="polite"` 和状态圆点/保存中呼吸点（减少动态效果时关闭动画）。
- **U-12** 代码去重与残留清理（2026-12-27）：`engine.asString` 与 `ytdlp.str` 合并为 `textutil.AnyString`（新增纯函数单测），`gallerydl.clip` 改用 `textutil.Clip`，`server.dirBytes` 合并为 `envcheck.DirBytes`，站点显示名统一走 `cookies.SiteByKey` / `siteLabel`；删除无用的旧版程序备份 `nagi.exe~` 与源码树内空的测试残留目录（`internal/ytdlp/data`、`internal/tiktok/tmpverify`）。行为与对外接口不变；`internal/textutil` 现有测试文件。

### 3.4 本轮验证结果

| 验证 | 结果 |
|---|---|
| `gofmt -l internal/ main.go` | 无输出 |
| `go vet ./...` | 通过 |
| `git diff --check` | 通过 |
| JavaScript/MJS 语法检查 | 9 个自有文件全部通过（`node --check`） |
| 全量 Go 回归 | 26 个包：25 个 `ok`，`internal/power` 无测试文件 |
| 本轮定向回归 | 批量入队折规范形态（抖音 `modal_id`）、`ytdlp_cmd` 多段前缀版本探测与解释器拒绝升级、受保护暂存文件子路径不可删、PO token 组件故障话术断言（`BotGuard` + `别连着重试`）、界面文案与后端一致性断言、顶栏胶囊跳转锚点（`chipJump` / `自检未就绪`）、顶栏动态让位命中（上报交互区覆盖胶囊点击 / 左侧仍可拖 / 窄窗至少留 `dragMinPx` / 负值归零）、`/api/window` `title-reserve` 动作（200 / 未知动作 400）、同代理 `ClientFor` 复用 Transport 且直连/异代理不串用、`biliCreatorPrefetchable` 仅认 B 站直播、`StageSpans` 记录 `spawn/extract/first_byte/transfer`、`trayRestoreCmd` 隐藏保持最大化/最小化还原/已可见只置前三种分流、Instagram `/share/` 规范地址补扫与 `resolved_url` 回传、`resolvedURLFromStdout` 只认 http(s)、X Space 回放清单时长只对 ENDLIST 生效、已知总时长时无百分比进度行算百分比 —— 全部通过 |
| 只读实测（12-27） | 用随包 yt-dlp 对 X `/status/` 直播链接做 `-s -J` 探测（确认落成 `twitter:spaces`、`was_live` 回放、`is_live=false`、音频档 m3u8）并读清单确认 `ENDLIST` 与 3709.6 秒总时长；对三种 X 图片推文链接形态做 `-s -J` 均识别出同一推文号并返回预期的无视频提示；对 Instagram `/share/` 规范 `/p/` 地址用随包 gallery-dl 抽取到元数据（`count: 2`），`/share/` 本身返回 HTTP 200 且带有 Instagram 元数据（原字面量计数脚本未适配缩进 JSON，未把 0 当作结论）；更早阶段曾做过一次限速短跑观察 yt-dlp 委托 ffmpeg 时的 `size=… time=…` 无百分比输出（临时目录已清理，未写入项目素材） |
| 界面/接口静态审计 | 脚本核对：`app.js` 引用的 `#id` 全部存在于 `index.html`；静态按钮/控件全部有绑定或走 `SET_FIELDS`；49 个 `/api/*` 调用与 `server.go` 62 处注册逐一对上；5 个 tab 与 5 个 view 一致；无未使用的顶层 JS 函数、无未使用的 Go 非导出函数；CSS 无同块重复属性（同名选择器均为主题/响应式覆盖） |
| 主页面静态 ID | 114 个，无重复 |
| 扩展弹窗静态 ID | 15 个，无重复 |
| Windows amd64 构建 | 通过，见 §3.1 指纹 |
| 新 exe 的 `/static/app.js` 与磁盘 md5 比对 | 未执行：本轮没有起服务（起服务会跑一次对账并动 `data/provenance`，未获授权）；构建在改前端之后完成，内嵌按 `go:embed` 取当前磁盘那一份 |
| 真实站点下载与真实直播录制 | 本轮未执行 |
| 新构建原生窗口真机验收 | 本轮未执行 |
| 扩展真机重新加载与弹窗验收 | 本轮未执行；扩展源码改动后需在浏览器扩展管理页重新加载 |
| Firefox 扩展兼容性 | 未实测，清单声明不等于验收 |
| 系统代理发现相关集成路径 | Go 测试包自身通过，但 `reg.exe` 被环境安全策略拦截，不能声称该路径完整验证 |

系统安全策略曾拦截 `reg.exe`。不得重试被拦截程序，也不得通过其它 shell 或脚本绕过。受影响结论必须按上表边界描述。

### 3.5 未提交文件

基准提交为 `974bd91`。本文件定稿时，`git status --short` 是 76 个修改加 4 个新增（新增 `internal/server/shortlink.go`、`internal/server/shortlink_test.go`、`internal/server/updates_verify_test.go` 及既有测试文件）；最终以实时 `git status` 为准。

```text
PROJECT-STATE.md
extension/README.md
extension/background.js
extension/manifest.json
extension/popup.css
extension/popup.html
extension/popup.js
internal/bilibili/room.go
internal/cdp/cdp.go
internal/cleanup/cleanup.go
internal/cleanup/cleanup_test.go
internal/config/config.go
internal/douyin/fetch.go
internal/engine/archive.go
internal/engine/args.go
internal/engine/browser.go
internal/engine/child.go
internal/engine/engine.go
internal/engine/engine_test.go
internal/engine/finish.go
internal/engine/images_sweep_test.go
internal/engine/imageset.go
internal/engine/imageset_test.go
internal/engine/livetracks.go
internal/engine/progress_bytes_test.go
internal/engine/provenance.go
internal/engine/reconcile.go
internal/engine/rename.go
internal/engine/repair_dest_test.go
internal/engine/run.go
internal/engine/save_race_test.go
internal/engine/still_test.go
internal/engine/sweep.go
internal/engine/sweep_test.go
internal/envcheck/diskcache.go
internal/envcheck/envcheck.go
internal/envcheck/envcheck_test.go
internal/errorsx/errorsx.go
internal/errorsx/youtube_solver_test.go
internal/gallerydl/gallerydl.go
internal/gallerydl/gallerydl_test.go
internal/model/model.go
internal/provenance/records.go
internal/provenance/records_test.go
internal/proxy/proxy.go
internal/proxy/proxy_test.go
internal/server/cover_thumb.go
internal/server/env_settings.go
internal/server/files.go
internal/server/images.go
internal/server/images_test.go
internal/server/parse_advice_test.go
internal/server/parse_diag.go
internal/server/routes_contract_test.go
internal/server/tasks.go
internal/server/updates.go
internal/server/updates_state_test.go
internal/server/vod_conflict_test.go
internal/server/window_action_test.go
internal/server/window_quit.go
internal/tiktok/parse.go
internal/webview/webview_other.go
internal/webview/webview_windows.go
internal/webview/webview_windows_test.go
internal/ytdlp/bili_creator_test.go
internal/ytdlp/nativelive.go
internal/ytdlp/nativelive_test.go
internal/ytdlp/ytdlp.go
internal/ytdlp/ytdlp_test.go
main.go
web/app.js
web/index.html
web/style.css
?? internal/engine/sweep_unreachable_test.go
?? internal/server/updates_verify_test.go
```

---

## 4. 目录与运行依赖

### 4.1 目录

```text
nagi/
  nagi.exe                    唯一构建产物，不入库
  main.go                     入口、监听、单实例、对账、退出流程
  go.mod / go.sum / vendor/   Go 模块与随项目管理的依赖
  rsrc.syso / nagi.ico        Windows 图标构建输入，已入库
  LICENSE                     根项目 MIT 开源协议（extension/ 沿用上游 MIT，见 extension/LICENSE）
  yt-dlp.conf                 探测与下载共用配置，必须纯 ASCII
  internal/                   业务包，见下表
  web/                        index.html、app.js、style.css、图标，内嵌进 exe
  bin/                        yt-dlp、ffmpeg、ffprobe、node、gallery-dl、bgutil-pot 等
  plugins/                    yt-dlp 插件容器（bgutil PO token、douyin-argus 抖音补头）；--plugin-dirs 按组件需要指向其子目录
  data/                       设置、任务、出处、cookie、缓存、临时文件、窗口状态
  media/                      图、纯视频、直播录制成品
  extension/                  MV3 浏览器扩展 v0.1.4
  brand/                      图标源
  logs/                       server.log 与轮转日志
```

`.gitignore` 对 `data/`、`media/`、`logs/` 使用根目录锚定模式，避免把源码树中同名的测试目录一起忽略。`nagi.exe` 与其备份不入库。

### 4.2 Go 包职责

| 包 | 职责 |
|---|---|
| 根包 `nagi` | 启动、embed、监听、单实例、主窗口调用与退出收尾 |
| `internal/bilibili` | B 站直播房间探针、WBI 签名、主播名补查 |
| `internal/browsers` | 本机浏览器目录发现，注册表只读 |
| `internal/cdp` | 裸 CDP、m3u8 嗅探、浏览器进程与 Profile 管理 |
| `internal/cleanup` | 临时文件、缩略图、下载碎片、两处浏览器缓存回收 |
| `internal/config` | 路径根、设置、补丁、工具定位、目录迁移、子进程环境 |
| `internal/cookies` | Netscape cookies 读写、站点表、cookie 统计 |
| `internal/douyin` | 抖音直播 HTML/接口取流与签名 |
| `internal/engine` | 队列、并发、进度、取消、重试、任务状态、成品收尾 |
| `internal/envcheck` | 环境自检、版本缓存、磁盘与空间状态 |
| `internal/errorsx` | 错误判据表、错误码与用户话术 |
| `internal/gallerydl` | gallery-dl 图文扫描、帖子级门槛、纯图判定、缩略图地址 |
| `internal/gating` | 画质档位可用性判据与提示 |
| `internal/guard` | 后台协程公共 panic 兜底 |
| `internal/model` | Preview、Meta、Format、ProbeError 等共享模型 |
| `internal/naming` | 文件名清洗、ID 标记、直播标题 |
| `internal/power` | 睡眠与关机 |
| `internal/proc` | 无窗口启动、进程树终止、资源管理器打开、文本解码 |
| `internal/provenance` | 素材出处记录公共迭代器与字段读取 |
| `internal/proxy` | 出口探测、直连判断、代理形态转换 |
| `internal/server` | HTTP 路由、SSE、缩略图、图片接口、扩展协作、退出接口 |
| `internal/textutil` | 文本裁剪、首个非空值与任意值转字符串 |
| `internal/tiktok` | TikTok 直播取流 |
| `internal/uamap` | 按站点区分请求与拉流 UA |
| `internal/webview` | Windows 原生窗口、托盘、DPI、系统目录选择框 |
| `internal/ytdlp` | yt-dlp 参数、探测、预览、直播清单、PO token 相关逻辑 |

### 4.3 外部工具与版本来源

| 组件 | 已知版本 | 说明 |
|---|---|---|
| Go | 1.27.3 | 本轮直接核实 |
| Wails | v3.0.0 | `go.mod` 与本轮构建元数据核实 |
| yt-dlp | 2026.11.23 | 历史直接核实，本轮未重新检测；人工升级，不自动更新 |
| ffmpeg / ffprobe | 9.0.2-essentials | 历史记录，使用项目内或 PATH 版本时以实际自检为准 |
| gallery-dl | 1.32.21 | 历史直接核实，图文扫描主路径 |
| Node.js | v24.14.0 | 历史记录，用于 yt-dlp JS 求解 |
| bgutil-pot 插件 | 0.8.1 | 第三方插件源码版本标记；不是本项目自有应用代码 |
| douyin-argus 插件 | 本项目自带 | `plugins/douyin-argus`，仅用于抖音点播：覆盖 yt-dlp `DouyinIE`，补 `x-tt-argus` / `uifid` 请求头；其它站点不挂载 |

FFmpeg 的实际选择顺序是：手填且存在的路径 → 项目内 `bin/ffmpeg.exe` → 系统 PATH。设置页标签为「FFmpeg 路径（可选）」，留空时优先使用自带版本。

---

## 5. 从症状找到源码

| 症状 | 优先检查 |
|---|---|
| 链接解析慢或同一链接一直显示解析中 | `internal/server/parse_diag.go`、`internal/ytdlp/ytdlp.go`；同一链接并发解析返回 409，预算按链接类型取 60 或 240 秒 |
| 批量粘贴的抖音/radiko 链接解析失败 | `internal/server/tasks.go` 的 `handleAddBatch` 是否仍走 `ytdlp.CanonicalURL` |
| Instagram 帖子没有进入选图器 | `internal/gallerydl/gallerydl.go` 的 `InstagramPost`、`PureImages`；12 秒预扫失败或含视频标记时继续视频探测 |
| Instagram `/share/` 短链解析失败 | `internal/ytdlp/ytdlp.go` 的 `resolvedURLFromStdout`（取失败输出里的 `webpage_url`）、`internal/server/parse_diag.go` 的规范地址补扫与 `resolved_url` 回传 |
| X Space 回放没有片长/看不到百分比 | `internal/ytdlp/ytdlp.go` 的 `CheckWindow`（`twitter:spaces` 读音频 m3u8 清单）、`nativelive.go` 的 `xSpaceReplayDuration`、`internal/engine/child.go` 的 `parseLine`、`web/app.js` 直播卡的百分比位 |
| 选图器串到上一次会话 | `web/app.js` 的 `pickerState === st` 与 `st.downloading` |
| 图片取消后仍显示成功 | `internal/engine/imageset.go` 的 `EndImageSet` 与 `internal/server/images.go` 的最终状态 |
| 图片保存路径被截断或写到项目根 | `internal/server/images.go`、`internal/engine/run.go`、`internal/engine/args.go`、`internal/engine/livetracks.go` |
| 图片超过 999 张后续编错误 | `internal/server/images.go` 的 `nextImageIndex` / `longImageName` |
| 素材库列表乱序或总数不对 | `web/app.js` 的 `libRequest`、`state.libTotal` 与 `internal/server/files.go` |
| 出处记录存在但封面或删除失效 | `internal/provenance/records.go` 的 ID 提取，封面读取处为 `internal/server/cover_thumb.go` |
| FFmpeg 自检显示正常但任务失败 | `internal/envcheck/envcheck.go` 是否只检查 `config.FfmpegExe`，以及 `diskcache.go` 缓存代际 |
| 视频/直播启动即报保存目录错误 | `internal/engine/run.go` 的启动前检查与错误码 `output_dir` |
| 抖音点播反复报 `Fresh cookies` / 403 | 先确认 `plugins/douyin-argus` 存在且 cookies 含 `UIFID`；细节见 §11 抖音条目与 `internal/server/parse_diag.go` |
| 抖音图文帖只抓到音频 / 报 `Unsupported URL` | `/note/<id>` 走 `errorsx.KnownImageOnly` 短路进图片勾选器；`/video/<id>` 图文帖由 `errorsx.ImageCapable` 改道扫图；抽取实现在 `internal/gallerydl/douyin.go`，403 说明 cookies 缺 `UIFID` |
| Twitch 直播卡片平台名/起点提示/第二段丢平台 | `internal/ytdlp/ytdlp.go` 的 `platformLabel`、`CheckWindow` Twitch 分支；`internal/engine/engine.go` 的 `RequeueLive` |
| 扩展按钮点击后没有任务 | `extension/popup.js`、`extension/background.js`、`internal/server/handoff.go`；先看桌面端是否收到请求 |
| 扩展休眠后媒体地址查不到 | `extension/background.js` 的 `chrome.storage.session` 恢复顺序（`restored.then`） |
| 扩展复制按钮在 Firefox 不工作 | `extension/manifest.json` 是否声明 `clipboardWrite` |
| 托盘退出文案或关闭语义不对 | `internal/webview/webview_windows.go`、`internal/server/server.go` 的 `/api/quit` |
| 启动后素材库记录被清理 | `internal/engine/reconcile.go` 的 `pathState`、`internal/engine/sweep.go` 的 `dropStaleRecords` / `dropStaleTasks`；现在只删「卷可达且成品明确不在」的那几条 |
| 对账提示「保存目录访问不到，未刷新」 | 输出目录所在卷离线或权限不足，是**有意的整轮跳过**，不是故障；盘恢复后下一次开机或点「刷新」自动补上 |
| 对账提示「另有 N 条暂时访问不到，原样保留」 | 同上，但只是个别条目所在的卷/目录访问不到；这些记录一条都没动 |
| 升级后显示「未做完整性校验」 | 该来源没有校验清单（ffmpeg 镜像、gallery-dl Codeberg 资产）；yt-dlp 与 node 会显示「已校验 SHA-256」 |
| 升级报「下载的文件没通过完整性校验」 | 下载到的文件与官方清单的 SHA-256 不一致，在用的旧文件没动；重试一次，仍不一致就别升级 |
| 升级报「没法校验下载的文件」 | 清单取不到（代理、网络、清单里没这一项），**不是文件有问题**；先看代理或过一会儿再试 |
| 升级 yt-dlp 提示命令前缀无法替换 | `ytdlp_cmd` 首段是解释器（python -m yt_dlp 等），自动升级已拒绝；手动替换 |
| 图片预览整片 404、提示预览失效 | 预览白名单 `_items.json` 不在（会话过期或被取消），重新识别一次即可 |
| 原生窗口拖边、贴边或 DPI 异常 | `internal/webview/` 下的 Win32 窗口过程与几何状态文件 |
| 自检显示旧结论 | `internal/envcheck/diskcache.go`、各缓存的单飞键与失效逻辑 |
| 顶栏胶囊点了没跳到对应设置 | `web/app.js` 的 `chipJump` / `jumpToSetting`、`renderSettings` 的 `data-bad` 标记，以及 `index.html` 的 `#envCard` / `#netCard` |

---

## 6. 用户操作与结果

### 6.1 取材与视频下载

1. 用户在「取材」页粘贴链接，可勾选是否按合集处理；前端调用 `POST /api/parse`，并传 `accept_images: true`。
2. 后端先规范化链接（`CanonicalURL`）、识别媒体类型，再调用视频探测或图文扫描。探测成功返回 `Preview`，用户选择档位后入队。
3. `POST /api/tasks` 或 `/api/tasks/batch` 创建任务；两条路径都先规范化链接，同一视频在 `queued` 或 `running` 时重复入队会被拒绝，防止两个下载器写同一个临时文件。
4. 引擎启动外部下载程序，进度通过 SSE 推送；完成后定位成品、改名、写封面、写出处记录。
5. 成品进入 `media/纯视频/` 或 `media/直播录制/`，出处记录进入 `data/provenance/`。

### 6.2 直播录制

- 默认走 yt-dlp 老路；有明确开播起点证据时才允许「从头录制」，且只在首次入队生效。Twitch 直播的「从开头」由 yt-dlp 走本场回放（VOD）补齐，回放未生成时会自动改为从现在起；其 HLS 清单序号从开播累计，不能拿来当 YouTube 那套窗口判据。抖音、TikTok、X Space 的自研取流不提供「从开头」。
- 预览卡、队列卡的平台显示名统一用 `cookies` 站点表的名称（如 `Twitch`、`哔哩哔哩`），不直接展示 yt-dlp 提取器键；续录/再录任务继承首段的平台、封面、发布日与回看能力。
- 有真实 HLS master 清单且满足分轨判据时，使用 ffmpeg 同时录画面和声音；「仅音频」通常让路回老路，X Space 是按内容限定的例外。
- 抖音、TikTok、X Space 先走自研取流，失败后只回落 yt-dlp 老路一次；`live_idle`、`geo_block`、`space_unavailable`、`space_ended` 不回落。
- 直播没有固定时长分母，队列显示已录时长与文件大小；已结束的回放（X Space 回放等）从 HLS 清单算出总时长，预览显示片长、队列按百分比显示进度。
- 「结束并保存」最多等待 90 秒，随后终止进程树、转封装并写出处；断流自动保存的最终状态是 `need_attention`，不是 `error`。
- 直播会自动重试尚未保存的任务；不做断线自动重连，不做未开播循环检查。

### 6.3 图文识别与选图下载

- 帖子级门槛：Instagram `/p/`、X `/status/` 与 `/photo/N`、B 站 `/opus/`、`/read/cv` 及其动态折叠链接、抖音 `/note/` 与 `/video/`（图文由 `scanDouyin` 判）、TikTok `/@用户/photo/<id>`。主页与时间线不进入选图器；TikTok 的路径判据在 `errorsx`（`tiktokPhotoPathRe`）与 `gallerydl`（`ttPhotoRe`）保持同一形状。
- Instagram `/share/<码>` 短链：现已纳入 `gallerydl.InstagramPost` 预扫与 `Scannable` 门槛；预扫未直接判定纯图时继续视频探测，失败后从 yt-dlp 输出取规范 `webpage_url`（如 `/p/<短码>/`）复用清单或补扫并进选图器；其它调用方拿回 `resolved_url` 再扫描。
- 分享短链展开（`internal/server/shortlink.go`）：白名单仅收 `t.co`、`b23.tv`、`v.douyin.com`、`vm.tiktok.com`、`vt.tiktok.com` 及 `tiktok.com/t/`；每跳经 `unsafeStreamHost` 校验、上限 6 跳、单链 8 秒超时；`/api/tasks/batch` 最多 6 路并发展开并共享 15 秒总时限。展开失败或超时时回退原链接继续下游流程。
- 离线规范化（`ytdlp.CanonicalURL` / `gallerydl.Canonical`）：覆盖 Instagram（`instagr.am`/`m.instagram.com`、用户名层、`/reels/`、`/share/`）、X（`twitter.com`/`mobile.`/`m.`、`/i/web/status`、`/photo|video/N`）、B 站（`t.bilibili.com`、`m.bilibili.com`、`/dynamic/` 折到 `/opus/` 并要求数字边界）、YouTube（`m.`/`music.`/`youtube-nocookie.com/embed/`/`/v/` 并保留查询参数）、niconico（`nico.ms` 折到主站或生放送）、抖音（`modal_id`、`iesdouyin.com/share/video/`）与 Twitch（`m.twitch.tv`）。
- Instagram 纯图快路径：12 秒内完成扫描，且图片数量、序号、扩展名、URL 路径、视频标志和进程输出都支持纯图判定时，直接返回选图器；若超时但已解析出清单，保留给 `no_video` 分支复用，不标为纯图。
- 证据不足或含视频标记时保留视频优先流程；视频探测确认没有视频后复用同轮图文清单。
- 选图器显示缩略图与尺寸，提供「看原图」入口；用户勾选后下载。缩略图与原图地址分离，不用缩略图替代原图。
- 图片下载使用 4 个工作线程；每张开始前检查取消，取消后不再开始新图片，已在途的图片允许完成。
- 单张预览或下载限制为 32 MiB；超限提示「图片超过 32 MB，未保存」。
- 图片任务记录借用了任务结构，状态为 `queued`、`running`、`finished`、`error`、`canceled` 等；取消的最终状态必须回显为已取消。

### 6.4 素材库

- 素材库只读取 `data/provenance/*.json`，不实时扫描媒体目录；列表只显示记录，盘上还在与否由 `exists` 字段表达。
- 启动和手动刷新会执行对账：补登记缺失出处、清理失去成品的记录；不删除媒体文件，也不改 `archive.txt`。保存目录不可达时整轮跳过并照实说，见 §7.7。
- 接口最多返回最近 300 条和真实总数；前端显示范围提示，搜索只覆盖已返回记录，不新增第二份常驻索引。排序按 `recorded_at` 倒序、同秒用记录编号做次级键（稳定排序）。
- 「原页面」链接、打开文件夹、删除记录是不同动作；删除视频记录时会尝试按 `external_id` 清理 yt-dlp 台账，图片记录没有该字段。
- 只剩封面的条目目录不是素材库条目：没有出处记录就不显示，对账也不为它补记录，文件与封面原样保留（视为用户自行挪走）。

### 6.5 设置与退出

- 设置没有保存按钮，常用控件变更后 800 毫秒防抖保存；进阶键走独立提交路径；`port` 与 `ffmpeg_proxy` 只读展示。
- 修改保存目录时，服务端先判断同目录、嵌套、上提、是否有文件、是否有任务在跑，再决定是否弹出搬移对话框。设置先写盘，再搬文件，再 rebase 出处记录。
- 关闭窗口时可选择真退出或收托盘，并记住偏好；Alt+F4、系统菜单和托盘退出不经过网页确认框，一律保留未完成片段，不替用户删除素材。
- 托盘菜单中的「退出」是真退出，会停止任务、清理碎片、关闭辅助程序、回收缓存并结束进程。

---

## 7. 核心流程与不可破坏约定

### 7.1 解析与下载分离

解析阶段做链接规范化、媒体类型识别、视频或图文探测，构造 `Preview`；实际下载由 `internal/engine` 调度。解析阶段和下载阶段可能存在重复的媒体信息提取；下载侧已在 `StageSpans` 落盘内部计时（`spawn` / `extract` / `first_byte` / `transfer`，界面不读）供实测取证，在拿到占比数据前，不为猜测增加缓存或绕过下载器验证。

同一链接正在解析时返回 HTTP 409，不施加人工冷却。客户端断开时，请求上下文应传递到外部解析进程；`gallerydl.ScanContext` 与 `ytdlp.ProbeWithContext` 是主要入口。部分直播补查和辅助探测仍有独立上下文，见 §8。

### 7.2 解析预算

| 场景 | 预算 |
|---|---|
| Instagram `/p/` 纯图预扫 | 12 秒 |
| 常规 gallery-dl 图文扫描 | 45 秒 |
| 具备图片能力的链接的视频探测 | 60 秒 |
| 其它视频探测 | 240 秒 |

预算不是下载速度保证，只是防止解析长期挂住。超时、取消和证据不足都必须返回可操作的人话，不伪造成功预览。

### 7.3 FFmpeg 选择一致性

`config.FfmpegCandidates` 列出候选，`config.FfmpegExe` 选出实际程序。环境自检必须使用同一个 `FfmpegExe`，不能遍历所有候选并在备用版本成功时报告 ready；否则实际任务选中损坏文件时会绕过自检。缓存代际为 2，旧结论会自然失效。

### 7.4 路径与目录创建

- `config.OutputDir(s)` 解析并创建目录，可返回错误。
- `config.OutputPath(s)` 只解析路径，不创建目录。参数构建阶段使用后者，目录在任务启动前统一检查。
- 路径不可用时不能回退到项目根目录。图片接口返回 HTTP 500；视频、直播和双轨任务在启动外部程序前写入 `output_dir` 错误并结束。
- 只限制最末级文件夹标题长度，不能裁剪用户选择的完整父路径。
- `%03d` 表示至少三位数字，不表示最多三位；续号逻辑必须兼容四位以上。

### 7.5 任务状态

状态包括 `queued`、`running`、`finished`、`error`、`canceled`、`interrupted`、`need_attention`。HTTP 响应、SSE 事件、队列卡片和前端提示必须使用实际最终状态。

- 图片任务取消时，已在途图片允许保存完成，但后续图片不再开始。`EndImageSet` 在引擎持锁更新时再次确认取消状态，并返回实际最终状态，防止迟到完成回调覆盖取消。
- 删除任务记录、取消任务、清理残留、结束并保存是不同操作；运行中删除任务仍需要让下载循环看到停止信号。
- 任务保存通常裁剪到最近 400 条，运行中或排队中的任务不能被裁剪。

### 7.6 图片通道

- gallery-dl 以 `-j` 输出的三元组解析图片清单；遇元数据数量不一致、序号不连续、明确视频扩展名、`is_video`、`media_type=2`、`video_url` 或异常输出时，不能判定为纯图。
- 不是所有图文都经 `gallery-dl.exe`：抖音图文（`/note/`、`/video/` 图文）由 `scanDouyin` 直连详情接口取 `aweme_detail.images`（不依赖 `bin/gallery-dl.exe`，缺它也能扫）；抖音原声页（`/music/<id>`）是单音频，由插件 `DouyinMusicIE` 交 yt-dlp，不进图片通道。`Scannable` 对 TikTok 只放 `/photo/`，`/video/` 留给 yt-dlp。
- `writeImagePicker` 是 Instagram 快路径、常规扫描和视频探测复用图文结果时的公共响应出口。
- 缩略图地址经 `gallerydl.ThumbURL` 降档；原图地址单独放在 `full` 字段。预览和正式下载都不能把缩略图当原图。
- `writeImagePicker` 写会话时同时落下 `_src.txt`（源页面）与 `_items.json`（这次扫描列出的缩略图与原图地址）。`/api/images/thumb` 只服务白名单内的地址；会话不存在或地址不在清单里分别回 404 / 403。
- 图片保存工作项默认带失败状态，只有正常完成才覆盖为成功；外层 panic 恢复不能让失败项变成成功。
- 进度回调与字节累计共用一把互斥锁，并使用 `defer` 释放。回调 panic 不能永久阻塞其它工作线程。
- 成品夹里的 `_src.txt` 是**一行一个来源**：同名不同来源的两个帖子落进同一个夹子时追加，不覆盖先来那组的出处。
- 同图集并发保存的**编号分配**已由包级 `imageNumberMu` 在锁内预留区间（下载不持锁，不同标题夹互不阻塞，P-18）；HTTP 连接复用已在 P-10 落地（`proxy.ClientFor` 按代理串共享 Transport），原图重复传输优化仍见 §8。

### 7.7 对账与出处

`ReconcileRecords` 和 `SweepStale` 在启动时执行，素材库手动刷新也会触发；两者由 `reconcileMu` 串行。两者共用 `pathState` 判断成品是否存在，图片集记录的 `output` 是目录，必须允许目录存在。

`pathState` 是三态：`pathPresent`（在）、`pathMissing`（明确没了，可以删记录）、`pathUnreachable`（暂时访问不到，必须保留）。判「明确没了」有两条硬条件，缺一不可：

1. `os.Stat` 的错误必须是 `fs.ErrNotExist`；权限不足、I/O 错误、设备未就绪一律算不可访问。
2. 该路径所在的**卷**必须可达（`volumeReachable`）。拔掉的移动硬盘、整卷离线时 `os.Stat` 报的正是 `ERROR_PATH_NOT_FOUND`，与「文件被删了」在 Go 里是同一个 `fs.ErrNotExist`（本机实测两者 `errors.Is` 均为 true）——只看错误种类拦不住。

`SweepStale` 动手前还有一道整轮闸门：`config.OutputDir` 拿不到、或输出根本身不可达（`dirReachable`）时整轮跳过，返回 `Skipped`，一条记录都不动。`SweepReport` 因此多两个字段：`Unreachable`（暂时访问不到、没动的条数）与 `Skipped`（整轮跳过原因），接口回包和前端 toast 都照实说，不许把跳过报成「已刷新」。

队列这一侧的判定口径只有 `staleTask` 一份（返回三态，生产路径与测试都走它）：`dropStaleTasks` 在锁内拷一份浅快照 → 锁外判 → 锁内复核状态与 dest 再删。空路径与「不是 finished / need_attention」的任务返回 `pathPresent`，既不会被删，也不会被算进「暂时访问不到」。判定口径不许在别处再抄一份。

仍然分不清、且**不打算改**的一处：用户把成品**移动**到别处（不是删除）时，对账同样判「没了」并删记录——`productIndex` 只扫输出目录，扫不到挪走的文件。只剩封面或只剩空目录的条目同属此类，按 §2 第 19 条不处理。

`internal/provenance.Each` 是公共迭代器，列表、封面和删除共用同一 ID 口径。大写 `.JSON` 后缀已修复，不再保留后缀作为 ID。

### 7.8 代理、出口与话术

- 出口候选优先级：手填代理、系统代理、环境变量、VPN/TUN、本地端口、直连。
- 境内站按实测延迟直连；直连时 yt-dlp 显式传 `--proxy ""`，同时剥离子进程继承的宿主代理变量，避免境内站被拖到不可用的代理。
- gallery-dl 不捆绑 PySocks； socks 类地址需改写为 `http://` 形态，否则可能挂死。
- PO token 组件失败、JS 求解器故障、登录验证、限流和 cookies 轮换是不同证据。`parseAdviceByEvidence` 按证据分流；没有证据不要把失败一律归因为出口 IP。
- 429 和 cookies 轮换是伴随证据，不应重新排到明确硬证据之前；`ShouldHoldRetry` 只作诊断语义，不用作禁止救援的唯一依据。
- `yt-dlp.conf` 必须保持纯 ASCII；中文注释会在中文 Windows 上导致 gbk 解码失败。不要加回 `--no-warnings`。

### 7.9 前端异步隔离

- 图片选择器用对象身份 `pickerState === st` 判断当前会话，过期会话的结果不能回写当前 UI。
- 素材库使用递增请求编号；旧成功不能覆盖新列表，旧失败不能清空新列表或弹错误提示。
- 图片下载按钮除禁用 DOM 按钮外，还用 `st.downloading` 防止勾选状态变化触发按钮刷新后重复提交。
- 只有素材库当前打开且实际有保存结果时才刷新列表。
- 顶栏胶囊是按钮（`chipJump`），点击必须真的跳到对应设置卡片并展开、缓动滚动、聚焦高亮（`jumpToSetting` / `smoothScrollTo` / `revealTarget` / `flashTarget`）；`#envCard`、`#netCard` 是跳转落点，改卡片结构时同步。不可点的只有瞬时占位「自检中…」。
- 跳转滚动是自定义 easeInOutCubic（`smoothScrollTo`，280–620ms；系统减少动态效果时直达）；高亮在输入框上打在包着它的 `label` 行，避免与聚焦环叠成双圈；`jumpSeq` 保证连点只让最后一次生效，`scrollAnim` 让新的滚动作废旧动画，旧落点不会再被聚焦/高亮；已在设置页时默认不重拉 `/api/env`（避免冲掉未保存编辑，`自检未就绪` 例外要重试）。
- 顶栏右侧交互区上报只在原生窗口模式生效（`nativeWindow`）；浏览器回落模式不上报，避免白发 `/api/window` 请求。
- SSE 卡片已经是**增量渲染**：`renderTasks` 按 `JSON.stringify(t)` 的指纹复用节点，展开状态存在 `cardUI`（log / dest 两枚），所以「看日志」不会自己关上。剩下的缺口是**运行中那张卡每次进度事件整卡重建**（指纹变了就 `taskCard(t)` 造新节点），焦点落在那张卡里时仍会丢；没有做单卡内增量更新前，不要声称这一点已解决。
- 设置页自动保存状态只由 `saveUI` + `renderSaveStatus` 统一渲染（`#saveNote`）：主表单与高级设置两条链不得直接写状态条 DOM；错误按 `errors.general/main/adv` 分别保留到对应管线下次成功，防止互相覆盖；`flushSave` / `saveAdvanced` 在飞与排队状态由 `saving` / `advSaving` / `saveQueued` 驱动，防抖等待由 `saveUI.pending` 驱动。

### 7.10 原生窗口与托盘

- 窗口层是 Wails v3.0.0 + WebView2，原生拖边、DPI、几何记忆、托盘和关闭语义用 Win32 补齐。
- 加载外部 URL 时 Wails 的 `runtime.js` 不注入，拖拽靠 Go 侧窗口过程处理，不靠 CSS 变量。
- 窗口句柄是懒创建的；拿不到句柄会让托盘、几何、关闭语义和顶栏拖拽全部失效。
- 托盘图标从窗口挂钩（`hookWindow`）起常驻，收托盘/恢复窗口不增删图标，只有真正退出（`startQuit`）才摘除；窗口过程处理 `TaskbarCreated` 广播，explorer.exe 重启后自动补回图标。点托盘图标或菜单「打开 nagi」：最小化走 `SW_RESTORE`、隐藏走 `SW_SHOW`（保留最大化状态）、已可见只置前（`trayRestoreCmd` 返回 0 时不动窗口），避免点托盘把最大化窗口还原；右键菜单仍是「打开 nagi / 退出」。
- 唤起已有窗口时先 `FocusExisting`；最小化时用 `SW_RESTORE`，否则用 `SW_SHOWNA`，不能一律 `SW_RESTORE` 打掉最大化状态。
- 顶栏命中区按页面实测动态划分：页面在 `loadEnv` / `resize` / 侧栏收起 / 窗口键显隐后量出 `.tb-right` 实际占用宽度，经 `POST /api/window` 的 `action=title-reserve` 报给 Go（`webview.SetTitleReserve`，夹取 0–4000 逻辑像素）；`hitDragBar` 取 `max(dragReservePx=190, 上报值)` 并从右侧让出，但至少保留 `dragMinPx=60` 可拖，避免窄窗拖不动。顶栏可点的胶囊落在这块让出的交互区里，不会被 `HTCAPTION` 吞掉点击。
- `rsrc.syso`、`nagi.ico` 是构建输入；`data/comctl6.manifest` 由窗口代码现写，供系统目录选择框使用。
- 系统目录选择框是阻塞式模态框，前端不得加超时或重试。
- 原生窗口底色与页面 `--bg` 保持同值（浅色 `#dbd2e9`、深色 `#17131f`），改 CSS 变量时必须同步 `windowBg` 与 `index.html` 的 `theme-color`。
- 原生关闭框与网页确认框的文案必须与 `keep` 行为一致：退出只停任务、保留未完成片段，不承诺清理。

### 7.11 浏览器扩展

- 扩展独立于桌面 exe，修改 `extension/` 后必须在浏览器中重新加载扩展；重建桌面程序不会自动更新已加载的扩展。
- 默认发现端口为 127.0.0.1 的 8765–8774。
- 三类播放页动作：「发给 nagi 下载」「交给 nagi 录制」「在 nagi 中打开」。按钮只根据网址分流，不代表已确认媒体存在或账号有权访问。
- 扩展直播入口不声明 `accept_images`，不会把图片响应当视频预览。
- `chrome.storage.session` 保存短期媒体请求记录；恢复、新增、关闭标签和查询必须按同一顺序执行（`restored.then`）。每标签页最多 24 条去重记录。
- 清单权限含 `cookies`、`downloads`、`tabs`、`scripting`、`webRequest`、`storage`、`clipboardWrite`；`clipboardWrite` 用于弹窗「复制」按钮（Firefox 扩展页必需）。
- 弹窗底部显示扩展版本号；已连接时点击右上角连接状态直接打开 nagi。
- 扩展与桌面端通过本机回环地址通信，这不等于整个应用离线；解析和下载仍会请求来源站点。

### 7.12 安全与数据边界

- 外部 URL 进入 `<a>`、`<img>` 或下载通道前必须过协议白名单；重定向也不能落到本机或内网。
- 缩略图和图片预览先写独立临时文件再 rename，临时名带序号；并发首发不能交叉写坏缓存。
- 写接口有 `X-nagi` 头、Origin 和 body 上限约束。
- 会起子进程或发外部请求的 **GET** 也要闸：`/api/env?force=1` 与 `/api/updates` 都要求 `X-nagi`（前端 `api()` 每个请求都带，扩展只打 `/api/ping`）。`/api/thumb` 与 `/api/images/thumb` 是 `<img src>` 用的，带不了头，改用**能力令牌**：`/api/images/thumb` 要求会话真实存在且 `u` 在这次扫描写下的 `_items.json` 白名单里。
- 升级与缺失安装共用同一条链路：在**运行下载来的二进制之前**先比 SHA-256（yt-dlp 的 `SHA2-256SUMS`、nodejs.org 的 `SHASUMS256.txt`），不匹配中止、在用文件不动；没有校验清单的来源（ffmpeg 镜像、gallery-dl）照实记成「未做完整性校验」，不许冒充已校验。清单地址必须与下载地址**同目录同版本**。失败分两种话术：「没法校验」与「没通过完整性校验」，前者不是篡改证据。首次安装只落项目 `bin/`，失败按「有备份换回、无备份删除」回滚，绝不替换系统 PATH 程序。
- cookie 文件、浏览器 Profile、日志和媒体文件不得外发。
- 清理接口只接受扫描器真正会列出的临时文件类型，不接受调用方传入整个 `data/`。
- `data/tmp/updates`（升级暂存）与 `data/tmp/bgutil-pot`（BotGuard 快照）是受保护目录：扫描器把整个 `data/tmp` 当一项报出来，整目录清理不碰它们；受保护目录下的任意文件子路径同样拒绝。`updates` 由 `sweepStaleStages` 在确认「这个组件没在升级」时才清。

### 7.13 全平台识别路径矩阵（2026-12-28 审计）

按「链接形态 → 归类 → 处理路径」核对过一遍；只补上面 P-17 列出的缺口，既有路径不改。主页 / 时间线 / 合集一律不自动展开（一次粘贴倒几千条），由 `Scannable` 与 `KnownImageOnly` 拦在门外。

| 平台 | 链接形态 | 归类 | 处理路径 |
|---|---|---|---|
| 抖音 | `/video/<id>`（普通 aweme） | 视频 | yt-dlp + `plugins/douyin-argus` |
| 抖音 | `/video/<id>`（`media_type=2` 图文） | 图文 | `handleParse` 预判 `scanDouyin` → 勾选器；`/api/images/scan` 同源 |
| 抖音 | `/note/<id>`、`iesdouyin.com/share/note/<id>`、`/share/slides/<id>` | 图文 | `KnownImageOnly` 短路 → `no_video` → `/api/images/scan` → `scanDouyin` |
| 抖音 | `/music/<id>`（原声/音乐页） | 单音频 | 插件 `DouyinMusicIE` → 单条 mp3 info → 预览（`audio` 档）→ yt-dlp 下载 |
| 抖音 | `live.douyin.com/<rid>`、短链展开到它 | 直播 | 自研 `douyin.Fetch`（`nativeLive` 先于 yt-dlp） |
| 抖音 | `user/self?modal_id=`、任意 `?modal_id=` | 视频/图文 | `CanonicalURL` 折 `/video/<id>` 后走上面三行 |
| 抖音 | `v.douyin.com/<code>` | 不定 | 短链展开 → 规范地址 → 按结果归类 |
| X | `/<user>/status/<id>`、`/i/web/status/<id>`、`/photo/N` | 视频/图文 | yt-dlp；图文走 `ImageCapable`/`Scannable`；`/i/spaces/`、`/i/broadcasts/` 不当图页 |
| X | `/i/spaces/<id>` | 直播/回放 | yt-dlp（`twitter:spaces`） |
| Instagram | `/p/`、`/reel/`、`/tv/`、`/share/`、用户名层、镜像域 | 图文/视频 | 12 秒预扫 → 纯图勾选器；否则视频探测；`/reel/`、`/tv/` 只走视频 |
| B站 | `/video/BV…`、`/video/av…`、番剧 | 视频 | yt-dlp（直播另有 PCDN/fmp4 过滤） |
| B站 | `/opus/…`、`/read/cv…`、`/dynamic/…`、`t.bilibili.com/<id>` | 图文 | `KnownImageOnly` → gallery-dl |
| B站 | `live.bilibili.com/<room>` | 直播 | yt-dlp 直播 + `LiveSelector` |
| YouTube | `watch?v=`、`youtu.be`、`/shorts/`、`/embed/`、`/v/`、`m.`/`music.` 镜像 | 视频 | yt-dlp（`compatBest` 只对 YouTube/X） |
| YouTube | `/live/<id>`、`/@channel/live` | 直播 | yt-dlp（DVR 能力来自站点表） |
| TikTok | `/@user/video/<id>` | 视频 | yt-dlp |
| TikTok | `/@user/photo/<id>` | 图文 | `KnownImageOnly` → gallery-dl `TiktokPostExtractor` |
| TikTok | `/@user/live` | 直播 | 自研 `tiktok.Fetch`；`/video/` 不被误判成图 |
| Twitch | `/<channel>`、`/videos/<id>`、`clips.twitch.tv/<slug>` | 直播/回放/片段 | yt-dlp；`IsLiveURL` 只认频道页 |
| niconico | `/watch/sm…`、`nico.ms/sm…` | 视频 | yt-dlp |
| niconico | `live.nicovideo.jp/watch/lv…`、`nico.ms/lv…` | 直播/回放 | yt-dlp（分轨清单走 `liveTracksArgs`） |
| radiko | `#!/ts/…`、`/share/?sid=&t=` | 电台直播/回放 | yt-dlp；`/share/` 折 `/#!/ts/` |
| 各站短链 | `t.co`、`b23.tv`、`v.douyin.com`、`vm/vt.tiktok.com`、`tiktok.com/t/` | — | `internal/server/shortlink.go` 白名单展开（≤6 跳、每跳内网校验） |

审计确认的行为边界（有意不支持的）：抖音 `collection/<id>`、`user/<id>` 主页，Instagram `stories`，TikTok 个人主页，X 长文 `/article/`——统一落到普通解析错误，不乱抓；批量入队 `POST /api/tasks/batch` 仍直接按 yt-dlp 处理，不自动转图片通道（与单条解析 `/api/parse` 的自动分流不同，属既有边界）。

---

## 8. 近期修改计划（未实施）

这些是依据本轮复查提出的后续建议，不应在文档收尾时擅自全部实现。每项都要先验证旧行为会失败，再修改并回归。

| 优先级 | 项目 | 成本/风险 | 验收条件 |
|---|---|---|---|
| P1 | Instagram 快路径和视频辅助探测的实测优化 | 中/中 | 对比纯图、视频、混合帖的 P50/P90，混合帖不漏视频 |
| P1 | 原图重复传输优化 | 中/中 | 同一帖子重复保存不重复拉取已存在哈希图（需确认语义）；不能用缩略图替代原图 |
| P1 | 辅助直播补查与探测完整接入请求上下文 | 中/中 | 取消后不再产生独立等待；不改变非取消路径的录制结果 |
| P2 | 解析等待的真实阶段提示（观感优化） | 小/低 | 基于已落盘的 `spawn/extract/first_byte` 数据，在现有「解析中…」一行显示不定量状态；不画假百分比、不新增卡片/动画、不改操作流程 |
| P2 | 解析结果复用给下载（`--load-info-json`）与 X 图文预扫并行 | 中/中 | 仅当计时证明 `extract` 占比高 / 图文帖占比高再做；直链过期自动回落、图文混合帖不漏视频 |
| P2 | 运行中卡片内的增量更新 | 中/中 | 进度事件不再整卡重建，焦点与滚动不丢（列表级增量渲染已做，见 §7.9） |
| P2 | 素材库超过 300 条后的按需查询 | 中/中 | 可查询历史记录，排序稳定、不漏不重，不新增常驻索引或文件系统监听 |
| P2 | 把临时 Node.js VM 异步测试持久化 | 小/低 | 素材库乱序和扩展恢复顺序成为仓库内可重复测试 |
| P2 | 用真实响应形状的契约测试替换源码字面锚点 | 中/低 | `routes_contract_test.go` 后半段的「恰好 N 处」「距离 ≤ 200 字符」类断言退场 |

已落地、不再列入本表的项：对账三态与整轮闸门（D-01～D-06）、受保护暂存子路径（S-03）、升级完整性校验与在用路径（P-02～P-06）、批量入队规范化（P-07）、图片口白名单（I-06、I-07）、界面文案清理与扩展完善（U-05、U-06）、图片/缩略图 HTTP 连接复用（P-10）、图集并发保存编号加锁（P-18）、下载启动分阶段计时（P-11）、B 站直播主播名并行预取（P-12）、首屏 SSE 首次 hello 不重复拉取 env/任务、短链展开结果缓存与响应体排空、图片扫描缺 gallery-dl 先报错、代理切换时释放缓存 Transport、gallerydl 与 ytdlp 共用一份链接规范化规则、抖音点播 Argus 插件（P-14）、Twitch 直播卡片与续录元数据（P-15）等，完整清单见 §3.3。

保留为「疑似」且本轮未改的两项：手写 SOCKS5 握手与标准库能力重叠，但本实现把 `socks5://` 也按远端域名解析处理（`socks5h` 语义），直接替换会改变 DNS 出口，须先归一化并回归用户名密码认证；只写不读字段（`Event.At`、`tasksDoc.UpdatedAt`、`Report.Total`、`settingsResp.Rebased`）中部分由契约测试或磁盘 JSON 格式锁定，删除收益低于风险。

---

## 9. 后续发展计划与真机验收

### 9.1 阶段一：建立可复查的性能证据

- 使用固定、授权、可重复的本地样本，不发真实站点请求。
- 区分冷启动与热启动，分别记录中位数、P90、失败率和超时率。
- 重点测量图文扫描、视频探测、首字节和实际传输，而不是只看总耗时。
- 在证据不足时不增加并发、不缓存容易过期的信息、不调整 `yt-dlp.conf` 的分片数。历史环境中 8 路分片比 4 路慢，不建议未测量就修改。

### 9.2 阶段二：提高长直播与归档可靠性

- 用本地夹具覆盖取消、退出、异常断流、自然结束、路径迁移和恢复。
- 经用户明确许可后再进行真实站点录像和图片归档。
- 检查成品可播放性、时长、音画、封面、出处记录与实际文件是否一致。
- 不增加断线自动重连、未开播循环检查或磁盘到线自动结束录制。

### 9.3 阶段三：降低维护成本

- 把临时执行的 Node.js VM 异步测试持久化。
- 用真实 JSON 响应形状的契约测试替代部分源码字面锚点测试。
- 让普通测试减少了对真实系统环境和外部程序的依赖。
- 只在真实负载证明必要时实施列表、缓存和连接复用优化。

### 9.4 待用户配合的真机验收

| 项目 | 当前状态 |
|---|---|
| Windows 150% 缩放下拖拽、四边四角拉伸、贴边、最大化、最小化 | 未在本轮验收 |
| Alt+F4、任务栏关闭与关闭偏好 | 未在本轮验收 |
| 连续收托盘与恢复，只保留一个托盘图标 | 未在本轮验收 |
| 系统目录选择框的确认、取消与自动保存 | 未在本轮验收 |
| 队列拖拽排序后的执行顺序 | 未在本轮验收 |
| 扩展重新加载、断联重试、三类按钮分流、复制按钮与版本显示 | 未在本轮验收；扩展源码已改，需在浏览器中重新加载 |
| 未开播直播间不创建注定失败的录制任务 | 仅有沙箱证据 |
| Instagram 纯图、视频、混合帖 | 未成组实测 |
| X 与 B 站图文完整归档 | 未在本轮实测 |
| B 站自然关播、画质和超过 30 分钟录制 | 未在本轮实测 |
| 抖音点播真实下载与 Twitch 直播卡片 | 仅用命令行 yt-dlp + Range 探针验证解析/直链，未在原生窗口完整验收 |
| 免费公开的 niconico 直播或电台 | 未在本轮实测 |
| 用户有权访问的其它直播及回放样本 | 未在本轮实测 |

以上项目未经验收时，不得把模拟测试或历史单次证据写成完整通过。

---

## 10. 明确不做与保留取舍

### 10.1 明确不做

- 不恢复 aria2c 自动下载分支和 `download_mode` 空设置。
- 不新增全局重试冷却、手动重试拦截、动态并发或批量错峰。
- 不引入新的 UI 框架、图标库、第二套前端或第二份素材索引。
- 不创建素材库轮询、文件系统监听或常驻后台服务。
- 不增加未开播循环检查、断线自动重连、磁盘到线自动结束录制。
- 不恢复回拨、缺口、分段账本体系。
- 不加入整队失败项一键重试；单卡重试已覆盖且意图更明确。
- 不自动更新 yt-dlp 或其它外部工具。
- 不恢复用户已拒绝的画质记忆、额外字幕界面、纯音频标签、`.info.json` sidecar 和额外小文件。
- 不绕过 DRM，不读取用户日常浏览器 cookie 库，不驱动浏览器登录。
- 不在未经授权或未经明确要求时执行真实下载与直播验证。
- 不为只剩封面/只剩空目录的条目目录补记录、报警或清理（视为用户自行挪走）。

### 10.2 需要证据才重开的讨论

- 非 AAC 音频转封装是否去掉 `aac_adtstoasc`：当前有 salvage 兜底，主流样本为 AAC，没有真实反例前保持现状。
- PO token 救援记忆是否改成「命中才续期」：旧结论只多付救援回合，不给错结果，等成本明显抬头再做对照。
- SABR 救援轮只给 360p：正常路径已恢复，不能把救援参数套回普通轮。
- `RunTree` 看门狗与 PID 复用、generation 缓存代际、SSE 重建丢焦点：均为已知边界，改动面或风险高于当前收益。

### 10.3 旧章节号映射

源码注释和 Git 历史中可能仍引用旧文档的章节号。按下列映射理解：

| 旧引用 | 当前位置 |
|---|---|
| §7.6 图文通道 | §7.6 图片通道 |
| §7.8 出口、代理与 YouTube | §7.8 代理、出口与话术 |
| §8 B 系列真机待办 | §9.4 待用户配合的真机验收 |
| §10 明确不做 | §10.1 明确不做 |
| §13 HTTP API | §13 HTTP 接口速查 |
| §14 设置项 | §14 设置项与默认值 |
| §17 故障档案 | §5 与 §11；历史过程查 `git log` |

问题编号同理：旧版连续编号 `1–42` 不再使用，按 §3.3 的新领域前缀编号（D/I/S/P/W/U）查。

---

## 11. 排障顺序

1. **确认进程和服务。** 检查 `tasklist` 中是否有 `nagi.exe`，再用 `/api/ping` 确认服务。服务静默退出时先看 `logs/server.log` 末尾。
2. **确认不是实例冲突。** 8765 可能被用户实例占用；检查监听端口与项目根是否一致，不要直接另起一份共用 `data/` 的进程。
3. **确认前端是新版。** 改过前端就必须重建；比对 `/static/app.js` 与磁盘 md5。`index.html` 因资源版本占位符替换不能直接比。
4. **确认接口状态与用户状态一致。** 用 `GET /api/tasks`、`GET /api/files` 看权威快照；SSE 卡片可能有陈旧窗口。
5. **确认外部工具。** FFmpeg 自检必须检查实际选中程序；yt-dlp、gallery-dl 的版本来自 `bin/`，不要假定系统 PATH 版本。
6. **确认代理与出口。** 区分手填代理、自动探测、直连和浏览器扩展发现端口；不要把扩展通信等同于应用离线。
7. **确认数据文件没被误解。** `tasks.json`、`provenance/*.json`、`archive.txt` 是不同账；删除记录不等于删除文件。
8. **确认是代码问题还是外部约束。** 站点风控、PO token 组件接口、外置盘离线、系统策略拦截都不是本轮代码修复能替代解决的问题。
9. **确认改动前先备份。** 大改前导出 patch；`git bundle` 不包含工作区未提交修改。
10. **确认不要重做已撤销功能。** 查 §10 和 `git log`，不要从旧提交捡回被用户明确拒绝的方案。

抖音点播的 `Fresh cookies` + HTTP 403（2026-12-27 复核）：根因不是链接或 cookies 缺失，而是抖音详情接口前的 ArgusSecurityPlugin 要求小写请求头 `x-tt-argus: 1` 与 `uifid`（取 cookies 里的 `UIFID`/`UIFID_TEMP`），且网关对头名大小写敏感；yt-dlp 用 urllib 发出的 `X-Tt-Argus` 会被拒成 `Signature Not Found`。现由项目自带插件 `plugins/douyin-argus` 用 `http.client` 保留小写头并仅对抖音站点挂载（`--plugin-dirs` 只在 `site == "douyin"` 传入；该问题只属于抖音，不改其它站点）。实测 `yt-dlp 2026.11.23` + 现有 `data/cookies/douyin.txt` 可解析 `douyin.com/video/7696107398611717403` 并拿到 84 个格式，CDN Range 请求 206。若仍报 `Fresh cookies`，先补含 `UIFID` 的抖音 cookies（浏览器打开/登录 douyin.com 后用扩展「发送全部 cookie」）；仍失败时用扩展「发给 nagi 下载」抓页面直链。插件自带的 `http.client` 只支持直连或 HTTP 代理隧道，SOCKS 代理下会退回直连；抖音直播走 `douyinLive` 内置取流，不依赖该插件。抖音图文帖（`/note/<id>`，`media_type=2`）不走 yt-dlp——后者只吐 `video.play_addr` 的背景音乐 mp3 或报 `Unsupported URL`——由 `internal/gallerydl/douyin.go` 用同一套小写头请求详情接口取 `aweme_detail.images` 进图片勾选器（P-17）。

---

## 12. 测试与发布检查

### 12.1 常用命令

```bash
# 静态检查
gofmt -l internal/ main.go
go vet ./...
git diff --check

# 测试
go test ./... -count=1 -timeout 300s

# 构建
go build \
  -trimpath \
  -ldflags "-s -w -H=windowsgui" \
  -o nagi.exe .

# 产物核对
go version -m nagi.exe
sha256sum nagi.exe

# 本机服务冒烟
curl --noproxy '*' -s -o /dev/null -w '%{http_code}\n' \
  http://127.0.0.1:8765/api/ping
curl --noproxy '*' -s -X POST http://127.0.0.1:8765/api/quit \
  -H 'Content-Type: application/json' -H 'X-nagi: cli' \
  -d '{"mode":"keep"}'
```

### 12.2 修改纪律

- 修复明确缺陷时，先在旧实现上写出会失败的测试，再修改生产代码。不要把测试夹具错误误判为生产 Bug。
- 变异体验证必须保证代码能编译；`build failed` 不算测试变红。
- 涉及共享 map、slice 或任务快照的异步编码，必须使用稳定快照，不在锁外 marshal 共享内存。
- 改设置默认值要同步 `config.Defaults()`、`index.html` 占位、`app.js` 回退和设置契约测试；已写入 `settings.json` 的值不会被新默认值覆盖。
- 加设置项要同步 `config.Patch` 与前端设置表；`port` 和 `ffmpeg_proxy` 是例外。
- 改用户可见文案时遵守 §2 第 16 条：不写内部路径与内部叫法；改到被测试断言的文案（如 PO token 组件故障话术、设置页 PO token 说明）要同步测试。
- 前端顶层作用域共享，局部变量不要遮蔽 `e`、`state`、`pref`、`win` 等活跃名字。
- 不把 `node` 输出接到 `head`，否则 EPIPE 可能留下假结果。
- 测试资产不要放进会被维护区清理的 `data/tmp`。

### 12.3 发布前检查表

- [ ] `gofmt -l internal/ main.go` 无输出。
- [ ] `go vet ./...` 通过。
- [ ] `git diff --check` 通过。
- [ ] 全量或定向 Go 回归通过，且记录实际运行范围。
- [ ] JavaScript/MJS 语法检查通过。
- [ ] 若改过前端，已重建 exe 并比对 `/static/app.js` 与磁盘 md5。
- [ ] 若改过 Go 或 `web/`，已更新 §3.1 的构建指纹。
- [ ] 若改过扩展，已更新 `extension/README.md` 的版本与权限说明，并提醒用户在浏览器中重新加载。
- [ ] 未执行未经授权的真实下载或直播录制。
- [ ] 未声称系统策略拦截路径或真机窗口路径已经完整验收。

---

## 13. HTTP 接口速查

完整注册以 `internal/server/server.go` 的 `mux.Handle*` 为准。当前共 62 处注册，其中 56 个业务方法与路径组合、4 个 OPTIONS 预检、首页与静态资源各 1 处。

**页面与静态**

```text
GET  /{$}
GET  /static/
```

**环境与设置**

```text
GET    /api/ping
GET    /api/env
POST   /api/settings
GET    /api/settings/dir-preview
```

**解析与任务**

```text
POST   /api/parse
GET    /api/tasks
POST   /api/tasks
POST   /api/tasks/batch
DELETE /api/tasks/{id}
POST   /api/tasks/{id}/cancel-clean
POST   /api/tasks/{id}/finish
POST   /api/tasks/{id}/retry
POST   /api/tasks/{id}/again
POST   /api/tasks/{id}/continue
POST   /api/tasks/{id}/remove
POST   /api/tasks/pause
POST   /api/tasks/resume
POST   /api/tasks/reorder
POST   /api/tasks/prune
POST   /api/tasks/clear
```

**图片**

```text
POST /api/images/scan
GET  /api/images/thumb
POST /api/images/download
POST /api/images/cancel
```

**素材库与文件**

```text
GET    /api/files
POST   /api/files/clear
POST   /api/files/reconcile
DELETE /api/files/{id}
POST   /api/open-folder
GET    /api/thumb
GET    /api/cover
```

**事件、清理与更新**

```text
GET  /api/events
POST /api/log-watch
GET  /api/cleanup/scan
POST /api/cleanup/temp
POST /api/cleanup/browser-cache
GET  /api/cleanup/browsers
POST /api/cleanup/browsers
GET  /api/updates
POST /api/updates/check
POST /api/updates/apply
```

**浏览器、Cookie 与扩展协作**

```text
POST /api/handoff
POST /api/cookies/import
POST /api/cookies/clear
GET  /api/browsers
POST /api/browser/open
POST /api/open-url
POST /api/open-extension
POST /api/rescue/forget
```

**偏好、窗口与退出**

```text
GET  /api/ui-prefs
POST /api/ui-prefs
GET  /api/close-action
POST /api/close-action
POST /api/window
POST /api/quit
POST /api/pick-dir
```

**OPTIONS 预检**

```text
OPTIONS /api/tasks
OPTIONS /api/parse
OPTIONS /api/handoff
OPTIONS /api/cookies/import
```

写接口必须带 `X-nagi` 头。多数写接口限制 body 大小；超限、坏 JSON 和非法值分别按接口返回 400 或 413。不要为了统一错误码逐处改写所有 handler。

两个 **GET** 也要带 `X-nagi`：`/api/env?force=1` 与 `/api/updates`——它们都是「能被跨站 `<img>` 轰出子进程」的形状。前端 `api()` 每个请求都带这个头，扩展只打 `/api/ping`，加闸对正常使用零成本。

两个用 `<img src>` 取、带不了头的 GET 走能力令牌：`/api/thumb` 靠域名白名单，`/api/images/thumb` 靠会话白名单（`_items.json`）。

`POST /api/files/reconcile` 的回包除 `added` / `repaired` / `records` / `tasks` 外还有 `unreachable`（暂时访问不到、没动的条数）与 `skipped`（整轮跳过原因，非空表示一条都没动）。

---

## 14. 设置项与默认值

`data/settings.json` 共 26 个键。普通 `Patch` 可修改其中 24 个；`port` 和 `ffmpeg_proxy` 不接受普通补丁，前者可通过启动参数覆盖，后者要直接改文件并重启。

| 键 | 默认值 | 说明 |
|---|---|---|
| `proxy` | 空 | 主代理地址；默认留空，由 `auto_proxy` 自动探测 |
| `auto_proxy` | `true` | 自动出口探测 |
| `ffmpeg_proxy` | 空 | FFmpeg 专用代理，普通补丁不改 |
| `browser_fallback` | `on` | 浏览器通道备用 |
| `output_dir` | `media` | 产物根目录 |
| `cookie_mode` | `file` | 登录态来源模式 |
| `concurrent` | `2` | 并发任务数，范围 1–4 |
| `ytdlp_cmd` | `[]` | 自定义 yt-dlp 命令前缀 |
| `ffmpeg_path` | 空 | 手填 FFmpeg 路径 |
| `port` | `8765` | 监听端口，普通补丁不改 |
| `name_template` | `%(title).80s.%(ext)s` | 文件命名模板 |
| `retry_limit` | `"20"` | 字符串形式的最大重试配置，上限 100 |
| `auto_retry` | `1` | 自动重试，补丁范围 0–10 |
| `limit_rate` | 空 | 限速 |
| `live_split_min` | `0` | 直播自动切片，范围 0–1440 |
| `disk_budget_gb` | `20` | 空间预算，范围 0–100000 |
| `after_finish` | `none` | `none`、`sleep`、`shutdown` |
| `auto_clean_temp` | `true` | 自动清理残留 |
| `write_subs` | `false` | 写入字幕 |
| `auto_subs` | `false` | 自动字幕 |
| `embed_subs` | `false` | 内嵌字幕 |
| `embed_thumbnail` | `true` | 内嵌封面 |
| `embed_metadata` | `true` | 内嵌元数据 |
| `embed_chapters` | `true` | 内嵌章节 |
| `sub_langs` | `zh-Hans,zh-Hant,ja,en,ko` | 字幕语言 |
| `po_token` | `true` | PO token 相关能力 |

界面常用控件来自一张设置表；进阶可写键有独立提交路径，只发送差异值，避免类型不同的键混进主保存链。`ffmpeg_proxy` 和 `port` 只读展示。没有界面控件的字幕与内嵌键仍由后端读取，行为已固化为默认值，不是半成品。

首次启动时，如果 `settings.json` 不存在，会写入默认设置；文件已存在或解析失败时不会覆盖，坏文件保留副本并明确报错。

---

## 15. 备份、迁移与恢复

### 15.1 数据文件

| 文件 | 作用 | 异常后果 |
|---|---|---|
| `data/tasks.json` | 任务队列历史，通常保留最近 400 条 | 队列历史丢失；坏文件备份后按空表启动 |
| `data/provenance/*.json` | 素材库唯一记录来源 | 素材库丢条目，但媒体文件仍在 |
| `data/settings.json` | 26 个设置键 | 缺失时下次启动补默认；坏文件不覆盖 |
| `data/archive.txt` | yt-dlp 去重台账 | 可能重复下载 |
| `data/window-state.json` | 窗口几何与关闭偏好 | 窗口回默认位置或每次询问 |
| `data/ui-prefs.json` | 主题与侧栏状态，文件是权威 | 回默认值 |
| `data/env.json` | 环境自检缓存 | 下次重算 |
| `data/pot_skip.json` | 救援结论记账 | 可能重复尝试 |
| `data/comctl6.manifest` | 系统目录选择框所需 manifest | 下次使用时重建 |
| `data/cache/` | 边车与 gallery-dl 缓存 | 重取缓存，可能影响首次速度 |
| `bin/yt-dlp/cache/` | yt-dlp 求解脚本等缓存 | 下次解析可能慢一轮 |
| `data/thumbs/` | 缩略图缓存 | 下次要图时重取 |
| `data/imgscan/` | 每轮图片选择器的预览缓存 | 关闭选择器或超时后回收 |
| `data/tmp/` | 子进程临时目录 | 建不出来时不设置临时目录变量 |
| `data/cookies/` | 每站一份 cookies 文件 | 会话丢失，需要重新导出 |
| `data/browser-profile/`、`data/webview/` | 两处浏览器 Profile | 会话丢失；只有清空登录态会主动处理 |

### 15.2 恢复顺序

1. 完全停止桌面程序及其子进程。有正在录制的直播时先「结束并保存」。
2. 再写回设置、任务、出处、cookie 或媒体文件。
3. 最后重新启动程序。

顺序反了，运行中的实例可能在下一次保存时覆盖恢复结果。

### 15.3 迁移边界

- 改保存目录只改变以后写到哪里；旧成品不会自动移动。
- 只有用户确认「一起搬」时才移动已有成品并 rebase 出处记录。
- 新目录落在旧目录里面时不执行搬移，只改路径并说明原因。
- 同一个目录的另一种写法要先解析再比较，不能只比字符串。
- 旧目录整个不存在时不改出处记录，避免给不存在的文件编新地址。
- 出处记录中的相对路径和绝对路径都要跟随搬移；搬运失败或 rebase 失败必须明确返回，不能吞掉错误。

盘上当前没有可靠的备份目录。历史 `nagi-backup`、`nagi-rounds` 已不在盘上；`git bundle` 也不包含未提交工作区改动。大改前自行导出 patch。

### 15.4 当前盘上观察（2026-12-26 复查）

- `data/tmp` 下有 6 个 `_MEI*` 目录（约 107 MB），是 gallery-dl 等单文件程序被超时/取消杀掉后留下的解包残留，可由「维护 → 清理临时文件」回收；退出时 `keep` 模式不清理它们。
- `data/tmp/bgutil-pot` 当前为空（BotGuard 快照按需重建），不影响自检结论。
- `media/纯视频/youtube/バンドリ！TV LIVE 2026 #344 [aiQrEDQJQy4]/` 只剩封面 jpg，无成品、无出处记录，`archive.txt` 仍有 `youtube aiQrEDQJQy4` 一行。按 §2 第 19 条与用户口径，视为用户自行挪走，不清理、不补记录。

---

## 16. 维护规则与历史定位

### 16.1 文档维护

- 本文件是唯一主维护文档；扩展说明见 `extension/README.md`。不要为每次复查新建多个报告文件。
- 不记录日期流水、分工和临时路径。只保留会影响后续判断的约束、边界、决策和验证结果。
- 构建指纹只在真正重建后更新；仅修改 Markdown 不改变 exe 哈希。
- 改 Go 或 `web/` 后必须重建并更新 §3.1；改扩展后更新 `extension/README.md` 并提醒用户重新加载扩展。
- 历史过程查 `git log`；旧问题按 §5 和 §11 的现象索引定位，不从旧提交恢复已撤销功能。
- 问题条目一律使用 §3.3 的领域前缀编号（D/I/S/P/W/U），新增问题追加到对应领域末尾，不复用旧号。

### 16.2 历史缺陷索引

早期连续编号 `#1–#154` 是现象索引，部分编号写入了提交信息、可用 `git log --grep="#数字"` 查到（例如 `#139` 单实例）；`#110` 音画长度差、`#134` 直播进度两种形状、`#135` 容器退回、`#154` 更新接口等在提交信息中检索为 0 条，只能按现象查本文与存档，不要假定该命令必有结果。

旧版 §3.3 的连续编号 `1–42` 已废止，按领域重编为 §3.3 的 D/I/S/P/W/U 编号；源码注释里仍可能引用旧章节号，按下表理解：

| 旧编号 | 内容 | 本文位置 |
|---|---|---|
| §7.12 | 电台类直播常只有音轨，`Height=0` 是常态而非故障，画面用节目封面静图 | §16.2 保留为工程约定 |
| §10.8 | 长直播录制 goroutine 里 `recover()` 拦不住进程级崩溃，需同构复现测试 | §16.2 保留为工程约定 |
| §14 | 设置项与默认值 | §14 |

后期修复不再连续编号。重要主题包括：YouTube 求解器/PO token 故障被误判为出口问题、429 与 cookies 轮换被误判为根因、botguard 组件 `jnn/Create` 超时、后台协程 panic 兜底、缓存状态机、素材库异步竞争、图片保存路径与编号、FFmpeg 自检一致性、对账三态、界面文案去内部用语、各站链接形态与短链展开、前后端连接复用与渲染优化、浏览器扩展 0.1.4。按现象查本文，按时间查提交历史。

### 16.3 明确撤销且不恢复的方案

- aria2c 自动下载、`download_mode` 三态开关。
- 回拨、缺口、分段账本、半自动重连。
- `workbench.html`、`dock.html`、两个 exe、多页面前端。
- 空闲自动退出、`after_finish=退出`、桌面倒计时浮条。
- 画质档位记忆、队列一键重试全部失败项、图片集卡「重新取这份」。
- 重试冷却、手动重试限速、动态并发、批量错峰。
- 素材库定时轮询、文件系统监听、第二份常驻索引。

### 16.4 当前结论的适用边界

- 本轮修复均以本地代码、测试和构建验证为依据；没有执行真实站点下载、真实直播录制或新构建的原生窗口端到端验收。
- 浏览器扩展改动通过静态语法检查和源码审阅；真实浏览器重新加载后的行为仍需用户确认。
- 材质、布局、无障碍和窗口历史结论保留为工程约束，但没有在本轮重新做像素级验收。
- 对代理发现、系统注册表和外部站点行为的结论，要以实际环境和最新证据为准；被系统安全策略拦截的路径不得声称通过。
- 用户明确拒绝过的能力不要从 Git 历史中恢复；新增能力前先确认是否符合 §2 的产品边界与 §10 的不做清单。

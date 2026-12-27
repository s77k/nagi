# Nagi (v0.1.4)

Nagi 是一个面向 Windows 的本地便携式音视频与图文抓取工具（Go + Wails v3 + WebView2 + 原生 JS/CSS），支持粘贴链接解析、画质选择、队列下载、直播录制与回放进度跟踪、纯图帖选图下载以及素材库管理。

主要用途是收藏日本声优与 VTuber 的活动素材：覆盖 YouTube、ニコニコ、Bilibili、Twitch、TikTok、抖音、X、Instagram 等平台的视频、直播与图文；也可作为一般本地下载与归档工具使用。

> 当前版本：**0.1.4**（配套浏览器扩展：`extension/` v0.1.4 / Manifest V3）。

## 功能特性

- **多平台链接规范化与短链展开**：自动处理 Instagram（`/p/`、`/reel/`、`/reels/`、`/share/`、用户名层与镜像域）、X/Twitter（`twitter.com`、`mobile.`、`/i/web/status`、`/photo|video/N`、Space 回放）、B 站（`t.bilibili.com`、`m.bilibili.com`、`/dynamic/` 折到 `/opus/`）、YouTube（`m.`、`music.`、`embed/`、`/v/`）、niconico（`nico.ms`）、抖音（`modal_id`、`iesdouyin.com`）与 Twitch 等多种链接形态；支持 `t.co`、`b23.tv`、`v.douyin.com`、`vm.tiktok.com`、`vt.tiktok.com`、`tiktok.com/t/` 跳转展开。
- **视频、直播与回放**：支持普通点播、直播录制（「结束并保存」转正）及已结束 HLS 回放（如 X Space）的时长识别与百分比进度。
- **图文帖勾选下载**：通过 `gallery-dl` 对单帖图文进行预览与勾选下载（不批量扫主页/时间线）。
- **素材库与三态对账**：仅以配置输出目录内实际存在的文件为准，启动与手动刷新时执行三态对账。
- **便携自包含**：数据、缓存、日志与外部工具均置于项目根目录下，无安装器、不写注册表、不自动更新外部工具。
- **可选浏览器扩展**：`extension/` 提供 MV3 扩展，支持发送/导出/复制 Netscape cookies 以及页面流地址交接。

## 目录结构

```text
.
├── main.go              # 桌面入口与本地服务启动
├── internal/            # 后端模块（解析、引擎、代理、对账、升级、HTTP 服务等）
├── web/                 # 内嵌前端资源（index.html / app.js / style.css）
├── extension/           # 可选浏览器扩展（MV3 v0.1.4）
├── plugins/             # yt-dlp 插件容器（bgutil、douyin-argus）
├── vendor/              # Go 依赖（离线构建）
├── yt-dlp.conf          # 纯 ASCII 默认配置
├── nagi.ico / rsrc.syso # 应用图标构建输入
├── PROJECT-STATE.md     # 维护手册与设计边界
└── bin/                 # 外部运行时工具（需自行放置，不随源码仓库提交）
```

## 准备外部工具（`bin/`）

源码仓库不包含大体积第三方二进制文件。程序内「设置 → 维护 → 环境与更新」提供缺失工具的下载安装入口，点击「检查更新」或「下载」即可从官方发布页获取当前版本并放入 `bin/`；也可按表自行放置：

| 文件/目录 | 用途 | 获取方式 |
|---|---|---|
| `bin/yt-dlp/yt-dlp.exe` | 视频/音频/直播解析与下载 | [yt-dlp Releases](https://github.com/yt-dlp/yt-dlp/releases)（SHA-256 校验） |
| `bin/ffmpeg.exe`、`bin/ffprobe.exe` | 混流、转封装、直播录制与时长探测 | [FFmpeg Windows Builds](https://www.gyan.dev/ffmpeg/builds/)（该镜像无校验清单） |
| `bin/gallery-dl.exe` | 图文帖识别与下载 | [gallery-dl Releases（Codeberg）](https://codeberg.org/mikf/gallery-dl/releases)；GitHub 仓库只发源码 |
| `bin/node.exe` | YouTube JS 求解运行环境（可选） | [Node.js](https://nodejs.org/)（SHA-256 校验） |
| `bin/bgutil-pot.exe` | PO Token 辅助组件（可选） | 对应项目 Releases（资产名不固定，需手动放置） |

下载安装只写入项目目录内的固定落点，不会替换系统 PATH 中已有的程序；`yt-dlp`、`node` 会先比对官方 SHA-256 清单，其余来源没有稳定清单时如实标注「未做完整性校验」。

以上外部工具由各自项目维护并遵循其原有开源协议；本仓库不包含、也不重新分发这些二进制文件。`extension/` 沿用上游 MIT 许可（见 `extension/LICENSE`）。

## 开源协议

本项目代码采用 [MIT License](LICENSE)。`extension/` 目录沿用其上游项目的 MIT 许可（见 `extension/LICENSE`），`bin/` 中的第三方工具遵循各自原有协议。

## 从源码构建（Windows amd64）

需要 Go 1.27+（`go.mod` 声明 `go 1.27`，当前构建环境使用 Go 1.27.3，纯 Go 无需 CGO）。

```powershell
go test ./... -count=1 -timeout 300s
go build -trimpath -ldflags "-s -w -H=windowsgui" -o nagi.exe .
```

- `-H=windowsgui` 用于隐藏命令行窗口。
- `web/` 通过 `go:embed` 内嵌，修改前端文件后需要重新构建 `nagi.exe`。
- 使用 `-no-open` 参数可仅启动本地 HTTP 服务（默认 `127.0.0.1:8765`，占用时向后探测至 `8774`）。

## 已知限制

- 抖音点播（`douyin.com/video/<id>` 与分享短链）由随项目分发的 `plugins/douyin-argus` 插件补齐详情接口要求的 Argus 请求头，并需要含 `UIFID` 的有效抖音 cookies：先在浏览器登录或打开过 `douyin.com`，再用扩展的「发送全部 cookie」。cookies 缺失/过期时会报 `Fresh cookies`；仍失败时可在播放页点扩展的「发给 nagi 下载」抓直链。抖音直播走内置取流，不依赖该插件。
- Twitch 直播的「从开头」录制走 yt-dlp 的本场回放（VOD）；回放尚未生成时会自动改为从现在起录。
- 其它站点与工具边界见 [PROJECT-STATE.md](PROJECT-STATE.md)。

## 浏览器扩展安装

1. 打开浏览器扩展管理页（如 `chrome://extensions` 或 `edge://extensions`）。
2. 开启「开发者模式」。
3. 点击「加载已解压的扩展程序」，选择本仓库的 `extension/` 目录。
4. 详细权限与行为说明见 [extension/README.md](extension/README.md)。

## 首次运行与代理

- 默认不预设代理地址（`proxy` 为空、`auto_proxy` 为 `true`），首次启动会自动探测系统代理、环境变量与常见本地代理端口。
- 需要固定出口时，在设置页「下载与网络」里填写自己的代理地址即可，例如 `socks5://127.0.0.1:1080` 或 `http://127.0.0.1:8080`。

## 隐私与安全边界

- 登录态仅来自用户主动导出的 Netscape cookies 文件，不读取浏览器本地 cookie 库。
- 不绕过 DRM 加密。
- 本地数据位于 `data/`、`logs/`、`media/`，已在 `.gitignore` 中排除；切勿提交个人 cookies、会话文件或未脱敏日志。
- 更多维护约定见 [PROJECT-STATE.md](PROJECT-STATE.md)。

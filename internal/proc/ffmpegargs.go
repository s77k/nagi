package proc

// FFmpegPrologue 是"让 ffmpeg 去收一条流"时永远不变的那七个开场参数。
//
// 为什么单独抽出来：这三份拷贝（分轨直播、handoff 分离轨、CDP 抓到的清单直下）
// 以前各写各的，11-01 补稳健参数时就差点漏掉第三处。而这里头只要少了
// `-progress pipe:1`，直播卡片就再也拿不到 out_time_ms —— 表现是"已录时长"永远
// 停在 0，不是报错，是静默给一个假数。这种必须三处一起对的东西不该靠人记着抄。
//
// ⚠ 只统一"开场"，**后面的参数一段都不能并**，三条通路的差异全在这一段里：
//   - 协议白名单三份各不相同 —— 分轨直播要 `crypto`（AES-128 取密钥）与
//     `httpproxy`，handoff 的两条直出地址没有密钥请求所以不给 `crypto`，
//     CDP 那份压根不设白名单。写宽是安全风险，写窄是录不进去。
//   - 输出一段也不同 —— 两条录制通路进 `mpegts` 等 salvage 转正，CDP 直出 mp4
//     并带 `-bsf:a aac_adtstoasc -movflags +faststart`。
//
// finish.go 里的 remux/merge 没并进来是对的：那是本地转封装，不去收任何流，
// 参数形状（`-y` 打头、没有 `-progress`）本来就两样。
//
// exe 由调用方给（各通路取 ffmpeg 路径的方式不同，兜底也不同），这里只负责拼
// 在它后面那一段，保证拼出来的命令行与合并前逐字相同。
func FFmpegPrologue(exe string) []string {
	return []string{exe, "-hide_banner", "-loglevel", "error", "-y", "-nostdin",
		"-progress", "pipe:1", "-nostats"}
}

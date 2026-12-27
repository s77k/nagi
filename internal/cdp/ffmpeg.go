package cdp

import (
	"strings"

	"nagi/internal/proc"
)

// FFmpegArgs builds the pull command for a captured playlist. Proxy and headers
// are input options, so they must appear before -i; -progress gives the UI the
// same out_time_ms heartbeat the yt-dlp path uses.
func FFmpegArgs(res Resolved, outPath, ffmpeg string) []string {
	if strings.TrimSpace(ffmpeg) == "" {
		ffmpeg = "ffmpeg"
	}
	args := proc.FFmpegPrologue(ffmpeg)
	if res.HTTPProxy != "" {
		args = append(args, "-http_proxy", res.HTTPProxy)
	}

	var lines []string
	addHeader := func(name string) {
		for k, v := range res.Headers {
			if strings.EqualFold(k, name) {
				lines = append(lines, k+": "+v)
				return
			}
		}
	}
	addHeader("User-Agent")
	addHeader("Referer")
	addHeader("Origin")
	if res.CookieLine != "" {
		lines = append(lines, "Cookie: "+res.CookieLine)
	}
	if len(lines) > 0 {
		args = append(args, "-headers", strings.Join(lines, "\r\n")+"\r\n")
	}

	return append(args, "-i", res.Playlist, "-c", "copy",
		"-bsf:a", "aac_adtstoasc", "-movflags", "+faststart", outPath)
}

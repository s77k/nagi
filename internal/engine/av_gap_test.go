package engine

import (
	"math"
	"os/exec"
	"path/filepath"
	"testing"

	"nagi/internal/config"
)

func TestLastProgressSecondsTakesTheMax(t *testing.T) {
	out := "[https @ 0x1] HTTP error 403 Forbidden\n" +
		"out_time_us=1000000\nout_time_ms=1000000\nout_time=00:00:01.000000\nprogress=continue\n" +
		"out_time_us=12345000\nout_time_ms=12345000\nout_time=00:00:12.345000\nprogress=end\n"
	if got := lastProgressSeconds(out); math.Abs(got-12.345) > 1e-6 {
		t.Errorf("应取最后那条 12.345 秒，实得 %v", got)
	}
	if got := lastProgressSeconds("没有进度行"); got != 0 {
		t.Errorf("量不到时应回 0，实得 %v", got)
	}
}

// 真跑一次：画面 6 秒、声音 18 秒的成品，两条轨必须各自量出自己的长度 ——
// 容器时长只会说 18 秒，光看它永远发现不了"后 12 秒只有声音"（§12 #110）。
func TestTrackSecondsMeasuresEachTrack(t *testing.T) {
	exe := config.FfmpegExe(config.Defaults())
	if exe == "" {
		t.Skip("没有 ffmpeg")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "av.mp4")
	cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=30:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=18",
		"-map", "0:v", "-map", "1:a", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", out)
	if err := cmd.Run(); err != nil {
		t.Skipf("造样本失败：%v", err)
	}
	if got := trackSeconds(exe, out, "0:v:0"); math.Abs(got-6) > 0.6 {
		t.Errorf("画面轨应约 6 秒，实得 %v", got)
	}
	if got := trackSeconds(exe, out, "0:a:0"); math.Abs(got-18) > 0.6 {
		t.Errorf("声音轨应约 18 秒，实得 %v", got)
	}
	// 没有这条轨时量不到，不能回一个"零秒"当真数用
	if got := trackSeconds(exe, out, "0:a:5"); got != 0 {
		t.Errorf("不存在的轨应回 0，实得 %v", got)
	}
}

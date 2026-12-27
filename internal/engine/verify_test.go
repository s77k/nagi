package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// verify（收尾时的成品时长校验）本轮把「起进程→Hide→合流 buffer→25s 超时」这串
// 内联管道换成复用 finish.go 的 runFFmpeg（B-1）。旧新两版的行为差异只有一处
// DecodeText（Duration 行是 ASCII，对它是无操作），纯等价重构 —— 这条测试钉的是
// 行为本身：清单时长对得上就放行、对不上要报差多少、量不出就别装校验过。
// 变异体处置见 §12 报告：回退型变异体（换回内联版）行为等价、按构造不可能红，
// 用「新调用点被打断」的变异体验红。
func TestVerifyComparesFileDurationAgainstProbe(t *testing.T) {
	exe := repoFFmpeg(t)
	dir := t.TempDir()
	dest := filepath.Join(dir, "seg.mp4")
	// 6 秒的已知时长样本（真跑 ffmpeg，Duration 行格式以它为准）。
	cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=30:duration=6",
		"-c:v", "libx264", "-preset", "ultrafast", dest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("本机 ffmpeg 造不出样本：%v %q", err, out)
	}

	tempRoot(t)
	s := config.Defaults()
	e := newEngine()
	e.tasks["v1"] = &Task{ID: "v1", Status: "finished", Meta: model.Meta{DurationSec: 6}}

	// 清单说 6 秒、实测 6 秒：通过。
	verified, delta, note := e.verify("v1", dest, s)
	if !verified || note != "时长校验通过" || delta > 1.5 {
		t.Errorf("6 秒清单对 6 秒成品该通过（note=%q delta=%v verified=%v）", note, delta, verified)
	}

	// 清单说 60 秒、实测 6 秒：不放行，且要说清差多少。
	e.tasks["v1"].Meta.DurationSec = 60
	verified, delta, note = e.verify("v1", dest, s)
	if verified || delta <= 10 || note == "" {
		t.Errorf("60 秒清单对 6 秒成品该拦下（note=%q delta=%v verified=%v）", note, delta, verified)
	}

	// 文件不在 / 量不出 Duration：回 (false, 0, "") —— 空注是「没校验成」，
	// 不许冒充「校验通过」。
	verified, delta, note = e.verify("v1", filepath.Join(dir, "没有这个文件.mp4"), s)
	if verified || delta != 0 || note != "" {
		t.Errorf("量不出时长该回零值三元组，实际 (%v, %v, %q)", verified, delta, note)
	}

	// 清单本来就没报时长（want<=0）：同样无从校验。
	e.tasks["v1"].Meta.DurationSec = 0
	verified, delta, note = e.verify("v1", dest, s)
	if verified || delta != 0 || note != "" {
		t.Errorf("清单没时长该回零值三元组，实际 (%v, %v, %q)", verified, delta, note)
	}
}

// 收尾守卫：note 空 = 校验根本没查。直播没有 DurationSec 可比、ffmpeg 量不出
// Duration 的 VOD 也一样 —— 这两种情况不许留下一个假装查过的 false（§7.4）。
// 界面口径：verified=nil（tasks.json 里字段整个缺席，omitempty）与 provenance
// 里 "verified": null（map 形状键在、值 null）是两回事，各断各的，别混。
// VOD 对照半支（DurationSec=6 → verified=true 落盘）证明守卫没误伤正常校验。
func TestFinishLeavesVerifiedNilWhenNothingWasChecked(t *testing.T) {
	exe := repoFFmpeg(t)
	tempRoot(t)
	s := config.Defaults()
	s.FfmpegPath = exe
	e := newEngine()
	out := config.OutputPath(s)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	makeSample := func(name string) string {
		dest := filepath.Join(out, name)
		cmd := exec.Command(exe, "-hide_banner", "-v", "error", "-y",
			"-f", "lavfi", "-i", "testsrc=size=160x120:rate=30:duration=6",
			"-c:v", "libx264", "-preset", "ultrafast", dest)
		if o, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("本机 ffmpeg 造不出样本：%v %q", err, o)
		}
		return dest
	}
	liveSeg := makeSample("live-seg.mp4")
	vodSeg := makeSample("vod-seg.mp4")

	e.mu.Lock()
	// StageSpans 必须给一个空表：finish 一进来 setStage("archive") 就要往里写。
	e.tasks["lv"] = &Task{ID: "lv", Status: "running", StageSpans: map[string]float64{},
		Meta: model.Meta{Live: true}}
	e.tasks["vd"] = &Task{ID: "vd", Status: "running", StageSpans: map[string]float64{},
		Meta: model.Meta{DurationSec: 6}}
	e.mu.Unlock()

	e.finish("lv", s, []string{liveSeg})
	e.finish("vd", s, []string{vodSeg})

	// 直播自然收尾：没查过就该是 nil，不是 false。
	lv := e.TaskByID("lv")
	if lv.Verified != nil {
		t.Errorf("直播没查过时长，verified 该是 nil，实得 %v（note=%q）", *lv.Verified, lv.VerifyNote)
	}
	if lv.VerifyNote != "" || lv.VerifyDelta != 0 {
		t.Errorf("没查过就不该有校验备注：%q %v", lv.VerifyNote, lv.VerifyDelta)
	}
	if lv.Dest == "" || lv.Status != "finished" {
		t.Fatalf("finish 没走到正常收尾：status=%s dest=%q", lv.Status, lv.Dest)
	}

	// VOD 对照：校验照常跑、照常落盘。
	vd := e.TaskByID("vd")
	if vd.Verified == nil || !*vd.Verified {
		t.Errorf("6 秒清单对 6 秒成品该 verified=true，实得 %v", vd.Verified)
	}
	if vd.VerifyNote != "时长校验通过" {
		t.Errorf("正常校验的备注没了：%q", vd.VerifyNote)
	}

	// provenance（map 形状）：键要在，null 与 true 各归各位。
	var lvRec, vdRec map[string]any
	loadRec := func(id string) map[string]any {
		raw, err := os.ReadFile(filepath.Join(config.ProvenanceDir(), id+".json"))
		if err != nil {
			t.Fatalf("出处记录没写出来 %s：%v", id, err)
		}
		var rec map[string]any
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatalf("出处记录不是 JSON：%v", err)
		}
		return rec
	}
	lvRec, vdRec = loadRec("lv"), loadRec("vd")
	if v, ok := lvRec["verified"]; !ok || v != nil {
		t.Errorf("直播的 provenance 该有 \"verified\": null（键在值空），实得 键在=%v 值=%v", ok, v)
	}
	if v, ok := vdRec["verified"]; !ok || v != true {
		t.Errorf("VOD 的 provenance 该记 verified=true，实得 键在=%v 值=%v", ok, v)
	}

	// tasks.json（struct omitempty）：没查过的字段整个缺席。
	raw, err := os.ReadFile(config.TasksFile())
	if err != nil {
		t.Fatalf("台账没写出来：%v", err)
	}
	var doc struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("台账不是 JSON：%v", err)
	}
	byID := map[string]map[string]any{}
	for _, tm := range doc.Tasks {
		if id, ok := tm["id"].(string); ok {
			byID[id] = tm
		}
	}
	if _, present := byID["lv"]["verified"]; present {
		t.Errorf("tasks.json 里直播的 verified 字段该缺席（omitempty），实得 %v", byID["lv"]["verified"])
	}
	if v, present := byID["vd"]["verified"]; !present || v != true {
		t.Errorf("tasks.json 里 VOD 的 verified 该是 true，实得 键在=%v 值=%v", present, v)
	}
}

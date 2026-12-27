package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 11-29 全修：把「界面摆了控件 → 请求体认这个键 → 后端真的存这个键」
// 这条链钉成契约。以前 SET_FIELDS 与 collectPatch 曾是两份镜像，加一个键
// 漏一处的表现就是「改了不生效」或「存出去是空值」；这里再往外扩一层，
// 连 config.Settings / config.Patch 一起对齐。
func TestFrontendSettingsFieldsMatchBackendContract(t *testing.T) {
	web := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "web", name))
		if err != nil {
			t.Fatalf("读不到 %s：%v", name, err)
		}
		return string(b)
	}
	app, html := web("app.js"), web("index.html")
	cfgBytes, err := os.ReadFile(filepath.Join("..", "..", "internal", "config", "config.go"))
	if err != nil {
		t.Fatalf("读不到 config.go：%v", err)
	}
	cfg := string(cfgBytes)

	structTags := func(start string) []string {
		i := strings.Index(cfg, start)
		if i < 0 {
			t.Fatalf("config.go 里找不到 %q", start)
		}
		end := strings.Index(cfg[i:], "\n}")
		if end < 0 {
			t.Fatalf("%q 没有结束", start)
		}
		re := regexp.MustCompile(`json:"([a-z_0-9]+)"`)
		var out []string
		for _, m := range re.FindAllStringSubmatch(cfg[i:i+end], -1) {
			out = append(out, m[1])
		}
		return out
	}
	settingsTags := structTags("type Settings struct {")
	patchTags := structTags("type Patch struct {")
	if len(settingsTags) != 26 {
		t.Errorf("设置项应是 26 个键（改了数量要同步 PROJECT-STATE.md §14），实际 %d", len(settingsTags))
	}

	// SET_FIELDS 是唯一一张表：灌值（renderSettings）与收集（collectPatch）
	// 都读它，所以抠这一处就够。
	from := strings.Index(app, "const SET_FIELDS = [")
	to := strings.Index(app, "function collectPatch")
	if from < 0 || to < 0 || to <= from {
		t.Fatal("app.js 里找不到 SET_FIELDS / collectPatch")
	}
	re := regexp.MustCompile(`id: "([^"]+)", key: "([^"]+)"`)
	fields := re.FindAllStringSubmatch(app[from:to], -1)
	if len(fields) < 10 {
		t.Fatalf("SET_FIELDS 只解析出 %d 项，正则可能失配", len(fields))
	}
	in := func(list []string, key string) bool {
		for _, x := range list {
			if x == key {
				return true
			}
		}
		return false
	}
	for _, f := range fields {
		id, key := f[1], f[2]
		if !strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("SET_FIELDS 的控件 #%s 在 index.html 里不存在", id)
		}
		if !in(settingsTags, key) {
			t.Errorf("前端键 %q 在 config.Settings 里不存在，值会被静默丢弃", key)
		}
		if !in(patchTags, key) {
			t.Errorf("前端键 %q 在 config.Patch 里不存在：POST /api/settings 收不到它，界面改了不生效", key)
		}
	}
	for _, key := range patchTags {
		if !in(settingsTags, key) {
			t.Errorf("Patch 里的 %q 在 Settings 里不存在（请求体死键）", key)
		}
	}
	// 6 个「进阶键」不进 SET_FIELDS 与主保存链：其中 auto_retry / ytdlp_cmd /
	// cookie_mode / auto_clean_temp 四个可写键由 #advCard 的 saveAdvanced()
	// 独立路径提交（指针类型，混进 SET_FIELDS 会让 collectPatch 发出类型错误，
	// 13 颗既有控件连坐 400）；ffmpeg_proxy / port 连 config.Patch 都不接，
	// 只做只读说明。断言不变：这 6 个键都不该出现在 SET_FIELDS 里。
	advanced := []string{"ffmpeg_proxy", "port", "auto_retry", "ytdlp_cmd", "cookie_mode", "auto_clean_temp"}
	for _, key := range advanced {
		for _, f := range fields {
			if f[2] == key {
				t.Errorf("进阶键 %q 不该进 SET_FIELDS 主保存链；可写键请走 saveAdvanced 独立路径", key)
			}
		}
	}
}

// 12-13 交叉复查：4 个可写进阶键走 #advCard 的独立提交路径，这条链此前
// 没有任何测试钉住 —— ADV_IDS 的 4 个 id、saveAdvanced 发出的 4 个 patch 键
// 及其值形态、index.html 里 6 个 adv* 控件 id、config.Patch 的指针类型，
// 全靠口头约定。这里沿用源码文本契约把四方对齐。
func TestAdvancedSettingsIndependentPathContract(t *testing.T) {
	read := func(parts ...string) string {
		p := filepath.Join(append([]string{"..", ".."}, parts...)...)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("读不到 %s：%v", p, err)
		}
		return string(b)
	}
	app := read("web", "app.js")
	html := read("web", "index.html")
	cfg := read("internal", "config", "config.go")

	// id → patch 键：这一张表把 ADV_IDS、saveAdvanced 的 body、Patch 字段
	// 与 index.html 的控件四方串起来。
	want := map[string]string{
		"advAutoRetry":     "auto_retry",
		"advCookieMode":    "cookie_mode",
		"advYtdlpCmd":      "ytdlp_cmd",
		"advAutoCleanTemp": "auto_clean_temp",
	}
	wantKeys := map[string]bool{}
	for _, k := range want {
		wantKeys[k] = true
	}
	readonlyIDs := []string{"advFfmpegProxy", "advPort"}

	// ① app.js：ADV_IDS 恰好是这 4 个 id。
	aFrom := strings.Index(app, "const ADV_IDS = new Set([")
	if aFrom < 0 {
		t.Fatal("app.js 里找不到 ADV_IDS")
	}
	aEnd := strings.Index(app[aFrom:], "]);")
	if aEnd < 0 {
		t.Fatal("ADV_IDS 的 Set 没有结束")
	}
	idRe := regexp.MustCompile(`"(adv[A-Za-z0-9_]+)"`)
	advIDs := map[string]bool{}
	for _, m := range idRe.FindAllStringSubmatch(app[aFrom:aFrom+aEnd], -1) {
		advIDs[m[1]] = true
	}
	if len(advIDs) != len(want) {
		t.Errorf("ADV_IDS 应有 %d 个 id，实际 %d：%v", len(want), len(advIDs), advIDs)
	}
	for id := range want {
		if !advIDs[id] {
			t.Errorf("ADV_IDS 里缺 %q，独立提交路径认不到这个控件", id)
		}
	}

	// ② app.js：键表与值形态收在 advBodyFromDOM()，saveAdvanced 只发
	// advDiff() 挑出的差异键（带 forced 参数，锚点不能写死无参形状）。
	sFrom := strings.Index(app, "async function saveAdvanced(")
	if sFrom < 0 {
		t.Fatal("app.js 里找不到 saveAdvanced(")
	}
	sEnd := strings.Index(app[sFrom:], "\n}")
	if sEnd < 0 {
		t.Fatal("saveAdvanced() 没有结束")
	}
	seg := app[sFrom : sFrom+sEnd]
	// 只发差异键：patch 来自 forced || advDiff()，body 是 JSON.stringify(patch)。
	if !strings.Contains(seg, "const patch = forced || advDiff()") ||
		!strings.Contains(seg, "JSON.stringify(patch)") {
		t.Errorf("saveAdvanced 不再只发差异键：有损往返会把没改的 3 个键归一后写回")
	}
	dFrom := strings.Index(app, "function advBodyFromDOM()")
	if dFrom < 0 {
		t.Fatal("app.js 里找不到 advBodyFromDOM()")
	}
	dEnd := strings.Index(app[dFrom:], "\n}")
	if dEnd < 0 {
		t.Fatal("advBodyFromDOM() 没有结束")
	}
	fromSeg := app[dFrom : dFrom+dEnd]
	bFrom := strings.Index(fromSeg, "return {")
	if bFrom < 0 {
		t.Fatal("advBodyFromDOM() 里找不到 return 对象")
	}
	bTo := strings.Index(fromSeg[bFrom:], "\n  };")
	if bTo < 0 {
		t.Fatal("advBodyFromDOM() 的 return 对象没有结束")
	}
	bodySeg := fromSeg[bFrom : bFrom+bTo]
	keyRe := regexp.MustCompile(`(?m)^\s{4}([a-z_0-9]+):`)
	bodyKeys := map[string]bool{}
	for _, m := range keyRe.FindAllStringSubmatch(bodySeg, -1) {
		bodyKeys[m[1]] = true
	}
	if len(bodyKeys) != len(want) {
		t.Errorf("saveAdvanced 应只发 %d 个键，实际 %d：%v", len(want), len(bodyKeys), bodyKeys)
	}
	// 值形态的线索：Patch 是指针类型，前端发错类型会让 decodeBody 整单 400。
	hints := map[string]string{
		"auto_retry":      "Number",   // *int
		"cookie_mode":     ".value",   // *string
		"ytdlp_cmd":       ".split(",  // *[]string
		"auto_clean_temp": ".checked", // *bool
	}
	for _, key := range want {
		if !bodyKeys[key] {
			t.Errorf("saveAdvanced 没发 %q", key)
		}
		line := regexp.MustCompile(`(?m)^\s{4}` + regexp.QuoteMeta(key) + `:.*` + regexp.QuoteMeta(hints[key]))
		if !line.MatchString(bodySeg) {
			t.Errorf("saveAdvanced 里 %q 的值形态不像 %q 该有的类型", key, hints[key])
		}
	}
	for key := range bodyKeys {
		if !wantKeys[key] {
			t.Errorf("saveAdvanced 多发了 %q（会改到主保存链的语义）", key)
		}
	}

	// ③ index.html：6 个 adv* 控件 id 各出现一次且唯一（另加 advCard 容器）。
	htmlIDRe := regexp.MustCompile(`id="(adv[A-Za-z0-9_]+)"`)
	counts := map[string]int{}
	for _, m := range htmlIDRe.FindAllStringSubmatch(html, -1) {
		counts[m[1]]++
	}
	allIDs := make([]string, 0, len(want)+len(readonlyIDs))
	for id := range want {
		allIDs = append(allIDs, id)
	}
	allIDs = append(allIDs, readonlyIDs...)
	for _, id := range allIDs {
		if counts[id] != 1 {
			t.Errorf("index.html 里 %q 应恰好出现 1 次，实际 %d", id, counts[id])
		}
	}
	if counts["advCard"] != 1 {
		t.Errorf("index.html 里 #advCard 容器应恰好出现 1 次，实际 %d", counts["advCard"])
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	if total != len(allIDs)+1 {
		t.Errorf("index.html 里出现了意料之外的 adv* id（共 %d 处，期望 %d）：%v", total, len(allIDs)+1, counts)
	}

	// ④ config.go：6 个键都在 Settings；4 个可写键都在 Patch 且指针类型
	// 与 saveAdvanced 发出的值形态一致；两个只读键不该进 Patch。
	fieldTypes := func(start string) map[string]string {
		i := strings.Index(cfg, start)
		if i < 0 {
			t.Fatalf("config.go 里找不到 %q", start)
		}
		end := strings.Index(cfg[i:], "\n}")
		if end < 0 {
			t.Fatalf("%q 没有结束", start)
		}
		re := regexp.MustCompile("(?m)^\\s*([A-Za-z_]\\w*)\\s+([^\\s`]+)\\s+`json:\"([a-z_0-9]+)\"`")
		out := map[string]string{}
		for _, m := range re.FindAllStringSubmatch(cfg[i:i+end], -1) {
			out[m[3]] = m[2]
		}
		return out
	}
	settingsTypes := fieldTypes("type Settings struct {")
	patchTypes := fieldTypes("type Patch struct {")
	for _, key := range []string{"ffmpeg_proxy", "port", "auto_retry", "ytdlp_cmd", "cookie_mode", "auto_clean_temp"} {
		if _, ok := settingsTypes[key]; !ok {
			t.Errorf("进阶键 %q 不在 config.Settings 里", key)
		}
	}
	wantPatch := map[string]string{
		"auto_retry":      "*int",
		"ytdlp_cmd":       "*[]string",
		"cookie_mode":     "*string",
		"auto_clean_temp": "*bool",
	}
	for key, typ := range wantPatch {
		got, ok := patchTypes[key]
		if !ok {
			t.Errorf("可写进阶键 %q 不在 config.Patch 里，独立提交会被静默丢弃", key)
			continue
		}
		if got != typ {
			t.Errorf("%q 在 Patch 里是 %s，saveAdvanced 发出的值需要 %s", key, got, typ)
		}
	}
	for _, key := range []string{"ffmpeg_proxy", "port"} {
		if _, ok := patchTypes[key]; ok {
			t.Errorf("只读键 %q 不该进 config.Patch", key)
		}
	}
}

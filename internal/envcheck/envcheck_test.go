package envcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"nagi/internal/config"
	"nagi/internal/model"
	"nagi/internal/textutil"
)

// TestMain 把整个包的默认根挪进临时目录：磁盘缓存 data/env.json 只应该存在于
// 运行中的程序目录里，不该在源码树里长出 internal/envcheck/data/。
// （这条真出现过：两个 .env.json.tmp-* 孤儿就藏在那儿，被不锚定的 `data/`
// 模式挡着看不见。）
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "nagi-envcheck-root")
	if err != nil {
		panic(err)
	}
	config.SetRoot(dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func TestCheckFfmpegUsesRuntimeChoice(t *testing.T) {
	s := config.Defaults()
	s.FfmpegPath = filepath.Join(t.TempDir(), "ffmpeg.exe")
	if err := os.WriteFile(s.FfmpegPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := runQuiet
	t.Cleanup(func() { runQuiet = old })
	runQuiet = func(name string, _ []string, _ time.Duration) (int, string) {
		if name == s.FfmpegPath {
			return 1, ""
		}
		return 0, "ffmpeg version 7.1"
	}
	if it := checkFfmpeg(s); it.Status != "missing" || !strings.Contains(it.Detail, s.FfmpegPath) {
		t.Fatalf("不能用备用版本掩盖实际路径故障：%+v", it)
	}
}

// stub 掉慢操作：缺陷#9 要测的是并发编排（锁的粒度、去重），不是每项检查的结论。
// 真起 yt-dlp / 真探代理在这里既慢又不稳定。
type stub struct {
	mu     sync.Mutex
	calls  map[string]int
	sleeps map[string]time.Duration
	// out 让调用方替换子进程的输出（用于"重验后结论变了"这类用例）。
	out string
}

func (st *stub) hit(key string) {
	st.mu.Lock()
	n := st.calls[key]
	st.calls[key] = n + 1
	sleep := st.sleeps[key]
	st.mu.Unlock()
	time.Sleep(sleep)
}

func (st *stub) count(key string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.calls[key]
}

func (st *stub) total() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	sum := 0
	for _, n := range st.calls {
		sum += n
	}
	return sum
}

// install 把三个慢入口换成桩，并把项目根指向临时目录（里面放齐 PO token 边车，
// 好让 checkPot 真去探测一次）。测试结束后全部还原。
func install(t *testing.T) *stub {
	t.Helper()
	st := &stub{calls: map[string]int{}, sleeps: map[string]time.Duration{}}
	oldQuiet, oldDetect := runQuiet, detectProxy
	oldRoot := config.Root
	runQuiet = func(name string, args []string, timeout time.Duration) (int, string) {
		key := name
		if strings.Contains(name, "bgutil") {
			key = "pot"
		} else if strings.Contains(name, "ffmpeg") {
			key = "ffmpeg"
		} else if strings.Contains(strings.Join(args, " "), "--version") {
			key = "ytdlp"
		}
		st.hit(key)
		st.mu.Lock()
		out := st.out
		st.mu.Unlock()
		if out == "" {
			out = "ffmpeg version 7.1 测试\n"
		}
		return 0, out
	}
	detectProxy = func(s config.Settings, force bool) model.ProxyInfo {
		st.hit("proxy")
		return model.ProxyInfo{Checked: true, Proxy: "socks5://127.0.0.1:7897",
			Note: "桩出口", Probed: 1, ElapsedMS: 5}
	}
	dir := t.TempDir()
	config.SetRoot(dir)
	for _, p := range []string{
		filepath.Join(dir, "bin", "bgutil-pot.exe"),
		filepath.Join(dir, "plugins", "bgutil-ytdlp-pot-provider", "yt_dlp_plugins", "extractor", "getpot_bgutil_cli.py"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ResetCache()
	t.Cleanup(func() {
		runQuiet, detectProxy = oldQuiet, oldDetect
		config.SetRoot(oldRoot)
		ResetCache()
	})
	return st
}

// withTempRoot 只把项目根挪走，供单项检查的截断测试用。
func withTempRoot(t *testing.T) {
	t.Helper()
	old := config.Root
	config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(old) })
}

func TestClipRunesCutsOnRunesNotBytes(t *testing.T) {
	// 旧写法是 head[:40]，按字节切：日文一个假名 3 字节，切在第 40 字节上
	// 就留下半个序列，JSON 一编码就是一排替换符。
	in := strings.Repeat("西尾夕香・倉知玲鳳のおゆれお", 20)
	got := textutil.Clip(in, 40, "")
	if n := len([]rune(got)); n != 40 {
		t.Errorf("按字头截应留 40 个字，实际 %d", n)
	}
	if !utf8.ValidString(got) {
		t.Errorf("截断后不是合法 UTF-8：%q", got)
	}
	if strings.ContainsRune(got, '\ufffd') {
		t.Errorf("截出替换符了：%q", got)
	}
	if textutil.Clip("短", 40, "") != "短" {
		t.Errorf("没超长的字符串不该被改动")
	}
}

// ffmpeg 横幅里认不出 "version" 时，剩下的整行要当版本号显示 —— 截断必须按字头。
func TestCheckFfmpegKeepsCJKHeadValid(t *testing.T) {
	withTempRoot(t)
	oldQuiet := runQuiet
	runQuiet = func(name string, args []string, timeout time.Duration) (int, string) {
		return 0, "ffmpeg 开发版 西尾夕香・倉知玲鳳のおゆれおTTK 2026-10-26 15_47 西尾夕香・倉知玲鳳\n"
	}
	t.Cleanup(func() { runQuiet = oldQuiet })

	it := checkFfmpeg(config.Defaults())
	if it.Status != "ready" {
		t.Fatalf("横幅认出来了就该是 ready，实际 %+v", it)
	}
	if !utf8.ValidString(it.Version) || strings.ContainsRune(it.Version, '\ufffd') {
		t.Errorf("版本号被按字节切断了：%q", it.Version)
	}
	if n := len([]rune(it.Version)); n > 40 {
		t.Errorf("该截到 40 个字，实际 %d：%q", n, it.Version)
	}
}

// yt-dlp 失败详情同理（这条早就是字头截断，钉住别再退回字节）。
func TestCheckYtdlpTruncatesDetailOnRunes(t *testing.T) {
	oldQuiet := runQuiet
	runQuiet = func(name string, args []string, timeout time.Duration) (int, string) {
		return 1, strings.Repeat("错误：无法解析这个直播间", 40)
	}
	t.Cleanup(func() { runQuiet = oldQuiet })

	it := checkYtdlp(config.Defaults())
	if it.Status != "missing" {
		t.Fatalf("非零返回码该报 missing，实际 %+v", it)
	}
	if !utf8.ValidString(it.Detail) || strings.ContainsRune(it.Detail, '\ufffd') {
		t.Errorf("详情被按字节切断：%q", it.Detail)
	}
	if n := len([]rune(it.Detail)); n > 160 {
		t.Errorf("详情该截到 160 个字，实际 %d", n)
	}
}

// 缺陷#9 的核心之一：同一个检查项并发只许跑一次，不许两个页签各起一套子进程。
func TestMemoRunsOncePerKeyUnderConcurrency(t *testing.T) {
	calls := int32(0)
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan []Item, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- memo("ytdlp", true, func() []Item {
				atomic.AddInt32(&calls, 1)
				time.Sleep(250 * time.Millisecond) // fn 时长即入场预算，3 倍口径压住调度抖动
				return []Item{item("ytdlp", "yt-dlp", "ready", "一次就够", "7.1", true, "")}
			})
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("并发下这项跑了 %d 次，应只跑一次", got)
	}
	n := 0
	for got := range results {
		if len(got) != 1 || got[0].Detail != "一次就够" {
			t.Errorf("有并发调用者没拿到共享结果：%+v", got)
		}
		n++
	}
	if n != 8 {
		t.Errorf("8 个调用者只回来 %d 个", n)
	}
}

// 锁的粒度：一项在跑子进程时，另一项必须能立刻开跑。旧写法整段 All 在同一把
// 锁里，ffmpeg 的 10 秒能把代理探测排到后面。
func TestMemoKeysDoNotBlockEachOther(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	go func() {
		memo("ytdlp", true, func() []Item {
			close(entered)
			<-release
			return []Item{item("ytdlp", "yt-dlp", "ready", "", "7.1", true, "")}
		})
	}()
	<-entered
	defer close(release)

	start := time.Now()
	got := memo("disk", false, func() []Item {
		return []Item{item("disk", "磁盘余量", "ready", "可用 100 GB", "", true, "")}
	})
	if took := time.Since(start); took > 50*time.Millisecond {
		t.Errorf("另一项被在跑的 ytdlp 挡了 %v", took)
	}
	if len(got) != 1 || got[0].ID != "disk" {
		t.Errorf("结果不对：%+v", got)
	}
}

// 两个页签同时开设置页：旧实现里第二个要等第一个把整套检查跑完（约 60 秒），
// 因为那把锁罩住了全部慢活。现在第二个人共享同一次在跑的探测，
// 两个人一起完成的时间不再是一个人的两倍。
func TestAllDoesNotSerializeBehindTheSlowCheck(t *testing.T) {
	st := install(t)
	st.mu.Lock()
	st.sleeps["ytdlp"] = 400 * time.Millisecond
	st.mu.Unlock()

	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items := All(config.Defaults(), true)
			if len(items) == 0 {
				t.Error("没有结果")
			}
		}()
	}
	wg.Wait()
	took := time.Since(start)

	// 串行会是 400ms × 2；共享一次就该贴着 400ms。
	if took > 650*time.Millisecond {
		t.Errorf("两个并发请求串行跑了：合计 %v", took)
	}
	if got := st.count("ytdlp"); got != 1 {
		t.Errorf("yt-dlp 探测起了 %d 次，并发只该起一次", got)
	}
}

// 四个页签同时按"重新检测"：每一次真探测（子进程 / 网络）都只许发生一次。
// 桩里给每项一点耗时，对应现实里"一次探测要几十秒"的重叠窗口。
func TestConcurrentForcedAllSharesOneRun(t *testing.T) {
	st := install(t)
	st.mu.Lock()
	for _, key := range []string{"ytdlp", "ffmpeg", "proxy", "pot"} {
		st.sleeps[key] = 80 * time.Millisecond
	}
	st.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			All(config.Defaults(), true)
		}()
	}
	wg.Wait()
	for _, key := range []string{"ytdlp", "ffmpeg", "proxy", "pot"} {
		if got := st.count(key); got != 1 {
			t.Errorf("4 个并发请求里 %s 跑了 %d 次，应共享一次", key, got)
		}
	}
}

// 缓存与强制刷新的语义不能因为换成按项缓存而走样。
func TestAllCachesUnlessForcedOrReset(t *testing.T) {
	st := install(t)
	first := All(config.Defaults(), false)
	if len(first) == 0 {
		t.Fatal("第一次就该有结果")
	}
	before := st.total()
	second := All(config.Defaults(), false)
	if st.total() != before {
		t.Errorf("25 秒内的第二次请求又跑了一遍检查（%d → %d）", before, st.total())
	}
	// 只比该被总缓存罩住的慢项：cookie/磁盘/空间按口径每次现算（agg_fresh_test），
	// 拿整表逐字比会把「空间从统计中变成有数」这种正确刷新误判成缓存走样。
	slowOnly := func(items []Item) string {
		var keep []Item
		for _, it := range items {
			switch it.ID {
			case "runtime", "ytdlp", "ffmpeg", "proxy", "pot":
				keep = append(keep, it)
			}
		}
		return fmt.Sprint(keep)
	}
	if slowOnly(second) != slowOnly(first) {
		t.Errorf("缓存回来的慢项内容变了：\n%v\n%v", first, second)
	}

	All(config.Defaults(), true)
	if st.total() <= before {
		t.Errorf("按重新检测就该真的重跑，实际还是 %d", st.total())
	}

	ResetCache()
	ran := st.total()
	All(config.Defaults(), false)
	if st.total() <= ran {
		t.Errorf("ResetCache 之后必须重跑")
	}
}

// 结果的顺序是界面在渲染时依赖的（runtime 第一行、逐站 cookie 在中间）。
func TestAllItemOrderStable(t *testing.T) {
	install(t)
	items := All(config.Defaults(), true)
	ids := []string{}
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	if ids[0] != "runtime" || ids[1] != "ytdlp" || ids[2] != "ffmpeg" || ids[3] != "proxy" || ids[4] != "pot" {
		t.Errorf("前五项顺序变了，界面按这个排：%v", ids)
	}
	for _, want := range []string{"disk"} {
		found := false
		for _, id := range ids {
			if id == want {
				found = true
			}
		}
		if !found {
			t.Errorf("结果里缺 %s：%v", want, ids)
		}
	}
}

// fn 在锁外裸跑，panic 被上层 recover 后 memo 必须删掉 calls[key]、关掉 ready：
// 否则同 key 的后来者永久挂在 <-c.ready，/api/env 的 wg.Wait 永不返回（挂死而非 500）。
func TestMemoPanicReleasesJoinersAndRetries(t *testing.T) {
	clear := func() {
		mu.Lock()
		results, expiry, calls = map[string][]Item{}, map[string]time.Time{}, map[string]*call{}
		mu.Unlock()
	}
	clear()
	t.Cleanup(clear)

	const key = "panicky"
	var rounds int32
	entered := make(chan struct{})
	release := make(chan struct{})
	fn := func() []Item {
		if atomic.AddInt32(&rounds, 1) == 1 {
			close(entered)
			<-release
			panic("第一轮故意炸")
		}
		return []Item{item(key, "这项", "ready", "第二轮", "", false, "")}
	}
	leader := make(chan struct{})
	go func() {
		defer close(leader)
		defer func() { _ = recover() }() // 模拟上层 recover，只看清理
		memo(key, true, fn)
	}()
	<-entered

	joining := make(chan struct{})
	joined := make(chan []Item, 1)
	go func() {
		close(joining)
		joined <- memo(key, true, fn)
	}()
	<-joining
	time.Sleep(50 * time.Millisecond) // 让 joiner 稳稳落到 <-c.ready
	close(release)
	select {
	case got := <-joined:
		if len(got) != 0 {
			t.Errorf("panic 那轮的 joiner 该拿到空 items，got %v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("panic 后 joiner 永久挂在 <-c.ready")
	}
	<-leader
	mu.Lock()
	_, leaked := calls[key]
	_, wrote := results[key]
	mu.Unlock()
	if leaked {
		t.Error("panic 后 calls[key] 泄漏，后来者会 join 到永不关闭的 ready")
	}
	if wrote {
		t.Error("panic 那轮不该把空结论写进 results")
	}

	// 清干净了 ⇒ 下一次调用能重新发起一轮并拿到结果。
	got := memo(key, true, fn)
	if len(got) != 1 || got[0].Detail != "第二轮" {
		t.Errorf("没能重新发起一轮，got %v", got)
	}
	if n := atomic.LoadInt32(&rounds); n != 2 {
		t.Errorf("fn 跑了 %d 次，期望 2", n)
	}
}

// All 作为 joiner 拿到空组时，清单仍要按原来的行数列出来（envResp.checks 不能
// 少行、后面的项不能整体前移），take 里的 out[0] 也不能越界。
func TestAllKeepsRowsWhenMemoRoundPanics(t *testing.T) {
	install(t)
	noReverify(t)

	entered := make(chan struct{})
	release := make(chan struct{})
	oldQuiet := runQuiet
	// 只有 checkYtdlp 那一路（--version 且不是 ffmpeg/bgutil）故意炸；其余照桩给值，
	// 免得 All 自己在别的项上再炸一次。
	runQuiet = func(name string, args []string, timeout time.Duration) (int, string) {
		if strings.Contains(strings.Join(args, " "), "--version") &&
			!strings.Contains(name, "ffmpeg") && !strings.Contains(name, "bgutil") {
			close(entered)
			<-release
			panic("yt-dlp 探测故意炸")
		}
		return 0, "ffmpeg version 7.1 测试\n"
	}
	t.Cleanup(func() { runQuiet = oldQuiet })

	leader := make(chan struct{})
	go func() {
		defer close(leader)
		defer func() { _ = recover() }()
		memo("ytdlp", true, func() []Item { return []Item{checkYtdlp(config.Settings{})} })
	}()
	<-entered

	joining := make(chan struct{})
	allDone := make(chan []Item, 1)
	go func() {
		close(joining)
		allDone <- All(config.Settings{}, false)
	}()
	<-joining
	time.Sleep(50 * time.Millisecond)
	close(release)

	var items []Item
	select {
	case items = <-allDone:
	case <-time.After(3 * time.Second):
		t.Fatal("All 在空组上挂死或越界 panic")
	}
	<-leader

	byID := map[string]Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	for _, id := range []string{"runtime", "ytdlp", "ffmpeg", "proxy", "pot", "disk"} {
		if _, ok := byID[id]; !ok {
			t.Errorf("清单少了 %s 行：%v", id, items)
		}
	}
	if it := byID["ytdlp"]; it.Status != "warning" || it.Detail == "" {
		t.Errorf("ytdlp 该是可见的占位告警行，got %+v", it)
	}
	cookieRows := 0
	for _, it := range items {
		if strings.HasPrefix(it.ID, "cookie_") {
			cookieRows++
		}
	}
	if want := len(checkCookies()); cookieRows != want {
		t.Errorf("cookie 组行数从 %d 变成 %d", want, cookieRows)
	}
}

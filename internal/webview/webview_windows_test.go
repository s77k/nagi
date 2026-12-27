//go:build windows

package webview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// statePathTemp 把包级的两个全局（statePathUsed / closeAction）换成临时目录下的
// 一份文件，跑完还原 —— 这层 precedence 很重要：真实的 window-state.json 在用户
// 数据目录里，测试不该碰它一根手指。
func statePathTemp(t *testing.T) string {
	t.Helper()
	oldPath, oldAction := statePathUsed, closeAction
	t.Cleanup(func() {
		statePathUsed, closeAction = oldPath, oldAction
	})
	p := filepath.Join(t.TempDir(), "window-state.json")
	statePathUsed, closeAction = p, ""
	return p
}

// ---------- 几何记忆的过滤闸 ----------
//
// 这条闸是 11-01「窗口收进托盘后记住了 (-32000,-32000) 的隐藏态，下次启动开出来
// 一小块」的正式修法。它曾经只活在 sizeHook 闭包里，闭包挂不上窗口就不存在，
// 于是这条规则完全没有测试兜底 —— 这也是那天连着三个 bug 都出在这个包的原因。

func TestShouldSaveGeometryRejectsHiddenTrayRect(t *testing.T) {
	// Windows 把最小化的窗口挪到 (-32000,-32000)；收托盘时也是这个矩形。
	// 尺寸同时被压到最小，所以两种退化形态都要挡住。
	for _, c := range []struct{ w, h, x, y int }{
		{237, 39, -32000, -32000}, // 11-01 实测 state 里的原样数据
		{1120, 720, -32000, 0},    // 只有 x 出屏
		{1120, 720, 0, -32000},    // 只有 y 出屏
		{237, 39, 100, 100},       // 坐标正常但被压成最小
	} {
		if shouldSaveGeometry(c.w, c.h, c.x, c.y) {
			t.Errorf("该丢弃矩形 %dx%d @(%d,%d)，却记下来了", c.w, c.h, c.x, c.y)
		}
	}
}

// 托盘图标常驻后，窗口开着时点托盘也会走到 restoreFromTray：已可见且最大化的
// 窗口只能置前，不能再发 SW_SHOWNORMAL 把它还原掉；最小化要 SW_RESTORE；
// 收进托盘（隐藏）才 SW_SHOWNORMAL。
func TestTrayRestoreCmd(t *testing.T) {
	cases := []struct {
		visible, iconic bool
		want            int
		why             string
	}{
		{true, false, 0, "已可见（普通/最大化）只置前，不动窗口状态"},
		{true, true, 9, "最小化要 SW_RESTORE"},
		{false, false, swShowCurrent, "收进托盘要按当前状态重新显示（保持最大化）"},
		{false, true, 9, "隐藏且最小化按还原处理"},
	}
	for _, c := range cases {
		if got := trayRestoreCmd(c.visible, c.iconic); got != c.want {
			t.Errorf("trayRestoreCmd(%v,%v)=%d，期望 %d（%s）", c.visible, c.iconic, got, c.want, c.why)
		}
	}
}

func TestShouldSaveGeometryAcceptsUsableRect(t *testing.T) {
	for _, c := range []struct{ w, h, x, y int }{
		{1120, 720, 100, 100},      // 常规
		{200, 150, 0, 0},           // 下边界：正好等于阈值，要留
		{3840, 2160, -9999, -9999}, // 负坐标但不是隐藏位（多显示器副屏在左上）
	} {
		if !shouldSaveGeometry(c.w, c.h, c.x, c.y) {
			t.Errorf("该记住矩形 %dx%d @(%d,%d)，却丢了", c.w, c.h, c.x, c.y)
		}
	}
}

func TestShouldSaveGeometryBoundaryValues(t *testing.T) {
	// 阈值是「小于」不是「小于等于」：199 / 149 刚好掉出闸门。
	if shouldSaveGeometry(199, 720, 0, 0) {
		t.Error("w=199 已小于最小窗口宽 200，不该记")
	}
	if shouldSaveGeometry(1120, 149, 0, 0) {
		t.Error("h=149 已小于最小窗口高 150，不该记")
	}
	// -10000 本身仍在屏内（坐标可以合法为负），-10001 才是「藏起来了」。
	if shouldSaveGeometry(1120, 720, -10000, -10000) {
		t.Error("坐标 -10000 还没到隐藏位，不该被挡")
	}
	if shouldSaveGeometry(1120, 720, -10001, 0) {
		t.Error("坐标 -10001 已越过隐藏位，该被挡")
	}
}

// sizeHook 是闭包挂在 WM_SIZE/WM_MOVE 上的那个钩子本体。这里用 hwnd=0 装一遍
// （Win32 对无效句柄只是失败返回，没有副作用），拿到真实的闭包再打它：
// 隐藏态矩形必须写不进 state 文件，正常矩形必须原样落地。
func TestSizeHookSkipsHiddenGeometryAndPersistsRealOne(t *testing.T) {
	oldHook, oldHooked := sizeHook, hookedWindow
	t.Cleanup(func() { sizeHook, hookedWindow = oldHook, oldHooked })
	hookedWindow = false

	p := statePathTemp(t)
	subclass(0, p)
	if sizeHook == nil {
		t.Fatal("subclass 之后必须挂上 sizeHook")
	}

	// 托盘隐藏态：一次都不许写盘。
	sizeHook(237, 39, false, -32000, -32000)
	if _, err := os.Stat(p); err == nil {
		t.Fatal("隐藏态矩形被写进了 state 文件 —— 下次启动会开出一小块")
	}

	// 正常矩形：要落地，且四个数字一个都不能错。
	sizeHook(1600, 1000, true, 40, 60)
	var st savedFile
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("正常矩形没写进 state 文件：%v", err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("state 文件坏掉：%v", err)
	}
	if st.Width != 1600 || st.Height != 1000 || st.X != 40 || st.Y != 60 || !st.Max {
		t.Errorf("落地的数据不对：%+v", st)
	}

	// 恢复路径要看的是同一份文件：round-trip 之后应当原样回来。
	w, h, x, y, max := restoreState(p)
	if w != 1600 || h != 1000 || x != 40 || y != 60 || !max {
		t.Errorf("restoreState 读回 %d x %d @(%d,%d) max=%v", w, h, x, y, max)
	}
}

// ---------- 物理像素 ↔ 逻辑单位 ----------
//
// Wails 的 Width/Height 是逻辑单位，GetWindowRect 给的是物理像素。两边没换算
// 清楚就是 11-01 那个「窗口开出来大得离谱」（恢复时漏除 = 按 DPI 乘了两次）。

func TestPhysicalToLogicalDividesByScale(t *testing.T) {
	cases := []struct {
		px, want int
		scale    float64
	}{
		{1120, 1120, 1},    // 96 DPI：1:1
		{1400, 1120, 1.25}, // 125% 缩放的屏
		{1680, 1120, 1.5},  // 150%
		{2240, 1120, 2},    // 200%
		{0, 0, 1.5},        // 没有记忆尺寸时为 0，交给 firstNonZero 兜默认
	}
	for _, c := range cases {
		if got := physicalToLogical(c.px, c.scale); got != c.want {
			t.Errorf("physicalToLogical(%d, %v) = %d，应为 %d", c.px, c.scale, got, c.want)
		}
	}
}

// 换算两边都是 int（像素本来就没有小数），所以往返允许 1 像素的截断误差 ——
// 但绝不允许差出一个数量级：那种差就是「乘了两次」或「漏乘」的形状。
func TestLogicalPhysicalRoundTrip(t *testing.T) {
	for _, scale := range []float64{1, 1.25, 1.5, 1.75, 2} {
		for _, lp := range []int{36, 190, 720, 1120} {
			phys := logicalToPhysical(lp, scale)
			got := physicalToLogical(phys, scale)
			if d := lp - got; d < 0 || d > 1 {
				t.Errorf("scale=%v：%d 逻辑像素 → %d 物理像素 → %d 逻辑像素（丢了 %d）",
					scale, lp, phys, got, d)
			}
			// 方向必须对：有缩放时物理值一定要比逻辑值大，反过来说明除成了乘。
			if scale > 1 && phys <= lp {
				t.Errorf("scale=%v：%d 逻辑像素算成 %d 物理像素，方向反了", scale, lp, phys)
			}
		}
	}
}

// 物理 → 逻辑 → 交给 Wails。这里钉的是换算的**方向**：state 里存的是物理像素，
// 必须除掉 scale 才是 Wails 要的逻辑值，当成乘以 scale 就是那天的大窗口。
func TestRestoreStateYieldsLogicalSizeForWails(t *testing.T) {
	p := statePathTemp(t)
	if err := os.WriteFile(p, []byte(`{"w":1400,"h":900,"x":100,"y":80,"max":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	w, h, _, _, _ := restoreState(p)
	const scale = 1.25
	lw, lh := physicalToLogical(w, scale), physicalToLogical(h, scale)
	if lw != 1120 || lh != 720 {
		t.Errorf("125%% 屏上存的是 1400x900 物理像素，交给 Wails 该是 1120x720 逻辑单位，实得 %dx%d", lw, lh)
	}
	// 反过来：Wails 内部会乘回来，落地的物理尺寸应当还是记忆里的 1400x900。
	if back := logicalToPhysical(lw, scale); back != 1400 {
		t.Errorf("逻辑尺寸乘回去成了 %d，与记忆的 1400 不符", back)
	}
}

// systemScale 是这条链路的另一半：它必须 ≥1，否则 96 DPI 上会算出「窗口变小」。
func TestSystemScaleIsAtLeastOne(t *testing.T) {
	if got := systemScale(); got < 1 {
		t.Errorf("systemScale()=%v 小于 1，窗口会在低 DPI 屏上被算小", got)
	}
}

// ---------- 拖拽区 / 按钮区（同一套 DPI 换算的下游） ----------

func TestTopBarSplitBetweenDragAndButtons(t *testing.T) {
	const w, scale = 1120, 1.0
	// 顶栏 36 逻辑像素以内才可拖；再往下属于页面，不该回答 HTCAPTION。
	if !hitDragBar(500, 10, w, scale) {
		t.Error("顶栏中间该能拖")
	}
	if hitDragBar(500, 40, w, scale) {
		t.Error("拖出顶栏之外（y=40）就不该还能拖")
	}
	// 右上角那排键（宽 190 逻辑像素）要让给点击。
	if !inButtonZone(w-10, 10, w, scale) {
		t.Error("右上角该让给窗口键")
	}
	if hitDragBar(w-10, 10, w, scale) {
		t.Error("右上角既是按钮区又是拖拽区 —— 按下去会被系统当成拖窗口，键点不动")
	}
	// 两块合起来必须正好覆盖整条顶栏：不重（上面那条）、也不能漏。
	for x := int32(0); x < w; x++ {
		if hitDragBar(x, 10, w, scale) == inButtonZone(x, 10, w, scale) {
			t.Fatalf("x=%d 处两块区域重叠或都落空（可拖=%v 按钮=%v）",
				x, hitDragBar(x, 10, w, scale), inButtonZone(x, 10, w, scale))
		}
	}
}

// 窗口特别窄时，固定 190 的保留区会把整条顶栏吃掉 —— 那就彻底拖不动了。
func TestDragBarSurvivesVeryNarrowWindow(t *testing.T) {
	old := titleReserve.Load()
	t.Cleanup(func() { titleReserve.Store(old) })
	w := int32(300)
	if !hitDragBar(10, 10, w, 1) {
		t.Error("窄窗口（300 宽）顶栏左侧仍该留一段可拖")
	}
	// 上报值再大，也至少留 dragMinPx 可拖，其余让给右侧交互区。
	SetTitleReserve(999)
	if inButtonZone(dragMinPx-10, 10, w, 1) {
		t.Error("保留区把 dragMinPx 的可拖区也吃掉了")
	}
	if hitDragBar(dragMinPx+10, 10, w, 1) {
		t.Error("窄窗口下右侧交互区仍该让给点击")
	}
}

// 页面把顶栏右侧交互区（状态胶囊 + 窗口键）的实测宽度报上来后，整块都要让给
// 点击；左侧顶栏仍可拖窗口。上报值要夹取，坏数据不能把整条顶栏吃掉。
func TestReportedTitleReserveWidensClickZone(t *testing.T) {
	old := titleReserve.Load()
	t.Cleanup(func() { titleReserve.Store(old) })

	SetTitleReserve(520)
	const w = int32(1120)
	if hitDragBar(w-300, 10, w, 1) {
		t.Error("页面上报的右侧交互区里仍回答 HTCAPTION —— 胶囊点击会被当成拖窗口")
	}
	if !hitDragBar(200, 10, w, 1) {
		t.Error("让出右侧交互区后，左侧顶栏仍应可拖")
	}
	if !inButtonZone(w-300, 10, w, 1) {
		t.Error("上报区内应判为按钮区")
	}

	// 超大上报值：最多只让到留 dragMinPx 可拖。
	SetTitleReserve(99999)
	if !hitDragBar(10, 10, w, 1) {
		t.Error("超大上报值把整条顶栏都变成按钮区，窗口拖不动了")
	}
	if hitDragBar(w-80, 10, w, 1) {
		t.Error("超大上报值仍应覆盖右侧交互区")
	}

	// 负值归零，回落到内置最小保留区。
	SetTitleReserve(-50)
	if got := titleReserve.Load(); got != 0 {
		t.Errorf("负值该归零，实际 %d", got)
	}
	if hitDragBar(w-dragReservePx+10, 10, w, 1) {
		t.Error("没有上报时至少保留内置的窗口键区")
	}
}

// ---------- × 偏好的存取 ----------

func TestRememberCloseRoundTripsThroughStateFile(t *testing.T) {
	p := statePathTemp(t)
	RememberClose("quit")
	if closeAction != "quit" {
		t.Fatalf("内存里的偏好是 %q", closeAction)
	}
	if got := loadCloseAction(p); got != "quit" {
		t.Fatalf("落盘再读回来成了 %q，期望 quit", got)
	}
	// 改主意：覆盖写同一份文件。
	RememberClose("tray")
	if got := loadCloseAction(p); got != "tray" {
		t.Errorf("改成托盘之后读回 %q，期望 tray", got)
	}
}

// 落盘失败不能「显示成功、重启丢失」：/api/window 的 remember 回包是 ok:true，
// 回显又取 getCloseAction()，所以内存必须回滚到仍旧生效的旧值。
func TestRememberCloseRollsBackWhenStateWriteFails(t *testing.T) {
	p := statePathTemp(t)
	RememberClose("quit")
	// 目标换成一个已存在的目录：原子写必失败，且不引入任何生产侧测试桩。
	statePathUsed = t.TempDir()
	RememberClose("tray")
	if closeAction != "quit" {
		t.Errorf("写盘失败后内存偏好是 %q，期望回滚到 quit", closeAction)
	}
	if got := loadCloseAction(p); got != "quit" {
		t.Errorf("写盘失败后原文件被改成了 %q，期望仍是 quit", got)
	}
}

func TestRememberCloseIgnoresUnknownValues(t *testing.T) {
	p := statePathTemp(t)
	RememberClose("quit")
	before, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// ⚠ 空串与 "ask" **不再是未知值** —— 11-01 起它们有了正式语义：清空偏好、
	// 恢复「每次点 × 都弹确认框」。这条是解开「以后都这样」自锁的退路，
	// 由 TestRememberCloseCanGoBackToAsking 单独钉住。
	// 这里只测真正的非法值：必须零副作用，连盘都不写。
	for _, bad := range []string{"later", "QUIT", "quit ", "exit"} {
		RememberClose(bad)
		if closeAction != "quit" {
			t.Errorf("RememberClose(%q) 改动了偏好：%q", bad, closeAction)
		}
		if got := loadCloseAction(p); got != "quit" {
			t.Errorf("RememberClose(%q) 之后文件里是 %q，期望保持 quit", bad, got)
		}
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("非法值也被写盘了：%s → %s", before, after)
	}
}

func TestLoadCloseActionRejectsUnusableFiles(t *testing.T) {
	statePathTemp(t)
	base := t.TempDir()

	missing := filepath.Join(base, "没有这个文件.json")
	if got := loadCloseAction(missing); got != "" {
		t.Errorf("文件不存在该回「每次问」，实际 %q", got)
	}
	broken := filepath.Join(base, "broken.json")
	if err := os.WriteFile(broken, []byte("{不是 json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadCloseAction(broken); got != "" {
		t.Errorf("坏文件该回「每次问」，实际 %q", got)
	}
	garbage := filepath.Join(base, "garbage.json")
	if err := os.WriteFile(garbage, []byte(`{"close_action":"maybe"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := loadCloseAction(garbage); got != "" {
		t.Errorf("文件里是没见过的偏好 %q，该回「每次问」", got)
	}
}

// 写偏好只能改 close_action 这一个字段 —— 几何数据是另一条路在写的，
// 把它冲掉就等于每次问一次偏好都丢一次窗口位置。
func TestSaveCloseActionKeepsGeometryIntact(t *testing.T) {
	p := statePathTemp(t)
	saveStateFile(p, 1600, 1000, 40, 60, true)
	RememberClose("tray")

	w, h, x, y, max := restoreState(p)
	if w != 1600 || h != 1000 || x != 40 || y != 60 || !max {
		t.Errorf("记住偏好之后几何数据被改了：%dx%d @(%d,%d) max=%v", w, h, x, y, max)
	}
	if got := loadCloseAction(p); got != "tray" {
		t.Errorf("偏好没写进去：%q", got)
	}
}

// 子目录不存在时 saveStateFile 要自己建，不能静默丢掉一轮记忆。
func TestSaveStateFileCreatesMissingDirectory(t *testing.T) {
	statePathTemp(t)
	p := filepath.Join(t.TempDir(), "nested", "deep", "window-state.json")
	closeAction = "quit"
	saveStateFile(p, 1120, 720, 0, 0, false)
	if w, h, _, _, _ := restoreState(p); w != 1120 || h != 720 {
		t.Errorf("往不存在的目录写几何记忆失败：%dx%d", w, h)
	}
	// path 为空（没配 StatePath）就是明确不要记忆，别去碰 CWD —— 11-01 修过的老 bug。
	saveStateFile("", 1120, 720, 0, 0, false)
	if _, err := os.Stat("window-state.json"); err == nil {
		t.Error("StatePath 为空时把状态写到了当前目录")
	}
}

// TestRememberCloseCanGoBackToAsking 钉住那条退路：
// 勾了「以后都这样」之后确认框就不再弹，而框本身是当时唯一的修改入口 ——
// 如果 ask / 空串不能清空偏好，人就永远改不回来（只能手编 window-state.json）。
func TestRememberCloseCanGoBackToAsking(t *testing.T) {
	p := statePathTemp(t)
	for _, v := range []string{"ask", ""} {
		RememberClose("tray")
		if closeAction != "tray" {
			t.Fatalf("前置失败：设为 tray 后实际是 %q", closeAction)
		}
		RememberClose(v)
		if closeAction != "" {
			t.Errorf("RememberClose(%q) 之后偏好是 %q，期望清空（回到每次问）", v, closeAction)
		}
		if got := loadCloseAction(p); got != "" {
			t.Errorf("RememberClose(%q) 之后文件里是 %q，期望已清空", v, got)
		}
	}
}

// ---------- 拖动循环的写盘节奏（geomGate / geomMsg） ----------

// 11-09 收拢：拖一次窗口曾经是几百次 WriteFileAtomic（WM_SIZE/WM_MOVE 每像素
// 一对，每条都读矩形写盘）。现在循环内零写、exit 用当前矩形补一次。窗口过程
// 与测试共用 geomMsg 这同一条路 —— 这里用记录型假 hook 与矩形桩钉住节奏与终值。
func TestGeomMsgCollapsesSizeMoveLoopToSingleSave(t *testing.T) {
	t.Cleanup(func() { winGeom = geomGate{} })
	winGeom = geomGate{}

	type saveRec struct {
		w, h, x, y int
		max        bool
	}
	var saves []saveRec
	hook := func(w, h int, max bool, x, y int) {
		saves = append(saves, saveRec{w, h, x, y, max})
	}
	const hwnd = uintptr(0) // 无窗口：矩形从 geomRectOf 的桩来
	oldRect := geomRectOf
	geomRectOf = func(uintptr) (int, int, int, int, bool) { return 1280, 800, 100, 60, true }
	t.Cleanup(func() { geomRectOf = oldRect })

	// enter → 循环内 move×N：零次落盘。
	geomMsg(wmEnterSizeMove, hwnd, hook)
	for i := 0; i < 200; i++ {
		geomMsg(wmSize, hwnd, hook)
		geomMsg(wmMove, hwnd, hook)
	}
	if len(saves) != 0 {
		t.Fatalf("拖动循环内落了 %d 次盘，应为 0", len(saves))
	}
	// exit：恰好一次，且带的是当前（终值）矩形 —— 循环里最后那批变化全在里面。
	if !geomMsg(wmExitSizeMove, hwnd, hook) {
		t.Fatal("exit 该补一次落盘")
	}
	if len(saves) != 1 {
		t.Fatalf("exit 落盘次数 %d，应为恰好 1 次", len(saves))
	}
	if s := saves[0]; s.w != 1280 || s.h != 800 || s.x != 100 || s.y != 60 || !s.max {
		t.Errorf("exit 落盘没带终值：%+v", s)
	}
	// 循环外恢复即时写。
	geomMsg(wmSize, hwnd, hook)
	geomMsg(wmMove, hwnd, hook)
	if len(saves) != 3 {
		t.Fatalf("循环外应恢复即时写，落盘 %d 次，应为 3", len(saves))
	}
	// 没进过循环的 exit 不落盘（消息序异常时保守处理）。
	if geomMsg(wmExitSizeMove, hwnd, hook) {
		t.Error("没进过循环的 exit 不该落盘")
	}
	if len(saves) != 3 {
		t.Errorf("异常 exit 落了盘：%d", len(saves))
	}
}

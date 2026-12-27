package envcheck

// 顶栏那颗「空间」胶囊的数据全在这儿算。
//
// 口径是用户 10-30 定的：**项目文件夹 + 下载目录**加起来对着一个自定义预算比。
// 之所以两个都数，是这个程序本来就"一个文件夹装下一切"，素材吃掉的盘就是它自己
// 身上的肉；而输出目录可能被设到项目外（`D:\素材` 那种），那种情况两份各数一次，
// 项目内的不重复数。

import (
	"fmt"
	"io/fs"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nagi/internal/config"
	"nagi/internal/guard"
)

// Space 是一次空间快照。State 为 off 时界面什么都不显示（预算填 0）。
type Space struct {
	BudgetGB   float64  `json:"budget_gb"`
	UsedGB     float64  `json:"used_gb"`
	FreeGB     float64  `json:"free_gb"` // 预算还剩多少，可以为负（＝已超）
	DiskFreeGB float64  `json:"disk_free_gb"`
	State      string   `json:"state"` // off / counting / ok / low / over
	Label      string   `json:"label"`
	Detail     string   `json:"detail"`
	Counted    []string `json:"counted"`

	sig string // 预算或目录变了就该重算，靠它认出来
}

const (
	spaceTTL  = 60 * time.Second
	spaceLow  = 5 * 1e9 // "剩余不足 5G 就报警"里的 5G
	spaceUnit = 1e9     // 与「磁盘余量」那一行同一口径，别一处 1e9 一处 1<<30
)

var (
	spaceMu   sync.Mutex
	spaceLast Space
	spaceAt   time.Time
	spaceRun  bool
	// spaceBuild 是测试缝：把后台那一轮数盘换成可控的桩，才能验 panic 后的收尾。
	// 默认就是真的 build，与 proxy 的 probeFn / ipFetch 同一套路。
	spaceBuild = build
)

// SpaceSnapshot 只读"上一次算好的那份"，绝不等盘：走一遍项目根要几百毫秒，而每次 /api/env
// 都要问它 —— 冷启动那 ~1.1 s（§7.2）不该为这个数付钱。所以数盘那一趟在后台跑，
// 第一次拿到的是 counting，随后自己变准。
func SpaceSnapshot(s config.Settings, force bool) Space {
	if s.DiskBudgetGB <= 0 {
		// 没设预算：立刻 off，不起后台那一轮数盘（关了就该一分力都不花）。
		return Space{State: "off"}
	}
	sig := spaceSig(s)
	spaceMu.Lock()
	defer spaceMu.Unlock()
	if sig == spaceLast.sig && !force && time.Since(spaceAt) < spaceTTL {
		return spaceLast
	}
	if !spaceRun {
		spaceRun = true
		// 起轮前定下取法：与 EgressSnapshot 的 fetch := ipFetch 同一条规矩，测试把
		// 桩换回去也不该被飞着的轮次穿过。
		buildFn := spaceBuild
		guard.Go("空间统计构建", func() {
			// 复位必须落在 defer 里：guard.Go 会吞掉 panic 保住进程，可标志一旦没放开，
			// spaceRun 就永久为 true —— 之后每次调用都只回旧缓存或 counting，顶栏空间
			// 与故障识别"再也刷不新"。成功与 panic 共用同一把锁收尾。
			var st Space
			ready := false
			defer func() {
				spaceMu.Lock()
				defer spaceMu.Unlock()
				// 复位排在写缓存之前：写快照那段自己炸了也算任何路径都放开。
				spaceRun = false
				if ready {
					spaceLast, spaceAt = st, time.Now()
				}
			}()
			// build 在自己的盘上跑，不进锁：与 proxy/envcheck 那两处同一纪律（缺陷#9）。
			st = buildFn(s)
			st.sig = sig
			ready = true
		})
	}
	if sig == spaceLast.sig {
		return spaceLast // 旧一点也比不显示强
	}
	return Space{BudgetGB: float64(s.DiskBudgetGB), State: "counting",
		Label: "空间统计中…", sig: sig}
}

// spaceSig 把"算出来的数跟什么有关"列全：预算、项目根、输出目录。
func spaceSig(s config.Settings) string {
	out, _ := config.OutputDir(s)
	return fmt.Sprintf("%d|%s|%s", s.DiskBudgetGB, config.Root, out)
}

func build(s config.Settings) Space {
	used, counted := usedBytes(s)
	budget := int64(float64(s.DiskBudgetGB) * spaceUnit)
	freeDisk, _ := diskFree(config.Root)
	state, label := spaceVerdict(used, budget)
	return Space{
		BudgetGB:   float64(s.DiskBudgetGB),
		UsedGB:     round1(float64(used) / spaceUnit),
		FreeGB:     round1(float64(budget-used) / spaceUnit),
		DiskFreeGB: round1(float64(freeDisk) / spaceUnit),
		State:      state,
		Label:      label,
		Detail: fmt.Sprintf("已用 %.1f G / 预算 %.0f G\n这块盘剩余 %.1f G\n数的是：%s",
			float64(used)/spaceUnit, float64(s.DiskBudgetGB), float64(freeDisk)/spaceUnit,
			strings.Join(counted, "、")),
		Counted: counted,
	}
}

// usedBytes 数项目根，外加"输出目录不在项目根里"时的那一份。
func usedBytes(s config.Settings) (int64, []string) {
	total := DirBytes(config.Root)
	counted := []string{"项目 " + config.Root}
	if dir, err := config.OutputDir(s); err == nil && dir != "" && !insideDir(config.Root, dir) {
		total += DirBytes(dir)
		counted = append(counted, "下载 "+dir)
	}
	return total, counted
}

// insideDir 判 b 是不是在 a 里面（或就是 a）。比之前统一折成小写：Windows 上同一个
// 根一会儿是 `D:\Work\Nagi`、一会儿被子进程报成 `D:\work\Nagi`，分大小写就会把项目内
// 的下载目录当成外部的，于是同一批文件被数两遍（§12 #87 那颗雷的另一个坑）。
func insideDir(a, b string) bool {
	rel, err := filepath.Rel(filepath.Clean(strings.ToLower(a)), filepath.Clean(strings.ToLower(b)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// spaceVerdict 把两个字节数折成界面上那一句词。单独拆出来是因为它必须能被测：
// "剩余正好 5G"这种边界要到真盘上凑出那个数是不可能的。
//
// **标签里必须带数字**（用户 10-30 说"空间充足"看不懂、20 也不知道指什么）：
// 光给一个结论要 hover 才知道剩多少，那界面等于没写。
func spaceVerdict(used, budget int64) (state, label string) {
	if budget <= 0 {
		return "off", ""
	}
	free := budget - used
	switch {
	case free < 0:
		return "over", fmt.Sprintf("超出预算 %s G（已用 %s / %s G）", gB(-free), gB(used), gB(budget))
	case free <= spaceLow:
		// 用户给的例子是"预算 20G、到 15G 就要提示"，所以 5G 这条线**含边界**。
		return "low", fmt.Sprintf("只剩 %s G（预算 %s G）", gB(free), gB(budget))
	}
	return "ok", fmt.Sprintf("空间剩 %s G（预算 %s G）", gB(free), gB(budget))
}

// gB 把一个字节数写成不带尾巴的 GB 数：18.4 就是 18.4，18.0 就写成 18。
func gB(v int64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(v)/spaceUnit), ".0")
}

// budgetItem 把同一份空间快照排进自检清单，紧挨着「磁盘余量」：一行讲"这块盘还能
// 写多少"，一行讲"你自己划的预算还剩多少"，并排才看得出该清哪个。预算填 0 就不出现
// —— 没设预算的人不该看到一行"未设置"。
func budgetItem(s config.Settings) (Item, bool) {
	st := SpaceSnapshot(s, false)
	if st.State == "off" {
		return Item{}, false
	}
	status := "ready"
	if st.State == "low" || st.State == "over" {
		status = "warning"
	}
	detail := st.Label
	if st.State != "counting" {
		// 标签自己已经带数字，这里补的是"已用多少"，让这一行不用 hover 也能读全。
		detail = fmt.Sprintf("%s ｜ 已用 %.1f G", st.Label, st.UsedGB)
	}
	hint := ""
	if status == "warning" {
		hint = "先清素材，或在设置里把「空间预算」那行调大"
	}
	return item("budget", "空间余量", status, detail, "", false, hint), true
}

// DirBytes 累加目录下普通文件的大小（字节）；不可读或不存在时按 0 计。
func DirBytes(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if st, err := d.Info(); err == nil {
			total += st.Size()
		}
		return nil
	})
	return total
}

func round1(v float64) float64 {
	// math.Round 对称舍入。原来 int64(v*10+0.5) 在负数上会向零截：FreeGB 可以
	// 为负（超预算的展示口径），负值经这双手就少 0.1（11-29 审查 D5）。
	return math.Round(v*10) / 10
}

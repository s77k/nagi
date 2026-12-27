package config

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// MoveStats 是一次目录搬迁的结果。Files/Bytes 只统计**真的搬过去**的那些。
type MoveStats struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// DirUsage 数一个目录里有几个文件、共多少字节。给"要不要搬"的确认框用：
// 空目录不该弹框，几万个文件也该让他在点之前知道。
func DirUsage(dir string) (files int, bytes int64) {
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if st, e := d.Info(); e == nil {
			files++
			bytes += st.Size()
		}
		return nil
	})
	return files, bytes
}

// OutputPath 是 OutputDir 的**不创建**版本：只解析成绝对路径。
// 用在"旧目录叫什么"这种只读场合 —— 为了看一眼路径就把一个空目录建出来不对。
func OutputPath(s Settings) string {
	raw := strings.TrimSpace(s.OutputDir)
	if raw == "" {
		raw = "media"
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(Root, raw)
	}
	if abs, err := filepath.Abs(raw); err == nil {
		return abs
	}
	return filepath.Clean(raw)
}

// SamePath 判断两个路径是不是同一个目录（Windows 大小写无关，容错分隔符与尾部斜杠）。
//
// 光比字符串不够：同一个目录有好几种写法（`media` / `D:\Work\Nagi\media` /
// `D:\work\nagi\media\.` / 短名 `NAGI~1`），字符串不等而盘上是同一个地方。以前这种
// "看起来换了目录其实没换"会一路走到 MoveTree，把每个条目改名到它自己所在的位置、
// 数出一大堆"已搬 N 个文件"，再把 14 条出处记录全部重写一遍（11-03 18:22 实测：
// 素材一根手指都没动，但 mtime 全刷了）。解析不了（路径还不存在）就退回字符串比。
func SamePath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if strings.EqualFold(ca, cb) {
		return true
	}
	if strings.EqualFold(strings.ReplaceAll(ca, "/", `\`), strings.ReplaceAll(cb, "/", `\`)) {
		return true
	}
	ra, rb := realDir(ca), realDir(cb)
	return ra != "" && strings.EqualFold(ra, rb)
}

// realDir 把目录解析成"盘上真正的那一个"（拆穿短名、`.`、软链与 junction）。
// 解析不了就回空 —— 调用方拿它当"能不能判同"的附加证据，不是必要条件。
func realDir(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(r)
	}
	return ""
}

// ErrNestedMove 是"新目录落在旧目录里面"。这时候搬不成：`ReadDir(旧)` 会数到新
// 目录本身，于是要搬的东西被一层一层往里拖 —— 11-03 实测把这道闸拿掉，它在临时目录
// 里连建 6941 层 `新目录\新目录\…` 都不返回；跨盘那条"先复制再删源"的分支每层还要
// 再抄一份。所以碰盘之前就拒掉，一行都不动。
var ErrNestedMove = errors.New("新目录在旧目录里面，文件不能搬进它自己")

// DirInside 判 p 是否严格落在 ancestor 里面（不含等于）。分隔符边界卡住，
// `D:\素材2` 不算 `D:\素材` 的孩子。搬迁的三条路都用它：MoveTree 碰盘之前拒，
// dir-preview 拿它决定给哪句人话，设置接口拿它兜住不看预览的调用方。
func DirInside(ancestor, p string) bool {
	norm := func(s string) string {
		return strings.ToLower(strings.ReplaceAll(filepath.Clean(s), "/", `\`))
	}
	a, b := norm(ancestor), norm(p)
	if a == b {
		return false
	}
	return strings.HasPrefix(strings.TrimSuffix(b, `\`)+`\`, strings.TrimSuffix(a, `\`)+`\`)
}

// MoveTree 把 src 里的**内容**搬到 dst 下（dst 不存在就建），src 之后只留空壳
// 并被删掉。三条规矩：
//
//  1. 跨盘自动退化成"复制 + 校验大小 + 删源"。os.Rename 跨卷在 Windows 上直接
//     报 ERROR_NOT_SAME_DEVICE，用户选 E: 盘时必然撞上。
//  2. **绝不覆盖**：新目录里已有同名文件时，新来的那份改名成 " (2)"、" (3)"。
//     搬错方向最多是多一份，不会是少一份。
//  3. 保留 mtime。定位成品、认出同素材旧封面全靠 mtime，复制时丢了它就等于
//     把一批文件变新，下次清理会认错。
func MoveTree(src, dst string) (MoveStats, error) {
	var st MoveStats
	if SamePath(src, dst) {
		return st, nil
	}
	if DirInside(src, dst) {
		return st, ErrNestedMove
	}
	if _, err := os.Stat(src); err != nil {
		return st, nil // 没有旧目录 = 没有要搬的
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return st, err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return st, err
	}
	var errs []string
	for _, e := range entries {
		from := filepath.Join(src, e.Name())
		to := filepath.Join(dst, e.Name())
		if _, statErr := os.Lstat(to); statErr == nil {
			to = uniquePath(to)
		}
		stats, err := moveOne(from, to)
		st.Files += stats.Files
		st.Bytes += stats.Bytes
		if err != nil {
			errs = append(errs, e.Name()+"："+err.Error())
		}
	}
	if len(errs) > 0 {
		return st, errors.New(strings.Join(errs, "；"))
	}
	// 全搬完了才收拾旧目录；还有东西就留着，免得把没搬走的藏起来。
	_ = os.Remove(src)
	return st, nil
}

func moveOne(from, to string) (MoveStats, error) {
	var st MoveStats
	if err := os.Rename(from, to); err == nil {
		if s, e := dirTreeUsage(to); e == nil {
			st = s
		}
		return st, nil
	}
	// 跨卷：自己复制，成功后再删源。复制失败时源原样留着，**目的端半截树也清掉**：
	// 留着它，重试时 MoveTree 见同名已存在会 uniquePath 成 " (2)" 整树重抄，
	// 文件翻倍、占用翻倍（11-29 功能审计）。to 进 moveOne 前必不存在（uniquePath 保证）。
	st, err := copyTree(from, to)
	if err != nil {
		_ = os.RemoveAll(to)
		return st, err
	}
	if err := os.RemoveAll(from); err != nil {
		return st, err
	}
	return st, nil
}

// dirTreeUsage 是一个目录（或单个文件）的文件数与字节数。
func dirTreeUsage(p string) (MoveStats, error) {
	var st MoveStats
	info, err := os.Stat(p)
	if err != nil {
		return st, err
	}
	if !info.IsDir() {
		return MoveStats{Files: 1, Bytes: info.Size()}, nil
	}
	st.Files, st.Bytes = DirUsage(p)
	return st, nil
}

func copyTree(from, to string) (MoveStats, error) {
	var st MoveStats
	info, err := os.Stat(from)
	if err != nil {
		return st, err
	}
	if !info.IsDir() {
		if err := copyFile(from, to, info); err != nil {
			_ = os.Remove(to) // 半截文件同样不留给重试当"已存在"
			return st, err
		}
		return MoveStats{Files: 1, Bytes: info.Size()}, nil
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		return st, err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return st, err
	}
	for _, e := range entries {
		sub, err := copyTree(filepath.Join(from, e.Name()), filepath.Join(to, e.Name()))
		st.Files += sub.Files
		st.Bytes += sub.Bytes
		if err != nil {
			return st, err
		}
	}
	_ = os.Chtimes(to, info.ModTime(), info.ModTime())
	return st, nil
}

func copyFile(from, to string, info os.FileInfo) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, src)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(to)
		return err
	}
	// 大小对不上就当没复制成功 —— 半截文件比没有更坏（它会被当成成品）。
	if n != info.Size() {
		_ = os.Remove(to)
		return errors.New("复制出来的大小对不上（" + strconv.FormatInt(n, 10) + "/" + strconv.FormatInt(info.Size(), 10) + "）")
	}
	_ = os.Chtimes(to, info.ModTime(), info.ModTime())
	return nil
}

// uniquePath 给已存在的同名文件找一个不冲突的名字："a.mp4" → "a (2).mp4"。
func uniquePath(p string) string {
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(p, ext)
	for i := 2; i < 1000; i++ {
		cand := base + " (" + strconv.Itoa(i) + ")" + ext
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return base + " (" + strconv.Itoa(os.Getpid()) + ")" + ext
}

// RebaseProvenance 把出处记录里的 output 从 oldRoot 之下改到 newRoot 之下。
//
// 为什么要改：素材库是从 data/provenance 读的，目录一搬走而记录不改，下一次开机
// 对账就按"成品没了"把记录删掉 —— 文件明明跟着搬过去了，库里却永久隐身。
//
// 两种形状都要吃到（以前只改绝对路径时的真因）：项目内的记录存的是**相对项目根**
// 的路径（`StorePath` 故意这么存，整个文件夹改名换盘还认得），项目外的存绝对，
// 搬家之前的老记录也是绝对。所以先按 `ProductPath` 折成当前绝对路径再比前缀，
// 改完按 `StorePath` 落回去：新位置还在项目内就继续存相对，跑到盘外就存绝对。
//
// 返回改成的条数与**没改成的那几条的文件名**（读不动/写不动的）；调用方必须把
// 后者说出来，不能拿 `_` 丢掉 —— 漏一条就是下次开机少一条记录。
func RebaseProvenance(oldRoot, newRoot string) (changed int, failed []string, err error) {
	if SamePath(oldRoot, newRoot) {
		return 0, nil, nil
	}
	entries, err := os.ReadDir(ProvenanceDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil, nil
		}
		return 0, nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		p := filepath.Join(ProvenanceDir(), e.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			failed = append(failed, e.Name()+"："+err.Error())
			continue
		}
		var rec map[string]any
		if json.Unmarshal(raw, &rec) != nil {
			continue // 半截文件不是"要改的记录"，也别去覆盖它
		}
		out, _ := rec["output"].(string)
		if out == "" {
			continue
		}
		next, ok := RebasePath(oldRoot, newRoot, ProductPath(out))
		if !ok {
			continue
		}
		rec["output"] = StorePath(next)
		body, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			failed = append(failed, e.Name()+"："+err.Error())
			continue
		}
		if err := WriteFileAtomic(p, body, 0o644); err != nil {
			failed = append(failed, e.Name()+"："+err.Error())
			continue
		}
		changed++
	}
	if len(failed) > 0 {
		err = errors.New(strings.Join(failed, "；"))
	}
	return changed, failed, err
}

// RebasePath 把**绝对路径** p 从 oldRoot 下换到 newRoot 下；不在 oldRoot 下时
// ok=false。只认完整的路径前缀（分隔符边界），`D:\素材2` 不会被当成 `D:\素材`
// 的子路径。相对形式在这儿没有意义 —— 调用方先用 `ProductPath` 折成绝对的。
func RebasePath(oldRoot, newRoot, p string) (string, bool) {
	cp := filepath.Clean(p)
	if !filepath.IsAbs(cp) {
		return "", false
	}
	oldClean := filepath.Clean(oldRoot)
	sep := string(filepath.Separator)
	prefix := strings.TrimSuffix(oldClean, sep) + sep
	// 大小写与分隔符都归一之后再比；返回值按原样的后缀拼回新根。
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "/", sep)) }
	if norm(cp) == norm(oldClean) {
		return newRoot, true
	}
	if !strings.HasPrefix(norm(cp), norm(prefix)) {
		return "", false
	}
	tail := cp[len(prefix):]
	return filepath.Join(newRoot, tail), true
}

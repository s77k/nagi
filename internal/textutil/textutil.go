// Package textutil holds the string shaping that several packages need but
// that belongs to none of them.
//
// 为什么要单独开一个包：需要它的包分布在依赖图的不同层（errorsx 是叶子、
// engine 已经 import 半个项目），塞进其中任何一个都会逼别人反向依赖过来。
// 这里只用标准库，谁 import 都不会成环。
package textutil

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// FirstNonEmpty 返回第一个"算有内容"的候选，全空则返回 ""。
// 判空按 TrimSpace 之后算：元数据里出现 " " 这种纯空白（站点给的空 title 常见）
// 与没有是一样的，不该顶掉后面的兜底值。
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Clip 把 s 截到最多 n 个字头，多字节字符一律整字符取舍 —— 按字节切会把
// 日文假名（3 字节）劈成半个 UTF-8 序列，JSON 一编码就是一排替换符
// （缺陷#10，四个包各自踩过一遍）。
//
// ellipsis 是截断时补在末尾的东西：errorsx 认不出原文时要留一个「…」告诉
// 使用者这也是截断过的，其他地方只是限制长度，给空串即可。没超长时原文
// 原样返回，ellipsis 不参与。
func Clip(s string, n int, ellipsis string) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + ellipsis
}

// AnyString 把任意 JSON 解码出来的值转成字符串：yt-dlp 信息字典与任务 Meta
// 都会出现 string / float64 / int / json.Number 混用。整数型 float64 不带小数点
// （ID 与时长不该变成 "123.000000"），非整数按最短可回读表示。
func AnyString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == math.Trunc(x) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

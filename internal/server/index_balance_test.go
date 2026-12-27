package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestIndexHTMLTagBalance 钉 web/index.html 的标签配平。
//
// 为什么要有这一支：86f8a7a 合并设置卡时丢了一个 </div>，8669ede 的「div 配平」
// 又补错位置，留下「一丢一多」计数抵消、DOM 树却拦腰截断的形状 —— 设置页的
// .setfoot/.foot 与整张维护页掉到 body 下：首页底部永远粘着「改动会自动保存」，
// 维护页展开后落在视口外（「维护页打不开」）。计数平衡骗过了人工复查，只有
// 逐标签入栈出栈才抓得住。解析口径与浏览器一致：注释剔除、void 与自闭合不入栈、
// script/style 跳到各自闭合标签。
func TestIndexHTMLTagBalance(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "index.html"))
	if err != nil {
		t.Fatalf("读 web/index.html 失败：%v", err)
	}
	src := regexp.MustCompile(`<!--[\s\S]*?-->`).ReplaceAllString(string(raw), "")
	voids := map[string]bool{
		"meta": true, "link": true, "input": true, "img": true, "br": true,
		"hr": true, "source": true, "path": true, "circle": true, "rect": true,
	}
	tagRe := regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:"[^"]*"|'[^']*'|[^>"'])*?)(/?)>`)
	var stack []string
	for _, m := range tagRe.FindAllStringSubmatchIndex(src, -1) {
		isClose := src[m[2]:m[3]] == "/"
		tag := strings.ToLower(src[m[4]:m[5]])
		self := src[m[8]:m[9]] == "/"
		if voids[tag] || self {
			continue
		}
		if tag == "script" || tag == "style" {
			continue // 内部内容不是标签；闭合标签由下一轮匹配自然处理
		}
		if !isClose {
			stack = append(stack, tag)
			continue
		}
		if len(stack) == 0 || stack[len(stack)-1] != tag {
			open := "(空栈)"
			if len(stack) > 0 {
				open = stack[len(stack)-1]
			}
			line := strings.Count(src[:m[0]], "\n") + 1
			t.Fatalf("index.html 第 %d 行 </%s> 与栈顶 %s 不配平（丢/多 div 会把视图截断到 body 下）", line, tag, open)
		}
		stack = stack[:len(stack)-1]
	}
	if len(stack) != 0 {
		t.Fatalf("index.html 有未闭合标签：%s", strings.Join(stack, ", "))
	}
}

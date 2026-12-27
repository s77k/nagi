//go:build windows

package browsers

// 注册表才是"这台机器装了哪个浏览器、装在哪"的权威来源。
//
// 光靠猜安装路径会漏掉两类最常见的情况：① 装在非默认目录（D:\Software\Chrome\、
// 绿色版、便携版）；② 只注册了自己、没有固定目录的国产壳子。两者都会让图片通道
// 报"没找到浏览器"，而用户桌面上明明就有一个能用的 Chrome。
//
// 问两个键，HKLM/HKCU 加上 64/32 位两个视图都问：
//   SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\<exe>            安装器写的真路径
//   SOFTWARE\Clients\StartMenuInternet\<ProgID>\shell\open\command       没有 App Paths 的在这

import (
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	appPathsKey  = `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths`
	startMenuKey = `SOFTWARE\Clients\StartMenuInternet`
)

// regScan 返回"小写 exe 文件名 → 绝对路径"。读不到的键一律跳过：注册表本来就常缺键，
// 缺了就退回猜路径那条路，不该把整个功能卡住。
func regScan() map[string]string {
	out := map[string]string{}
	for _, root := range []syscall.Handle{syscall.HKEY_LOCAL_MACHINE, syscall.HKEY_CURRENT_USER} {
		for _, view := range []uint32{syscall.KEY_WOW64_64KEY, syscall.KEY_WOW64_32KEY} {
			collectFromKeys(root, appPathsKey, view, out, "")
			collectFromKeys(root, startMenuKey, view, out, `\shell\open\command`)
		}
	}
	return out
}

// collectFromKeys 枚举 parent\<name> 下的每个子键，读它的默认值（sub 非空时读
// parent\<name>\<child>\<sub> 的默认值）。
func collectFromKeys(root syscall.Handle, parent string, view uint32, out map[string]string, sub string) {
	ph, err := regOpen(root, parent, view)
	if err != nil {
		return
	}
	defer syscall.RegCloseKey(ph)
	for _, child := range regSubKeys(ph) {
		value, err := regDefaultValue(ph, child+sub)
		if err != nil {
			continue
		}
		putExe(out, value)
	}
}

// expandEnv 把 %VAR% 换成本机环境变量的值。只展一层（和 ExpandEnvironmentStrings
// 一样），认不出的变量原样留着 —— 那条随后会因 stat 不过而被扔掉，宁可不收也不
// 拿 "%SystemRoot%\…" 去当路径用。
func expandEnv(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := strings.IndexByte(s[i+1:], '%')
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		name := s[i+1 : i+1+j]
		if v := os.Getenv(name); v != "" {
			b.WriteString(v)
		} else {
			b.WriteString(s[i : i+2+j])
		}
		i += 2 + j
	}
	return b.String()
}

func regOpen(root syscall.Handle, path string, view uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(root, p, 0, uint32(syscall.KEY_READ)|view, &h); err != nil {
		return 0, err
	}
	return h, nil
}

func regSubKeys(h syscall.Handle) []string {
	out := []string{}
	for i := uint32(0); ; i++ {
		nameLen := uint32(255)
		name := make([]uint16, nameLen)
		if err := syscall.RegEnumKeyEx(h, i, &name[0], &nameLen, nil, nil, nil, nil); err != nil {
			return out // ERROR_NO_MORE_ITEMS 或别的错都到此为止
		}
		out = append(out, syscall.UTF16ToString(name[:nameLen]))
	}
}

// regDefaultValue 读 subKey 的默认值（"" 那个值）。
func regDefaultValue(h syscall.Handle, subKey string) (string, error) {
	p, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return "", err
	}
	var child syscall.Handle
	if err := syscall.RegOpenKeyEx(h, p, 0, uint32(syscall.KEY_READ), &child); err != nil {
		return "", err
	}
	defer syscall.RegCloseKey(child)

	var (
		typ uint32
		n   uint32 = 1024
	)
	buf := make([]uint16, n)
	// 名字为 nil 就是问默认值。
	err = syscall.RegQueryValueEx(child, nil, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &n)
	if err != nil {
		return "", err
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return "", syscall.Errno(2)
	}
	s := syscall.UTF16ToString(buf[:n/2])
	if typ == syscall.REG_EXPAND_SZ {
		// 展开放在"读"这一层而不是调用点：REG_EXPAND_SZ 形如
		// %SystemRoot%\system32\…\PowerShell.exe，不展就 stat 不过、被当成卸载残留扔掉
		// （本机 App Paths 的 33 个子键里有 6 条是这种）。放调用点等于给以后留一个
		// "忘了调"的口子，而它的症状和"没装"一模一样。
		s = expandEnv(s)
	}
	return s, nil
}

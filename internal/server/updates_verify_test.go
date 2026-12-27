package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nagi/internal/config"
)

// 升级链路以前只验"下载来的文件能不能跑出 --version"——那等于先执行再检查，一个
// 被换过的包早就在本机跑起来了。现在下载完先比 SHA-256，不匹配直接中止。
//
// 这里用本机 httptest 冒充 nodejs.org 的版本目录（清单与 zip 同目录，形状与真实
// 站点一致），把「一致 / 被改过 / 没有校验源」三种结果都走一遍，不碰真网络。
func TestVerifyDownloadChecksSHA256(t *testing.T) {
	payload := []byte("node zip bytes")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	mux := http.NewServeMux()
	mux.HandleFunc("/dist/v1/SHASUMS256.txt", func(w http.ResponseWriter, r *http.Request) {
		// 清单里故意放一条别的平台的条目：只认基名，别把别的包的张冠李戴过来。
		fmt.Fprintf(w, "%s  node-v1-win-x64.zip\n%s  node-v1-linux-x64.tar.gz\n", hexSum, strings.Repeat("0", 64))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	dir := t.TempDir()
	good := filepath.Join(dir, "node-v1-win-x64.zip")
	if err := os.WriteFile(good, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.zip")
	if err := os.WriteFile(bad, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 零值设置：不走代理探测，直连本机测试源。
	s := New(config.Settings{}, mapFS("const X = 1;"))
	asset := ts.URL + "/dist/v1/node-v1-win-x64.zip"

	if checked, err := s.verifyDownload("node", asset, good); err != nil || !checked {
		t.Fatalf("与清单一致的包该校验通过：checked=%v err=%v", checked, err)
	}
	if _, err := s.verifyDownload("node", asset, bad); err == nil {
		t.Fatal("被改过的包必须中止，不能装进 bin")
	}
	// 清单取不到属于「没法校验」，不是「校验不通过」——话术必须分开，否则用户会以为
	// 下到了坏包。v2 那个目录没有清单，源回 404。
	_, err := s.verifyDownload("node", ts.URL+"/dist/v2/node-v2-win-x64.zip", good)
	var unv *unverifiableError
	if !errors.As(err, &unv) {
		t.Fatalf("清单 404 该归「没法校验」，实际 %v", err)
	}
	// 没有校验源的组件：不算校验通过，但也不该报错——由调用方照实记成"未校验"。
	if checked, err := s.verifyDownload("ffmpeg", asset, good); err != nil || checked {
		t.Fatalf("没有校验源的组件该回 (false, nil)：checked=%v err=%v", checked, err)
	}
}

// 清单的两种常见写法（`<hex>  name` 与 `<hex> *name`）都要认；条目带目录前缀的
// 也要按基名匹配（有的清单把文件排在子目录里）。
func TestLookupSHAReadsBothListFormats(t *testing.T) {
	want := strings.Repeat("ab", 32)
	other := strings.Repeat("cd", 32)
	list := "deadbeef  other.zip\n" + // 畸形行（非 64 位十六进制）必须忽略
		want + " *node-v1-win-x64.zip\n" +
		other + "  dist/node-v2-win-x64.zip\n" +
		"NOT-A-HASH  bad.zip\n"
	if got := lookupSHA(list, "node-v1-win-x64.zip"); got != want {
		t.Errorf("二进制标记写法没认出来：%q", got)
	}
	if got := lookupSHA(list, "node-v2-win-x64.zip"); got != other {
		t.Errorf("带目录前缀的条目该按基名匹配：%q", got)
	}
	if got := lookupSHA(list, "没有这个.zip"); got != "" {
		t.Errorf("清单里没有的条目该回空串，实际 %q", got)
	}
	if got := lookupSHA("NOT-A-HASH  bad.zip\n", "bad.zip"); got != "" {
		t.Errorf("畸形校验行不能当成哈希：%q", got)
	}
}

// 升级要换的是实际在用的 yt-dlp，不能写死 bin/yt-dlp/yt-dlp.exe。
func TestLiveTargetsFollowYtdlpCmd(t *testing.T) {
	custom := filepath.Join(config.Root, "bin", "yt-dlp", "custom.exe")
	got := liveTargets("yt-dlp", config.Settings{YtdlpCmd: []string{custom, "--flag"}})
	if len(got) != 1 || got[0] != custom {
		t.Fatalf("自定义 ytdlp_cmd 时该换在用路径，实际 %v", got)
	}
}

// ytdlp_cmd 是「命令前缀」：版本探测要把整组前缀后接 --version（与 envcheck
// 同口径），而自动升级只替换直接指向 yt-dlp 可执行文件的那种；首段是解释器
// （python -m yt_dlp）时不能把解释器换成 yt-dlp.exe。
func TestYtdlpProbeAndUpgradeTargetHandleCommandPrefix(t *testing.T) {
	py := config.Settings{YtdlpCmd: []string{`C:\tools\python.exe`, "-m", "yt_dlp"}}
	exe, args := ytdlpProbe(py)
	if exe != `C:\tools\python.exe` || strings.Join(args, " ") != "-m yt_dlp --version" {
		t.Fatalf("版本探测命令不对：exe=%q args=%v", exe, args)
	}
	if _, ok := ytdlpUpgradeTarget(py); ok {
		t.Fatal("解释器命令前缀不该被当成可替换的 yt-dlp")
	}
	for _, interp := range []string{`C:\Python\python.exe`, `/usr/bin/node`, `pwsh.exe`, `cmd.exe`} {
		if _, ok := ytdlpUpgradeTarget(config.Settings{YtdlpCmd: []string{interp}}); ok {
			t.Errorf("解释器 %s 不该允许自动替换", interp)
		}
	}
	custom := filepath.Join(config.Root, "bin", "yt-dlp", "custom.exe")
	if got, ok := ytdlpUpgradeTarget(config.Settings{YtdlpCmd: []string{custom, "--no-color"}}); !ok || got != custom {
		t.Fatalf("自定义 exe + 参数前缀仍应可替换首段：got=%q ok=%v", got, ok)
	}
	if exe, args := ytdlpProbe(config.Settings{}); exe == "" || len(args) == 0 || args[len(args)-1] != "--version" {
		t.Fatalf("默认解析的探测命令不对：exe=%q args=%v", exe, args)
	}
}

// 每个组件的清单地址：清单必须与下载件**同目录、同版本**。yt-dlp 以前两边都漂在
// latest/download 上，下完 exe 再拉清单之间若发了新版，清单里那行就是新版的哈希，
// 会被误判成篡改并中止升级 —— 所以检查时拿到 tag 之后两个地址都要钉住。
func TestChecksumURLPerComponent(t *testing.T) {
	if got := checksumURL("yt-dlp", "https://github.com/yt-dlp/yt-dlp/releases/download/2026.12.12/yt-dlp.exe"); got !=
		"https://github.com/yt-dlp/yt-dlp/releases/download/2026.12.12/SHA2-256SUMS" {
		t.Errorf("yt-dlp 的清单该与 exe 同目录同版本，实际 %q", got)
	}
	if got := checksumURL("node", "https://nodejs.org/dist/v24.14.0/node-v24.14.0-win-x64.zip"); got !=
		"https://nodejs.org/dist/v24.14.0/SHASUMS256.txt" {
		t.Errorf("node 的清单该与 zip 同目录，实际 %q", got)
	}
	for _, name := range []string{"ffmpeg", "pot"} {
		if got := checksumURL(name, "https://example.org/x.zip"); got != "" {
			t.Errorf("%s 没有稳定清单，该回空串，实际 %q", name, got)
		}
	}
}

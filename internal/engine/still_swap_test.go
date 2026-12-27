package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// 替换成品是"先备份、再就位、失败回滚"。11-17 之前是 Remove(product) 再
// Rename，Rename 一失败就把唯一成品删没了。这组测试直接钉住三条路径，确保
// 无论就位成功还是失败，盘上始终保有一份可用成品。

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s 失败：%v", path, err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestReplaceSuccessLeavesNoBackup(t *testing.T) {
	dir := t.TempDir()
	product := filepath.Join(dir, "product.mp4")
	out := filepath.Join(dir, "product.still.mp4")
	putFile(t, product, "AUDIO-ONLY")
	putFile(t, out, "WITH-STILL")

	kept, ok := replaceProductWithBackup(product, out)
	if !ok || kept {
		t.Fatalf("就位应成功、不留备份，得到 kept=%v ok=%v", kept, ok)
	}
	if got := readFile(t, product); got != "WITH-STILL" {
		t.Errorf("product 应是静帧版，实际 %q", got)
	}
	if exists(out) || exists(product+".still.bak") {
		t.Error("成功路径不该留下 out 或 .still.bak 中间文件")
	}
}

func TestReplaceFailureRollsBackOriginal(t *testing.T) {
	dir := t.TempDir()
	product := filepath.Join(dir, "product.mp4")
	putFile(t, product, "AUDIO-ONLY")
	// out 故意不存在 ⇒ Rename(out, product) 必失败，但备份已经就位。
	// 这时必须把原成品从备份改回 product，不能有任何数据丢失。

	kept, ok := replaceProductWithBackup(product, filepath.Join(dir, "missing.mp4"))
	if ok || kept {
		t.Fatalf("就位应失败并成功回滚，得到 kept=%v ok=%v", kept, ok)
	}
	if got := readFile(t, product); got != "AUDIO-ONLY" {
		t.Errorf("回滚后 product 应还是原纯音频成品，实际 %q", got)
	}
	if exists(product + ".still.bak") {
		t.Error("回滚成功后不该留下 .still.bak")
	}
}

func TestReplaceBackupFailureKeepsOriginal(t *testing.T) {
	dir := t.TempDir()
	// product 不存在 ⇒ 第一步 Rename(product, backup) 就失败。
	// 此时 out 必须被清掉，且绝不能凭空造出一个坏的 product。
	out := filepath.Join(dir, "product.still.mp4")
	putFile(t, out, "WITH-STILL")
	product := filepath.Join(dir, "product.mp4")

	kept, ok := replaceProductWithBackup(product, out)
	if ok || kept {
		t.Fatalf("备份就应失败，得到 kept=%v ok=%v", kept, ok)
	}
	if exists(product) {
		t.Error("备份失败时不该产生 product")
	}
	if exists(out) {
		t.Error("备份失败时中间产物 out 应被清掉")
	}
}

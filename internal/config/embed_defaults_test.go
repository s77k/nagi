package config

import "testing"

// 只内嵌封面/元数据/章节；字幕和机器字幕默认不生成边车文件。
func TestDefaultSidecarPolicy(t *testing.T) {
	d := Defaults()
	if d.WriteSubs || d.AutoSubs || d.EmbedSubs {
		t.Fatalf("字幕默认应关闭：write=%v auto=%v embed=%v", d.WriteSubs, d.AutoSubs, d.EmbedSubs)
	}
	if !d.EmbedThumb || !d.EmbedMeta || !d.EmbedChapters {
		t.Fatalf("封面/元数据/章节默认应内嵌：thumb=%v meta=%v chapters=%v",
			d.EmbedThumb, d.EmbedMeta, d.EmbedChapters)
	}
}

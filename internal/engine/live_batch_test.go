package engine

import (
	"testing"

	"nagi/internal/config"
	"nagi/internal/model"
)

// #55：批量入队口（/api/tasks/batch）以前完全绕过直播防撞 —— 它没有解析环节，
// preview 是 nil，于是同一场直播能从批量口开第二个录制器，两个下载器抢同一个
// .part。修的是两处：批量进来的任务要能被认出是直播，以及批量口要真的做防撞。

func TestBatchTaskIsRecognisedAsLive(t *testing.T) {
	// 没有解析结果可依时，只能退回按 URL 形态判断。这一条不成立的话，
	// 后面所有防撞都形同虚设（Meta.Live 永远是 false）。
	for _, u := range []string{
		"https://www.youtube.com/@someone/live",
		"https://live.bilibili.com/12345",
		"https://www.twitch.tv/someone",
	} {
		if m := metaFromPreview(nil, u); !m.Live {
			t.Errorf("批量入队的直播没被认出来：%s", u)
		}
	}
	for _, u := range []string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		"https://www.bilibili.com/video/BV1xx411c7mD",
	} {
		if m := metaFromPreview(nil, u); m.Live {
			t.Errorf("点播被误判成直播：%s", u)
		}
	}
}

func TestLiveCollisionURLCatchesBatchDoublePaste(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })

	const room = "https://www.youtube.com/@someone/live"
	// 直接放一条"批量口进来的"在录任务：没有 preview，所以 ExternalID 是空的，
	// 只能靠 URL 认。不用 e.Add 是因为它会真的把任务交给 worker 跑，
	// 状态随时可能被改成 error，断言就飘了。
	e.mu.Lock()
	e.tasks["a"] = &Task{ID: "a", Status: "running", URL: room,
		Meta: model.Meta{Live: true}}
	e.mu.Unlock()

	// 同一间房间，只是多了查询串和尾部斜杠 —— 应当被认成同一场。
	for _, again := range []string{
		room,
		room + "/",
		room + "?t=30",
		"https://youtube.com/@someone/live",
	} {
		if _, ok := e.LiveCollisionURL(again); !ok {
			t.Errorf("同一场直播重复入队没被拦住：%s", again)
		}
	}

	// 别把点播和别的房间一起拦掉。
	if _, ok := e.LiveCollisionURL("https://www.youtube.com/watch?v=dQw4w9WgXcQ"); ok {
		t.Error("点播不该被直播规则拦")
	}
	if _, ok := e.LiveCollisionURL("https://www.youtube.com/@otherone/live"); ok {
		t.Error("另一间直播间不该被拦")
	}

	// 录完之后允许再录一条（重录是合理需求，撞名由 freePath 处理）。
	e.mu.Lock()
	for _, t := range e.tasks {
		t.Status = "finished"
	}
	e.mu.Unlock()
	if _, ok := e.LiveCollisionURL(room); ok {
		t.Error("上一段已结束后应当允许再录")
	}
}

// 有解析结果时仍按提取器 id 精确比对，不被 URL 那条退路带偏。
func TestLiveCollisionStillPrefersExtractorID(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })
	e.tasks["a"] = &Task{ID: "a", Status: "running",
		Meta: model.Meta{Live: true, ExternalID: "-abc"}, URL: "https://live.bilibili.com/1"}

	if _, ok := e.LiveCollision(map[string]any{"is_live": true, "id": "-abc"}); !ok {
		t.Error("同 id 应命中")
	}
	if _, ok := e.LiveCollision(map[string]any{"is_live": true, "id": "-xyz"}); ok {
		t.Error("不同 id 不该命中，即便 URL 恰好相同也不该")
	}
}

// 点播版的防撞（#55 的 VOD 半边）：同一条视频已经排队/在下载时，重复入队只会
// 开出抢同一个文件的第二路。判据与直播那套完全不同 —— query 就是视频身份本身，
// 绝不许剥；尾部斜杠与大小写仍然要算同一条。finished 不拦：重下是合理需求。
func TestVodConflictCatchesDoublePaste(t *testing.T) {
	tempRoot(t)
	e := New(func() config.Settings { return config.Defaults() })

	const vod = "https://www.youtube.com/watch?v=abc12345678"
	e.mu.Lock()
	e.tasks["v"] = &Task{ID: "v", Status: "running", URL: vod}
	e.mu.Unlock()

	// 同一条视频的三种写法（原样 / 尾斜杠 / 大小写）都得拦。
	for _, again := range []string{
		vod,
		vod + "/",
		"https://www.youtube.com/watch?v=ABC12345678",
	} {
		if _, ok := e.VodConflict(again); !ok {
			t.Errorf("同一条点播重复入队没被拦住：%s", again)
		}
	}

	// 别把「不同视频」拦掉：query 不同就是不同的东西，这是与直播规则的分水岭。
	if _, ok := e.VodConflict("https://www.youtube.com/watch?v=other9999999"); ok {
		t.Error("不同 v= 的视频不该被拦（query 是视频身份，不许剥）")
	}

	// 下载完成后允许重下一条（撞名由 freePath 处理）。
	e.mu.Lock()
	for _, t := range e.tasks {
		t.Status = "finished"
	}
	e.mu.Unlock()
	if _, ok := e.VodConflict(vod); ok {
		t.Error("已完成的任务不该拦重下")
	}
}

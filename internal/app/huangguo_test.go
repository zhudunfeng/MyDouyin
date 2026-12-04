package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/hub"
	"github.com/egoist/mygo/ui"
)

// huangguoTestService 提供离线短剧数据和可观察的线路设置。
type huangguoTestService struct {
	playerStubHGService                  // 已有的离线播放服务。
	current             string           // 用户当前选择的线路。
	routes              []huangguo.Route // 可切换的候选地址。
}

// CurrentURL 返回测试服务的当前线路。
func (s *huangguoTestService) CurrentURL() string { return s.current }

// Routes 返回测试服务的线路副本。
func (s *huangguoTestService) Routes() []huangguo.Route {
	return append([]huangguo.Route(nil), s.routes...)
}

// SetRoutes 更新测试服务的配置。
func (s *huangguoTestService) SetRoutes(routes []huangguo.Route, current string) error {
	s.routes, s.current = routes, current
	return nil
}

// SetRoute 手动切换测试线路。
func (s *huangguoTestService) SetRoute(current string) error { s.current = current; return nil }

// RefreshRoutes 模拟离线刷新完成。
func (s *huangguoTestService) RefreshRoutes(context.Context) ([]huangguo.Route, error) {
	return s.Routes(), nil
}

// TestHuangguoBrandAndStateIsolation 验证品牌入口、快捷键以及两种短剧状态隔离。
func TestHuangguoBrandAndStateIsolation(t *testing.T) {
	svc := &huangguoTestService{current: "https://one.example", routes: []huangguo.Route{{Name: "一号", URL: "https://one.example", Kind: "content"}}}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, newHGService: func(hg.Config) (hg.Service, error) { return &fakeHGService{}, nil }, newHuangguoService: func(huangguo.Config) (hg.Service, error) { return svc, nil }})
	tt := newTester(a)
	tt.Frame()
	a.brandMenuOpen = true
	tt.Frame()
	if err := tt.Click("切换到 MyHuangguo"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.mode != modeHuangguo || a.windowTitle() != "MyHuangguo" || a.currentHubSource() != hub.Huangguo {
		t.Fatalf("黄果入口未就绪: %v", a.mode)
	}
	yellow := a.hg
	yellow.root = hgRootTrack
	if _, err := yellow.hist.ToggleFavorite(hg.Series{ID: "42", Title: "黄果剧集"}); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Cmd, ui.Key2)
	tt.Frame()
	if a.hg == yellow || a.hg.hist.IsFavorited("42") {
		t.Fatal("黄果数据污染红果状态")
	}
	red := a.hg
	tt.Key(ui.Cmd, ui.Key8)
	tt.Frame()
	if a.hg != yellow || a.hg == red || a.hg.root != hgRootTrack || !a.hg.hist.IsFavorited("42") {
		t.Fatal("切回黄果未恢复独立状态")
	}
}

// TestHuangguoSettingsRoundTrip 验证线路与选中地址持久化。
func TestHuangguoSettingsRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	a.loadSettings(file)
	a.mode = modeHuangguo
	a.huangguoURL = "https://two.example"
	a.huangguoRoutes = []huangguo.Route{{Name: "备用", URL: "https://two.example", Kind: "content"}}
	flushTestSettings(t, a)
	b := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	b.loadSettings(file)
	if b.mode != modeHuangguo || b.huangguoURL != a.huangguoURL || len(b.huangguoRoutes) != 1 || b.huangguoRoutes[0].Name != "备用" {
		t.Fatalf("线路配置未完整往返: %v", b.current())
	}
}

// TestHuangguoRouteSwitchRetainsEpisodePosition 验证手动切线重新解析同集并保留进度。
func TestHuangguoRouteSwitchRetainsEpisodePosition(t *testing.T) {
	svc := &huangguoTestService{current: "https://one.example", routes: []huangguo.Route{{Name: "一号", URL: "https://one.example", Kind: "content"}, {Name: "二号", URL: "https://two.example", Kind: "content"}}}
	svc.resolveFn = func(_ context.Context, id string) (hg.Playback, error) {
		return hg.Playback{EpisodeID: id, Duration: 120 * time.Second, Streams: []hg.Stream{{Definition: "main", Codec: "h264", URL: "https://cdn.example/episode.m3u8", HLS: true}}}, nil
	}
	a, tt, opened, mu := newHGPlayerTestEnv(t, &svc.playerStubHGService, 120*time.Second)
	a.newHuangguoService = func(huangguo.Config) (hg.Service, error) { return svc, nil }
	a.switchMode(modeHuangguo)
	a.hgOpenPlayer(hg.Series{ID: "42", Title: "离线黄果", EpisodeCount: 2}, []hg.Episode{{ID: "42:1", Index: 1}, {ID: "42:2", Index: 2}}, 1)
	waitUntil(t, a, tt, "黄果起播", func() bool { return a.hg.player.pl.vp != nil && !a.hg.player.loading })
	hp := a.hg.player
	hp.pl.vp.(*fakeHGVideoPlayer).setPos(42 * time.Second)
	hp.paused = true
	hp.pauseMedia()
	if err := a.huangguoSwitchRoute("https://two.example"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, a, tt, "切线续播", func() bool { return hp.pl.vp != nil && !hp.loading })
	mu.Lock()
	n := len(*opened)
	mu.Unlock()
	if n < 2 || hp.epIdx != 1 || svc.current != "https://two.example" || hp.resume != 42*time.Second && hp.at() != 42*time.Second {
		t.Fatalf("切线未保留位置: opens=%d ep=%d resume=%v at=%v", n, hp.epIdx, hp.resume, hp.at())
	}
	if !hp.paused || hp.pl.vp.Playing() {
		t.Fatal("切换线路后丢失暂停状态")
	}
}

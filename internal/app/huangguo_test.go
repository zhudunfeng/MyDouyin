package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// huangguoDownloadTestService 为下载任务提供受控本地文件写入。
type huangguoDownloadTestService struct {
	*huangguoTestService
	called []string // 已请求下载的分集 ID。
}

// DownloadEpisode 模拟客户端写入完整文件并报告一个分片。
func (s *huangguoDownloadTestService) DownloadEpisode(_ context.Context, episodeID, dst string, progress func(done, total int64)) error {
	s.called = append(s.called, episodeID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst+".part", []byte("temporary"), 0o644); err != nil {
		return err
	}
	defer os.Remove(dst + ".part")
	if err := os.WriteFile(dst, []byte("cached:"+episodeID), 0o644); err != nil {
		return err
	}
	if progress != nil {
		progress(1, 1)
	}
	return nil
}

// CurrentURL 返回测试服务的当前线路。
func (s *huangguoTestService) CurrentURL() string { return s.current }

// Routes 返回测试服务的线路副本。
func (s *huangguoTestService) Routes() []huangguo.Route {
	return append([]huangguo.Route(nil), s.routes...)
}

// SetRoutes 更新测试服务的配置。
func (s *huangguoTestService) SetRoutes(routes []huangguo.Route, current string) error {
	// 使用真实客户端的纯配置校验，测试不执行网络请求。
	c, err := huangguo.New(huangguo.Config{Routes: routes, BaseURL: current})
	if err != nil {
		return err
	}
	s.routes, s.current = c.Routes(), c.CurrentURL()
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
	a.huangguoSaveDir = filepath.Join(t.TempDir(), "huangguo-videos")
	flushTestSettings(t, a)
	b := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	b.loadSettings(file)
	if b.mode != modeHuangguo || b.huangguoURL != a.huangguoURL || b.huangguoSaveDir != a.huangguoSaveDir || len(b.huangguoRoutes) != 1 || b.huangguoRoutes[0].Name != "备用" {
		t.Fatalf("线路配置未完整往返: %v", b.current())
	}
}

// TestHuangguoSeriesDownloadAndCachePlayback 验证整剧缓存去重、临时文件清理和本地播放优先。
func TestHuangguoSeriesDownloadAndCachePlayback(t *testing.T) {
	root := t.TempDir()
	base := &huangguoTestService{current: "https://one.example", routes: []huangguo.Route{{Name: "主线", URL: "https://one.example", Kind: "content"}}}
	svc := &huangguoDownloadTestService{huangguoTestService: base}
	h := newHGApp(hg.Config{})
	h.source, h.svc = hub.Huangguo, svc
	a := &app{mode: modeHuangguo, hg: h, huangguoSaveDir: root, posted: make(chan func(), 32)}
	series := hg.Series{ID: "42", Title: "缓存短剧"}
	eps := []hg.Episode{{ID: "42:1", Index: 1, Title: "开场"}, {ID: "42:2", Index: 2, Title: "转折"}}
	a.huangguoStartSeriesDownload(series, eps, root, "缓存")
	for len(a.huangguoDownloads) > 0 {
		(<-a.posted)()
	}
	if len(svc.called) != 2 {
		t.Fatalf("下载调用=%v", svc.called)
	}
	for i, ep := range eps {
		path := huangguoEpisodePath(root, series, ep, i+1)
		if b, err := os.ReadFile(path); err != nil || string(b) != "cached:"+ep.ID {
			t.Fatalf("缓存文件=%s 内容=%q 错误=%v", path, b, err)
		}
		if _, err := os.Stat(path + ".part"); !os.IsNotExist(err) {
			t.Fatalf("临时文件仍存在：%s", path+".part")
		}
	}
	if _, ok := a.huangguoCachedPlayback(h, series, eps[0]); !ok {
		t.Fatal("完整缓存没有优先作为本地播放源")
	}
}

// TestHuangguoRouteEditing 验证设置页提供已保存线路的编辑入口。
func TestHuangguoRouteEditing(t *testing.T) {
	svc := &huangguoTestService{current: "https://one.example", routes: []huangguo.Route{{Name: "主线路", URL: "https://one.example", Kind: "content"}}}
	a := withRoots(&app{mode: modeHuangguo, pages: []*page{stub("推荐", 1)}, newHuangguoService: func(huangguo.Config) (hg.Service, error) { return svc, nil }})
	a.ensureHG()
	a.openSettings(settingsHuangguo)
	tt := newTester(a)
	tt.Frame()
	if err := tt.Click("编辑线路 主线路"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("编辑线路") {
		t.Fatal("没有显示线路编辑表单")
	}
	a.huangguoEditor.route.URL = "http://localhost"
	if err := tt.Click("保存线路"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if svc.current != "https://one.example" || a.huangguoURL != svc.current || a.huangguoEditor == nil {
		t.Fatal("非法编辑污染了当前配置或丢弃了编辑草稿")
	}
	a.huangguoEditor.route.Name, a.huangguoEditor.route.URL = "新主线", "https://two.example/"
	a.huangguoRefreshing = true
	if err := tt.Click("保存线路"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.huangguoEditor != nil || a.huangguoRefreshing || svc.current != "https://two.example" || a.huangguoURL != svc.current || a.huangguoRoutes[0].Name != "新主线" {
		t.Fatal("保存后没有应用规范化线路或清除过时的刷新状态")
	}
}

// TestHuangguoRuntimeUsesProjectRoot 验证包目录中的测试也将临时文件写到项目根 runtime。
func TestHuangguoRuntimeUsesProjectRoot(t *testing.T) {
	dir := filepath.ToSlash(huangguoRuntimeDir())
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.ToSlash(filepath.Join(root, "runtime", "huangguo")) || strings.Contains(dir, "/internal/app/runtime/") {
		t.Fatalf("黄果运行目录不在项目 runtime: %s", dir)
	}
}

// TestHuangguoInvalidSavedRouteCanBeRepaired 验证损坏的持久线路仍能从设置页修复。
func TestHuangguoInvalidSavedRouteCanBeRepaired(t *testing.T) {
	a := &app{mode: modeHuangguo, huangguoURL: "http://invalid.example", huangguoRoutes: []huangguo.Route{{Name: "待修复", URL: "http://invalid.example", Kind: "content"}}}
	h := a.ensureHuangguo()
	if h.svc != nil || h.err == "" {
		t.Fatal("非法持久配置没有被拒绝")
	}
	if err := a.huangguoSaveRoute("http://invalid.example", huangguo.Route{Name: "已修复", URL: "https://fixed.example", Kind: "content"}); err != nil {
		t.Fatal(err)
	}
	if h.svc == nil || h.err != "" || a.huangguoURL != "https://fixed.example" {
		t.Fatal("有效线路无法恢复已初始化失败的客户端")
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

// TestDramaEpisodesCompleteInOwnedBackgroundState 验证切平台后分集响应不会丢失或启动另一来源的播放。
func TestDramaEpisodesCompleteInOwnedBackgroundState(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	svc := &stubHGService{episodesFn: func(context.Context, string) ([]hg.Episode, error) {
		close(started)
		<-finish
		return []hg.Episode{{ID: "one", Index: 1}}, nil
	}}
	red, yellow := newHGApp(hg.Config{}), newHGApp(hg.Config{})
	red.svc = svc
	yellow.source = hub.Huangguo
	hp := &hgPlayer{series: hg.Series{ID: "42"}}
	red.player = hp
	a := &app{mode: modeHongguo, hg: red, posted: make(chan func(), 8), dramaModes: map[appMode]*hgApp{modeHongguo: red, modeHuangguo: yellow}}
	a.hgFetchPlayerEpisodes(hp)
	<-started
	a.mode, a.hg = modeHuangguo, yellow
	close(finish)
	drainPost(t, a)
	if hp.listLoading || len(hp.episodes) != 1 || yellow.player != nil {
		t.Fatalf("后台分集响应未更新所属状态: loading=%v eps=%v", hp.listLoading, hp.episodes)
	}
}

// TestDramaFilterResponseCannotResetAnotherSource 验证旧平台筛选面板响应不会清空当前平台结果。
func TestDramaFilterResponseCannotResetAnotherSource(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	red, yellow := newHGApp(hg.Config{}), newHGApp(hg.Config{})
	red.svc = &stubHGService{filterPanelFn: func(context.Context, string) ([]hg.FilterRow, error) { close(started); <-finish; return nil, nil }}
	yellow.source = hub.Huangguo
	yellow.svc = &fakeHGService{}
	yellow.filterResult.items = []hg.Series{{ID: "keep"}}
	yellow.filterResult.loaded = true
	a := &app{mode: modeHongguo, hg: red, posted: make(chan func(), 8), dramaModes: map[appMode]*hgApp{modeHongguo: red, modeHuangguo: yellow}}
	a.hgLoadFilterPanel("")
	<-started
	a.mode, a.hg = modeHuangguo, yellow
	close(finish)
	drainPost(t, a)
	if len(yellow.filterResult.items) != 1 || yellow.filterResult.items[0].ID != "keep" {
		t.Fatal("旧平台回调清空了当前黄果筛选结果")
	}
}

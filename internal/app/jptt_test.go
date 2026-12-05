package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"douyin/internal/hub"
	"douyin/internal/jptt"
	"douyin/internal/tvbox"
	"github.com/egoist/mygo/ui"
)

// TestJPTTModeIdentity 验证用户可以通过独立模式标识进入 JPTTVideo。
func TestJPTTModeIdentity(t *testing.T) {
	m := parseAppMode("jpttvideo")
	a := &app{mode: m}
	if m.String() != "jpttvideo" || a.windowTitle() != "JPTTVideo" {
		t.Fatalf("JPTTVideo 独立模式未接入: mode=%s title=%s", m, a.windowTitle())
	}
	found := false
	for _, src := range hub.Sources() {
		found = found || src == hub.Source("jpttvideo")
	}
	if !found {
		t.Fatal("Hub 缺少独立 JPTTVideo 来源")
	}
}

// jpttOfflineTransport 为列表、详情和图片提供本地样例，拒绝真实联网。
type jpttOfflineTransport struct{}

// RoundTrip 返回真实解析器消费的 HTML fixture。
func (jpttOfflineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/cover.png" {
		pic := image.NewNRGBA(image.Rect(0, 0, 120, 180))
		for y := 0; y < 180; y++ {
			for x := 0; x < 120; x++ {
				pic.SetNRGBA(x, y, color.NRGBA{R: uint8(30 + x), G: uint8(60 + y/2), B: 160, A: 255})
			}
		}
		var b bytes.Buffer
		_ = png.Encode(&b, pic)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(b.Bytes())), Request: req}, nil
	}
	body := `<div class="oneVideo"><a href="/cn/video/TEST-001"><img class="card-img-top" alt="离线示例影片" src="/cover.png"></a><span class="p_duration">12:34</span></div>`
	if strings.Contains(req.URL.Path, "/video/") {
		body = `<title>离线示例影片</title><meta name="description" content="离线简介"><video poster="/cover.png"><source data-src="https://media.example/movie.m3u8"></video>`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// newJPTTTestApp 创建全部 HTTP 请求由 fixture 响应的原生 UI 测试环境。
func newJPTTTestApp(t *testing.T) (*app, *ui.Tester, *tvOpened) {
	t.Helper()
	a, tt, opened := newTVTestApp(t, newFakeTVService())
	a.jpttRoutes = []jptt.Route{{Name: "测试主线", URL: "https://first.example"}, {Name: "测试备用", URL: "https://second.example/cn"}}
	a.jpttURL = a.jpttRoutes[0].URL
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: jpttOfflineTransport{}}
		return jptt.New(cfg)
	}
	return a, tt, opened
}

// TestJPTTIndependentModeOfflineUI 验证品牌入口、本站浏览与独立本地记录。
func TestJPTTIndependentModeOfflineUI(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	a.switchMode(modeTVBox)
	mytv := a.tv
	a.brandMenuOpen = true
	tt.Frame()
	if err := tt.Click("切换到 JPTTVideo"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "JPTT列表", func() bool { return a.tv.homeLoaded })
	j := a.tv
	if j == mytv || j.hubSource() != hub.JPTTVideo || j.root != tvRootVod {
		t.Fatal("JPTT未隔离")
	}
	for _, label := range []string{"网盘", "直播", "片源"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, label); ok {
			t.Fatalf("JPTT暴露无协议入口 %s: %v", label, tt.Texts())
		}
	}
	if err := tt.Click("离线示例影片"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "JPTT播放", func() bool { return j.player != nil && j.player.pl.vp != nil })
	a.tvToggleFavorite(j.player)
	j.player.resume = 23 * time.Second
	j.player.pl = players{}
	a.tvCheckpoint(true)
	if len(j.store.Favorites()) != 1 || len(mytv.store.Favorites()) != 0 {
		t.Fatal("收藏串源")
	}
	if len(j.store.History()) != 1 || len(mytv.store.History()) != 0 {
		t.Fatal("历史串源")
	}
	a.switchMode(modeTVBox)
	if a.tv != mytv {
		t.Fatal("未恢复MyTV")
	}
	a.switchMode(modeJPTTVideo)
	if a.tv != j {
		t.Fatal("未恢复JPTT")
	}
	if a.currentHubSource() != hub.JPTTVideo {
		t.Fatal("Hub来源错误")
	}
	if len(tvbox.NewStore(filepath.Join(filepath.Dir(a.settingsFile), "jpttvideo")).Favorites()) != 1 {
		t.Fatal("收藏未持久化")
	}
}

// TestJPTTRouteMutationPersistsAndRepairs 验证整组校验、增改删及坏配置可修复。
func TestJPTTRouteMutationPersistsAndRepairs(t *testing.T) {
	a, _, _ := newJPTTTestApp(t)
	a.switchMode(modeJPTTVideo)
	before := a.jpttURL
	if err := a.jpttApplyRoutes([]jptt.Route{{Name: "坏地址", URL: "http://localhost"}}, "http://localhost"); err == nil {
		t.Fatal("接受非法线路")
	}
	if a.jpttURL != before || len(a.jpttRoutes) != 2 {
		t.Fatal("非法更新破坏旧配置")
	}
	if err := a.jpttSaveRoute("", jptt.Route{Name: "第三条", URL: "https://third.example/cn"}); err != nil {
		t.Fatal(err)
	}
	if err := a.jpttSwitchRoute("https://third.example/cn"); err != nil {
		t.Fatal(err)
	}
	if err := a.jpttSaveRoute(a.jpttURL, jptt.Route{Name: "编辑线路", URL: "https://edited.example/cn"}); err != nil {
		t.Fatal(err)
	}
	if a.jpttURL != "https://edited.example/cn" {
		t.Fatal("当前线路编辑未同步")
	}
	if err := a.jpttDeleteRoute(a.jpttURL); err != nil {
		t.Fatal(err)
	}
	if a.jpttURL != before || len(a.jpttRoutes) != 2 {
		t.Fatal("删除当前线路未选择剩余线路")
	}
	s := a.current()
	b := &app{}
	data, _ := json.Marshal(s)
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	b.loadSettings(file)
	if b.jpttURL != a.jpttURL || len(b.jpttRoutes) != 2 {
		t.Fatal("配置未往返")
	}
	a.jpttURL, a.jpttRoutes = "http://localhost", []jptt.Route{{Name: "旧坏配置", URL: "http://localhost"}}
	a.tvModes[modeJPTTVideo] = nil
	a.tv = nil
	if a.ensureTV().svc != nil {
		t.Fatal("坏配置初始化应失败")
	}
	defaults := jptt.DefaultRoutes()
	if err := a.jpttApplyRoutes(defaults, defaults[0].URL); err != nil {
		t.Fatal(err)
	}
	if a.tv.svc == nil || a.tv.configErr != "" {
		t.Fatal("坏配置无法修复")
	}
}

// TestJPTTRouteKeepsPausedProgress 验证切线重新解析同一影片并恢复暂停进度。
func TestJPTTRouteKeepsPausedProgress(t *testing.T) {
	a, tt, opened := newJPTTTestApp(t)
	a.switchMode(modeJPTTVideo)
	waitTV(t, a, tt, "首页", func() bool { return a.tv.homeLoaded })
	a.tvOpenVod(a.tv.homeItems[0])
	waitTV(t, a, tt, "播放", func() bool { return a.tv.player.pl.vp != nil })
	tp := a.tv.player
	fp := tp.pl.vp.(*fakeHGVideoPlayer)
	fp.pos = 42 * time.Second
	a.tvTogglePlay()
	if err := a.jpttSwitchRoute("https://second.example/cn"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "切线重开", func() bool { return tp.pl.vp != nil && !tp.loading && !tp.detailLoading })
	if tp.vod.ID != "TEST-001" || !tp.paused || tp.currentPos() != 42*time.Second {
		t.Fatalf("切线丢失状态: id=%s paused=%v pos=%s", tp.vod.ID, tp.paused, tp.currentPos())
	}
	opened.mu.Lock()
	n := len(opened.urls)
	opened.mu.Unlock()
	if n != 2 {
		t.Fatalf("播放重开次数=%d", n)
	}
	// 快速连续切线时，前一条线路仍在加载，第二次切线继续保留恢复状态。
	if err := a.jpttSwitchRoute("https://first.example"); err != nil {
		t.Fatal(err)
	}
	if err := a.jpttSwitchRoute("https://second.example/cn"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "连续切线重开", func() bool { return tp.pl.vp != nil && !tp.loading && !tp.detailLoading })
	if !tp.paused || tp.currentPos() != 42*time.Second {
		t.Fatalf("连续切线丢失恢复状态 paused=%v pos=%s", tp.paused, tp.currentPos())
	}
}

// TestJPTTSettingsOfflineUI 通过真实设置控件验证添加、编辑、选择、删除和恢复。
func TestJPTTSettingsOfflineUI(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	a.switchMode(modeJPTTVideo)
	waitTV(t, a, tt, "首页", func() bool { return a.tv.homeLoaded })
	jpttTestScreenshot(t, tt, "browse")
	if err := tt.Click("线路设置"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("JPTT新线路地址"); err != nil {
		t.Fatal(err)
	}
	tt.Type("https://third.example/cn")
	if err := tt.Click("添加线路"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(a.jpttRoutes) != 3 || a.jpttDraft != "" {
		t.Fatalf("添加未生效 %+v", a.jpttRoutes)
	}
	if err := tt.Click("编辑JPTT线路 测试主线"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("JPTT线路名称"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Type("编辑主线")
	if err := tt.Click("保存线路"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.jpttRoutes[0].Name != "编辑主线" {
		t.Fatal("名称未保存")
	}
	if err := tt.Click("使用JPTT线路 测试备用"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.jpttURL != "https://second.example/cn" {
		t.Fatal("选择未生效")
	}
	if err := tt.Click("删除JPTT线路 测试备用"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.jpttURL != "https://first.example" || len(a.jpttRoutes) != 2 {
		t.Fatal("删除未生效")
	}
	jpttTestScreenshot(t, tt, "settings")
	if err := tt.Click("恢复默认线路"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(a.jpttRoutes) != 3 || a.jpttURL != "https://jptt.tv" {
		t.Fatal("默认线路未恢复")
	}
}

// jpttTestScreenshot 按需导出离线原生控件截图，默认不产生文件。
func jpttTestScreenshot(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("JPTT_TEST_SCREENSHOTS")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "jptt-"+name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(f, tt.Image()); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}

// gatedTVHome 阻塞MyTV首页以覆盖跨模式异步回调。
type gatedTVHome struct {
	*fakeTVService               // 现有MyTV离线服务。
	gate           chan struct{} // 允许首页完成的信号。
}

// Home 等待切换模式后返回MyTV的原始结果。
func (g *gatedTVHome) Home(ctx context.Context, s tvbox.Site) (*tvbox.HomeResult, error) {
	select {
	case <-g.gate:
		return g.fakeTVService.Home(ctx, s)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestTVBackgroundHomeRemainsOwned 验证首页后继分类仍属于后台MyTV。
func TestTVBackgroundHomeRemainsOwned(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	svc := &gatedTVHome{fakeTVService: newFakeTVService(), gate: make(chan struct{})}
	a.newTVService = func(tvbox.Config) tvbox.Service { return svc }
	a.switchMode(modeTVBox)
	a.tvAddSubscription("本地测试", "https://fixture.example/config")
	waitTV(t, a, tt, "等待MyTV首页", func() bool { return a.tv.homeLoading })
	mytv := a.tv
	a.switchMode(modeJPTTVideo)
	j := a.tv
	close(svc.gate)
	waitTV(t, a, tt, "后台首页完成", func() bool { return !mytv.homeLoading && mytv.homeLoaded })
	if a.tv != j || j.activeSiteKey != "jptt" || !mytv.homeLoaded {
		t.Fatal("后台响应串源")
	}
	a.switchMode(modeTVBox)
	if a.tv != mytv || mytv.homeLoading {
		t.Fatal("返回MyTV永久加载")
	}
}

// jpttSearchTransport 提供有下一页及拒绝访问的搜索响应。
type jpttSearchTransport struct{}

// RoundTrip 让搜索分页与错误显示完全离线可重复。
func (jpttSearchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Query().Get("kw") == "denied" {
		return &http.Response{StatusCode: 403, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("拒绝访问")), Request: req}, nil
	}
	if req.URL.Query().Get("kw") == "paged" {
		body := `<div class="oneVideo"><a href="/cn/video/PAGE-001"><img class="card-img-top" alt="搜索第一页"></a></div><a href="?idx=2&amp;kw=paged&amp;sort=1">2</a>`
		if req.URL.Query().Get("idx") == "2" {
			body = `<div class="oneVideo"><a href="/cn/video/PAGE-002"><img class="card-img-top" alt="搜索第二页"></a></div>`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	return (jpttOfflineTransport{}).RoundTrip(req)
}

// TestJPTTSearchShowsErrorsAndPages 验证关键词翻页与403错误不会显示成空结果。
func TestJPTTSearchShowsErrorsAndPages(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: jpttSearchTransport{}}
		return jptt.New(cfg)
	}
	a.switchMode(modeJPTTVideo)
	a.tvSearch("denied")
	waitTV(t, a, tt, "拒绝访问搜索完成", func() bool { return !a.tv.top().search.running })
	if !strings.Contains(strings.Join(tt.Texts(), " "), "JPTT_HTTP_FORBIDDEN") {
		t.Fatalf("403被当成空结果: %v", tt.Texts())
	}
	a.tvSearch("paged")
	waitTV(t, a, tt, "关键词第二页", func() bool { return tt.HasText("搜索第二页") })
}

// gatedTVRequests 用于在用户切换模式后完成原有MyTV请求。
type gatedTVRequests struct {
	*fakeTVService               // 现有MyTV离线服务。
	configGate     chan struct{} // 配置加载完成信号。
	detailGate     chan struct{} // 详情加载完成信号。
	searchGate     chan struct{} // 搜索加载完成信号。
}

// LoadConfig 等待测试允许配置返回。
func (g *gatedTVRequests) LoadConfig(ctx context.Context, raw, depot string) (*tvbox.LoadedConfig, error) {
	if g.configGate != nil {
		select {
		case <-g.configGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.fakeTVService.LoadConfig(ctx, raw, depot)
}

// Detail 等待测试允许详情返回。
func (g *gatedTVRequests) Detail(ctx context.Context, site tvbox.Site, id string) (*tvbox.VodDetail, error) {
	if g.detailGate != nil {
		select {
		case <-g.detailGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return g.fakeTVService.Detail(ctx, site, id)
}

// SearchSites 等待测试允许搜索返回。
func (g *gatedTVRequests) SearchSites(ctx context.Context, sites []tvbox.Site, q string, onHit func(tvbox.SearchHit)) []tvbox.SearchHit {
	if g.searchGate != nil {
		select {
		case <-g.searchGate:
		case <-ctx.Done():
			return nil
		}
	}
	return g.fakeTVService.SearchSites(ctx, sites, q, onHit)
}

// TestTVBackgroundSubscriptionRemainsOwned 验证添加订阅过程中切模式不会永久加载或改写JPTT。
func TestTVBackgroundSubscriptionRemainsOwned(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	svc := &gatedTVRequests{fakeTVService: newFakeTVService(), configGate: make(chan struct{})}
	a.newTVService = func(tvbox.Config) tvbox.Service { return svc }
	a.switchMode(modeTVBox)
	a.tvAddSubscription("自己的MyTV订阅", "https://fixture.example/config")
	mytv := a.tv
	a.switchMode(modeJPTTVideo)
	j := a.tv
	close(svc.configGate)
	waitTV(t, a, tt, "后台订阅完成", func() bool { return !mytv.subSubmitting })
	if len(mytv.state.Subscriptions) != 1 || len(j.state.Subscriptions) != 0 || a.tv != j || j.activeSiteKey != "jptt" {
		t.Fatal("订阅完成串源")
	}
}

// TestTVBackgroundDetailAndSearchRemainOwned 验证晚到详情不启动播放器且搜索能退出加载。
func TestTVBackgroundDetailAndSearchRemainOwned(t *testing.T) {
	a, tt, opened := newJPTTTestApp(t)
	svc := &gatedTVRequests{fakeTVService: newFakeTVService(), detailGate: make(chan struct{}), searchGate: make(chan struct{})}
	svc.hits = []tvbox.SearchHit{{SiteKey: "alist", SiteName: "MyTV测试", Items: []tvbox.Vod{{ID: "only-mytv", Title: "MyTV搜索结果"}}}}
	a.newTVService = func(tvbox.Config) tvbox.Service { return svc }
	a.switchMode(modeTVBox)
	a.tvAddSubscription("MyTV", "https://fixture.example/config")
	waitTV(t, a, tt, "MyTV首页", func() bool { return a.tv.homeLoaded })
	a.tvSearch("自己的搜索")
	mytv, search := a.tv, a.tv.top().search
	a.switchMode(modeJPTTVideo)
	j := a.tv
	close(svc.searchGate)
	waitTV(t, a, tt, "后台搜索完成", func() bool { return !search.running })
	if len(search.items()) != 1 || a.tv != j {
		t.Fatal("搜索结果串源或丢失")
	}
	a.switchMode(modeTVBox)
	a.tvOpenVod(tvbox.Vod{SiteKey: "alist", ID: "v1", Title: "MyTV影片"})
	tp := mytv.player
	a.switchMode(modeJPTTVideo)
	close(svc.detailGate)
	waitTV(t, a, tt, "后台详情完成", func() bool { return !tp.detailLoading })
	opened.mu.Lock()
	n := len(opened.urls)
	opened.mu.Unlock()
	if n != 0 || tp.pl.vp != nil || a.tv != j {
		t.Fatal("后台详情启动播放器")
	}
	a.switchMode(modeTVBox)
	waitTV(t, a, tt, "返回MyTV续播", func() bool { return tp.pl.vp != nil })
}

// TestTVPendingOpenResumesAfterBackgroundConfig 验证配置后台完成后返回MyTV仍打开原请求。
func TestTVPendingOpenResumesAfterBackgroundConfig(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	svc := &gatedTVRequests{fakeTVService: newFakeTVService(), configGate: make(chan struct{})}
	a.newTVService = func(tvbox.Config) tvbox.Service { return svc }
	a.switchMode(modeTVBox)
	mytv := a.tv
	sub, st, err := mytv.store.AddSubscription("MyTV", "https://fixture.example/config")
	if err != nil {
		t.Fatal(err)
	}
	mytv.state = st
	a.tvActivateSub(sub)
	a.tvOpenVodAt("alist", tvbox.Vod{SiteKey: "alist", ID: "v1", Title: "待打开影片"}, 0, "", 20*time.Second)
	a.switchMode(modeJPTTVideo)
	close(svc.configGate)
	waitTV(t, a, tt, "后台配置完成", func() bool { return mytv.loaded != nil && !mytv.configLoading })
	a.switchMode(modeTVBox)
	waitTV(t, a, tt, "待打开影片续播", func() bool { return mytv.player != nil && mytv.player.pl.vp != nil })
}

// jpttCanceledTransport 记录旧线路浏览请求是否被主动取消。
type jpttCanceledTransport struct {
	started  chan struct{} // 首条线路请求启动信号。
	canceled chan struct{} // 首条线路请求已取消信号。
}

// RoundTrip 阻塞首条线路首页，其他线路返回离线页面。
func (tr *jpttCanceledTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "first.example" && req.URL.Path == "/cn/search" {
		select {
		case <-tr.started:
		default:
			close(tr.started)
		}
		<-req.Context().Done()
		select {
		case <-tr.canceled:
		default:
			close(tr.canceled)
		}
		return nil, req.Context().Err()
	}
	return (jpttOfflineTransport{}).RoundTrip(req)
}

// TestJPTTRouteCancelsOldBrowse 验证手动切线主动取消旧HTTP请求且新首页仍完成。
func TestJPTTRouteCancelsOldBrowse(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	tr := &jpttCanceledTransport{started: make(chan struct{}), canceled: make(chan struct{})}
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jptt.New(cfg)
	}
	a.switchMode(modeJPTTVideo)
	waitTV(t, a, tt, "旧首页请求开始", func() bool {
		select {
		case <-tr.started:
			return true
		default:
			return false
		}
	})
	if err := a.jpttSwitchRoute("https://second.example/cn"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "新首页完成", func() bool { return a.tv.homeLoaded })
	select {
	case <-tr.canceled:
	default:
		t.Fatal("旧线路浏览请求未取消")
	}
}

// jpttSearchRouteTransport 提供切线前后的独立搜索结果与阻塞分页。
type jpttSearchRouteTransport struct{}

// RoundTrip 让第一页可播放，同时让旧线路第二页保持加载直到取消。
func (jpttSearchRouteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Query().Get("kw") == "route" {
		body := `<div class="oneVideo"><a href="/cn/video/TEST-001"><img class="card-img-top" alt="备用线路搜索"></a></div>`
		if req.URL.Host == "first.example" {
			if req.URL.Query().Get("idx") == "2" {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			body = `<div class="oneVideo"><a href="/cn/video/TEST-001"><img class="card-img-top" alt="原线路搜索"></a></div><a href="?idx=2&amp;kw=route&amp;sort=1">2</a>`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}
	return (jpttOfflineTransport{}).RoundTrip(req)
}

// TestJPTTRouteReloadsSearchUnderPlayer 验证搜索分页未完成时进播放器切线再返回会重载原关键词。
func TestJPTTRouteReloadsSearchUnderPlayer(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: jpttSearchRouteTransport{}}
		return jptt.New(cfg)
	}
	a.switchMode(modeJPTTVideo)
	a.tvSearch("route")
	s := a.tv.top().search
	waitTV(t, a, tt, "第一页及在途第二页", func() bool { return len(s.paged.items) > 0 && s.paged.loading })
	if err := tt.Click("原线路搜索"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "搜索影片播放", func() bool { return a.tv.player != nil && a.tv.player.pl.vp != nil })
	if err := a.jpttSwitchRoute("https://second.example/cn"); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "切线重开", func() bool { return a.tv.player.pl.vp != nil && !a.tv.player.loading })
	a.tvPop()
	waitTV(t, a, tt, "返回重载搜索", func() bool { return tt.HasText("备用线路搜索") && !s.paged.loading })
	if tt.HasText("原线路搜索") {
		t.Fatal("返回搜索沿用旧线路结果")
	}
}

// jpttCookieTransport 记录离线页面请求实际携带的会话。
type jpttCookieTransport struct {
	mu      sync.Mutex // 保护请求头记录。
	cookies []string   // 列表请求按顺序携带的Cookie。
}

// RoundTrip 记录Cookie并返回公开HTML fixture。
func (tr *jpttCookieTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/cn/search" {
		tr.mu.Lock()
		tr.cookies = append(tr.cookies, req.Header.Get("Cookie"))
		tr.mu.Unlock()
	}
	return (jpttOfflineTransport{}).RoundTrip(req)
}

// lastCookie 返回最近一次页面请求的会话。
func (tr *jpttCookieTransport) lastCookie() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if len(tr.cookies) == 0 {
		return ""
	}
	return tr.cookies[len(tr.cookies)-1]
}

// TestJPTTRouteNormalizationKeepsOwnSession 验证等价地址编辑保留会话而不同域不继承。
func TestJPTTRouteNormalizationKeepsOwnSession(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	a.jpttSessions = map[string]string{"https://first.example": "session=fixture"}
	tr := &jpttCookieTransport{}
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jptt.New(cfg)
	}
	a.switchMode(modeJPTTVideo)
	waitTV(t, a, tt, "带会话首页", func() bool { return a.tv.homeLoaded })
	if tr.lastCookie() != "session=fixture" {
		t.Fatal("初始会话未生效")
	}
	if err := a.jpttSaveRoute(a.jpttURL, jptt.Route{Name: "规范主线", URL: "https://FIRST.example/"}); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "等价地址首页", func() bool { return a.tv.homeLoaded })
	if tr.lastCookie() != "session=fixture" {
		t.Fatal("等价地址编辑丢失原会话")
	}
	if err := a.jpttSaveRoute(a.jpttURL, jptt.Route{Name: "另一域", URL: "https://third.example"}); err != nil {
		t.Fatal(err)
	}
	waitTV(t, a, tt, "另一域首页", func() bool { return a.tv.homeLoaded })
	if tr.lastCookie() != "" {
		t.Fatal("页面会话被发送到另一域")
	}
}

// TestJPTTHubSearchKeepsSourceAndErrors 验证Hub搜索保留独立来源与拒绝访问原因。
func TestJPTTHubSearchKeepsSourceAndErrors(t *testing.T) {
	a, _, _ := newJPTTTestApp(t)
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: jpttSearchTransport{}}
		return jptt.New(cfg)
	}
	tv := a.ensureTVSource(modeJPTTVideo)
	p := newTVHubProvider(tv)
	items, err := p.Search(context.Background(), "paged")
	if err != nil || len(items) != 1 || items[0].Source != hub.JPTTVideo {
		t.Fatalf("Hub来源错误 %v %v", items, err)
	}
	if _, err = p.Search(context.Background(), "denied"); err == nil || !strings.Contains(err.Error(), "JPTT_HTTP_FORBIDDEN") {
		t.Fatal("Hub把403当作无结果")
	}
}

// proxyTVService 记录MyTV自己的代理更新。
type proxyTVService struct {
	*fakeTVService        // 既有MyTV离线能力。
	proxy          string // 最近一次生效代理。
}

// SetProxy 记录用户设置的共享网络代理。
func (p *proxyTVService) SetProxy(raw string) error { p.proxy = raw; return nil }

// TestJPTTProxySettingUpdatesBothOwners 验证现有代理入口同时更新后台MyTV和JPTT且构造失败保持原值。
func TestJPTTProxySettingUpdatesBothOwners(t *testing.T) {
	a, tt, _ := newJPTTTestApp(t)
	mytvSvc := &proxyTVService{fakeTVService: newFakeTVService()}
	a.newTVService = func(tvbox.Config) tvbox.Service { return mytvSvc }
	a.ensureTVSource(modeTVBox)
	var configs []jptt.Config
	fail := false
	a.newJPTTService = func(cfg jptt.Config) (tvbox.Service, error) {
		configs = append(configs, cfg)
		if fail {
			return nil, errors.New("JPTT_TEST_PROXY：离线构造失败")
		}
		cfg.HTTPClient = &http.Client{Transport: jpttOfflineTransport{}}
		return jptt.New(cfg)
	}
	a.switchMode(modeJPTTVideo)
	waitTV(t, a, tt, "首页", func() bool { return a.tv.homeLoaded })
	if err := a.applyProxySetting("socks5://127.0.0.1:1080"); err != nil {
		t.Fatal(err)
	}
	if len(configs) < 2 || configs[len(configs)-1].ProxyURL != "socks5://127.0.0.1:1080" {
		t.Fatal("JPTT没有重建代理传输")
	}
	if mytvSvc.proxy != "socks5://127.0.0.1:1080" {
		t.Fatal("后台MyTV代理未更新")
	}
	previous := a.tv.svc
	fail = true
	if err := a.applyProxySetting("socks5://127.0.0.1:1081"); err == nil {
		t.Fatal("代理客户端构造失败却返回成功")
	}
	if a.tv.svc != previous || a.proxyURL != "socks5://127.0.0.1:1080" || mytvSvc.proxy != "socks5://127.0.0.1:1080" {
		t.Fatal("构造失败破坏原有代理配置")
	}
}

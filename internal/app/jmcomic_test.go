package app

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmTestTransport 在真实客户端前拦截全部请求，确保 UI 测试不会访问外站。
type jmTestTransport struct {
	image []byte /* 中性正文图片。 */
}

// RoundTrip 返回中性的分页、详情和正文样例。
func (tr jmTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := "入口"
	switch {
	case strings.HasPrefix(r.URL.Path, "/media/"):
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(tr.image)), Request: r}, nil
	case strings.HasPrefix(r.URL.Path, "/albums"), strings.HasPrefix(r.URL.Path, "/search/photos"):
		body = `<div class="well well-sm"><span class="text-white">81</span> 搜尋結果<div class="row"><div class="well well-sm"><a href="/album/123/"><img title="测试漫画" data-original="https://images.example/media/cover.png"></a><div class="label-loveicon"><a>测试标签</a></div><div class="title-truncate tags "><a>测试标签</a></div><div class="clearfix"></div></div></div><div class="row"></div></div>`
	case strings.HasPrefix(r.URL.Path, "/album/"):
		body = `<h1 id="book-name">测试漫画</h1><span class="number">编号：JM123</span><li data-album="123">第1話 测试章节</li>`
	case strings.HasPrefix(r.URL.Path, "/photo/"):
		body = `<meta property="og:url" content="https://catalog.example/photo/123"><title>测试章节 | 样例</title><script>var scramble_id = 220980;var series_id = 123;var page_arr = ["00001.png","00002.png"];</script><img src="https://images.example/media/albums/blank.png">`
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// jmTestFactory 创建只使用离线传输的服务工厂。
func jmTestFactory() func(jmcomic.Config) (jmcomic.Service, error) {
	img := image.NewNRGBA(image.Rect(0, 0, 360, 520))
	for y := 0; y < 520; y++ {
		for x := 0; x < 360; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(30 + x/3), G: uint8(60 + y/4), B: 180, A: 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: jmTestTransport{image: b.Bytes()}}
		return jmcomic.New(cfg)
	}
}

// jmWait 仅在主线程执行异步回调，等待可见状态完成。
func jmWait(t *testing.T, a *app, tt *ui.Tester, done func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for !done() {
		select {
		case fn := <-a.posted:
			fn()
			tt.Frame()
		case <-deadline:
			t.Fatalf("漫画界面未完成，文本=%v", tt.Texts())
		}
	}
	tt.Frame()
}

// jmScreenshot 可选导出真实 UI 测试帧，供主线程查看后清理。
func jmScreenshot(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	dir := os.Getenv("JMCOMIC_TEST_SCREENSHOTS")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name))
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

// TestJMComicUIFlow 从真实菜单驱动分页、搜索、阅读、收藏和线路设置。
func TestJMComicUIFlow(t *testing.T) {
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, posted: make(chan func(), 64), newJMService: jmTestFactory()})
	tt := newTester(a)
	tt.Frame()
	a.brandMenuOpen = true
	tt.Frame()
	if err := tt.Click("切换到 MyJMComic"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("漫画列表"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jm != nil && !a.jm.busy && len(a.jm.list.Items) > 0 })
	if err := tt.Click("下一页列表"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.list.Number == 2 })
	if err := tt.Click("高级搜索"); err != nil {
		t.Fatal(err)
	}
	for _, pick := range [][2]string{{"漫画搜索范围", "作者"}, {"漫画分类", "同人"}, {"漫画子分类", "CG"}, {"漫画排序", "最多浏览"}, {"漫画时间范围", "本周"}} {
		if err := tt.Click(pick[0]); err != nil {
			t.Fatal(err)
		}
		if err := tt.Click(pick[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := tt.Click("JMComic 搜索词"); err != nil {
		t.Fatal(err)
	}
	tt.Type("测试")
	if err := tt.Click("搜索漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.list.Number == 1 })
	if q := a.jm.query; q.MainTag != 2 || q.Category != "doujin" || q.Subcategory != "CG" || q.Order != "mv" || q.Time != "w" {
		t.Fatalf("高级搜索条件未贯通: %+v", q)
	}
	jmScreenshot(t, tt, "jmcomic-browse.png")
	if err := tt.Click("打开漫画 测试漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.album.ID == "123" })
	if err := tt.Click("收藏漫画"); err != nil {
		t.Fatal(err)
	}
	if !a.jm.library.IsFavorite("123") {
		t.Fatal("收藏没有接通书架")
	}
	if err := tt.Click("阅读 第1話 测试章节"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	if err := tt.Click("下一页正文"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil && a.jm.imagePage == 2 })
	e, _ := a.jm.library.Entry("123")
	if e.Progress.Page != 2 {
		t.Fatal("翻页未保存进度")
	}
	jmScreenshot(t, tt, "jmcomic-reader.png")
	if info, ok := tt.Access("下一章"); !ok || !info.Disabled {
		t.Fatalf("单章作品的下一章按钮应禁用，access=%+v，exists=%t，chapters=%+v，chapter=%s，文本=%v，a11y=%+v", info, ok, a.jm.album.Chapters, a.jm.chapterID, tt.Texts(), tt.AccessAll())
	}
	for i := 0; i < 4; i++ {
		if err := tt.Click("放大正文"); err != nil {
			t.Fatal(err)
		}
	}
	before := tt.Image().RGBAAt(300, 350)
	tt.Scroll(400, 350, 400, 0)
	tt.Frame()
	after := tt.Image().RGBAAt(300, 350)
	if before == after {
		t.Fatal("放大正文后无法横向滚动查看右侧图片")
	}
	if err := tt.Click("适宽阅读"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("线路设置"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("分流线路 3"); err != nil {
		t.Fatal(err)
	}
	jmScreenshot(t, tt, "jmcomic-routes.png")
	if err := tt.Click("保存并应用线路"); err != nil {
		t.Fatal(err)
	}
	if a.jmShunt != 3 {
		t.Fatal("分流选择没有应用")
	}
}

// TestJMComicSettingsRoundTrip 验证独立模式、地址列表及分流能往返保存。
func TestJMComicSettingsRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	a.loadSettings(file)
	a.mode = modeJMComic
	a.jmRoutes = []jmcomic.Route{{Name: "自定义", URL: "https://catalog.example"}}
	a.jmURL = a.jmRoutes[0].URL
	a.jmShunt = 4
	flushTestSettings(t, a)
	b := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	b.loadSettings(file)
	if b.mode != modeJMComic || b.jmShunt != 4 || b.jmURL != a.jmURL || !b.current().equal(a.current()) {
		t.Fatalf("漫画设置往返不完整: %+v", b.current())
	}
}

// jmDelayedService 只替换列表加载时序，其他行为继续调用真实离线客户端。
type jmDelayedService struct {
	jmcomic.Service                                                            // 已有的离线客户端。
	list            func(context.Context, jmcomic.Query) (jmcomic.Page, error) // 可控列表请求。
}

// List 返回测试控制的异步结果。
func (s jmDelayedService) List(ctx context.Context, q jmcomic.Query) (jmcomic.Page, error) {
	return s.list(ctx, q)
}

// TestJMComicDropsLateListResponse 验证旧搜索即使忽略取消也不能覆盖新结果。
func TestJMComicDropsLateListResponse(t *testing.T) {
	oldStarted, releaseOld := make(chan struct{}), make(chan struct{})
	base, _ := jmTestFactory()(jmcomic.Config{})
	svc := jmDelayedService{Service: base, list: func(ctx context.Context, q jmcomic.Query) (jmcomic.Page, error) {
		if q.Text == "old" {
			close(oldStarted)
			<-releaseOld
		}
		return jmcomic.Page{Number: 1, Items: []jmcomic.Album{{ID: "123", Title: q.Text}}}, nil
	}}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 16), newJMService: func(jmcomic.Config) (jmcomic.Service, error) { return svc, nil }})
	tt := newTester(a)
	a.jmLoadList(jmcomic.Query{Text: "old", Page: 1})
	<-oldStarted
	a.jmLoadList(jmcomic.Query{Text: "new", Page: 1})
	jmWait(t, a, tt, func() bool { return !a.jm.busy && len(a.jm.list.Items) > 0 })
	close(releaseOld)
	drainPosted(t, a.posted)
	if a.jm.list.Items[0].Title != "new" {
		t.Fatal("旧搜索覆盖了新结果")
	}
}

// TestJMComicResumeInterruptedDetail 验证离开模式时取消的详情在返回后重新加载。
func TestJMComicResumeInterruptedDetail(t *testing.T) {
	for _, via := range []string{"mode", "routes"} {
		t.Run(via, func(t *testing.T) {
			base, _ := jmTestFactory()(jmcomic.Config{})
			started, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			svc := jmObservedService{Service: base, album: func(ctx context.Context, id string) (jmcomic.Album, error) {
				if calls.Add(1) == 1 {
					close(started)
					<-release
					return jmcomic.Album{ID: id, Title: "迟到作品"}, nil
				}
				return base.Album(ctx, id)
			}}
			a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 64), newJMService: func(jmcomic.Config) (jmcomic.Service, error) { return svc, nil }})
			tt := newTester(a)
			a.jmOpenAlbum("123")
			<-started
			if via == "mode" {
				a.switchMode(modeDouyin)
				a.switchMode(modeJMComic)
			} else {
				a.jmShowRoutes()
				a.jmBack()
			}
			jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.album.Title == "测试漫画" })
			close(release)
			drainPosted(t, a.posted)
			if a.jm.album.Title != "测试漫画" || calls.Load() != 2 {
				t.Fatal("详情恢复或迟到隔离失败")
			}
		})
	}
}

// jmObservedService 为跨页面恢复提供受控详情请求。
type jmObservedService struct {
	jmcomic.Service                                                      // 真实离线服务。
	album           func(context.Context, string) (jmcomic.Album, error) // 可控制的作品请求。
}

// Album 记录或延迟作品请求。
func (s jmObservedService) Album(ctx context.Context, id string) (jmcomic.Album, error) {
	return s.album(ctx, id)
}

// TestJMComicRoutesWriteFailureClearsOldPhoto 验证保存失败仍不会从旧线路继续读取正文。
func TestJMComicRoutesWriteFailureClearsOldPhoto(t *testing.T) {
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 64), newJMService: jmTestFactory()})
	tt := newTester(a)
	a.jmOpenAlbum("123")
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.album.Title != "" })
	a.jmOpenPhoto("123", 2)
	jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.settingsFile = filepath.Join(blocker, "settings.json")
	a.jmShowRoutes()
	a.jm.routes = []jmcomic.Route{{Name: "新地址", URL: "https://new.example"}}
	a.jm.selected = a.jm.routes[0].URL
	a.jm.shunt = 3
	if err := a.jmApplyRoutes(); err == nil || !strings.Contains(err.Error(), "JM_SETTINGS_WRITE") {
		t.Fatalf("设置写入失败未显示独立错误: %v", err)
	}
	if len(a.jm.photo.Images) > 0 {
		t.Fatal("设置失败保留了旧正文会话")
	}
	a.settingsFile = ""
	a.jmBack()
	jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	if a.jm.imagePage != 2 || a.jm.svc.Configuration().CurrentURL != "https://new.example" {
		t.Fatal("新线路未恢复同一续读位置")
	}
}

// TestJMComicLibraryReadRetry 验证损坏书架原件保留并能从真实控件重试读取。
func TestJMComicLibraryReadRetry(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "jmcomic-library.json")
	if err := os.WriteFile(file, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, posted: make(chan func(), 32), newJMService: jmTestFactory()})
	a.loadSettings(filepath.Join(dir, "settings.json"))
	t.Cleanup(func() { _ = a.flushSettings() })
	a.mode = modeJMComic
	a.jmGoRoot(jmFavorites)
	tt := newTester(a)
	tt.Frame()
	if a.jm.library != nil || a.jm.libraryErr == "" {
		t.Fatal("损坏书架被当作空库")
	}
	before, _ := os.ReadFile(file)
	if string(before) != "{broken" {
		t.Fatal("损坏原文件被覆盖")
	}
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("重试读取书架"); err != nil {
		t.Fatal(err)
	}
	if a.jm.library == nil || a.jm.libraryErr != "" {
		t.Fatal("书架修复后仍不能恢复收藏")
	}
}

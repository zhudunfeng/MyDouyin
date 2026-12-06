package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmReaderTransport 记录正文请求、失败与并发，所有图片均为内存中性图。
type jmReaderTransport struct {
	mu      sync.Mutex  // 保护并发计数与失败开关。
	images  [][]byte    // 二十张不同尺寸的中性正文。
	calls   map[int]int // 按页记录真实正文 HTTP 次数。
	active  int         // 当前在途正文请求。
	maximum int         // 观察到的最大正文并发。
	fail    int         // 指定失败页，零表示不失败。
}

// RoundTrip 返回真实章节 HTML 与有区别的离线图像。
func (tr *jmReaderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.Path, "/photo/") {
		var names []string
		for i := 1; i <= len(tr.images); i++ {
			names = append(names, fmt.Sprintf(`"%05d.png"`, i))
		}
		chapter := strings.TrimPrefix(r.URL.Path, "/photo/")
		body := fmt.Sprintf(`<meta property="og:url" content="https://catalog.example/photo/%s"><title>长章 | 样例</title><script>var scramble_id=220980;var series_id=123;var page_arr=[%s];</script><img src="https://images.example/media/albums/blank.png">`, chapter, strings.Join(names, ","))
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	if strings.HasPrefix(r.URL.Path, "/media/photos/") {
		page, _ := strconv.Atoi(strings.TrimSuffix(filepath.Base(r.URL.Path), ".png"))
		tr.mu.Lock()
		tr.calls[page]++
		tr.active++
		tr.maximum = max(tr.maximum, tr.active)
		fail := tr.fail == page
		tr.mu.Unlock()
		defer func() { tr.mu.Lock(); tr.active--; tr.mu.Unlock() }()
		select {
		case <-time.After(2 * time.Millisecond):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if fail {
			return nil, &jmcomic.Error{Code: "JM_TEST_IMAGE", Message: "离线图片失败"}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(tr.images[page-1])), Request: r}, nil
	}
	return jmTestTransport{image: tr.images[0]}.RoundTrip(r)
}

// jmLongReader 创建可观察正文请求的真实客户端与原生页面。
func jmLongReader(t *testing.T) (*app, *ui.Tester, *jmReaderTransport) {
	t.Helper()
	tr := &jmReaderTransport{calls: map[int]int{}}
	for i := 0; i < 20; i++ {
		height := 300 + i%3*120
		if i == 19 {
			height = 80
		}
		im := image.NewNRGBA(image.Rect(0, 0, 240, height))
		for y := 0; y < im.Bounds().Dy(); y++ {
			for x := 0; x < 240; x++ {
				im.SetNRGBA(x, y, color.NRGBA{R: uint8(20 + x/2), G: uint8(30 + y/3), B: uint8(40 + i*9), A: 255})
			}
		}
		var b bytes.Buffer
		if err := png.Encode(&b, im); err != nil {
			t.Fatal(err)
		}
		tr.images = append(tr.images, b.Bytes())
	}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 128), newJMService: func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jmcomic.New(cfg)
	}})
	t.Cleanup(a.jmClose)
	tt := newTester(a)
	a.jmOpenAlbum("123")
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.album.Title != "" })
	a.jmOpenPhoto("123", 1)
	jmReaderWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	return a, tt, tr
}

// jmReaderWait 同时驱动布局和异步结果，让虚拟列表的实际可见行稳定。
func jmReaderWait(t *testing.T, a *app, tt *ui.Tester, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if done() {
			tt.Frame()
			return
		}
		select {
		case fn := <-a.posted:
			fn()
		case <-time.After(2 * time.Millisecond):
		}
	}
	if a.jm.reader != nil {
		first, last := a.jm.reader.list.Visible()
		t.Logf("布局可见=%d..%d pending=%d issued=%t", first, last, a.jm.reader.jump, a.jm.reader.jumpIssued)
	}
	t.Fatalf("正文状态未完成，页=%d 错误=%s 文本=%v", a.jm.imagePage, a.jm.err, tt.Texts())
}

// jmClickJump 只通过页码输入控件跳转连续正文。
func jmClickJump(t *testing.T, tt *ui.Tester, page int) {
	t.Helper()
	if err := tt.Click("正文跳转页码"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Type(strconv.Itoa(page))
	if err := tt.Click("跳转页码"); err != nil {
		t.Fatal(err)
	}
}

// TestJMComicContinuousScrollAndBudget 验证真实滚动更新进度、模式保持位置且不会加载整章。
func TestJMComicContinuousScrollAndBudget(t *testing.T) {
	a, tt, tr := jmLongReader(t)
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.reader != nil && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	jmClickJump(t, tt, 12)
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 12 && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	e, _ := a.jm.library.Entry("123")
	if e.Progress.Page != 12 {
		t.Fatalf("跳页未保存实际目标: %+v", e.Progress)
	}
	access, ok := tt.Access("漫画正文 第12页")
	if !ok {
		t.Fatal("目标正文缺少可见图像")
	}
	// 先在长页内部滚动，再跨过实际图像高度，覆盖真实输入和当前页切换。
	beforeY := access.Bounds.Y
	tt.Scroll(650, 500, 0, 200)
	tt.Frame()
	if after, exists := tt.Access("漫画正文 第12页"); !exists || after.Bounds.Y >= beforeY {
		t.Fatal("连续正文没有响应实际滚动")
	}
	// Access 的图像 Bounds 高度按视口裁切，使用显示宽度与独立样例比例计算完整页高。
	tt.Scroll(650, 500, 0, access.Bounds.W*540/240+700)
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage > 12 && a.jm.bitmap != nil })
	page := a.jm.imagePage
	e, _ = a.jm.library.Entry("123")
	if e.Progress.Page != page {
		t.Fatalf("滚动未保存实际可见页: %+v current=%d", e.Progress, page)
	}
	tr.mu.Lock()
	downloaded, maximum := len(tr.calls), tr.maximum
	tr.mu.Unlock()
	if downloaded >= 20 || maximum > 2 {
		t.Fatalf("连续模式预载无界: downloaded=%d concurrent=%d", downloaded, maximum)
	}
	retained := 0
	for _, p := range a.jm.reader.pages {
		if p.bitmap != nil {
			retained++
		}
	}
	if retained > 6 {
		t.Fatalf("保留位图超过约定: %d", retained)
	}
	jmScreenshot(t, tt, "jmcomic-continuous.png")
	if err := tt.Click("单页阅读"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	if a.jm.imagePage != page {
		t.Fatal("滚动后切换单页丢失当前位置")
	}
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.reader != nil && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	if a.jm.imagePage != page {
		t.Fatal("连续模式未恢复原页")
	}
	jmClickJump(t, tt, 20)
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 20 && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	if err := tt.Click("下一页正文"); err == nil {
		if a.jm.imagePage != 20 {
			t.Fatal("正文越过章节末尾")
		}
	}
	jmClickJump(t, tt, 1)
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 1 && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
}

// jmLateReaderService 延迟一个旧正文结果，确保取消后返回也不会写回。
type jmLateReaderService struct {
	jmcomic.Service               // 其余行为继续使用真实离线客户端。
	started         chan struct{} // 指定旧图片已经开始。
	release         chan struct{} // 主测试允许旧响应返回。
	finished        chan struct{} // 旧响应已经取到字节。
	once            sync.Once     // 只延迟一次指定图片。
}

// Image 模拟不遵守取消的在途下载，仍通过离线真实客户端取得图片。
func (s *jmLateReaderService) Image(ctx context.Context, im jmcomic.Image) ([]byte, error) {
	delay := false
	if im.ChapterID == "123" && im.Filename == "00003.png" {
		s.once.Do(func() { delay = true; close(s.started) })
	}
	if delay {
		<-s.release
		b, err := s.Service.Image(context.Background(), im)
		close(s.finished)
		return b, err
	}
	return s.Service.Image(ctx, im)
}

// TestJMComicContinuousDropsLatePage 验证切章后旧正文即使忽略取消也不会覆盖新页。
func TestJMComicContinuousDropsLatePage(t *testing.T) {
	a, tt, _ := jmLongReader(t)
	svc := &jmLateReaderService{Service: a.jm.svc, started: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
	a.jm.svc = svc
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmClickJump(t, tt, 3)
	select {
	case <-svc.started:
	case <-time.After(3 * time.Second):
		t.Fatal("旧图片没有开始")
	}
	a.jmOpenPhoto("456", 1)
	close(svc.release)
	jmReaderWait(t, a, tt, func() bool { return a.jm.chapterID == "456" && a.jm.bitmap != nil && a.jm.reader.jump == 0 })
	<-svc.finished
	for i := 0; i < 8; i++ {
		select {
		case fn := <-a.posted:
			fn()
		default:
		}
		tt.Frame()
	}
	if a.jm.chapterID != "456" || a.jm.imagePage != 1 || a.jm.photo.ChapterID != "456" {
		t.Fatal("旧正文覆盖新章节")
	}
}

// TestJMComicContinuousPageRetry 验证失败页不逐帧重试，用户可只重试该页。
func TestJMComicContinuousPageRetry(t *testing.T) {
	a, tt, tr := jmLongReader(t)
	tr.mu.Lock()
	tr.fail = 8
	tr.mu.Unlock()
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmClickJump(t, tt, 8)
	jmReaderWait(t, a, tt, func() bool {
		return a.jm.reader != nil && a.jm.reader.pages[8] != nil && a.jm.reader.pages[8].status == jmPageFailed
	})
	tr.mu.Lock()
	before := tr.calls[8]
	tr.mu.Unlock()
	for i := 0; i < 10; i++ {
		tt.Frame()
	}
	tr.mu.Lock()
	after := tr.calls[8]
	tr.fail = 0
	tr.mu.Unlock()
	if before != after {
		t.Fatal("失败页发生自动循环重试")
	}
	if err := tt.Click("重试正文第8页"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 8 && a.jm.bitmap != nil })
	tr.mu.Lock()
	after = tr.calls[8]
	tr.mu.Unlock()
	if after != before+1 {
		t.Fatalf("手动重试次数错误: %d -> %d", before, after)
	}
}

// TestJMComicReadModePersistence 验证旧配置兼容、连续模式落盘与保存失败后的真实重试。
func TestJMComicReadModePersistence(t *testing.T) {
	a, tt, _ := jmLongReader(t)
	file := filepath.Join(t.TempDir(), "settings.json")
	a.settingsFile = file
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	b := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	b.loadSettings(file)
	if b.jmReadingMode() != jmReadContinuous {
		t.Fatal("重启未恢复连续模式")
	}
	if err := os.WriteFile(file, []byte(`{"jmcomicReadMode":"unknown"}`), 0600); err != nil {
		t.Fatal(err)
	}
	b.loadSettings(file)
	if b.jmReadingMode() != jmReadSingle {
		t.Fatal("未知模式未兼容为单页")
	}
	blocker := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	a.settingsFile = filepath.Join(blocker, "settings.json")
	if err := tt.Click("单页阅读"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.jm.err, "JM_READER_SETTINGS_WRITE") {
		t.Fatalf("模式保存失败未提示: %s", a.jm.err)
	}
	a.settingsFile = file
	tt.Frame()
	if err := tt.Click("保存阅读模式"); err != nil {
		t.Fatal(err)
	}
	b.loadSettings(file)
	if b.jmReadingMode() != jmReadSingle || a.jm.err != "" {
		t.Fatalf("修复目录后未保存模式: mode=%s err=%s", b.jmReadingMode(), a.jm.err)
	}
}

// TestJMComicContinuousShortPages 验证同屏多张短图全部加载，预载不能越过实际可见页。
func TestJMComicContinuousShortPages(t *testing.T) {
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewNRGBA(image.Rect(0, 0, 240, 1))); err != nil {
		t.Fatal(err)
	}
	tr := &jmReaderTransport{calls: map[int]int{}}
	for i := 0; i < 20; i++ {
		tr.images = append(tr.images, raw.Bytes())
	}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 128), newJMService: func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jmcomic.New(cfg)
	}})
	t.Cleanup(a.jmClose)
	tt := newTester(a)
	a.jmOpenAlbum("123")
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.album.Title != "" })
	a.jmOpenPhoto("123", 1)
	jmReaderWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	a.jm.zoom = 0.5
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool {
		if a.jm.reader == nil || a.jm.reader.jump != 0 {
			return false
		}
		first, last := a.jm.reader.list.Visible()
		if last-first < 4 {
			return false
		}
		for row := first; row <= last && row < 20; row++ {
			p := a.jm.reader.pages[row+1]
			if p == nil || p.bitmap == nil {
				return false
			}
		}
		return true
	})
	jmClickJump(t, tt, 20)
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 20 && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
}

// TestJMComicContinuousZoomAndResume 验证连续模式可横向查看放大正文，并从书架恢复同一页。
func TestJMComicContinuousZoomAndResume(t *testing.T) {
	a, tt, _ := jmLongReader(t)
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.reader != nil && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	jmClickJump(t, tt, 7)
	jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 7 && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	for i := 0; i < 4; i++ {
		if err := tt.Click("放大正文"); err != nil {
			t.Fatal(err)
		}
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	before := tt.Image().RGBAAt(400, 400)
	tt.Scroll(650, 500, 350, 0)
	tt.Frame()
	after := tt.Image().RGBAAt(400, 400)
	if before == after {
		t.Fatal("连续阅读放大后不能横向查看正文")
	}
	if err := tt.Click("返回漫画页面"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("继续阅读漫画"); err != nil {
		t.Fatal(err)
	}
	jmReaderWait(t, a, tt, func() bool { return a.jm.reader != nil && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
	if a.jm.imagePage != 7 {
		t.Fatal("书架续读丢失连续阅读页")
	}
}

// TestJMComicReaderModes 通过原生控件切换阅读模式，保持同章同页。
func TestJMComicReaderModes(t *testing.T) {
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 64), newJMService: jmTestFactory()})
	t.Cleanup(a.jmClose)
	tt := newTester(a)
	a.jmOpenAlbum("123")
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.album.Title != "" })
	a.jmOpenPhoto("123", 2)
	jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	if err := tt.Click("连续阅读"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.imageBusy })
	tt.Frame()
	tt.Frame()
	if a.jm.imagePage != 2 || a.jm.chapterID != "123" {
		t.Fatal("进入连续模式丢失当前页")
	}
	if err := tt.Click("单页阅读"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jm.bitmap != nil })
	if a.jm.imagePage != 2 {
		t.Fatal("切回单页未保留当前页")
	}
}

// TestJMComicReaderToolbarRight 验证阅读操作区位于正文右侧并按纵向顺序排列。
func TestJMComicReaderToolbarRight(t *testing.T) {
	for _, size := range [][2]int{{1920, 1050}, {1100, 760}, {700, 600}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			a, _, _ := jmLongReader(t)
			tt := newTesterSized(a, size[0], size[1])
			tt.Frame()
			toolbar, ok := tt.Access("单页阅读")
			if !ok {
				t.Fatal("阅读工具栏缺少单页阅读按钮")
			}
			body, ok := tt.Access("漫画正文")
			if !ok || toolbar.Bounds.X < body.Bounds.X+body.Bounds.W {
				t.Fatalf("阅读工具栏遮挡正文或未处于右侧: toolbar=%+v image=%+v", toolbar.Bounds, body.Bounds)
			}
			continuous, ok := tt.Access("连续阅读")
			if !ok || continuous.Bounds.Y <= toolbar.Bounds.Y || continuous.Bounds.X != toolbar.Bounds.X {
				t.Fatalf("阅读模式按钮没有纵向排列: single=%+v continuous=%+v", toolbar.Bounds, continuous.Bounds)
			}
			prevChapter, ok := tt.Access("上一章")
			if !ok || prevChapter.Bounds.Y <= continuous.Bounds.Y {
				t.Fatalf("章节控制没有接在模式控制下方: continuous=%+v prevChapter=%+v", continuous.Bounds, prevChapter.Bounds)
			}
			jmScreenshot(t, tt, fmt.Sprintf("jmcomic-sidebar-single-%d.png", size[0]))
			if err := tt.Click("连续阅读"); err != nil {
				t.Fatal(err)
			}
			jmReaderWait(t, a, tt, func() bool { return a.jm.reader != nil && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
			if body, ok = tt.Access("漫画正文 第1页"); !ok || toolbar.Bounds.X < body.Bounds.X+body.Bounds.W {
				t.Fatalf("连续正文未预留右侧栏: toolbar=%+v image=%+v", toolbar.Bounds, body.Bounds)
			}
			jmScreenshot(t, tt, fmt.Sprintf("jmcomic-sidebar-continuous-%d.png", size[0]))
			// 短窗口独立滚动操作栏，正文页码不随侧栏滚动改变。
			tt.Scroll(toolbar.Bounds.X+20, toolbar.Bounds.Y+100, 0, 800)
			tt.Frame()
			if a.jm.imagePage != 1 {
				t.Fatal("右侧工具栏滚动改变了正文页码")
			}
			jmClickJump(t, tt, 12)
			jmReaderWait(t, a, tt, func() bool { return a.jm.imagePage == 12 && a.jm.reader.jump == 0 && a.jm.bitmap != nil })
			tt.Scroll(toolbar.Bounds.X+20, toolbar.Bounds.Y+100, 0, -800)
			tt.Frame()
			if err := tt.Click("放大正文"); err != nil {
				t.Fatal(err)
			}
			jmReaderWait(t, a, tt, func() bool { return a.jm.reader.jump == 0 && a.jm.bitmap != nil })
			body, ok = tt.Access("漫画正文 第12页")
			if !ok || toolbar.Bounds.X < body.Bounds.X+body.Bounds.W {
				t.Fatalf("放大正文遮挡右侧工具栏: toolbar=%+v image=%+v", toolbar.Bounds, body.Bounds)
			}
		})
	}
}

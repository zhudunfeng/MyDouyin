package app

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmDownloadTransport 提供两章三页的真实离线解析链路，并在第二页暂停任务。
type jmDownloadTransport struct {
	raw     []byte        // 中性还原前图片。
	release chan struct{} // 允许继续第二页请求。
	once    sync.Once     // 清理时只释放一次等待。
	calls   atomic.Int32  // 真实图片请求数量。
	failAt  atomic.Int32  // 指定一次正文请求返回离线错误，零表示正常。
	mu      sync.Mutex    // 保护目录请求轨迹。
	hosts   []string      // 实际章节请求采用的域名。
}

// RoundTrip 在内存响应所有请求，绝不访问内容站。
func (tr *jmDownloadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := "离线入口"
	if strings.HasPrefix(r.URL.Path, "/photo/") {
		id := strings.TrimPrefix(r.URL.Path, "/photo/")
		tr.mu.Lock()
		tr.hosts = append(tr.hosts, r.URL.Host)
		tr.mu.Unlock()
		pages := `"00001.png","00002.png"`
		if id == "456" {
			pages = `"00001.png"`
		}
		body = `<meta property="og:url" content="https://catalog.example/photo/` + id + `"><title>离线章节 | 样例</title><script>var scramble_id = 220980;var series_id = 123;var page_arr = [` + pages + `];</script><img src="https://images.example/media/albums/blank.png">`
	}
	if strings.HasPrefix(r.URL.Path, "/media/") {
		n := tr.calls.Add(1)
		if n == tr.failAt.Load() {
			return nil, &jmcomic.Error{Code: "JM_TEST_IMAGE_FAILED", Message: "离线图片暂不可用"}
		}
		if n == 2 && tr.release != nil {
			select {
			case <-tr.release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(tr.raw)), Request: r}, nil
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// jmDownloadApp 创建不触网的原生详情页，任务初始目录固定在测试临时目录。
func jmDownloadApp(t *testing.T) (*app, *ui.Tester, *jmDownloadTransport) {
	t.Helper()
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewNRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	tr := &jmDownloadTransport{raw: raw.Bytes(), release: make(chan struct{})}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 256), newJMService: func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jmcomic.New(cfg)
	}})
	a.jmSaveDir = t.TempDir()
	a.jmRoutes, a.jmURL, a.jmShunt = []jmcomic.Route{{Name: "离线线路", URL: "https://catalog.example"}}, "https://catalog.example", 1
	h := a.ensureJM()
	h.kind, h.loaded = jmDetail, true
	h.album = jmcomic.Album{ID: "123", Title: "整本下载测试", Chapters: []jmcomic.Chapter{{ID: "123", Title: "第一章", Number: 1}, {ID: "456", Title: "第二章", Number: 2}}}
	t.Cleanup(func() { a.jmShutdownDownload(); tr.once.Do(func() { close(tr.release) }); a.jmClose() })
	tt := newTester(a)
	tt.Frame()
	return a, tt, tr
}

// TestJMComicAlbumDownloadUI 驱动真实下载按钮，验证后台任务固定目录和线路并完整落盘。
func TestJMComicAlbumDownloadUI(t *testing.T) {
	a, tt, tr := jmDownloadApp(t)
	root := a.jmSaveDir
	if err := tt.Click("下载整本漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload != nil && a.jmDownload.progress.Done == 1 })
	if !tt.HasText("整本下载测试") || !tt.HasText("取消下载") {
		t.Fatalf("任务进度或取消入口不可见: %v", tt.Texts())
	}
	jmScreenshot(t, tt, "jmcomic-download-running.png")
	other := t.TempDir()
	a.jmSaveDir = other
	if err := a.jm.svc.SetRoutes([]jmcomic.Route{{Name: "其他线路", URL: "https://other.example"}}, "https://other.example", 3); err != nil {
		t.Fatal(err)
	}
	a.jmSuspend()
	a.mode = modeDouyin
	tt.Frame()
	tr.once.Do(func() { close(tr.release) })
	jmWait(t, a, tt, func() bool { return a.jmDownload.state == jmDownloadSucceeded })
	files, _ := filepath.Glob(filepath.Join(root, "*", "*", "*.png"))
	if len(files) != 3 {
		t.Fatalf("整本没有下载完成: %v", files)
	}
	elsewhere, _ := os.ReadDir(other)
	if len(elsewhere) != 0 {
		t.Fatal("设置变更影响在途下载目录")
	}
	tr.mu.Lock()
	hosts := append([]string(nil), tr.hosts...)
	tr.mu.Unlock()
	if strings.Join(hosts, ",") != "catalog.example,catalog.example" {
		t.Fatalf("设置变更影响在途下载线路: %v", hosts)
	}
	a.mode = modeJMComic
	tt.Frame()
	if !tt.HasText("整本下载完成") {
		t.Fatalf("返回漫画页丢失任务状态: %v", tt.Texts())
	}
	jmScreenshot(t, tt, "jmcomic-download-completed.png")
}

// TestJMComicAlbumDownloadCancelResume 通过原生控件取消并继续，只重新下载尚未完成页。
func TestJMComicAlbumDownloadCancelResume(t *testing.T) {
	a, tt, tr := jmDownloadApp(t)
	if err := tt.Click("下载整本漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload != nil && a.jmDownload.progress.Done == 1 })
	if err := tt.Click("取消下载"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload.state == jmDownloadCanceled })
	files, _ := filepath.Glob(filepath.Join(a.jmSaveDir, "*", "*", "*"))
	if len(files) != 1 {
		t.Fatalf("取消未保留已完成页或留下临时文件: %v", files)
	}
	if err := tt.Click("继续下载"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload.state == jmDownloadSucceeded })
	if tr.calls.Load() != 4 || a.jmDownload.progress.Skipped != 1 {
		t.Fatalf("继续下载重复请求完整页: %d %+v", tr.calls.Load(), a.jmDownload.progress)
	}
}

// TestJMComicAlbumDownloadRetryRoute 验证失败后切线重试采用新线路，同时沿用原目录及完整页。
func TestJMComicAlbumDownloadRetryRoute(t *testing.T) {
	a, tt, tr := jmDownloadApp(t)
	root := a.jmSaveDir
	tr.failAt.Store(2)
	if err := tt.Click("下载整本漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload != nil && a.jmDownload.state == jmDownloadFailed })
	if !strings.Contains(a.jmDownload.err, "JM_TEST_IMAGE_FAILED") {
		t.Fatalf("图片原始错误码丢失: %s", a.jmDownload.err)
	}
	a.jmSaveDir = t.TempDir()
	if err := a.jm.svc.SetRoutes([]jmcomic.Route{{Name: "重试线路", URL: "https://retry.example"}}, "https://retry.example", 2); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("重试下载"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload.state == jmDownloadSucceeded })
	if a.jmDownload.root != root || a.jmDownload.progress.Skipped != 1 || tr.calls.Load() != 4 {
		t.Fatalf("重试未保留目录及完整页: %+v calls=%d", a.jmDownload, tr.calls.Load())
	}
	tr.mu.Lock()
	hosts := append([]string(nil), tr.hosts...)
	tr.mu.Unlock()
	if strings.Join(hosts, ",") != "catalog.example,retry.example,retry.example" {
		t.Fatalf("重试未采用新线路: %v", hosts)
	}
}

// TestJMComicAlbumDownloadShutdownOwnership 验证退出取消及已入队的旧进度不会复活或覆盖新任务。
func TestJMComicAlbumDownloadShutdownOwnership(t *testing.T) {
	a, tt, _ := jmDownloadApp(t)
	if err := tt.Click("下载整本漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload != nil && a.jmDownload.progress.Done == 1 })
	old := a.jmDownload
	a.jmShutdownDownload()
	if a.jmDownload != nil {
		t.Fatal("退出没有清理任务所有权")
	}
	tt.Frame()
	// 用真实按钮再次启动，旧任务的网络取消回调与新任务进度在同一主线程队列交错。
	if err := tt.Click("下载整本漫画"); err != nil {
		t.Fatal(err)
	}
	if a.jmDownload == old {
		t.Fatal("新下载复用了旧任务所有权")
	}
	jmWait(t, a, tt, func() bool { return a.jmDownload != nil && a.jmDownload.state == jmDownloadSucceeded })
	if a.jmDownload.progress.Done != 3 || a.jmDownload.err != "" {
		t.Fatalf("旧回调覆盖新任务: %+v", a.jmDownload)
	}
}

// TestJMComicDownloadDirectorySettings 验证原生配置、设置往返、旧设置默认与保存失败重试。
func TestJMComicDownloadDirectorySettings(t *testing.T) {
	a, tt, _ := jmDownloadApp(t)
	a.settingsFile = filepath.Join(t.TempDir(), "settings.json")
	if err := tt.Click("漫画下载设置"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("JMComic 默认下载目录"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	dir := filepath.Join(t.TempDir(), "自定义漫画")
	tt.Type(dir)
	if err := tt.Click("保存下载目录"); err != nil {
		t.Fatal(err)
	}
	b := withRoots(&app{pages: []*page{stub("推荐", 1)}})
	b.loadSettings(a.settingsFile)
	if b.jmDownloadDirectory() != dir || a.jmSaveDirErr != "" {
		t.Fatalf("目录未保存: %s %s", b.jmDownloadDirectory(), a.jmSaveDirErr)
	}
	jmScreenshot(t, tt, "jmcomic-download-settings.png")
	block := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(block, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	file := a.settingsFile
	a.settingsFile = filepath.Join(block, "settings.json")
	if err := tt.Click("JMComic 默认下载目录"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	retryDir := filepath.Join(t.TempDir(), "保存重试")
	tt.Type(retryDir)
	if err := tt.Click("保存下载目录"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.jmSaveDirErr, "JM_DOWNLOAD_SETTINGS_WRITE") {
		t.Fatalf("保存失败被误报成功: %s", a.jmSaveDirErr)
	}
	a.settingsFile = file
	if err := tt.Click("保存下载目录"); err != nil {
		t.Fatal(err)
	}
	if a.jmSaveDirErr != "" {
		t.Fatalf("修复后无法重试保存: %s", a.jmSaveDirErr)
	}
	b.loadSettings(file)
	if b.jmDownloadDirectory() != retryDir {
		t.Fatalf("重试未写出新目录: %s", b.jmDownloadDirectory())
	}
	if err := os.WriteFile(file, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	b.loadSettings(file)
	if b.jmDownloadDirectory() != jmDefaultDownloadDir() || b.jmSaveDir != "" {
		t.Fatal("旧配置没有回退系统默认目录")
	}
}

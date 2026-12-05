package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"douyin/internal/hg"
	"douyin/internal/hub"
	"github.com/egoist/mygo/ui"
)

// huangguoFFmpegTestService 记录桌面传入的封装程序并允许测试暂停分集下载。
type huangguoFFmpegTestService struct {
	*huangguoDownloadTestService                 // 复用原生下载与离线服务。
	paths                        chan string     // 每个分集收到的程序路径。
	resume                       <-chan struct{} // 首集完成前的受控等待信号。
}

// DownloadEpisodeWithFFmpeg 模拟已下载流的本地封装，暴露真实调用参数。
func (s *huangguoFFmpegTestService) DownloadEpisodeWithFFmpeg(ctx context.Context, episodeID, dst, ffmpegPath string, progress func(done, total int64)) error {
	s.paths <- ffmpegPath
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.resume:
	}
	return s.DownloadEpisode(ctx, episodeID, dst, progress)
}

// huangguoLoadFFmpegTestSetting 通过真实设置文件加载下载配置。
func huangguoLoadFFmpegTestSetting(t *testing.T, a *app, path string) {
	t.Helper()
	data, err := json.Marshal(map[string]string{"huangguoFFmpegPath": path})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	a.loadSettings(file)
}

// huangguoFFmpegTestSetting 读取与磁盘使用相同 JSON 字段的当前配置。
func huangguoFFmpegTestSetting(t *testing.T, a *app) string {
	t.Helper()
	data, err := json.Marshal(a.current())
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	var path string
	if raw := values["huangguoFFmpegPath"]; raw != nil {
		if err := json.Unmarshal(raw, &path); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// TestHuangguoFFmpegSettingsEditableRoundTrip 验证设置输入、单字段变更保存和重新读取。
func TestHuangguoFFmpegSettingsEditableRoundTrip(t *testing.T) {
	a := &app{}
	huangguoLoadFFmpegTestSetting(t, a, "")
	a.settingsPage = settingsHuangguo
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Children(func() { a.settingsBody(c) })
	}, 1100, 2200)
	tt.Frame()
	if !tt.HasText("FFmpeg MP4封装") {
		t.Fatal("黄果视频保存设置没有显示 FFmpeg MP4 封装选项")
	}
	if err := tt.Click("黄果 FFmpeg 路径"); err != nil {
		t.Fatal(err)
	}
	tt.Type(`C:\本地工具\ffmpeg.exe`)
	tt.Frame()
	flushTestSettings(t, a)
	b := &app{}
	b.loadSettings(a.settingsFile)
	if path := huangguoFFmpegTestSetting(t, b); path != `C:\本地工具\ffmpeg.exe` {
		t.Fatalf("FFmpeg 配置未完整往返：%q", path)
	}
	if err := tt.Click("清空 FFmpeg 路径"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	flushTestSettings(t, a)
	b.loadSettings(a.settingsFile)
	if path := huangguoFFmpegTestSetting(t, b); path != "" {
		t.Fatalf("清空后的 FFmpeg 配置未保存：%q", path)
	}
}

// TestHuangguoFFmpegDownloadKeepsTaskSnapshot 验证整剧下载固定启动时的封装路径。
func TestHuangguoFFmpegDownloadKeepsTaskSnapshot(t *testing.T) {
	root := t.TempDir()
	resume := make(chan struct{})
	svc := &huangguoFFmpegTestService{
		huangguoDownloadTestService: &huangguoDownloadTestService{huangguoTestService: &huangguoTestService{}},
		paths:                       make(chan string, 2),
		resume:                      resume,
	}
	h := newHGApp(hg.Config{})
	h.source, h.svc = hub.Huangguo, svc
	a := &app{hg: h, posted: make(chan func(), 32)}
	huangguoLoadFFmpegTestSetting(t, a, "ffmpeg")
	series := hg.Series{ID: "42", Title: "封装短剧"}
	eps := []hg.Episode{{ID: "42:1", Index: 1}, {ID: "42:2", Index: 2}}
	a.huangguoStartSeriesDownload(series, eps, root, "缓存")
	t.Cleanup(a.huangguoCancelDownloads)
	select {
	case path := <-svc.paths:
		if path != "ffmpeg" {
			t.Fatalf("首集封装路径=%q", path)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("桌面下载没有调用 FFmpeg 封装能力")
	}
	// 模拟下载期间通过设置文件重新加载另一条程序路径。
	huangguoLoadFFmpegTestSetting(t, a, "other-ffmpeg")
	close(resume)
	select {
	case path := <-svc.paths:
		if path != "ffmpeg" {
			t.Fatalf("后续分集受到中途配置修改影响：%q", path)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("后续分集没有调用 FFmpeg 封装能力")
	}
	deadline := time.After(2 * time.Second)
	for len(a.huangguoDownloads) > 0 {
		select {
		case posted := <-a.posted:
			posted()
		case <-deadline:
			t.Fatal("封装任务未完成")
		}
	}
	for i, ep := range eps {
		data, err := os.ReadFile(huangguoEpisodePath(root, series, ep, i+1))
		if err != nil || string(data) != "cached:"+ep.ID {
			t.Fatalf("封装输出不完整：%q，%v", data, err)
		}
	}
}

// TestHuangguoFFmpegDownloadRequiresCapability 验证配置封装时不悄悄退回原生下载。
func TestHuangguoFFmpegDownloadRequiresCapability(t *testing.T) {
	svc := &huangguoDownloadTestService{huangguoTestService: &huangguoTestService{}}
	h := newHGApp(hg.Config{})
	h.source, h.svc = hub.Huangguo, svc
	a := &app{hg: h, posted: make(chan func(), 32)}
	huangguoLoadFFmpegTestSetting(t, a, "ffmpeg")
	a.huangguoStartSeriesDownload(hg.Series{ID: "42"}, []hg.Episode{{ID: "42:1"}}, t.TempDir(), "缓存")
	t.Cleanup(a.huangguoCancelDownloads)
	if !strings.Contains(a.toast, "HG_DOWNLOAD_FFMPEG_CAPABILITY") || len(a.huangguoDownloads) != 0 {
		t.Fatalf("缺少封装能力时未明确拒绝下载：toast=%q，任务数=%d", a.toast, len(a.huangguoDownloads))
	}
}

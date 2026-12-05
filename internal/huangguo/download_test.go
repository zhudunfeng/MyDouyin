package huangguo

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDownloadEpisodeWritesAtomicHLS 验证 UAV 播放源、CDN 认证、主列表选择和原子写入。
func TestDownloadEpisodeWritesAtomicHLS(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		switch {
		case r.URL.Host == "one.example.test" && r.Method == "GET" && r.URL.Path == "/video/42/":
			return 200, detailFixture("")
		case r.URL.Host == "one.example.test" && r.Method == "POST":
			return 200, `{"status":1,"data":{"id":42,"ep":1,"manifest_method":"GET","streams":{"main":"https://cdn.example.test/show/master.m3u8"},"cdn":{"m3u8Enabled":true,"otherEnabled":false,"authKey":"x-cdn-auth","authValue":"fixture-auth","app":"150"}}}`
		case r.URL.Host == "cdn.example.test" && r.URL.Path == "/show/master.m3u8":
			return 200, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=100\nlow.m3u8\n#EXT-X-STREAM-INF:BANDWIDTH=200\nhigh.m3u8\n"
		case r.URL.Host == "cdn.example.test" && r.URL.Path == "/show/high.m3u8":
			return 200, "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:1,\nseg-1.m4s\n#EXTINF:1,\nseg-2.m4s\n#EXT-X-ENDLIST\n"
		case r.URL.Host == "cdn.example.test" && r.URL.Path == "/show/init.mp4":
			return 200, "I"
		case r.URL.Host == "cdn.example.test" && r.URL.Path == "/show/seg-1.m4s":
			return 200, "A"
		case r.URL.Host == "cdn.example.test" && r.URL.Path == "/show/seg-2.m4s":
			return 200, "B"
		default:
			return 404, "missing"
		}
	}}
	c := fixtureClient(t, f)
	runtimeDir := t.TempDir()
	c.runtimeDir = runtimeDir
	dst := filepath.Join(t.TempDir(), "episode.mp4")
	var gotDone, gotTotal int64
	if err := c.DownloadEpisode(context.Background(), "42:1", dst, func(done, total int64) { gotDone, gotTotal = done, total }); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "IAB" {
		t.Fatalf("下载文件=%q 错误=%v", b, err)
	}
	if gotDone != 2 || gotTotal != 2 {
		t.Fatalf("下载进度=%d/%d", gotDone, gotTotal)
	}
	if _, err := os.Stat(dst + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("临时文件仍存在：%v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(runtimeDir, "downloads")); err != nil || len(entries) != 0 {
		t.Fatalf("runtime 临时目录未清理：entries=%v err=%v", entries, err)
	}
	for _, req := range f.requests {
		if req.URL.Host == "cdn.example.test" && req.URL.Path == "/show/master.m3u8" && req.Header.Get("x-cdn-auth") != "fixture-auth" {
			t.Fatalf("主列表未带分集认证头：%v", req.Header)
		}
	}
}

// TestDownloadEpisodeRejectsSampleAESAndCleansPart 验证未支持的采样加密被拒绝且不发布文件。
func TestDownloadEpisodeRejectsSampleAESAndCleansPart(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.Host == "one.example.test" && r.Method == "GET" && r.URL.Path == "/video/42/" {
			return 200, detailFixture("")
		}
		if r.URL.Host == "one.example.test" && r.Method == "POST" {
			return 200, `{"status":1,"data":{"id":42,"ep":1,"manifest_method":"GET","streams":{"main":"https://cdn.example.test/show/index.m3u8"},"cdn":{}}}`
		}
		if r.URL.Host == "cdn.example.test" {
			return 200, "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"key.key\"\n#EXTINF:1,\nseg.ts\n#EXT-X-ENDLIST\n"
		}
		return 404, "missing"
	}}
	c := fixtureClient(t, f)
	runtimeDir := t.TempDir()
	c.runtimeDir = runtimeDir
	dst := filepath.Join(t.TempDir(), "episode.ts")
	err := c.DownloadEpisode(context.Background(), "42:1", dst, nil)
	if err == nil || !strings.Contains(err.Error(), "HG_DOWNLOAD_ENCRYPTED") {
		t.Fatalf("加密 HLS 未拒绝：%v", err)
	}
	if _, statErr := os.Stat(dst); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("未支持的 HLS 发布了目标文件：%v", statErr)
	}
	if _, statErr := os.Stat(dst + ".part"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("失败临时文件仍存在：%v", statErr)
	}
	entries, err := os.ReadDir(filepath.Join(runtimeDir, "downloads"))
	if err != nil && !os.IsNotExist(err) || err == nil && len(entries) != 0 {
		t.Fatalf("加密 HLS 失败后 runtime 未清理：entries=%v err=%v", entries, err)
	}
}

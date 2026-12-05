package huangguo

import (
	"bytes"
	"context"
	"crypto/aes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestDownloadEpisodeWithFFmpeg 验证真实 AES HLS 下载后通过用户配置的 FFmpeg 生成可识别 MP4。
func TestDownloadEpisodeWithFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("本机未安装可用于离线封装验证的 FFmpeg")
	}
	source := filepath.Join(t.TempDir(), "source.ts")
	cmd := exec.Command(ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=black:s=32x32:r=10", "-t", "0.3", "-c:v", "mpeg2video", "-f", "mpegts", source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("生成离线视频夹具失败：%v %s", err, output)
	}
	plain, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	c, _ := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\"\n#EXTINF:0.3,\na.ts\n#EXT-X-ENDLIST\n", map[string]string{
		"/show/main.key": string(key),
		"/show/a.ts":     encryptDownloadFixture(t, key, iv[:], plain),
	})
	dst := filepath.Join(t.TempDir(), "episode with spaces.mp4")
	if err := c.DownloadEpisodeWithFFmpeg(context.Background(), "42:1", dst, ffmpeg, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || len(got) < 8 || string(got[4:8]) != "ftyp" {
		t.Fatalf("FFmpeg 输出不是 MP4，字节=%d 错误=%v", len(got), err)
	}
	// 让 FFmpeg 再次打开完整文件，确认封装产物可被实际解复用。
	if output, err := exec.Command(ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-i", dst, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("封装文件不能读取：%v %s", err, output)
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeWithFFmpegFragmentedMP4 验证加密初始化片段和 fMP4 媒体片段也能正确封装。
func TestDownloadEpisodeWithFFmpegFragmentedMP4(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("本机未安装可用于离线封装验证的 FFmpeg")
	}
	source := filepath.Join(t.TempDir(), "fragmented.mp4")
	cmd := exec.Command(ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=black:s=32x32:r=10", "-t", "0.3", "-c:v", "mpeg4", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4", source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("生成 fMP4 夹具失败：%v %s", err, output)
	}
	plain, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	// 受控 FFmpeg 输出以第一个 moof 盒拆分初始化与媒体内容。
	boundary := bytes.Index(plain, []byte("moof")) - 4
	if boundary <= 0 {
		t.Fatal("夹具没有媒体片段")
	}
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	c, _ := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\",IV=0x0\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:0.3,\na.m4s\n#EXT-X-ENDLIST\n", map[string]string{
		"/show/main.key": string(key),
		"/show/init.mp4": encryptDownloadFixture(t, key, iv[:], plain[:boundary]),
		"/show/a.m4s":    encryptDownloadFixture(t, key, iv[:], plain[boundary:]),
	})
	dst := filepath.Join(t.TempDir(), "episode.mp4")
	if err := c.DownloadEpisodeWithFFmpeg(context.Background(), "42:1", dst, ffmpeg, nil); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-i", dst, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("fMP4 封装产物不能读取：%v %s", err, output)
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeWithFFmpegTSMap 验证 MPEG-TS 初始化片段不会因 MAP 标签被误判为 fMP4。
func TestDownloadEpisodeWithFFmpegTSMap(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("本机未安装可用于离线封装验证的 FFmpeg")
	}
	source := filepath.Join(t.TempDir(), "source.ts")
	cmd := exec.Command(ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=black:s=32x32:r=10", "-t", "0.3", "-c:v", "mpeg2video", "-f", "mpegts", source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("生成 TS 夹具失败：%v %s", err, output)
	}
	plain, err := os.ReadFile(source)
	if err != nil || len(plain) < 188 {
		t.Fatalf("TS 夹具长度无效：%v", err)
	}
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	c, _ := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\",IV=0x0\n#EXT-X-MAP:URI=\"init.ts\"\n#EXTINF:0.3,\na.ts\n#EXT-X-ENDLIST\n", map[string]string{
		"/show/main.key": string(key),
		"/show/init.ts":  encryptDownloadFixture(t, key, iv[:], plain[:188]),
		"/show/a.ts":     encryptDownloadFixture(t, key, iv[:], plain[188:]),
	})
	dst := filepath.Join(t.TempDir(), "episode.mp4")
	if err := c.DownloadEpisodeWithFFmpeg(context.Background(), "42:1", dst, ffmpeg, nil); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-i", dst, "-f", "null", "-").CombinedOutput(); err != nil {
		t.Fatalf("TS 初始化片段封装产物不能读取：%v %s", err, output)
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeFFmpegFailureKeepsDestination 验证路径无效及执行失败时不覆盖已有完整文件。
func TestDownloadEpisodeFFmpegFailureKeepsDestination(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string // FFmpeg 配置失败场景。
		path string // 用户配置的可执行文件。
		code string // 对应的独立错误码。
	}{
		{name: "路径无效", path: filepath.Join(t.TempDir(), "missing-ffmpeg"), code: "HG_DOWNLOAD_FFMPEG_PATH"},
		{name: "执行失败", path: testBinary, code: "HG_DOWNLOAD_FFMPEG_RUN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, requests := encryptedDownloadFixture(t, "#EXTM3U\n#EXTINF:1,\na.ts\n#EXT-X-ENDLIST\n", map[string]string{"/show/a.ts": "fixture video"})
			dst := filepath.Join(t.TempDir(), "episode.mp4")
			if err := os.WriteFile(dst, []byte("已有完整文件"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := c.DownloadEpisodeWithFFmpeg(context.Background(), "42:1", dst, tc.path, nil)
			var coded *Error
			if !errors.As(err, &coded) || coded.Code != tc.code {
				t.Fatalf("FFmpeg 错误=%v 期望=%s", err, tc.code)
			}
			if tc.code == "HG_DOWNLOAD_FFMPEG_PATH" && len(requests.requests) != 0 {
				t.Fatal("无效 FFmpeg 路径仍下载了网络分集")
			}
			got, err := os.ReadFile(dst)
			if err != nil || string(got) != "已有完整文件" {
				t.Fatalf("FFmpeg 失败覆盖目标：%q %v", got, err)
			}
			assertDownloadScratchEmpty(t, c)
		})
	}
}

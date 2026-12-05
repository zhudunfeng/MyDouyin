package huangguo

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// encryptedDownloadFixture 使用内存 HLS 资源构造真实下载客户端，不访问网站或 CDN。
func encryptedDownloadFixture(t *testing.T, playlist string, resources map[string]string) (*Client, *fixtureTransport) {
	t.Helper()
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		switch {
		case r.URL.Host == "one.example.test" && r.Method == "GET":
			return 200, detailFixture("")
		case r.URL.Host == "one.example.test" && r.Method == "POST":
			return 200, `{"status":1,"data":{"id":42,"ep":1,"manifest_method":"GET","streams":{"main":"https://cdn.example.test/show/index.m3u8"},"cdn":{"m3u8Enabled":true,"otherEnabled":true,"authKey":"x-cdn-auth","authValue":"fixture-auth","app":"150"}}}`
		case r.URL.Path == "/show/index.m3u8":
			return 200, playlist
		}
		if content, ok := resources[r.URL.Path]; ok {
			return 200, content
		}
		return 404, "missing"
	}}
	c := fixtureClient(t, f)
	c.runtimeDir = t.TempDir()
	return c, f
}

// encryptDownloadFixture 以标准 AES-CBC 和 PKCS7 构造可与下载输出逐字节比较的密文。
func encryptDownloadFixture(t *testing.T, key, iv, plain []byte) string {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	data := append(bytes.Clone(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)
	return string(data)
}

// assertDownloadScratchEmpty 验证成功、失败或取消后均未遗留实际的 runtime 临时文件。
func assertDownloadScratchEmpty(t *testing.T, c *Client) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(c.runtimeDir, "downloads"))
	if err != nil && !os.IsNotExist(err) || len(entries) != 0 {
		t.Fatalf("下载临时文件未清理：entries=%v err=%v", entries, err)
	}
}

// TestDownloadEpisodeAES128Sequence 验证非零序号的隐式 IV、流式解密、去填充和同源密钥认证。
func TestDownloadEpisodeAES128Sequence(t *testing.T) {
	key := []byte("0123456789abcdef")
	var iv1, iv2 [aes.BlockSize]byte
	binary.BigEndian.PutUint64(iv1[8:], 17)
	binary.BigEndian.PutUint64(iv2[8:], 18)
	first := bytes.Repeat([]byte("完整视频分片"), 5000)
	second := []byte("第二个分片")
	c, f := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:17\n#EXT-X-KEY:METHOD=AES-128,URI=\"../keys/main.key\"\n#EXTINF:1,\na.ts\n#EXTINF:1,\nb.ts\n#EXT-X-ENDLIST\n", map[string]string{
		"/keys/main.key": string(key),
		"/show/a.ts":     encryptDownloadFixture(t, key, iv1[:], first),
		"/show/b.ts":     encryptDownloadFixture(t, key, iv2[:], second),
	})
	dst := filepath.Join(t.TempDir(), "新保存目录", "剧集42", "episode.ts")
	var done, total int64
	if err := c.DownloadEpisode(context.Background(), "42:1", dst, func(d, n int64) { done, total = d, n }); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, append(bytes.Clone(first), second...)) || done != 2 || total != 2 {
		t.Fatalf("明文不匹配或进度错误：字节=%d 进度=%d/%d 错误=%v", len(got), done, total, err)
	}
	keyRequests := 0
	for _, req := range f.requests {
		if req.URL.Path == "/keys/main.key" {
			keyRequests++
			if req.Header.Get("x-cdn-auth") != "fixture-auth" || req.Header.Get("x-cdn-app") != "150" {
				t.Fatalf("密钥请求缺少当前分集认证")
			}
		}
	}
	if keyRequests != 1 {
		t.Fatalf("单次下载的密钥请求数=%d，期望 1", keyRequests)
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeAES128RotationAndMap 验证初始化片段的密钥快照、显式 IV、换钥及 NONE。
func TestDownloadEpisodeAES128RotationAndMap(t *testing.T) {
	key1, key2 := []byte("0123456789abcdef"), []byte("fedcba9876543210")
	var iv1, iv2 [aes.BlockSize]byte
	iv1[15], iv2[15] = 1, 2
	c, f := encryptedDownloadFixture(t, `#EXTM3U
#EXT-X-KEY:METHOD=AES-128,URI="first.key?sig=a,b",IV=0x1,KEYFORMAT="identity"
#EXT-X-MAP:URI="init.mp4"
#EXTINF:1,
a.m4s
#EXT-X-KEY:METHOD=AES-128,URI="second.key",IV=0X02
#EXTINF:1,
b.m4s
#EXT-X-KEY:METHOD=NONE
#EXTINF:1,
c.m4s
#EXT-X-ENDLIST
`, map[string]string{
		"/show/first.key":  string(key1),
		"/show/second.key": string(key2),
		"/show/init.mp4":   encryptDownloadFixture(t, key1, iv1[:], []byte("初始化片段")),
		"/show/a.m4s":      encryptDownloadFixture(t, key1, iv1[:], []byte("首段")),
		"/show/b.m4s":      encryptDownloadFixture(t, key2, iv2[:], []byte("换钥段")),
		"/show/c.m4s":      "明文段",
	})
	dst := filepath.Join(t.TempDir(), "episode.mp4")
	if err := c.DownloadEpisode(context.Background(), "42:1", dst, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "初始化片段首段换钥段明文段" {
		t.Fatalf("换钥输出=%q 错误=%v", got, err)
	}
	for _, req := range f.requests {
		if req.URL.Path == "/show/first.key" && req.URL.RawQuery != "sig=a,b" {
			t.Fatalf("密钥地址查询参数被截断")
		}
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeAES128Failures 验证无效加密元数据或密文有独立错误码，已有文件不被半成品覆盖。
func TestDownloadEpisodeAES128Failures(t *testing.T) {
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	block, _ := aes.NewCipher(key)
	badPadding := make([]byte, aes.BlockSize)
	cipher.NewCBCEncrypter(block, iv[:]).CryptBlocks(badPadding, badPadding)
	for _, tc := range []struct {
		name    string // 失败场景。
		tags    string // HLS 加密与序号元数据。
		key     string // 密钥资源内容。
		segment string // 密文分片资源。
		code    string // 对外可判断的独立错误码。
	}{
		{name: "密钥过短", tags: `#EXT-X-KEY:METHOD=AES-128,URI="main.key"`, key: "short", code: "HG_DOWNLOAD_KEY_LENGTH"},
		{name: "密钥过长", tags: `#EXT-X-KEY:METHOD=AES-128,URI="main.key"`, key: strings.Repeat("K", 17), code: "HG_DOWNLOAD_KEY_LENGTH"},
		{name: "密钥缺失", tags: `#EXT-X-KEY:METHOD=AES-128`, code: "HG_DOWNLOAD_KEY_URI"},
		{name: "非法密钥地址", tags: `#EXT-X-KEY:METHOD=AES-128,URI="https://127.0.0.1/private.key"`, code: "HG_DOWNLOAD_URL"},
		{name: "非法IV", tags: `#EXT-X-KEY:METHOD=AES-128,URI="main.key",IV=0xZZ`, code: "HG_DOWNLOAD_IV"},
		{name: "序号无效", tags: "#EXT-X-MEDIA-SEQUENCE:-1\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\"", code: "HG_DOWNLOAD_SEQUENCE"},
		{name: "序号超限", tags: "#EXT-X-MEDIA-SEQUENCE:18446744073709551616\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\"", code: "HG_DOWNLOAD_SEQUENCE"},
		{name: "缺少加密方式", tags: `#EXT-X-KEY:URI="main.key"`, code: "HG_DOWNLOAD_KEY_METHOD"},
		{name: "私有密钥格式", tags: `#EXT-X-KEY:METHOD=AES-128,URI="main.key",KEYFORMAT="com.apple.streamingkeydelivery"`, code: "HG_DOWNLOAD_ENCRYPTED"},
		{name: "加密MAP缺少IV", tags: "#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\"\n#EXT-X-MAP:URI=\"init.mp4\"", code: "HG_DOWNLOAD_MAP_IV"},
		{name: "多个加密MAP", tags: "#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\",IV=0x1\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXT-X-MAP:URI=\"other.mp4\"", code: "HG_DOWNLOAD_MAP_CHANGED"},
		{name: "加密字节范围", tags: "#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\"\n#EXT-X-BYTERANGE:16@0", code: "HG_DOWNLOAD_ENCRYPTED_RANGE"},
		{name: "密文不对齐", tags: `#EXT-X-KEY:METHOD=AES-128,URI="main.key"`, key: string(key), segment: "broken", code: "HG_DOWNLOAD_CIPHERTEXT"},
		{name: "填充错误", tags: `#EXT-X-KEY:METHOD=AES-128,URI="main.key"`, key: string(key), segment: string(badPadding), code: "HG_DOWNLOAD_PADDING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := encryptedDownloadFixture(t, "#EXTM3U\n"+tc.tags+"\n#EXTINF:1,\na.ts\n#EXT-X-ENDLIST\n", map[string]string{"/show/main.key": tc.key, "/show/a.ts": tc.segment})
			dst := filepath.Join(t.TempDir(), "episode.ts")
			if err := os.WriteFile(dst, []byte("已有完整文件"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := c.DownloadEpisode(context.Background(), "42:1", dst, nil)
			var coded *Error
			if !errors.As(err, &coded) || coded.Code != tc.code {
				t.Fatalf("下载错误=%v 期望=%s", err, tc.code)
			}
			got, readErr := os.ReadFile(dst)
			if readErr != nil || string(got) != "已有完整文件" {
				t.Fatalf("失败覆盖了已有文件：%q %v", got, readErr)
			}
			assertDownloadScratchEmpty(t, c)
		})
	}
}

// TestDownloadEpisodeAES128Cancellation 验证已写完首段后取消不会发布不完整文件。
func TestDownloadEpisodeAES128Cancellation(t *testing.T) {
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	c, _ := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key\",IV=0x0\n#EXTINF:1,\na.ts\n#EXTINF:1,\nb.ts\n#EXT-X-ENDLIST\n", map[string]string{
		"/show/main.key": string(key),
		"/show/a.ts":     encryptDownloadFixture(t, key, iv[:], []byte("首段")),
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dst := filepath.Join(t.TempDir(), "episode.ts")
	err := c.DownloadEpisode(ctx, "42:1", dst, func(done, total int64) {
		if done == 1 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("下载取消错误=%v", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("取消后目标文件仍存在：%v", err)
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeAES128KeyRedirect 验证相对地址使用实际列表 URL，跨域密钥跳转不泄漏认证。
func TestDownloadEpisodeAES128KeyRedirect(t *testing.T) {
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	c, f := encryptedDownloadFixture(t, "", map[string]string{
		"/moved/index.m3u8": "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"main.key?sig=private\"\n#EXTINF:1,\na.ts\n#EXT-X-ENDLIST\n",
		"/moved/a.ts":       encryptDownloadFixture(t, key, iv[:], []byte("跳转后的视频")),
		"/public/main.key":  string(key),
	})
	original := f.respond
	f.respond = func(r *http.Request) (int, string) {
		if r.URL.Path == "/show/index.m3u8" || r.URL.Path == "/moved/main.key" {
			return http.StatusFound, ""
		}
		return original(r)
	}
	f.headers = func(r *http.Request) http.Header {
		switch r.URL.Path {
		case "/show/index.m3u8":
			return http.Header{"Location": {"https://cdn.example.test/moved/index.m3u8"}}
		case "/moved/main.key":
			return http.Header{"Location": {"https://key.example.test/public/main.key"}}
		}
		return nil
	}
	dst := filepath.Join(t.TempDir(), "episode.ts")
	if err := c.DownloadEpisode(context.Background(), "42:1", dst, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "跳转后的视频" {
		t.Fatalf("跳转下载结果=%q 错误=%v", got, err)
	}
	seenKey := false
	for _, req := range f.requests {
		if req.URL.Host == "key.example.test" {
			seenKey = true
			if req.Header.Get("x-cdn-auth") != "" || req.Header.Get("x-cdn-app") != "" || req.Header.Get("Authorization") != "" {
				t.Fatal("跨域密钥请求泄漏了分集认证")
			}
		}
	}
	if !seenKey {
		t.Fatal("没有请求跳转后的公开密钥")
	}
	assertDownloadScratchEmpty(t, c)
}

// TestDownloadEpisodeAES128LaterKeyFailure 验证首段已写入后换钥失败也不会发布半成品。
func TestDownloadEpisodeAES128LaterKeyFailure(t *testing.T) {
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	for _, cancelKey := range []bool{false, true} {
		t.Run(map[bool]string{false: "密钥请求失败", true: "密钥请求取消"}[cancelKey], func(t *testing.T) {
			c, f := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"first.key\",IV=0x0\n#EXTINF:1,\na.ts\n#EXT-X-KEY:METHOD=AES-128,URI=\"second.key\"\n#EXTINF:1,\nb.ts\n#EXT-X-ENDLIST\n", map[string]string{
				"/show/first.key": string(key),
				"/show/a.ts":      encryptDownloadFixture(t, key, iv[:], []byte("已完成首段")),
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			original := f.respond
			f.respond = func(r *http.Request) (int, string) {
				if cancelKey && r.URL.Path == "/show/second.key" {
					cancel()
				}
				return original(r)
			}
			dst := filepath.Join(t.TempDir(), "episode.ts")
			var done int64
			err := c.DownloadEpisode(ctx, "42:1", dst, func(d, total int64) { done = d })
			if done != 1 {
				t.Fatalf("未在已写入首段后失败，进度=%d 错误=%v", done, err)
			}
			if cancelKey {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("密钥请求取消错误=%v", err)
				}
			} else {
				var coded *Error
				if !errors.As(err, &coded) || coded.Code != "HG_DOWNLOAD_KEY_FETCH" || strings.Contains(err.Error(), "https://") {
					t.Fatalf("密钥请求失败错误=%v", err)
				}
			}
			if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("密钥请求失败发布了目标文件：%v", err)
			}
			assertDownloadScratchEmpty(t, c)
		})
	}
}

// TestDownloadEpisodeAES128KeyWithoutExtension 验证明确的密钥请求不依赖 URI 扩展名携带同源认证。
func TestDownloadEpisodeAES128KeyWithoutExtension(t *testing.T) {
	key := []byte("0123456789abcdef")
	var iv [aes.BlockSize]byte
	for _, keyPath := range []string{"material.bin", "key?id=42"} {
		t.Run(keyPath, func(t *testing.T) {
			c, f := encryptedDownloadFixture(t, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\""+keyPath+"\"\n#EXTINF:1,\na.ts\n#EXT-X-ENDLIST\n", map[string]string{
				"/show/material.bin": string(key),
				"/show/key":          string(key),
				"/show/a.ts":         encryptDownloadFixture(t, key, iv[:], []byte("带认证的密钥")),
			})
			original := f.respond
			f.respond = func(r *http.Request) (int, string) {
				if (r.URL.Path == "/show/material.bin" || r.URL.Path == "/show/key") && r.Header.Get("x-cdn-auth") != "fixture-auth" {
					return http.StatusForbidden, "missing auth"
				}
				return original(r)
			}
			dst := filepath.Join(t.TempDir(), "episode.ts")
			if err := c.DownloadEpisode(context.Background(), "42:1", dst, nil); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dst)
			if err != nil || string(got) != "带认证的密钥" {
				t.Fatalf("下载结果=%q 错误=%v", got, err)
			}
			assertDownloadScratchEmpty(t, c)
		})
	}
}

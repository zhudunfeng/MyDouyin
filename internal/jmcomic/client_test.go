package jmcomic

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// testTransport 将所有请求限制在内存样例中。
type testTransport func(*http.Request) (*http.Response, error)

// RoundTrip 执行离线响应函数。
func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// response 构造保留请求地址的 HTML 响应。
func response(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// TestRedirectSessionCookiesAndImageReferer 验证根入口分流 Cookie、最终来源及正文查询不被改写。
func TestRedirectSessionCookiesAndImageReferer(t *testing.T) {
	var raw bytes.Buffer
	_ = png.Encode(&raw, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
	var seenImage bool
	c, err := New(Config{Routes: []Route{{Name: "入口", URL: "https://entry.example"}}, Shunt: 4, HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "entry.example" {
			if r.URL.Query().Get("shunt") != "4" {
				t.Error("分流未访问根入口")
			}
			resp := response(r, "")
			resp.StatusCode = 302
			resp.Header.Set("Location", "https://content.example/")
			return resp, nil
		}
		if r.URL.Path == "/" {
			resp := response(r, "入口")
			resp.Header.Add("Set-Cookie", "route=4; Path=/")
			return resp, nil
		}
		if r.URL.Path == "/photo/123" {
			if cookie, err := r.Cookie("route"); err != nil || cookie.Value != "4" {
				t.Error("未保留根入口 Cookie")
			}
			return response(r, `<meta property="og:url" content="https://content.example/photo/123"><title>正文 | 样例</title><script>var scramble_id=220980;var series_id=123;var page_arr=["00001.png"];</script><img src="https://images.example/media/albums/blank.png">`), nil
		}
		if r.URL.Host == "images.example" {
			resp := response(r, "")
			resp.StatusCode = 302
			resp.Header.Set("Location", "https://cdn.example/final.png?signature=ok")
			return resp, nil
		}
		seenImage = true
		if r.Header.Get("Referer") != "https://content.example/" {
			t.Errorf("正文来源未采用内容根: %s", r.Header.Get("Referer"))
		}
		if r.URL.Query().Get("shunt") != "" || r.URL.Query().Get("signature") != "ok" {
			t.Errorf("正文查询被改写: %s", r.URL.RawQuery)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw.Bytes())), Request: r}, nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.Photo(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Image(context.Background(), p.Images[0]); err != nil {
		t.Fatal(err)
	}
	if !seenImage {
		t.Fatal("正文没有进入真实下载链路")
	}
}

// TestParseIgnoresNonContentNodes 验证广告图片和收藏控件不会污染正文域及章节目录。
func TestParseIgnoresNonContentNodes(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/photo/123")
	photo := `<meta property="og:url" content="https://catalog.example/photo/123"><title>中性章节 | 样例</title><script>var scramble_id=220980;var series_id=123;var page_arr=["00001.jpg"];</script><img data-original="https://ads.example/ad.jpg"><img src="https://images.example/media/albums/blank.jpg">`
	p, err := parsePhoto([]byte(photo), base, "123")
	if err != nil {
		t.Fatal(err)
	}
	if p.Images[0].URL != "https://images.example/media/photos/123/00001.jpg" {
		t.Fatalf("非正文图片污染域名: %s", p.Images[0].URL)
	}
	a, err := parseAlbum([]byte(`<h1 id="book-name">中性作品</h1><button data-album="456">收藏</button><a data-album="456">第2話 后章</a><a data-album="123">第1話 首章</a>`), base, "123")
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Chapters) != 2 || a.Chapters[1].ID != "456" {
		t.Fatalf("非章节控件污染目录: %+v", a.Chapters)
	}
}

// TestSpecificRequestErrors 验证 HTTP 包装不会吞掉明确的目标错误码。
func TestSpecificRequestErrors(t *testing.T) {
	c, _ := New(Config{HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		return nil, failure("JM_TARGET_PRIVATE", "测试拒绝目标")
	})}})
	_, err := c.List(context.Background(), Query{})
	if err == nil || !strings.Contains(err.Error(), "JM_TARGET_PRIVATE") {
		t.Fatalf("错误码丢失: %v", err)
	}
}

// TestListSearchAndShunt 验证搜索分页和分流完整传递且不访问外网。
func TestListSearchAndShunt(t *testing.T) {
	var seen string
	c, err := New(Config{Routes: []Route{{Name: "测试", URL: "https://catalog.example"}}, Shunt: 3, HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/" {
			return response(r, "入口"), nil
		}
		seen = r.URL.String()
		return response(r, `<div class="well well-sm"><span class="text-white">81</span> 搜尋結果<div class="row"><div class="col"><a href="/album/123/" title="测试作品"><img data-original="https://images.example/cover.jpg"></a><div class="title-truncate tags"><a>测试</a></div></div></div><a rel="next" href="?page=3">下一页</a><div class="row"></div></div>`), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.List(context.Background(), Query{Text: "测试", Page: 2, MainTag: 1, Category: "doujin", Subcategory: "CG", Order: "mr", Time: "a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"/search/photos/doujin/sub/CG?", "page=2", "main_tag=1", "shunt=3", "o=mr", "t=a", "search_query="} {
		if !strings.Contains(seen, part) {
			t.Fatalf("未传递 %s: %s", part, seen)
		}
	}
	if len(p.Items) != 1 || p.Items[0].ID != "123" || !p.HasMore {
		t.Fatalf("分页结果错误: %+v", p)
	}
	before := c.Configuration()
	if err := c.SetRoutes([]Route{{Name: "非法", URL: "http://localhost"}}, "", 1); err == nil {
		t.Fatal("非法配置被接受")
	}
	if c.Configuration().CurrentURL != before.CurrentURL {
		t.Fatal("校验失败污染配置")
	}
}

// TestAlbumPhotoAndInvalidPage 验证 Base64 详情、章节顺序和非内容页错误。
func TestAlbumPhotoAndInvalidPage(t *testing.T) {
	album := `<span class="number">编号：JM123</span><h1 id="book-name">测试作品</h1><span itemprop="author" data-type="author"><a>作者</a></span><ul><li data-album="456">第2話 后章</li><li data-album="123">第1話 首章</li></ul>`
	c, err := New(Config{HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/":
			return response(r, "入口"), nil
		case "/album/123":
			return response(r, `const html = base64DecodeUtf8("`+base64.StdEncoding.EncodeToString([]byte(album))+`")`), nil
		case "/photo/123":
			return response(r, `<meta property="og:url" content="https://catalog.example/photo/123"><title>首章 | 测试</title><script>var scramble_id = 220980; var series_id = 123; var page_arr = ["00002.webp","00001.jpg"];</script><img src="https://images.example/media/albums/blank.jpg">`), nil
		default:
			return response(r, `<title>验证访问</title>`), nil
		}
	})}})
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.Album(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if a.Title != "测试作品" || len(a.Chapters) != 2 || a.Chapters[0].ID != "123" {
		t.Fatalf("详情错误: %+v", a)
	}
	p, err := c.Photo(context.Background(), "123")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Images) != 2 || !strings.HasSuffix(p.Images[0].URL, "/123/00002.webp") {
		t.Fatalf("图片次序错误: %+v", p)
	}
	if _, err = c.List(context.Background(), Query{}); err == nil {
		t.Fatal("验证页被当作空列表")
	}
}

// TestLibraryRoundTripAndFailedWrite 验证收藏与续读持久化及保存失败的原子性。
func TestLibraryRoundTripAndFailedWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "library.json")
	l, err := OpenLibrary(path)
	if err != nil {
		t.Fatal(err)
	}
	a := Album{ID: "123", Title: "测试作品"}
	if err = l.SetFavorite(a, true); err != nil {
		t.Fatal(err)
	}
	if err = l.SetProgress(a, Progress{ChapterID: "456", Page: 3}); err != nil {
		t.Fatal(err)
	}
	l, err = OpenLibrary(path)
	if err != nil {
		t.Fatal(err)
	}
	e, ok := l.Entry("123")
	if !ok || !e.Favorite || e.Progress.Page != 3 || e.Progress.ChapterID != "456" {
		t.Fatalf("持久化失败: %+v", e)
	}
	if err = l.SetFavorite(a, false); err != nil {
		t.Fatal(err)
	}
	if l.IsFavorite("123") {
		t.Fatal("取消收藏无效")
	}
	l.path = filepath.Join(path, "bad.json")
	if err = l.SetFavorite(a, true); err == nil {
		t.Fatal("无效书架写入路径未返回错误")
	}
	if l.IsFavorite(a.ID) {
		t.Fatal("失败的收藏写入污染内存状态")
	}
	_ = fmt.Sprint(l.Entries(false))
}

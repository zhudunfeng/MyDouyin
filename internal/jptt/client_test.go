package jptt_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"douyin/internal/jptt"
	"douyin/internal/tvbox"
)

// roundTripFunc 让离线响应通过公开 HTTPClient 边界注入。
type roundTripFunc func(*http.Request) (*http.Response, error)

// RoundTrip 执行本地构造的响应函数，禁止访问外部网络。
func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// htmlResponse 创建不依赖真实站点的 HTML 响应。
func htmlResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// newClient 使用离线传输创建独立客户端。
func newClient(t *testing.T, base string, fn roundTripFunc) *jptt.Client {
	t.Helper()
	c, err := jptt.New(jptt.Config{BaseURL: base, Routes: []jptt.Route{{Name: "测试", URL: base}, {Name: "备用", URL: "https://backup.example/cn"}}, HTTPClient: &http.Client{Transport: fn}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSearchUsesV2CardsAndLanguagePath 验证真实列表调用及语言路径不会重复。
func TestSearchUsesV2CardsAndLanguagePath(t *testing.T) {
	c := newClient(t, "https://video.example/cn/", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/cn/search" || r.URL.Query().Get("idx") != "2" || r.URL.Query().Get("kw") != "中文 代码" || r.URL.Query().Get("sort") != "1" {
			t.Errorf("错误搜索地址：%s", r.URL)
		}
		if r.Header.Get("User-Agent") == "" || r.Header.Get("Referer") != "https://video.example/cn/" {
			t.Errorf("缺少匹配页面请求头：%v", r.Header)
		}
		return htmlResponse(r, 200, `<div class="oneVideo"><a href="/cn/watch/ABC-123?from=list"><img class="card-img-top" alt=" 测试影片 " src="//images.example/cover.jpg"></a><span class="p_duration">12:34</span><span class="views">1234次</span></div><a href="/cn/search?idx=3&kw=x&sort=1">3</a>`), nil
	})
	p, err := c.Search(context.Background(), c.Site(), "中文 代码", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.Items[0].ID != "ABC-123" || p.Items[0].Title != "测试影片" || p.Items[0].CoverURL != "https://images.example/cover.jpg" || p.Items[0].Remarks != "12:34 · 1234次" || p.Items[0].SiteKey != "jptt" || !p.HasMore || p.PageCount != 3 {
		t.Fatalf("列表转换错误：%+v", p)
	}
	if c.Site().Key != "jptt" || !c.Site().CanSearch() {
		t.Fatal("站点未启用搜索")
	}
}

// TestDetailAndPlayResolveFreshMedia 验证卡片详情、元数据优先级和每次播放刷新签名。
func TestDetailAndPlayResolveFreshMedia(t *testing.T) {
	requests := 0
	c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/cn/search" {
			return htmlResponse(r, 200, `<div class="oneVideo"><a href="/cn/watch/ABC-123"><img class="card-img-top" alt="卡片标题" src="/card.jpg"></a></div>`), nil
		}
		if r.URL.Path != "/cn/watch/ABC-123" {
			t.Fatalf("详情没有采用卡片链接：%s", r.URL)
		}
		requests++
		return htmlResponse(r, 200, fmt.Sprintf(`<title>页面标题</title><meta name="description" content="简介"><video poster="/poster.jpg"><source src="https://cdn.example/fallback.m3u8"><source data-src="//cdn.example/master.m3u8?sig=%d" data-poster="/secondary.jpg"></video><div class="tags"><a>标签一</a><a>标签二</a></div><div class="publisher">发行商</div><div class="p_date">2026-12-05</div>`, requests)), nil
	})
	page, err := c.Search(context.Background(), c.Site(), "ABC", 1)
	if err != nil {
		t.Fatal(err)
	}
	d, err := c.Detail(context.Background(), c.Site(), page.Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Vod.ID != "ABC-123" || d.Vod.Title != "卡片标题" || d.Vod.Content != "简介" || d.Vod.CoverURL != "https://video.example/poster.jpg" || d.Vod.Director != "发行商" || d.Vod.TypeName != "标签一 / 标签二" || d.Vod.Year != "2026" || len(d.Routes) != 1 || d.Routes[0].Episodes[0].URL != "ABC-123" {
		t.Fatalf("详情转换错误：%+v", d)
	}
	p, err := c.Play(context.Background(), c.Site(), d.Routes[0].Flag, d.Routes[0].Episodes[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	if p.URL != "https://cdn.example/master.m3u8?sig=2" || p.Headers["Referer"] != "https://video.example/cn/watch/ABC-123" || p.Headers["User-Agent"] == "" || p.Parse || p.Format != "m3u8" {
		t.Fatalf("播放转换错误：%+v", p)
	}
	var _ tvbox.Service = c
}

// TestRouteValidationIsAtomic 验证非法或重复线路不会损坏当前配置。
func TestRouteValidationIsAtomic(t *testing.T) {
	c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) { t.Fatal("配置不应联网"); return nil, nil })
	cases := []struct{ name, url, code string }{{"HTTP", "http://video.example", "JPTT_ROUTE_URL"}, {"私网", "https://127.0.0.1", "JPTT_ROUTE_URL"}, {"语言路径", "https://video.example/other", "JPTT_ROUTE_PATH"}, {"凭据", "https://u:p@video.example", "JPTT_ROUTE_URL"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := c.SetRoutes([]jptt.Route{{Name: "无效", URL: tc.url}}, tc.url)
			assertCode(t, err, tc.code)
			if c.CurrentURL() != "https://video.example" || len(c.Routes()) != 2 {
				t.Fatal("失败改变了线路")
			}
		})
	}
	assertCode(t, c.SetRoutes([]jptt.Route{{Name: "一", URL: "https://video.example"}, {Name: "二", URL: "https://video.example/"}}, "https://video.example"), "JPTT_ROUTE_DUPLICATE")
	assertCode(t, c.SetRoute("https://unknown.example"), "JPTT_ROUTE_UNKNOWN")
	if err := c.SetRoute("https://backup.example/cn/"); err != nil {
		t.Fatal(err)
	}
	if c.CurrentURL() != "https://backup.example/cn" {
		t.Fatal(c.CurrentURL())
	}
	routes := c.Routes()
	routes[0].URL = "changed"
	if c.Routes()[0].URL == "changed" {
		t.Fatal("线路副本影响客户端")
	}
}

// assertCode 校验调用方可识别的独立错误码。
func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var typed *jptt.Error
	if !errors.As(err, &typed) || typed.Code != code {
		t.Fatalf("期望 %s，得到 %v", code, err)
	}
}

// TestStatusChallengeAndEmptyAreDistinct 验证失败不能伪装成空结果。
func TestStatusChallengeAndEmptyAreDistinct(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body, code string
	}{
		{"拒绝", 403, "forbidden", "JPTT_HTTP_FORBIDDEN"}, {"限流", 429, "rate limited", "JPTT_HTTP_RATE_LIMIT"},
		{"验证", 200, `<title>Just a moment...</title><div id="cf-chl-widget">verify you are human</div>`, "JPTT_CHALLENGE"},
		{"模板变化", 200, `<html><body><h1>欢迎</h1></body></html>`, "JPTT_LIST_PARSE"},
		{"损坏卡片", 200, `<div class="oneVideo"><a href="javascript:bad">无效</a></div>`, "JPTT_LIST_PARSE"},
		{"明确空列表", 200, `<form action="/cn/search"><input name="kw"></form><div>没有找到相关视频</div>`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) { return htmlResponse(r, tc.status, tc.body), nil })
			p, err := c.Search(context.Background(), c.Site(), "x", 1)
			if tc.code != "" {
				assertCode(t, err, tc.code)
				return
			}
			if err != nil || len(p.Items) != 0 || p.HasMore {
				t.Fatalf("明确空结果错误：%+v %v", p, err)
			}
		})
	}
}

// TestRouteSnapshotDoesNotAcceptLateCards 验证切线后在途请求保留来源且不能污染新线路详情。
func TestRouteSnapshotDoesNotAcceptLateCards(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "video.example" {
			once.Do(func() { close(started) })
			<-release
			return htmlResponse(r, 200, `<div class="oneVideo"><a href="/old/ABC-123"><img class="card-img-top" alt="旧"></a></div>`), nil
		}
		if r.URL.Path == "/cn/search" {
			return htmlResponse(r, 200, `<div class="oneVideo"><a href="/new/ABC-123"><img class="card-img-top" alt="新"></a></div>`), nil
		}
		if r.URL.Path != "/new/ABC-123" || r.Header.Get("Referer") != "https://backup.example/cn/" {
			t.Errorf("新线路串用了旧卡片或凭据：%s %v", r.URL, r.Header)
		}
		return htmlResponse(r, 200, `<video><source src="https://cdn.example/fresh.m3u8"></video>`), nil
	})
	done := make(chan error, 1)
	go func() { _, err := c.Search(context.Background(), c.Site(), "old", 1); done <- err }()
	<-started
	if err := c.SetRoute("https://backup.example/cn"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	p, err := c.Play(context.Background(), c.Site(), "jptt", "ABC-123")
	if err != nil || p.Headers["Referer"] != "https://backup.example/new/ABC-123" {
		t.Fatalf("切线后的播放错误：%+v %v", p, err)
	}
}

// TestPageSizeAndSortsFollowV2 验证三个排序频道与每页六十张卡片的下一页提示。
func TestPageSizeAndSortsFollowV2(t *testing.T) {
	var body strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&body, `<div class="oneVideo"><a href="/cn/watch/CODE-%d"><img class="card-img-top" alt="影片%d"></a></div>`, i, i)
	}
	requestedSort := "1"
	c := newClient(t, "https://video.example/cn", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/cn/search" || r.URL.Query().Get("sort") != requestedSort {
			t.Errorf("排序请求错误：%s", r.URL)
		}
		return htmlResponse(r, 200, body.String()), nil
	})
	for _, sort := range []string{"1", "2", "6"} {
		requestedSort = sort
		p, err := c.Category(context.Background(), c.Site(), sort, 1, nil)
		if err != nil || !p.HasMore || len(p.Items) != 60 || p.PageCount != 0 {
			t.Fatalf("六十张卡片分页错误：%+v %v", p, err)
		}
	}
	requestedSort = "1"
	home, err := c.Home(context.Background(), c.Site())
	if err != nil || len(home.Categories) != 3 || len(home.Items) != 60 {
		t.Fatalf("首页数据错误：%+v %v", home, err)
	}
	if _, ok := any(c).(tvbox.CineService); ok {
		t.Fatal("JPTT 不应提升额外影院能力")
	}
	if _, ok := any(c).(tvbox.CompanionService); ok {
		t.Fatal("JPTT 不应提升 T3 能力")
	}
}

// TestCookieStaysOnConfiguredPageOrigin 验证媒体 CDN 和跨线路页面不会继承用户会话。
func TestCookieStaysOnConfiguredPageOrigin(t *testing.T) {
	httpClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		want := ""
		if r.URL.Host == "video.example" {
			want = "session=fixture"
		}
		if r.Header.Get("Cookie") != want || r.Header.Get("User-Agent") != "fixture-browser" {
			t.Errorf("请求身份跨域泄露：host=%s", r.URL.Host)
		}
		if r.URL.Path == "/cover.jpg" {
			return htmlResponse(r, 200, "image"), nil
		}
		return htmlResponse(r, 200, `<div class="oneVideo"><a href="/cn/watch/ABC-123"><img class="card-img-top" alt="影片"></a></div>`), nil
	})}
	c, err := jptt.New(jptt.Config{BaseURL: "https://video.example", Routes: []jptt.Route{{Name: "主", URL: "https://video.example"}, {Name: "备", URL: "https://backup.example"}}, Cookie: "session=fixture", UserAgent: "fixture-browser", HTTPClient: httpClient})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Search(context.Background(), c.Site(), "", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FetchImage(context.Background(), "https://cdn.example/cover.jpg", map[string]string{"Cookie": "must-not-forward"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRoute("https://backup.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Search(context.Background(), c.Site(), "", 1); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://cdn.example/media.m3u8", nil)
	req.Header.Set("Cookie", "must-not-forward")
	resp, err := c.MediaClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// TestDetailFallbackAndSafety 验证 source[src] 回退、相对地址与独立媒体错误。
func TestDetailFallbackAndSafety(t *testing.T) {
	cases := []struct{ name, body, code string }{
		{"回退", `<title>页面标题</title><img class="card-img-top" src="/fallback.jpg"><video><source src="/media/fallback.m3u8"></video>`, ""},
		{"缺少媒体", `<video></video>`, "JPTT_MEDIA_MISSING"},
		{"私网媒体", `<video><source data-src="https://192.168.1.1/video.m3u8"></video>`, "JPTT_MEDIA_URL"},
		{"非安全协议", `<video><source data-src="http://cdn.example/video.m3u8"></video>`, "JPTT_MEDIA_URL"},
		{"无播放器", `<title>页面变更</title>`, "JPTT_DETAIL_PARSE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, "https://video.example/cn", func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/cn/search" {
					return htmlResponse(r, 200, `<div class="oneVideo"><a href="https://video.example/cn/watch/ABC-123"><img class="card-img-top" alt="影片"></a></div>`), nil
				}
				return htmlResponse(r, 200, tc.body), nil
			})
			p, err := c.Play(context.Background(), c.Site(), "jptt", "ABC-123")
			if tc.code != "" {
				assertCode(t, err, tc.code)
				return
			}
			if err != nil || p.URL != "https://video.example/media/fallback.m3u8" {
				t.Fatalf("相对媒体回退错误：%+v %v", p, err)
			}
		})
	}
}

// TestSearchKeepsUntitledCards 验证无标题的合法卡片仍可搜索并从详情补全标题。
func TestSearchKeepsUntitledCards(t *testing.T) {
	for _, image := range []string{`<img class="card-img-top" src="/cover.jpg">`, `<img class="card-img-top" alt="" src="/cover.jpg">`} {
		t.Run(image, func(t *testing.T) {
			c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/cn/search" {
					return htmlResponse(r, 200, `<div class="oneVideo"><a href="/cn/watch/ABC-123">`+image+`</a></div>`), nil
				}
				return htmlResponse(r, 200, `<title>详情补全标题</title><video><source src="https://cdn.example/main.m3u8"></video>`), nil
			})
			p, err := c.Search(context.Background(), c.Site(), "ABC", 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Items) != 1 || p.Items[0].ID != "ABC-123" || p.Items[0].Title != "ABC-123" || p.Items[0].CoverURL != "https://video.example/cover.jpg" {
				t.Fatalf("合法无标题卡片被丢弃：%+v", p)
			}
			d, err := c.Detail(context.Background(), c.Site(), p.Items[0].ID)
			if err != nil || d.Vod.Title != "详情补全标题" {
				t.Fatalf("详情未补全无标题卡片：%+v %v", d, err)
			}
		})
	}
}

// TestPlayPrefersDataSourceAcrossVideos 验证全页面主视频优先于前置预览且海报仍遵守 v2 优先级。
func TestPlayPrefersDataSourceAcrossVideos(t *testing.T) {
	c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/cn/search" {
			return htmlResponse(r, 200, `<div class="oneVideo"><a href="/cn/watch/ABC-123"><img class="card-img-top" alt="影片"></a></div>`), nil
		}
		return htmlResponse(r, 200, `<video poster="/first-poster.jpg"><source src="https://cdn.example/preview.m3u8"></video><img class="card-img-top" src="/card-poster.jpg"><video poster="/main-poster.jpg"><source data-src="https://cdn.example/main.m3u8" data-poster="/source-poster.jpg"></video>`), nil
	})
	p, err := c.Play(context.Background(), c.Site(), "jptt", "ABC-123")
	if err != nil || p.URL != "https://cdn.example/main.m3u8" {
		t.Fatalf("播放未采用全页面 data-src 主视频：%+v %v", p, err)
	}
	d, err := c.Detail(context.Background(), c.Site(), "ABC-123")
	if err != nil || d.Vod.CoverURL != "https://video.example/first-poster.jpg" {
		t.Fatalf("媒体选择改变了首个 video 海报优先级：%+v %v", d, err)
	}
}

package huangguo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"douyin/internal/hg"
)

// fixtureTransport 用内存响应记录真实客户端发送的请求，避免触网。
type fixtureTransport struct {
	mu       sync.Mutex                        // 保护请求记录。
	requests []*http.Request                   // 已发送的请求副本。
	respond  func(*http.Request) (int, string) // 按 URL 提供公开协议夹具。
	headers  func(*http.Request) http.Header   // 按请求补充重定向等响应头。
}

// RoundTrip 记录请求并返回受控响应。
func (f *fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Clone(r.Context()))
	f.mu.Unlock()
	status, body := f.respond(r)
	headers := http.Header{"Content-Type": {"text/html"}}
	if f.headers != nil {
		for k, values := range f.headers(r) {
			headers[k] = values
		}
	}
	return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// fixtureClient 创建不触网的黄果客户端。
func fixtureClient(t *testing.T, f *fixtureTransport) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: "https://one.example.test", Routes: []Route{{Name: "一", URL: "https://one.example.test"}, {Name: "二", URL: "https://two.example.test"}}, HTTPClient: &http.Client{Transport: f}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// detailFixture 构造 UAV 使用的原始公开 JSON 与真实分集锚点。
func detailFixture(source string) string {
	return fmt.Sprintf(`<script id="videoInitialData" type="application/json">{"id":"42","ep":1,"title":"测试短剧","videoSrc":%q,"videoApi":"","videoKey":"","videoIv":"","cdnM3u8Enabled":true,"cdnOtherEnabled":false,"cdnAuthKey":"x-cdn-auth","cdnAuthValue":"fixture-auth","cdnApp":"150"}</script><script type="application/ld+json">{"@graph":[{"@type":"WebPage","dateModified":"2026-11-03T01:02:03+08:00","description":"简介"}]}</script><div data-web-play><a class="hg-web-play__ep" data-ep-id="1" href="/video/42/">1</a><span class="hg-web-play__ep" data-ep-id="2">2</span><a class="hg-web-play__ep" data-ep-id="3" href="/video/42/ep-3/">3</a><a class="hg-web-play__ep" data-ep-id="4" href="/video/42/ep-9/">错误编号</a><a class="hg-web-play__ep" data-ep-id="1" href="/video/999/">推荐</a></div>`, source)
}

// TestPublicListingAndEpisodes 验证搜索建议、非当前面板和未发布集不会进入目录。
func TestPublicListingAndEpisodes(t *testing.T) {
	card := func(id string) string {
		return `<div class="hg-drama-card"><a class="hg-drama-card__cover-link" href="/video/` + id + `/"></a><h3 class="hg-drama-card__title"><a>测试短剧</a></h3><span data-ep-at="1793629019"></span></div>`
	}
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.Path == "/video/42/" {
			return 200, detailFixture("https://cdn.example.test/show/index.m3u8")
		}
		return 200, `<aside>` + card("99") + `</aside><main><section class="hg-list-page"><div class="hg-card-grid" data-channel-panel="latest">` + card("42") + card("42") + `</div><div class="hg-card-grid" data-channel-panel="hot">` + card("98") + `</div></section></main>`
	}}
	c := fixtureClient(t, f)
	p, err := c.Discover(context.Background(), "短剧", "")
	if err != nil || len(p.Items) != 1 || p.Items[0].ID != "42" || p.Items[0].CoverURL != "" {
		t.Fatalf("列表=%+v 错误=%v", p, err)
	}
	eps, err := c.ListEpisodes(context.Background(), "42")
	if err != nil || len(eps) != 2 || eps[0].ID != "42:1" || eps[1].ID != "42:3" || eps[1].Index != 3 {
		t.Fatalf("分集=%+v 错误=%v", eps, err)
	}
	s, err := c.GetSeries(context.Background(), "42")
	if err != nil || s.Title != "测试短剧" || s.Abstract != "简介" || s.EpisodeCount != 2 || s.PublishAt.Format("2006-01-02") != "2026-11-03" {
		t.Fatalf("详情=%+v 错误=%v", s, err)
	}
}

// TestListingCoverUsesPublicImageMetadata 验证列表卡片的普通封面地址会随系列返回。
func TestListingCoverUsesPublicImageMetadata(t *testing.T) {
	f := &fixtureTransport{respond: func(*http.Request) (int, string) {
		return 200, `<main><section class="hg-list-page"><div class="hg-card-grid"><div class="hg-drama-card"><a class="hg-drama-card__cover-link" href="/video/42/"><img data-src="/images/42.webp" alt="测试短剧"></a><h3 class="hg-drama-card__title"><a>测试短剧</a></h3></div></div></section></main>`
	}}
	p, err := fixtureClient(t, f).Discover(context.Background(), "短剧", "")
	if err != nil || len(p.Items) != 1 || p.Items[0].CoverURL != "https://one.example.test/images/42.webp" {
		t.Fatalf("列表封面=%+v 错误=%v", p.Items, err)
	}
}

// TestDetailCoverUsesInitialDataAndImageProxy 验证详情封面与带来源头的图片代理。
func TestDetailCoverUsesInitialDataAndImageProxy(t *testing.T) {
	requests := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.Path == "/video/42/" {
			return 200, strings.Replace(detailFixture(""), `"title":"测试短剧"`, `"title":"测试短剧","thumbnail":"/images/42.jpg"`, 1)
		}
		return 200, "cover-bytes"
	}, headers: func(r *http.Request) http.Header {
		if r.URL.Path == "/images/42.jpg" {
			return http.Header{"Content-Type": {"image/jpeg"}}
		}
		return nil
	}}
	c := fixtureClient(t, requests)
	s, err := c.GetSeries(context.Background(), "42")
	if err != nil || s.CoverURL != "https://one.example.test/images/42.jpg" {
		t.Fatalf("详情封面=%+v 错误=%v", s, err)
	}
	data, err := c.Image(context.Background(), s.CoverURL)
	if err != nil || string(data) != "cover-bytes" {
		t.Fatalf("图片代理=%q 错误=%v", data, err)
	}
	last := requests.requests[len(requests.requests)-1]
	if last.Header.Get("Referer") != "https://one.example.test/" {
		t.Fatalf("图片来源头=%q", last.Header.Get("Referer"))
	}
}

// TestImageRejectsPrivateURL 验证封面代理不会访问内网或本机地址。
func TestImageRejectsPrivateURL(t *testing.T) {
	c := fixtureClient(t, &fixtureTransport{respond: func(*http.Request) (int, string) { return 200, "unused" }})
	if _, err := c.Image(context.Background(), "https://127.0.0.1/cover.jpg"); err == nil {
		t.Fatal("内网封面地址未被拒绝")
	}
}

// TestFreshPlaybackAndScopedHeaders 验证每次播放重新解析，且 CDN 凭据不跨域或跨资源泄漏。
func TestFreshPlaybackAndScopedHeaders(t *testing.T) {
	posts := 0
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/playback") {
			posts++
			body, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || string(body) != "{}" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "https://one.example.test/video/42/" {
				t.Errorf("播放请求=%s %s %v", r.Method, body, r.Header)
			}
			return 200, fmt.Sprintf(`{"status":1,"data":{"id":42,"ep":1,"manifest_method":"GET","streams":{"main":"https://cdn.example.test/show/index.m3u8?sig=%d"},"cdn":{"m3u8Enabled":true,"otherEnabled":false,"authKey":"x-cdn-auth","authValue":"fixture-auth","app":"150"}}}`, posts)
		}
		if strings.HasPrefix(r.URL.Path, "/video/") {
			return 200, detailFixture("")
		}
		return 200, "#EXTM3U\n"
	}}
	c := fixtureClient(t, f)
	p1, e1 := c.ResolvePlayback(context.Background(), "42:1")
	p2, e2 := c.ResolvePlayback(context.Background(), "42:1")
	if e1 != nil || e2 != nil || len(p1.Streams) != 1 || p1.Streams[0].URL == p2.Streams[0].URL || posts != 2 {
		t.Fatalf("播放=%+v/%+v 错误=%v/%v 次数=%d", p1, p2, e1, e2, posts)
	}
	for _, tc := range []struct {
		url  string
		auth string
	}{
		{"https://cdn.example.test/show/index.m3u8", "fixture-auth"},
		{"https://cdn.example.test/show/seg.ts", ""},
		{"https://cdn.example.test/show/key.key", ""},
		{"https://other.example.test/show/index.m3u8", ""},
	} {
		r, _ := http.NewRequest("GET", tc.url, nil)
		r.Header.Set("x-cdn-auth", "wrong")
		resp, err := c.MediaClient().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		got := f.requests[len(f.requests)-1]
		if got.Header.Get("x-cdn-auth") != tc.auth {
			t.Errorf("资源=%s 认证=%q", tc.url, got.Header.Get("x-cdn-auth"))
		}
	}
}

// TestInvalidPlaybackRejected 验证上游身份、私有源和 CDN 头异常均失败关闭。
func TestInvalidPlaybackRejected(t *testing.T) {
	for _, body := range []string{
		`{"status":1,"data":{"id":43,"ep":1,"manifest_method":"GET","streams":{"main":"https://cdn.example.test/a.m3u8"},"cdn":{}}}`,
		`{"status":1,"data":{"id":42,"ep":1,"manifest_method":"POST","streams":{"main":"https://cdn.example.test/a.m3u8"},"cdn":{}}}`,
		`{"status":1,"data":{"id":42,"ep":1,"manifest_method":"GET","streams":{"main":"https://127.0.0.1/a.m3u8"},"cdn":{}}}`,
		`{"status":1,"data":{"id":42,"ep":1,"manifest_method":"GET","streams":{"main":"https://cdn.example.test/a.m3u8"},"cdn":{"m3u8Enabled":true,"authKey":"Authorization","authValue":"secret","app":"150"}}}`,
	} {
		f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
			if strings.HasSuffix(r.URL.Path, "/playback") {
				return 200, body
			}
			return 200, detailFixture("")
		}}
		_, err := fixtureClient(t, f).ResolvePlayback(context.Background(), "42:1")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("未拒绝异常源或泄漏凭据：%v", err)
		}
	}
}

// TestManualRouteAndFallback 验证手动选择零请求、失败回退不更改选择。
func TestManualRouteAndFallback(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.Host == "one.example.test" {
			return 503, "down"
		}
		return 200, detailFixture("https://cdn.example.test/show/a.m3u8")
	}}
	c := fixtureClient(t, f)
	if err := c.SetRoute("https://one.example.test/"); err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 0 {
		t.Fatal("手动选择产生了网络请求")
	}
	if _, err := c.GetSeries(context.Background(), "42"); err != nil {
		t.Fatal(err)
	}
	if c.CurrentURL() != "https://one.example.test" || len(f.requests) != 2 {
		t.Fatalf("选择=%s 请求=%d", c.CurrentURL(), len(f.requests))
	}
	for _, bad := range []string{"http://example.test", "https://u:p@example.test", "https://example.test/path", "https://127.0.0.1", "https://example.test?q=1"} {
		if err := c.SetRoute(bad); err == nil {
			t.Errorf("接受非法地址 %s", bad)
		}
	}
}

// TestRefreshRoutesWithoutScript 验证发布页只发现 HTTPS 锚点，不执行脚本。
func TestRefreshRoutesWithoutScript(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		return 200, `<a href="https://mirror.example.test/">备用网址</a><a href="javascript:alert(1)">bad</a><script>fetch('https://untrusted.example.test')</script>`
	}}
	c := fixtureClient(t, f)
	if err := c.SetRoutes([]Route{{Name: "发布", URL: "https://publish.example.test", Kind: "publication"}, {Name: "主", URL: "https://one.example.test"}}, "https://one.example.test"); err != nil {
		t.Fatal(err)
	}
	routes, err := c.RefreshRoutes(context.Background())
	if err != nil || len(routes) != 3 || c.CurrentURL() != "https://one.example.test" {
		t.Fatalf("链路=%+v 错误=%v", routes, err)
	}
	for _, r := range routes {
		if strings.Contains(r.URL, "untrusted") {
			t.Fatal("执行了页面脚本")
		}
	}
}

// TestUnsupportedAndCancellation 验证未实现能力明确返回不支持，请求取消不触网。
func TestUnsupportedAndCancellation(t *testing.T) {
	f := &fixtureTransport{respond: func(*http.Request) (int, string) { return 200, "" }}
	c := fixtureClient(t, f)
	if _, err := c.ShortRank(context.Background(), "", "", ""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("榜单错误=%v", err)
	}
	if _, err := c.ListSeriesComments(context.Background(), "42", ""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("评论错误=%v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := c.GetSeries(ctx, "42"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("取消错误=%v", err)
	}
	if len(f.requests) != 0 {
		t.Fatal("已取消操作仍触网")
	}
	var _ hg.Service = c
}

// TestSearchUsesEscapedPath 验证含中文与斜杠的搜索词仍是单个路径片段。
func TestSearchUsesEscapedPath(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.EscapedPath() != "/search/video/A%20B%2F%E4%B8%AD%E6%96%87/" {
			t.Errorf("请求路径=%s", r.URL.EscapedPath())
		}
		return 200, `<main><section class="hg-list-page"><div class="hg-card-grid"></div></section></main>`
	}}
	c := fixtureClient(t, f)
	if _, err := c.Search(context.Background(), "A B/中文", "", hg.SearchAll); err != nil {
		t.Fatal(err)
	}
}

// TestLineSwitchDiscardsOldInFlightCache 验证切换后旧线路响应不会写回新缓存。
func TestLineSwitchDiscardsOldInFlightCache(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.Host == "one.example.test" {
			close(started)
			<-release
			return 200, detailFixture("https://cdn.example.test/a.m3u8")
		}
		return 200, strings.ReplaceAll(detailFixture("https://cdn.example.test/b.m3u8"), "测试短剧", "新线路短剧")
	}}
	c := fixtureClient(t, f)
	go func() { _, err := c.GetSeries(context.Background(), "42"); done <- err }()
	<-started
	if err := c.SetRoute("https://two.example.test"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s, err := c.GetSeries(context.Background(), "42")
	if err != nil || s.Title != "新线路短剧" {
		t.Fatalf("详情=%+v 错误=%v", s, err)
	}
}

// TestPublicationWithoutAnchorsKeepsRoutes 验证只含脚本的发布页不会替换用户配置。
func TestPublicationWithoutAnchorsKeepsRoutes(t *testing.T) {
	f := &fixtureTransport{respond: func(*http.Request) (int, string) {
		return 200, `<script>window.routes=['https://invented.example.test']</script>`
	}}
	c := fixtureClient(t, f)
	routes := append(c.Routes(), Route{Name: "发布", URL: "https://publish.example.test", Kind: "publication"})
	if err := c.SetRoutes(routes, c.CurrentURL()); err != nil {
		t.Fatal(err)
	}
	after, err := c.RefreshRoutes(context.Background())
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != "HG_ROUTE_DISCOVERY_EMPTY" || len(after) != len(routes) {
		t.Fatalf("链路=%+v 错误=%v", after, err)
	}
}

// TestPlaybackClientSnapshotSurvivesPrefetch 验证下一集预热不覆盖当前播放器的同域认证。
func TestPlaybackClientSnapshotSurvivesPrefetch(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if strings.HasPrefix(r.URL.Path, "/video/43/") {
			body := strings.ReplaceAll(detailFixture("https://cdn.example.test/next/index.m3u8"), "42", "43")
			return 200, strings.ReplaceAll(strings.ReplaceAll(body, "fixture-auth", "next-auth"), `"cdnOtherEnabled":false`, `"cdnOtherEnabled":true`)
		}
		if strings.HasPrefix(r.URL.Path, "/video/") {
			return 200, strings.ReplaceAll(detailFixture("https://cdn.example.test/show/index.m3u8"), `"cdnOtherEnabled":false`, `"cdnOtherEnabled":true`)
		}
		return 200, "#EXTM3U\n"
	}}
	c := fixtureClient(t, f)
	if _, err := c.ResolvePlayback(context.Background(), "42:1"); err != nil {
		t.Fatal(err)
	}
	active := c.MediaClient()
	if _, err := c.ResolvePlayback(context.Background(), "43:1"); err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest("GET", "https://cdn.example.test/show/index.m3u8", nil)
	resp, err := active.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	got := f.requests[len(f.requests)-1]
	if got.Header.Get("x-cdn-auth") != "fixture-auth" {
		t.Fatalf("当前集认证被预热覆盖：%v", got.Header)
	}
	r, _ = http.NewRequest("GET", "https://cdn.example.test/keys/shared.key", nil)
	resp, err = active.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := f.requests[len(f.requests)-1].Header.Get("x-cdn-auth"); got != "fixture-auth" {
		t.Fatalf("当前集跨目录key认证=%s", got)
	}
	// 返回旧预取分集时，必须按该分集身份获取快照，不能采用最后预热的同域凭据。
	r, _ = http.NewRequest("GET", "https://cdn.example.test/keys/shared.key", nil)
	resp, err = c.PlaybackClient("42:1").Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := f.requests[len(f.requests)-1].Header.Get("x-cdn-auth"); got != "fixture-auth" {
		t.Fatalf("旧预取分集认证=%s", got)
	}
}

// TestSanitizeMediaErrors 验证标准库错误包装和任意媒体诊断不会暴露签名信息。
func TestSanitizeMediaErrors(t *testing.T) {
	upstream := &url.Error{Op: "Get", URL: "https://cdn.example.test/a.m3u8?sig=PRIVATE", Err: errors.New("x-cdn-auth=SECRET socket failed")}
	err := SanitizeError(upstream)
	if err == nil || strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("诊断泄漏：%v", err)
	}
	if !errors.Is(err, upstream) {
		t.Fatal("安全错误丢失可识别原因")
	}
	if got := SanitizeError(&url.Error{URL: "https://cdn.example.test/?sig=PRIVATE", Err: context.Canceled}); got != context.Canceled {
		t.Fatalf("取消=%v", got)
	}
	if SanitizeError(nil) != nil {
		t.Fatal("空错误被转为非空")
	}
}

// TestPaginationUsesActualNextPage 验证普通页号链接能加载下一页，且其他分类的翻页不误导当前目录。
func TestPaginationUsesActualNextPage(t *testing.T) {
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		if r.URL.Path == "/ai-duanju/2/" {
			return 200, `<main><section class="hg-list-page"><div class="hg-card-grid"></div><a rel="next" href="/ai-manju/3/">别的分类</a></section></main>`
		}
		return 200, `<main><section class="hg-list-page"><div class="hg-card-grid"></div></section><nav><a href="/ai-duanju/2/">2</a></nav></main>`
	}}
	c := fixtureClient(t, f)
	first, err := c.Discover(context.Background(), "短剧", "")
	if err != nil || !first.HasMore || first.Cursor != "2" {
		t.Fatalf("首页=%+v 错误=%v", first, err)
	}
	next, err := c.Discover(context.Background(), "短剧", first.Cursor)
	if err != nil || next.HasMore || next.Cursor != "" {
		t.Fatalf("末页=%+v 错误=%v", next, err)
	}
}

// TestRelativeAuthorityDoesNotBecomeLocalSeries 验证协议相对跨站推荐不能冒充本地分集。
func TestRelativeAuthorityDoesNotBecomeLocalSeries(t *testing.T) {
	f := &fixtureTransport{respond: func(*http.Request) (int, string) {
		return 200, `<main><section class="hg-list-page"><div class="hg-card-grid"><div class="hg-drama-card"><a class="hg-drama-card__cover-link" href="//evil.example.test/video/99/"></a><h3 class="hg-drama-card__title">外站</h3></div></div></section></main>`
	}}
	p, err := fixtureClient(t, f).Discover(context.Background(), "短剧", "")
	if err != nil || len(p.Items) != 0 {
		t.Fatalf("跨站列表=%+v 错误=%v", p, err)
	}
}

// TestRouteSwitchCancelsOldPlaybackResult 验证切换线路后旧解析不会登记失效凭据。
func TestRouteSwitchCancelsOldPlaybackResult(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
		close(started)
		<-release
		return 200, detailFixture("https://cdn.example.test/show/index.m3u8")
	}}
	c := fixtureClient(t, f)
	go func() { _, err := c.ResolvePlayback(context.Background(), "42:1"); done <- err }()
	<-started
	if err := c.SetRoute("https://two.example.test"); err != nil {
		t.Fatal(err)
	}
	close(release)
	var pe *Error
	if err := <-done; !errors.As(err, &pe) || pe.Code != "HG_ROUTE_CHANGED" {
		t.Fatalf("旧解析返回=%v", err)
	}
}

// TestRefreshDoesNotOverwriteNewSettings 验证慢速入口发现不会覆盖用户刚保存的线路。
func TestRefreshDoesNotOverwriteNewSettings(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	f := &fixtureTransport{respond: func(*http.Request) (int, string) {
		close(started)
		<-release
		return 200, `<a href="https://found.example.test/">备用地址</a>`
	}}
	c := fixtureClient(t, f)
	routes := append(c.Routes(), Route{Name: "发布", URL: "https://publish.example.test", Kind: "publication"})
	if err := c.SetRoutes(routes, c.CurrentURL()); err != nil {
		t.Fatal(err)
	}
	go func() { _, err := c.RefreshRoutes(context.Background()); done <- err }()
	<-started
	routes = append(routes, Route{Name: "刚添加", URL: "https://new.example.test", Kind: "content"})
	if err := c.SetRoutes(routes, c.CurrentURL()); err != nil {
		t.Fatal(err)
	}
	close(release)
	var pe *Error
	if err := <-done; !errors.As(err, &pe) || pe.Code != "HG_ROUTE_CHANGED" {
		t.Fatalf("旧发现返回=%v", err)
	}
	if len(c.Routes()) != len(routes) {
		t.Fatalf("用户新配置被覆盖：%+v", c.Routes())
	}
}

// TestMediaRedirectRecomputesHeaders 验证公开媒体跳转重算认证头，私网跳转在发送前被拒绝。
func TestMediaRedirectRecomputesHeaders(t *testing.T) {
	for _, target := range []string{"https://other.example.test/result.m3u8", "https://127.0.0.1/result.m3u8"} {
		t.Run(target, func(t *testing.T) {
			f := &fixtureTransport{respond: func(r *http.Request) (int, string) {
				if strings.HasPrefix(r.URL.Path, "/video/") {
					return 200, detailFixture("https://cdn.example.test/show/index.m3u8")
				}
				if r.URL.Host == "cdn.example.test" {
					return 302, ""
				}
				return 200, "#EXTM3U\n"
			}, headers: func(r *http.Request) http.Header {
				if r.URL.Host == "cdn.example.test" {
					return http.Header{"Location": {target}}
				}
				return nil
			}}
			c := fixtureClient(t, f)
			if _, err := c.ResolvePlayback(context.Background(), "42:1"); err != nil {
				t.Fatal(err)
			}
			r, _ := http.NewRequest("GET", "https://cdn.example.test/show/index.m3u8", nil)
			resp, err := c.PlaybackClient("42:1").Do(r)
			if strings.Contains(target, "127.0.0.1") {
				if err == nil {
					if resp != nil {
						resp.Body.Close()
					}
					t.Fatal("私网媒体重定向未被拒绝")
				}
				for _, r := range f.requests {
					if r.URL.Host == "127.0.0.1" {
						t.Fatal("发送了私网请求")
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 200 || resp.Request.URL.Host != "other.example.test" {
				t.Fatalf("未跟随公开跳转：%+v", resp)
			}
			last := f.requests[len(f.requests)-1]
			if last.Header.Get("x-cdn-auth") != "" || strings.Contains(last.Header.Get("Referer"), "index.m3u8") {
				t.Fatalf("跨域重定向泄漏认证或签名Referer：%v", last.Header)
			}
		})
	}
}

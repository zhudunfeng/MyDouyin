package jmcomic

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestSearchResultBoundary 验证零结果页外部推荐链接及推荐分页不会冒充搜索结果。
func TestSearchResultBoundary(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/search/photos")
	body := `<main><div class="well well-sm"><span class="text-white">0</span> 搜尋結果<div class="row"></div></div></main><aside><div class="well well-sm"><a href="/album/999/" title="推荐作品"><img title="推荐作品"></a><div class="title-truncate tags "><a>标签</a></div><a rel="next" href="?page=9">推荐下一页</a><div class="row"></div></div></aside>`
	p, err := parsePage([]byte(body), base, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 0 || p.HasMore || p.TotalPages != 0 {
		t.Fatalf("推荐内容污染零结果: %+v", p)
	}
}

// TestNonzeroSearchExcludesRecommendation 验证非零真实结果之外的完整推荐卡片和推荐分页也被排除。
func TestNonzeroSearchExcludesRecommendation(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/search/photos?search_query=测试&page=1")
	body := `<main><div class="well well-sm"><span class="text-white">1</span> 搜尋結果<div class="row"><div class="well well-sm"><a href="/album/123/"><img title="真实结果"></a><div class="title-truncate tags "><a>标签</a></div></div></div><div class="row"></div></div></main><aside><div class="well well-sm"><a href="/album/999/"><img title="推荐作品"></a><div class="title-truncate tags "><a>推荐标签</a></div><a rel="next" href="?page=9">推荐下一页</a><div class="row"></div></div></aside>`
	for _, withMain := range []bool{true, false} {
		sample := body
		if !withMain {
			sample = strings.ReplaceAll(strings.ReplaceAll(sample, "<main>", ""), "</main>", "")
		}
		p, err := parsePage([]byte(sample), base, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Items) != 1 || p.Items[0].ID != "123" || p.HasMore || p.TotalPages != 1 {
			t.Fatalf("非零结果被推荐区域污染，main=%t: %+v", withMain, p)
		}
	}
}

// TestAnalyticsScriptIsNotChallenge 验证正常分析脚本不会误触发访问验证错误。
func TestAnalyticsScriptIsNotChallenge(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/search/photos")
	body := `<div class="well well-sm"><span class="text-white">1</span> 搜尋結果<div class="row"><div class="well well-sm"><a href="/album/123/"><img title="正常作品"></a><div class="title-truncate tags "><a>标签</a></div></div></div><div class="row"></div></div><script defer src="https://static.cloudflareinsights.com/beacon.min.js"></script>`
	p, err := parsePage([]byte(body), base, 1)
	if err != nil || len(p.Items) != 1 || p.Items[0].ID != "123" {
		t.Fatalf("分析脚本被当成访问验证: page=%+v err=%v", p, err)
	}
}

// TestSearchPaginationKeepsResultPath 验证其他搜索路径的导航不会改变本页分页状态。
func TestSearchPaginationKeepsResultPath(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/search/photos/doujin?search_query=测试&page=1")
	body := `<div class="well well-sm"><span class="text-white">1</span> 搜尋結果<div class="row"><div class="well well-sm"><a href="/album/123/"><img title="真实结果"></a><div class="title-truncate tags "><a>标签</a></div></div></div><a rel="next" href="/albums?page=9">其他分类分页</a><div class="row"></div></div>`
	p, err := parsePage([]byte(body), base, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.HasMore || p.TotalPages != 1 {
		t.Fatalf("其他结果路径污染分页: %+v", p)
	}
}

// TestImageDecodeQueueDeadline 验证图片解码并发队列同样返回中文超时错误。
func TestImageDecodeQueueDeadline(t *testing.T) {
	var raw bytes.Buffer
	_ = png.Encode(&raw, image.NewNRGBA(image.Rect(0, 0, 2, 2)))
	c, _ := New(Config{HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/" {
			return response(r, "入口"), nil
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(raw.Bytes())), Request: r}, nil
	})}})
	_, err := c.snapshot().origin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c.decode <- struct{}{}
	c.decode <- struct{}{}
	defer func() { <-c.decode; <-c.decode }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = c.Image(ctx, Image{URL: "https://images.example/one.png", ChapterID: "123", Filename: "one.png", ScrambleID: 220980})
	if err == nil || !strings.Contains(err.Error(), "JM_REQUEST_TIMEOUT") {
		t.Fatalf("解码排队超时未转换: %v", err)
	}
}

// TestListErrorBeforeAlbumLinks 验证有作品链接的站点错误或验证页仍明确失败。
func TestListErrorBeforeAlbumLinks(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/search/photos")
	for _, tc := range []struct {
		name   string /* 场景名称。 */
		prefix string /* 错误内容。 */
		code   string /* 应有错误码。 */
	}{{"搜索错误", "<fieldset><legend>错误</legend><div class=\"error\">关键词过短</div></fieldset>", "JM_LIST_SEARCH_ERROR"}, {"验证页", "<title>Cloudflare challenge</title>", "JM_LIST_CHALLENGE"}} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parsePage([]byte(tc.prefix+`<div class="well well-sm"><span class="text-white">1</span> 搜尋結果<a href="/album/999/" title="推荐作品"><img title="推荐作品"></a><div class="title-truncate tags "><a>标签</a></div><div class="row"></div></div>`), base, 1)
			if err == nil || !strings.Contains(err.Error(), tc.code) {
				t.Fatalf("错误页被当作结果: %v", err)
			}
		})
	}
}

// TestCategoryCardContract 验证分类只接受上游卡片结构，忽略页面导航和推荐文字链接。
func TestCategoryCardContract(t *testing.T) {
	base, _ := url.Parse("https://catalog.example/albums")
	body := `<nav><a href="/album/999/" title="导航作品">作品导航</a></nav><main><span class="text-white">1</span> A漫<div class="row"><div class="well well-sm"><a href="/album/123/"><img title="分类作品" data-original="https://images.example/cover.jpg"></a><div class="label-loveicon"><a>标签</a></div><div class="clearfix"></div></div></div></main><aside><a href="/album/888/" title="推荐链接">推荐</a></aside>`
	p, err := parsePage([]byte(body), base, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.Items[0].ID != "123" || p.Items[0].Title != "分类作品" {
		t.Fatalf("分类卡片边界错误: %+v", p)
	}
}

// TestRequestDeadlineErrorCode 验证用户可见超时具有中文提示和独立错误码。
func TestRequestDeadlineErrorCode(t *testing.T) {
	c, _ := New(Config{HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := c.List(ctx, Query{})
	if err == nil || !strings.Contains(err.Error(), "JM_REQUEST_TIMEOUT") {
		t.Fatalf("超时未转换: %v", err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	_, err = c.List(ctx, Query{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("主动取消含义改变: %v", err)
	}
}

// TestOriginWaitDeadline 验证等待另一请求初始化入口时能够及时按本请求超时退出。
func TestOriginWaitDeadline(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	c, _ := New(Config{HTTPClient: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-release
		return response(r, "入口"), nil
	})}})
	first := make(chan struct{})
	go func() { defer close(first); _, _ = c.snapshot().origin(context.Background()) }()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := c.snapshot().origin(ctx); done <- err }()
	select {
	case err := <-done:
		close(release)
		<-first
		if err == nil || !strings.Contains(err.Error(), "JM_REQUEST_TIMEOUT") {
			t.Fatalf("入口排队超时未转换: %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		close(release)
		<-first
		<-done
		t.Fatal("入口排队忽略请求超时")
	}
}

package app

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"douyin/internal/jmcomic"
)

// jmChallengeTransport 离线切换真实阻断页与带后台检测的有效页面。
type jmChallengeTransport struct {
	next    http.RoundTripper // 既有中性页面与图片响应。
	blocked atomic.Bool       // 是否返回阻断式验证页。
}

// RoundTrip 仅替换列表响应，所有请求均由内存传输处理。
func (tr *jmChallengeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := tr.next.RoundTrip(r)
	if err != nil || !strings.HasPrefix(r.URL.Path, "/albums") && !strings.HasPrefix(r.URL.Path, "/search/photos") {
		return resp, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if tr.blocked.Load() {
		body = []byte(`<title>Just a moment...</title><form id="challenge-form"></form>`)
	} else {
		body = append(body, []byte(`<script src="/cdn-cgi/challenge-platform/scripts/jsd/main.js"></script>`)...)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// TestJMComicChallengeRetry 驱动原生列表与搜索重试，验证有效后台检测页面恢复作品与分页。
func TestJMComicChallengeRetry(t *testing.T) {
	var cover bytes.Buffer
	if err := png.Encode(&cover, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	tr := &jmChallengeTransport{next: jmTestTransport{image: cover.Bytes()}}
	tr.blocked.Store(true)
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 64), newJMService: func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.Routes = []jmcomic.Route{{Name: "离线", URL: "https://catalog.example"}}
		cfg.CurrentURL = cfg.Routes[0].URL
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jmcomic.New(cfg)
	}})
	t.Cleanup(a.jmClose)
	a.jmGoRoot(jmBrowse)
	tt := newTester(a)
	tt.Frame()
	jmWait(t, a, tt, func() bool { return !a.jm.busy && a.jm.err != "" })
	if !strings.Contains(a.jm.err, "JM_LIST_CHALLENGE") {
		t.Fatalf("初始列表未显示验证错误: %s", a.jm.err)
	}
	tr.blocked.Store(false)
	if err := tt.Click("重试漫画请求"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if a.jm.err != "" || len(a.jm.list.Items) != 1 || a.jm.list.Items[0].ID != "123" || a.jm.list.Total != 81 || !a.jm.list.HasMore {
		t.Fatalf("列表重试未恢复有效结果: page=%+v err=%s", a.jm.list, a.jm.err)
	}
	if err := tt.Click("下一页列表"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if a.jm.err != "" || a.jm.list.Number != 2 {
		t.Fatalf("后台检测页面不能翻页: page=%+v err=%s", a.jm.list, a.jm.err)
	}
	tr.blocked.Store(true)
	a.jm.draft.Text = "测试"
	if err := tt.Click("搜索漫画"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if !strings.Contains(a.jm.err, "JM_LIST_CHALLENGE") || a.jm.query.Text != "测试" || a.jm.query.Page != 1 {
		t.Fatalf("搜索错误或条件不正确: query=%+v err=%s", a.jm.query, a.jm.err)
	}
	tr.blocked.Store(false)
	if err := tt.Click("重试漫画请求"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if a.jm.err != "" || len(a.jm.list.Items) != 1 || a.jm.list.Items[0].ID != "123" || a.jm.list.Total != 81 || a.jm.list.TotalPages != 2 || a.jm.list.Number != 1 || !a.jm.list.HasMore || a.jm.query.Text != "测试" {
		t.Fatalf("搜索重试未恢复分页结果或搜索条件: page=%+v query=%+v err=%s", a.jm.list, a.jm.query, a.jm.err)
	}
	if access, ok := tt.Access("打开漫画 测试漫画"); !ok || access.Disabled {
		t.Fatalf("重试后的作品不能打开: access=%+v exists=%t", access, ok)
	}
}

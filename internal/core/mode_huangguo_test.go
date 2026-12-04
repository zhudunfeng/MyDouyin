package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/hub"
)

// fakeHuangguo 用本地目录和媒体服务器验证黄果模式的来源隔离。
type fakeHuangguo struct {
	fakeHG                   // 复用公开目录测试数据。
	routes  []huangguo.Route // 当前可配置链路。
	current string           // 用户选定的链路。
}

// episodeClientHuangguo 为不同分集提供独立的媒体请求头。
type episodeClientHuangguo struct{ fakeHG } // 复用本地目录测试数据。

// episodeHeaderTransport 记录一个分集不可变的鉴权上下文。
type episodeHeaderTransport struct{ episode string } // 当前分集标识。

// RoundTrip 将当前分集请求头传给真实的本地 CDN。
func (tr episodeHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("X-Test-Episode", tr.episode)
	return http.DefaultTransport.RoundTrip(clone)
}

// PlaybackClient 返回调用时的分集凭据快照。
func (f *episodeClientHuangguo) PlaybackClient(episode string) *http.Client {
	return &http.Client{Transport: episodeHeaderTransport{episode: episode}}
}

// TestHuangguoPlaybackUsesEpisodeMediaClient 验证预解析下一集不会让当前集丢失专属请求头。
func TestHuangguoPlaybackUsesEpisodeMediaClient(t *testing.T) {
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Episode") != "e2" {
			http.Error(w, "分集凭据不匹配", http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "v.mp4", time.Time{}, strings.NewReader("EPISODE-2"))
	}))
	t.Cleanup(cdn.Close)
	swap(t, &newHuangguoService, func(huangguo.Config) (hg.Service, error) { return &episodeClientHuangguo{fakeHG{cdn: cdn.URL}}, nil })
	c := startCore(t, Config{})
	_, body := playAndFetch(t, c, PlayRequest{Source: ModeHuangguo, ID: "s1", EpisodeIndex: 1})
	if body != "EPISODE-2" {
		t.Fatalf("播放内容=%q", body)
	}
}

// CurrentURL 返回选中的线路。
func (f *fakeHuangguo) CurrentURL() string { return f.current }

// Routes 返回线路快照。
func (f *fakeHuangguo) Routes() []huangguo.Route { return append([]huangguo.Route(nil), f.routes...) }

// SetRoutes 应用已经校验的线路配置。
func (f *fakeHuangguo) SetRoutes(routes []huangguo.Route, current string) error {
	f.routes, f.current = append([]huangguo.Route(nil), routes...), current
	return nil
}

// TestHuangguoModeKeepsSourceAndPlaybackHistoryIsolated 验证黄果真正经过独立 API 和历史链路。
func TestHuangguoModeKeepsSourceAndPlaybackHistoryIsolated(t *testing.T) {
	cdn := fakeCDN(t)
	fake := &fakeHuangguo{fakeHG: fakeHG{cdn: cdn.URL}}
	swap(t, &newHuangguoService, func(huangguo.Config) (hg.Service, error) { return fake, nil })
	c := startCore(t, Config{})
	var feed FeedPage
	if st := call(t, c, "GET", "/api/v1/modes/huangguo/feed?channel=recommend", nil, &feed); st != http.StatusOK || len(feed.Items) != 1 {
		t.Fatalf("feed status=%d body=%+v", st, feed)
	}
	card := feed.Items[0]
	cover, err := url.Parse(card.Cover)
	if err != nil || card.Source != ModeHuangguo || cover.Query().Get("source") != "huangguo" {
		t.Fatalf("黄果封面来源错误: %+v", card)
	}
	s, body := playAndFetch(t, c, PlayRequest{Source: ModeHuangguo, ID: "s1", EpisodeIndex: 0})
	if s.Source != ModeHuangguo || body != "FAKE-VIDEO:/ok/hg-e1.mp4" || s.Danmaku.Supported || s.Danmaku.Endpoint != "" || s.NextCard == nil || s.NextCard.Source != ModeHuangguo || !strings.Contains(s.Cover, "source=huangguo") {
		t.Fatalf("黄果播放响应来源或能力错误: %+v body=%q", s, body)
	}
	call(t, c, "POST", "/api/v1/play/progress", ProgressReport{Source: ModeHuangguo, ID: "s1", EpisodeIndex: 0, PositionSec: 42, DurationSec: 90}, nil)
	var detail Detail
	deadline := time.Now().Add(3 * time.Second)
	for {
		call(t, c, "GET", "/api/v1/modes/huangguo/detail?id=s1", nil, &detail)
		if detail.ResumePositionSec == 42 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if detail.ResumePositionSec != 42 || detail.Card.Source != ModeHuangguo {
		t.Fatalf("黄果续播错误: %+v", detail)
	}
	var actions PlayActions
	call(t, c, "POST", "/api/v1/play/interact", Interaction{Source: ModeHuangguo, ID: "s1", Action: "collect", On: true}, &actions)
	if !actions.Collected {
		t.Fatal("黄果收藏没有保存")
	}
	var search searchPage
	call(t, c, "GET", "/api/v1/search?mode=huangguo&q=fixture", nil, &search)
	if len(search.Sections) != 1 || len(search.Sections[0].Items) != 1 || search.Sections[0].Items[0].Source != ModeHuangguo {
		t.Fatalf("黄果搜索来源错误: %+v", search)
	}
	a := c.modes[ModeHuangguo].loaded()
	recent, err := a.Recent(context.Background())
	if err != nil || len(recent) != 1 || recent[0].Source != hub.Huangguo {
		t.Fatalf("黄果历史来源错误: %+v %v", recent, err)
	}
	if c.modes[ModeHongguo].loaded() != nil {
		t.Fatal("访问黄果时意外初始化红果")
	}
	var envelope struct{ Error Error }
	if st := call(t, c, "GET", "/api/v1/danmaku?source=huangguo&id=s1", nil, &envelope); st != http.StatusNotImplemented || envelope.Error.Code != "huangguo_danmaku_unsupported" {
		t.Fatalf("未支持弹幕状态=%d %+v", st, envelope)
	}
	if st := call(t, c, "GET", "/api/v1/modes/huangguo/comments?id=s1", nil, &envelope); st != http.StatusNotImplemented || envelope.Error.Code != "huangguo_comments_unsupported" {
		t.Fatalf("未支持评论状态=%d %+v", st, envelope)
	}
}

// TestHuangguoSettingsSwitchRoutesAndPersist 验证设置页切换会作用于现有客户端并持久化。
func TestHuangguoSettingsSwitchRoutesAndPersist(t *testing.T) {
	fake := &fakeHuangguo{fakeHG: fakeHG{}}
	swap(t, &newHuangguoService, func(cfg huangguo.Config) (hg.Service, error) {
		fake.current, fake.routes = cfg.BaseURL, cfg.Routes
		return fake, nil
	})
	c := startCore(t, Config{})
	if _, err := c.modeLocked(ModeHuangguo); err != nil {
		t.Fatal(err)
	}
	routes := []huangguo.Route{{Name: "主线", URL: "https://route-one.example", Kind: "content"}, {Name: "备用", URL: "https://route-two.example", Kind: "content"}}
	var settings Settings
	if st := call(t, c, "PUT", "/api/v1/settings", map[string]any{"huangguoBaseUrl": routes[1].URL, "huangguoRoutes": routes}, &settings); st != http.StatusOK {
		t.Fatalf("配置状态=%d", st)
	}
	if fake.current != routes[1].URL || len(fake.routes) != 2 || settings.HuangguoBaseURL != routes[1].URL {
		t.Fatalf("线路未生效: %+v %+v", settings, fake)
	}
	reopened := openSettings(c.env.settings.path).Get()
	if reopened.HuangguoBaseURL != routes[1].URL || len(reopened.HuangguoRoutes) != 2 {
		t.Fatalf("线路未持久化: %+v", reopened)
	}
	var envelope struct{ Error Error }
	if st := call(t, c, "PUT", "/api/v1/settings", map[string]any{"huangguoBaseUrl": "javascript:bad", "huangguoRoutes": []huangguo.Route{{Name: "非法替换", URL: "https://invalid-replacement.example", Kind: "content"}}}, &envelope); st != http.StatusBadRequest {
		t.Fatalf("非法地址状态=%d", st)
	}
	call(t, c, "GET", "/api/v1/settings", nil, &settings)
	if settings.HuangguoBaseURL != routes[1].URL || fake.current != routes[1].URL || len(settings.HuangguoRoutes) != 2 || settings.HuangguoRoutes[0].URL != routes[0].URL {
		t.Fatal("非法配置破坏了现有线路")
	}
}

// TestHuangguoSettingsDoNotMutateDefaultRoutes 验证读取个性化线路不会修改其他用户默认配置。
func TestHuangguoSettingsDoNotMutateDefaultRoutes(t *testing.T) {
	want := huangguo.DefaultRoutes()
	path := filepath.Join(t.TempDir(), "settings.json")
	store := openSettings(path)
	if _, _, err := store.Patch([]byte(`{"huangguoBaseUrl":"https://personal.example","huangguoRoutes":[{"name":"个人线路","url":"https://personal.example","kind":"content"}]}`)); err != nil {
		t.Fatal(err)
	}
	_ = openSettings(path)
	got := openSettings("").Get().HuangguoRoutes
	if len(got) != len(want) || got[0].URL != want[0].URL {
		t.Fatalf("默认线路被个人配置污染: %+v", got)
	}
}

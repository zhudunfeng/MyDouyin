package app

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmNavigationTransport 为导航提供不同作品与可观察的真实分页请求。
type jmNavigationTransport struct {
	next     jmTestTransport // 详情和图片的既有离线响应。
	mu       sync.Mutex      // 保护实际请求轨迹。
	requests []string        // 实际发给HTTP的路径和查询，不记录正文或Cookie。
}

// RoundTrip 通过真实 HTML 解析链路返回十六项作品，其他请求保持离线。
func (tr *jmNavigationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(r.URL.Path, "/albums") && !strings.HasPrefix(r.URL.Path, "/search/photos") {
		return tr.next.RoundTrip(r)
	}
	var body strings.Builder
	tr.mu.Lock()
	tr.requests = append(tr.requests, r.URL.RequestURI())
	tr.mu.Unlock()
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	body.WriteString(`<div class="well well-sm"><span class="text-white">161</span> 搜尋結果<div class="row">`)
	count := 16
	if r.URL.Host == "short.example" {
		count = 3
	}
	for i := 0; i < count; i++ {
		index := i + max(0, page-1)*16
		fmt.Fprintf(&body, `<div class="well well-sm"><a href="/album/%d/"><img title="导航漫画%d" data-original="https://images.example/media/cover.png"></a><div class="label-loveicon"><a>标签</a></div><div class="title-truncate tags"><a>标签</a></div><div class="clearfix"></div></div>`, 123+index, index)
	}
	body.WriteString(`</div><div class="row"></div></div>`)
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body.String())), Request: r}, nil
}

// TestJMComicNavigation 驱动引力场、发现和分类，验证独立条件、换批和详情返回。
func TestJMComicNavigation(t *testing.T) {
	var cover bytes.Buffer
	if err := png.Encode(&cover, image.NewNRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	tr := &jmNavigationTransport{next: jmTestTransport{image: cover.Bytes()}}
	a := withRoots(&app{pages: []*page{stub("推荐", 1)}, mode: modeJMComic, posted: make(chan func(), 64), newJMService: func(cfg jmcomic.Config) (jmcomic.Service, error) {
		cfg.HTTPClient = &http.Client{Transport: tr}
		return jmcomic.New(cfg)
	}})
	t.Cleanup(a.jmClose)
	tt := newTester(a)
	tt.Frame()
	jmWait(t, a, tt, func() bool { return !a.jm.busy && len(a.jm.list.Items) > 0 })
	if err := tt.Click("引力场"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("导航漫画0") {
		t.Fatal("引力场未展示漫画")
	}
	if err := tt.Click("换一批漫画"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("导航漫画8") || tt.HasText("导航漫画0") {
		t.Fatal("引力场未切换独立批次")
	}
	if err := tt.Click("发现"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if err := tt.Click("本周热门"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if a.jm.query.Order != "mv" || a.jm.query.Time != "w" || a.jm.query.Page != 1 {
		t.Fatalf("发现条件错误: %+v", a.jm.query)
	}
	if err := tt.Click("下一页列表"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if len(a.jm.list.Items) == 0 || a.jm.list.Items[0].ID != "139" {
		t.Fatal("发现第二页重复了第一页作品")
	}
	if err := tt.Click("分类"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if err := tt.Click("分类 同人"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if err := tt.Click("子分类 CG"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if a.jm.query.Category != "doujin" || a.jm.query.Subcategory != "CG" || a.jm.query.Page != 1 || a.jm.query.Text != "" {
		t.Fatalf("分类条件错误: %+v", a.jm.query)
	}
	if err := tt.Click("打开漫画 导航漫画0"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if err := tt.Click("返回漫画页面"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.jm.query.Subcategory != "CG" || !tt.HasText("导航漫画0") {
		t.Fatal("详情返回丢失分类")
	}
	if err := tt.Click("发现"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if a.jm.query.Order != "mv" || a.jm.query.Time != "w" || a.jm.query.Page != 2 {
		t.Fatalf("分类污染发现游标: %+v", a.jm.query)
	}
	if err := tt.Click("引力场"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if !tt.HasText("导航漫画8") {
		t.Fatal("发现分页污染引力场批次")
	}
	jmScreenshot(t, tt, "jmcomic-orbit.png")
	// 检查真实卡片外壳，不只检查封面布局矩形，避免标题与内边距导致卡片相叠。
	for _, size := range [][2]int{{1100, 760}, {900, 650}, {700, 600}} {
		layout := newTesterSized(a, size[0], size[1])
		layout.Frame()
		layout.Frame()
		var bounds []ui.Rect
		hub, hubExists := layout.Access("漫画引力场搜索区")
		if !hubExists {
			t.Fatal("缺少引力场搜索区")
		}
		for i := 8; i < 16; i++ {
			info, ok := layout.Access(fmt.Sprintf("打开漫画 导航漫画%d", i))
			if !ok || info.Offscreen {
				continue
			}
			b := info.Bounds
			if b.X < contentLeft || b.X+b.W > float32(size[0])+1 || b.Y < 0 {
				t.Fatalf("卡片越界 %v %+v", size, b)
			}
			for _, other := range bounds {
				if b.X < other.X+other.W && b.X+b.W > other.X && b.Y < other.Y+other.H && b.Y+b.H > other.Y {
					t.Fatalf("卡片重叠 %v %+v %+v", size, b, other)
				}
			}
			if b.X < hub.Bounds.X+hub.Bounds.W && b.X+b.W > hub.Bounds.X && b.Y < hub.Bounds.Y+hub.Bounds.H && b.Y+b.H > hub.Bounds.Y {
				t.Fatalf("封面遮挡中央搜索区 %v card=%+v hub=%+v", size, b, hub.Bounds)
			}
			bounds = append(bounds, b)
		}
		if len(bounds) == 0 {
			t.Fatalf("窗口没有可见漫画卡片 %v", size)
		}
		jmScreenshot(t, layout, fmt.Sprintf("jmcomic-orbit-%dx%d.png", size[0], size[1]))
	}
	tr.mu.Lock()
	requests := append([]string(nil), tr.requests...)
	tr.mu.Unlock()
	var discover, category bool
	for _, request := range requests {
		discover = discover || strings.HasPrefix(request, "/albums?") && strings.Contains(request, "o=mv") && strings.Contains(request, "t=w") && strings.Contains(request, "page=2")
		category = category || strings.HasPrefix(request, "/albums/doujin/sub/CG?") && strings.Contains(request, "page=1")
	}
	if !discover || !category {
		t.Fatalf("实际HTTP参数未接通: %v", requests)
	}
	// 切线后来源结果缩短，旧批次偏移不能造成空白画布。
	if err := tt.Click("线路设置"); err != nil {
		t.Fatal(err)
	}
	a.jm.routes = []jmcomic.Route{{Name: "短来源", URL: "https://short.example"}}
	a.jm.selected = "https://short.example"
	tt.Frame()
	if err := tt.Click("保存并应用线路"); err != nil {
		t.Fatal(err)
	}
	jmWait(t, a, tt, func() bool { return !a.jm.busy })
	if !tt.HasText("导航漫画0") || len(a.jm.list.Items) != 3 {
		t.Fatal("切线后保留越界批次，未显示缩短的来源")
	}
}

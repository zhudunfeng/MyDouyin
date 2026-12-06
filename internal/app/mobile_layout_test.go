package app

import (
	"fmt"
	"testing"

	"douyin/internal/bili"
	"douyin/internal/dy"
	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/rr"
	"douyin/internal/yt"
	"github.com/egoist/mygo/ui"
)

// TestCompactNavigationTouch 验证手机安全区、键盘和触摸导航保留真实频道入口。
func TestCompactNavigationTouch(t *testing.T) {
	for _, size := range [][2]int{{390, 844}, {430, 932}, {844, 390}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			p := stub("推荐", 0)
			p.grid = true
			a := withRoots(&app{pages: []*page{p}})
			tt := newTesterSized(a, size[0], size[1])
			tt.SetInsets(24, 0, 34, 0)
			menu, found := tt.Find("打开导航")
			if !found {
				t.Fatal("没有触摸导航入口")
			}
			if menu.X < 0 || menu.Y < 24 || menu.X+menu.W > float32(size[0]) {
				t.Fatalf("导航位于安全区域外：%+v", menu)
			}
			tt.FingerDown(menu.X+menu.W/2, menu.Y+menu.H/2)
			tt.FingerUp(menu.X+menu.W/2, menu.Y+menu.H/2)
			tt.Frame()
			closeButton, found := tt.Find("关闭")
			if !found || closeButton.Y < 24 || closeButton.Y+closeButton.H > float32(size[1])-34 {
				t.Fatalf("导航关闭按钮位于安全区域外：%+v，%v", closeButton, found)
			}
			for _, label := range []string{"抖音", "红果短剧", "TikTok", "哔哩哔哩", "YouTube", "人人视频", "MyTV", "黄果短剧", "JMComic", "JPTTVideo"} {
				if !tt.HasText(label) {
					t.Errorf("触摸导航缺少来源 %s", label)
				}
			}
			tt.Key(0, ui.KeyEscape)
			tt.Frame()
			if err := tt.Click("打开导航"); err != nil {
				t.Fatal(err)
			}
			if err := tt.Click("频道 精选"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if a.cur() != a.picks {
				t.Fatal("触摸频道未接入现有页面切换")
			}
			tt.SetInsets(24, 0, 300, 0)
			field, found := tt.Find("搜索")
			if !found || field.W < 180 || field.X < 0 || field.X+field.W > float32(size[0]) || field.Y+field.H > float32(size[1])-300 {
				t.Fatalf("键盘显示后搜索不可用：%+v，%v", field, found)
			}
		})
	}
}

// mobileSourceTestApp 为手机来源入口注入已有离线服务，避免布局验证发起真实网络请求。
func mobileSourceTestApp(t *testing.T, mode appMode) *app {
	t.Helper()
	a, _, _ := newJPTTTestApp(t)
	a.newBiliService = func(bili.Config) bili.Service { return &stubBiliService{} }
	a.newYTService = func(yt.Config) yt.Service { return &stubYTService{} }
	a.newRRService = func(rr.Config) rr.Service { return &stubRRService{} }
	a.newHGService = func(hg.Config) (hg.Service, error) { return &stubHGService{}, nil }
	a.newHuangguoService = func(huangguo.Config) (hg.Service, error) { return &stubHGService{}, nil }
	a.newJMService = jmTestFactory()
	if mode == modeDouyin || mode == modeTikTok {
		a.mode = mode
		a.ttFeed = a.feed
	} else {
		a.switchMode(mode)
	}
	return a
}

// TestCompactSourceHeaders 验证全部来源都接入同一手机导航和搜索，入口不超出安全区域。
func TestCompactSourceHeaders(t *testing.T) {
	for _, source := range mobileSources {
		t.Run(source.label, func(t *testing.T) {
			a := mobileSourceTestApp(t, source.mode)
			tt := newTesterSized(a, 390, 844)
			tt.SetInsets(24, 0, 34, 0)
			for _, label := range []string{"打开导航", "搜索"} {
				control, found := tt.Find(label)
				if !found || control.X < 0 || control.X+control.W > 390 || control.Y < 24 || control.Y+control.H > 810 {
					t.Fatalf("来源 %s 的 %s 不可用：%+v，%v", source.label, label, control, found)
				}
			}
		})
	}
}

// TestCompactLoginScroll 验证手机竖屏和横屏均能滚动到原有登录操作，且不进入安全区域。
func TestCompactLoginScroll(t *testing.T) {
	for _, size := range [][2]int{{390, 844}, {844, 390}} {
		for _, source := range []string{"douyin", "bili", "youtube", "hongguo", "renren"} {
			t.Run(fmt.Sprintf("%s-%v", source, size), func(t *testing.T) {
				a := &app{loginOpen: true}
				label := "以后再说"
				var draw func(*ui.Context)
				switch source {
				case "bili":
					a.mode, a.bili, label = modeBili, newBiliApp(bili.Config{}), "取消"
					a.bili.loginOpen = true
					draw = a.biliLoginDialog
				case "youtube":
					a.mode, a.yt, label = modeYouTube, newYTApp(yt.Config{}), "取消"
					a.yt.loginOpen = true
					draw = a.ytLoginDialog
				case "hongguo":
					a.mode, a.hg, label = modeHongguo, newHGApp(hg.Config{}), "取消"
					a.hg.auth.loginOpen = true
					draw = a.hgLoginDialog
				case "renren":
					a.mode, a.rr, label = modeRenren, newRRApp(rr.Config{}), "登录"
					a.rr.loginOpen = true
					draw = a.rrLoginDialog
				default:
					draw = a.loginPanel
				}
				tt := ui.NewTester(draw, size[0], size[1])
				tt.SetInsets(24, 0, 34, 0)
				var control ui.Rect
				found := false
				for range 12 {
					control, found = tt.Find(label)
					if found && control.Y >= 24 && control.Y+control.H <= float32(size[1])-34 && control.X >= 0 && control.X+control.W <= float32(size[0]) {
						break
					}
					tt.Scroll(float32(size[0])/2, float32(size[1])/2, 0, 80)
					tt.Frame()
				}
				if !found || control.Y < 24 || control.Y+control.H > float32(size[1])-34 || control.X < 0 || control.X+control.W > float32(size[0]) {
					t.Fatalf("登录操作无法滚动到安全区域：%s %+v，%v", label, control, found)
				}
			})
		}
	}
}

// TestCompactOrbitSelection 验证手机首页封面复用既有详情与返回栈。
func TestCompactOrbitSelection(t *testing.T) {
	home := &page{title: "引力场", grid: true}
	source := &page{title: "精选", grid: true, done: true, list: []*slot{{v: dy.Video{ID: "mobile-1", Desc: "手机首页视频"}, loading: true}}}
	a := &app{pages: []*page{home}, home: home, picks: source, orbitPicks: source}
	tt := newTesterSized(a, 390, 844)
	tt.SetInsets(24, 0, 34, 0)
	if err := tt.Click("手机首页视频"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(a.pages) != 2 || a.cur().from != source || a.shownVideo() != source.list[0] {
		t.Fatal("首页封面未进入既有播放页面")
	}
	a.escape()
	if a.cur() != home {
		t.Fatal("返回没有回到手机首页")
	}
}

// mobileTestView 使用可比较身份模拟原生画面，headless 宿主无需实际系统窗口。
type mobileTestView struct {
	ui.NativeWebView // 仅提供原生视图身份，测试宿主不调用平台方法。
}

// TestMobileVideoTouchCover 验证原生画面不会截获手势，事件仍到达播放页面。
func TestMobileVideoTouchCover(t *testing.T) {
	view := &mobileTestView{}
	plain := ui.NewTester(func(c *ui.Context) { ui.WebView(c, view).Fill() }, 390, 844)
	if plain.WebViewAt(100, 200) != view {
		t.Fatal("测试原生画面未实际参与宿主放置")
	}
	var events []ui.InputEvent
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Fill().HandleInput(func(ev ui.InputEvent) bool {
			events = append(events, ev)
			return true
		}).Children(func() { mobileVideoView(c, view).Fill() })
	}, 390, 844)
	if tt.WebViewAt(100, 200) != nil {
		t.Fatal("原生播放器截获了应由 Go 接收的触摸")
	}
	tt.FingerDown(100, 200)
	tt.FingerMove(100, 120)
	tt.FingerUp(100, 120)
	seen := map[ui.InputKind]bool{}
	for _, ev := range events {
		if ev.Pointer == ui.PointerTouch {
			seen[ev.Kind] = true
		}
	}
	for _, kind := range []ui.InputKind{ui.InputPointerDown, ui.InputPointerMove, ui.InputPointerUp} {
		if !seen[kind] {
			t.Fatalf("播放页面未收到手势事件 %v", kind)
		}
	}
}

// TestCompactPlayerBounds 验证手机竖屏和横屏的必要播放控件始终留在安全区域内。
func TestCompactPlayerBounds(t *testing.T) {
	for _, size := range [][2]int{{390, 844}, {430, 932}, {844, 390}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			a, _ := newBiliPlayingApp(t, &stubBiliService{})
			a.bili.player.paused, a.bili.player.drawerOpen = true, false
			tt := newTesterSized(a, size[0], size[1])
			tt.SetInsets(24, 0, 34, 0)
			tt.Frame()
			tt.Frame()
			for _, name := range []string{"全屏", "音量", "切换侧栏"} {
				control, ok := tt.Access(name)
				if !ok || control.Bounds.Y < 24 || control.Bounds.Y+control.Bounds.H > float32(size[1])-34 || control.Bounds.X < 0 || control.Bounds.X+control.Bounds.W > float32(size[0]) {
					t.Errorf("必要播放控件位于安全区域外 %s：%+v，%v", name, control.Bounds, ok)
				}
			}
		})
	}
}

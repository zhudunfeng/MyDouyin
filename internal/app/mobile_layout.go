package app

import (
	"fmt"
	"log"
	"strings"

	"github.com/egoist/mygo/ui"
)

// compactUI 根据可用尺寸重排界面，手机横屏也保留触摸导航。
func compactUI(c *ui.Context) bool {
	w, h := c.Size()
	return mobileUI(c) && (w < minWinW || h < 480)
}

// mobileUI 识别手机宿主及带系统安全区域的预览，桌面缩窗继续使用原有布局。
func mobileUI(c *ui.Context) bool {
	top, right, bottom, left := c.SafeArea()
	return mobilePlatform || top != 0 || right != 0 || bottom != 0 || left != 0
}

// playerMinHeight 允许手机横屏的播放区域缩到可用高度，控件始终留在安全区域内。
func playerMinHeight(c *ui.Context, desktop float32) float32 {
	if compactUI(c) {
		return 0
	}
	return desktop
}

// mobileVideoView 在原生画面之后放置透明输入层，让宿主把手势送回 Go 父容器。
func mobileVideoView(c *ui.Context, view ui.NativeWebView) ui.Element {
	return ui.Box(c.Key("mobile-video")).Children(func() {
		ui.WebView(c, view).Fill()
		// mygo 使用画面之后的命中区域生成原生 covers，TextureView 不再截获手势。
		ui.Box(c.Key("mobile-video-touch")).Absolute().Top(0).Left(0).Right(0).Bottom(0)
	})
}

// adaptiveDialog 让手机弹窗避开状态栏与键盘，长登录表单可滚动；桌面保持既有布局。
func adaptiveDialog(c *ui.Context, open *bool, scroll bool, build func(ui.Element, ui.Element)) ui.Element {
	return ui.DialogBase(c, open, func(back, panel ui.Element) {
		if !compactUI(c) {
			build(back, panel)
			return
		}
		w, h := c.Size()
		top, right, bottom, left := c.SafeArea()
		if scroll {
			ui.Scroll(c.Key("mobile-dialog-scroll")).FillWidth().Grow(1).Shrink(1).MinHeight(0).Gap(14).AlignItems(ui.Center).Children(func() { build(back, panel) })
		} else {
			build(back, panel)
		}
		// 最后应用尺寸边界，来源自己的桌面 MaxHeight 不得覆盖安全区域约束。
		back.Padding(top+12, right+12, bottom+12, left+12)
		panel.MaxWidth(max(0, w-left-right-24)).MaxHeight(max(0, h-top-bottom-24))
	})
}

// mobileOrbitView 将环绕首页改为手机可滚动的搜索和封面列表。
func (a *app) mobileOrbitView(c *ui.Context) {
	ui.Column(c.Key("mobile-orbit")).Fill().Children(func() {
		a.mobileTopBar(c)
		ui.ScrollHorizontal(c).Height(48).Padding(4, 12).Gap(8).Children(func() {
			for _, source := range orbitSources {
				if ui.Button(c.Key(source.id), source.label).Height(40).Background(onOff(a.orbit.source == source.id, pal.dockActiveBg, pal.raised)).Clicked() {
					a.setOrbitSource(source.id)
				}
			}
		})
		if p := a.orbitSourcePage(a.orbit.source); p != nil {
			a.gridVideos(c, p, a.playFromOrbit)
		} else {
			ui.Text(c, "登录后可查看关注、稍后和历史内容").Padding(24).TextColor(pal.muted)
		}
	})
}

// mobileDramaOrbit 将双翼剧集转换为手机竖向浏览，来源与点击仍走原业务方法。
func (a *app) mobileDramaOrbit(c *ui.Context, h *hgApp) {
	ui.Column(c.Key("mobile-drama-orbit")).Fill().Children(func() {
		a.mobileTopBar(c)
		ui.ScrollHorizontal(c).Height(48).PaddingX(12).Gap(8).Children(func() {
			for _, source := range hgOrbitSources {
				if ui.Button(c.Key(source.id), source.label).Height(40).Background(onOff(h.orbit.source == source.id, pal.dockActiveBg, pal.raised)).Clicked() {
					a.hgSetOrbitSource(source.id)
				}
			}
		})
		ui.Scroll(c.Key("mobile-drama-cards")).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).Padding(12).Gap(12).Children(func() {
				for i, card := range h.currentOrbitCards() {
					if card == nil {
						continue
					}
					a.hgSeriesCard(c.Key(i), h, card.series)
				}
			})
		})
	})
}

// contentInset 在紧凑界面取消桌面悬浮侧栏留白。
func contentInset(c *ui.Context) float32 {
	if compactUI(c) {
		return 0
	}
	return contentLeft
}

// mobileDestination 将频道显示名、选中状态和既有业务入口绑定。
type mobileDestination struct {
	label      string // 频道名称。
	on         bool   // 当前频道是否选中。
	selectPage func() // 既有页面切换方法。
}

// mobileSource 是触摸导航中的完整来源入口。
type mobileSource struct {
	mode  appMode // 来源模式，沿用既有持久化编号。
	label string  // 来源的简短显示名。
}

var mobileSources = []mobileSource{
	{modeDouyin, "抖音"}, {modeHongguo, "红果短剧"}, {modeTikTok, "TikTok"}, {modeBili, "哔哩哔哩"},
	{modeYouTube, "YouTube"}, {modeRenren, "人人视频"}, {modeTVBox, "MyTV"}, {modeHuangguo, "黄果短剧"},
	{modeJMComic, "JMComic"}, {modeJPTTVideo, "JPTTVideo"},
}

// mobileSourceName 返回当前来源名称。
func (a *app) mobileSourceName() string {
	for _, source := range mobileSources {
		if source.mode == a.mode {
			return source.label
		}
	}
	return "MyDouyin"
}

// mobileTopBar 渲染触摸页头与独立搜索行，避免桌面绝对定位挤掉搜索框。
func (a *app) mobileTopBar(c *ui.Context) bool {
	if !compactUI(c) {
		return false
	}
	_, height := c.Size()
	top, _, bottom, _ := c.SafeArea()
	short := height-top-bottom < 180
	ui.Column(c.Key("mobile-header")).FillWidth().Shrink(0).Background(pal.bg).Children(func() {
		ui.Row(c.Key("mobile-header-actions")).Height(48).PaddingX(8).Gap(4).AlignItems(ui.Center).Children(func() {
			if ui.Button(c.Key("mobile-menu"), "☰").Size(44, 44).Label("打开导航").Clicked() {
				a.mobileMenuOpen = true
			}
			if short {
				a.mobileSearchField(c)
				return
			}
			if ui.Button(c.Key("mobile-back"), "‹").Size(44, 44).Label("返回").Clicked() {
				a.escape()
			}
			ui.Text(c, a.mobileSourceName()).FontSize(16).FontWeight(700).TextColor(pal.strong).Grow(1).Shrink(1).MinWidth(0).SingleLine()
			if ui.Button(c.Key("mobile-history"), "历史").Height(44).Label("历史").Clicked() {
				a.openHubHistory()
			}
			if ui.Button(c.Key("mobile-settings"), "设置").Height(44).Label("设置").Clicked() {
				a.settingsOpen = true
			}
		})
		if !short {
			ui.Row(c.Key("mobile-search-row")).Height(52).Padding(2, 12, 8, 12).Children(func() { a.mobileSearchField(c) })
		}
	})
	return true
}

// mobileSearchField 将所有来源的搜索接入既有方法，并使用系统输入法。
func (a *app) mobileSearchField(c *ui.Context) {
	ui.Row(c.Key("mobile-search-field")).Grow(1).MinWidth(0).Height(42).Radius(12).PaddingX(10).Gap(8).AlignItems(ui.Center).
		Background(pal.searchTint).Border(1, pal.searchBorder).Children(func() {
		in := ui.TextInputBase(c.Key("mobile-search"), &a.query).Bind(&a.searchBox).Grow(1).MinWidth(0).Height(40).FontSize(15).Placeholder("搜索或粘贴链接").Label("搜索")
		goButton := ui.Button(c.Key("mobile-search-go"), "搜索").Height(40).Label("搜索按钮")
		if in.Submitted() || goButton.Clicked() {
			a.mobileSearch()
		}
	})
}

// mobileSearch 按当前来源提交查询，不复制客户端或搜索业务。
func (a *app) mobileSearch() {
	q := strings.TrimSpace(a.query)
	if q == "" {
		return
	}
	log.Printf("移动界面：提交 %s 搜索", a.mobileSourceName())
	switch a.mode {
	case modeHongguo, modeHuangguo:
		a.hgSearch(q)
	case modeBili:
		a.biliSearch(q)
	case modeYouTube:
		a.ytSearch(q)
	case modeRenren:
		a.rrSearch(q)
	case modeTVBox, modeJPTTVideo:
		a.tvSearch(q)
	case modeJMComic:
		h := a.ensureJM()
		query := h.draft
		query.Text, query.Page = q, 1
		a.jmLoadList(query)
	default:
		a.search(q)
	}
}

// mobileDestinations 只适配导航数据，选中后仍调用各来源原有状态所有者。
func (a *app) mobileDestinations() []mobileDestination {
	var items []mobileDestination
	switch a.mode {
	case modeHongguo, modeHuangguo:
		h := a.hg
		if h == nil {
			return nil
		}
		for _, root := range []hgRootKind{hgRootOrbit, hgRootFeed, hgRootDiscover, hgRootRank, hgRootFilter, hgRootNew, hgRootTrack} {
			if a.mode == modeHuangguo && (root == hgRootRank || root == hgRootNew) {
				continue
			}
			items = append(items, mobileDestination{root.title(), h.root == root, func() { a.hgSelectRoot(root) }})
		}
	case modeBili:
		if a.bili == nil {
			return nil
		}
		for _, root := range []biliRootKind{biliRootHome, biliRootDynamic, biliRootPopular, biliRootRank, biliRootPGC, biliRootLive, biliRootMine} {
			items = append(items, mobileDestination{root.title(), a.bili.root == root, func() { a.biliSelectRoot(root) }})
		}
	case modeYouTube:
		if a.yt == nil {
			return nil
		}
		for _, root := range []ytRootKind{ytRootHome, ytRootExplore, ytRootSubs, ytRootLive, ytRootMine} {
			items = append(items, mobileDestination{root.title(), a.yt.root == root, func() { a.ytSelectRoot(root) }})
		}
	case modeRenren:
		if a.rr == nil {
			return nil
		}
		for _, root := range []rrRootKind{rrRootHome, rrRootFilter, rrRootRank, rrRootMine} {
			items = append(items, mobileDestination{root.title(), a.rr.root == root, func() { a.rrSelectRoot(root) }})
		}
	case modeTVBox, modeJPTTVideo:
		if a.tv == nil {
			return nil
		}
		for _, item := range []struct {
			root  tvRootKind
			label string
		}{{tvRootDiscover, "发现"}, {tvRootVod, "片库"}, {tvRootRemote, "网盘"}, {tvRootLive, "直播"}, {tvRootMine, "我的"}} {
			if a.mode == modeJPTTVideo && item.root != tvRootVod && item.root != tvRootMine {
				continue
			}
			items = append(items, mobileDestination{item.label, a.tv.root == item.root, func() { a.tvSelectRoot(item.root) }})
		}
		if a.mode == modeTVBox {
			items = append(items, mobileDestination{"片源", false, a.tvOpenSubDialog}, mobileDestination{"切换站点", false, func() { a.tv.siteMenuOpen = true }})
		} else {
			items = append(items, mobileDestination{"线路设置", false, func() { a.openSettings(settingsJPTT) }})
		}
	case modeJMComic:
		if a.jm == nil {
			return nil
		}
		for _, item := range []struct {
			kind  jmPageKind
			label string
		}{{jmOrbit, "引力场"}, {jmDiscover, "发现"}, {jmCategories, "分类"}, {jmBrowse, "漫画列表"}, {jmFavorites, "漫画收藏"}, {jmHistory, "阅读历史"}, {jmRoutes, "线路设置"}} {
			items = append(items, mobileDestination{item.label, a.jm.root == item.kind, func() {
				if item.kind == jmRoutes {
					a.jmShowRoutes()
				} else {
					a.jmGoRoot(item.kind)
				}
			}})
		}
	default:
		pages := []*page{a.home, a.picks, a.feed, a.follow, a.friends, a.live, a.drama}
		if a.isTikTok() {
			pages = []*page{a.ttFeed, a.ttFollow, a.ttLive}
		}
		for _, p := range pages {
			if p != nil {
				items = append(items, mobileDestination{p.title, len(a.pages) > 0 && a.pages[0] == p, func() { a.root(p) }})
			}
		}
	}
	return items
}

// mobileNavigation 使用可滚动抽屉替代 hover 才展开的桌面导航。
func (a *app) mobileNavigation(c *ui.Context) {
	if !compactUI(c) || !a.mobileMenuOpen {
		return
	}
	w, _ := c.Size()
	top, _, bottom, _ := c.SafeArea()
	ui.Box(c.Key("mobile-nav-backdrop")).Absolute().Top(0).Left(0).Right(0).Bottom(0).Background(ui.RGBA(0, 0, 0, 0.5)).ZIndex(100).HandleInput(func(ev ui.InputEvent) bool {
		if ev.Kind == ui.InputPointerDown {
			a.mobileMenuOpen = false
			return true
		}
		return false
	})
	ui.Column(c.Key("mobile-navigation")).Absolute().Top(top).Left(0).Bottom(bottom).Width(min(360, w-16)).Background(pal.popover).ZIndex(101).Children(func() {
		ui.Row(c).Height(52).PaddingX(12).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "导航").FontSize(18).FontWeight(700).TextColor(pal.strong).Grow(1)
			if ui.Button(c.Key("mobile-nav-close"), "关闭").Height(44).Clicked() {
				a.mobileMenuOpen = false
			}
		})
		ui.Scroll(c.Key("mobile-navigation-scroll")).Grow(1).MinHeight(0).Children(func() {
			ui.Column(c).Padding(8, 12, 20, 12).Gap(8).Children(func() {
				ui.Text(c, "频道").TextColor(pal.muted)
				for i, it := range a.mobileDestinations() {
					if ui.Button(c.Key(fmt.Sprint("mobile-destination-", i)), it.label).Height(44).FillWidth().AlignItems(ui.Start).Label("频道 " + it.label).
						Background(onOff(it.on, pal.dockActiveBg, pal.raised)).Clicked() {
						a.mobileMenuOpen = false
						it.selectPage()
					}
				}
				ui.Text(c, "来源").TextColor(pal.muted).Margin(8, 0, 0, 0)
				for i := 0; i < len(mobileSources); i += 2 {
					ui.Row(c).Gap(8).Children(func() {
						for _, source := range mobileSources[i:min(i+2, len(mobileSources))] {
							if ui.Button(c.Key(source.mode), source.label).Grow(1).Basis(0).MinWidth(0).Height(44).
								Background(onOff(a.mode == source.mode, pal.dockActiveBg, pal.raised)).Clicked() {
								a.mobileMenuOpen = false
								a.switchMode(source.mode)
							}
						}
					})
				}
				if ui.Button(c.Key("mobile-nav-account"), "账号与登录").Height(44).FillWidth().Clicked() {
					a.mobileMenuOpen = false
					a.openSettings(settingsAccount)
				}
			})
		})
	})
}

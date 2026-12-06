package app

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmListing 独占一个根页面的已提交条件、结果与错误。
type jmListing struct {
	query  jmcomic.Query // 此根页已提交的查询。
	page   jmcomic.Page  // 此根页最近成功的结果。
	loaded bool          // 此查询是否已完成或失败，避免逐帧重试。
	err    string        // 可由用户重试的加载错误。
}

// jmDiscoverChannel 将发现标签映射为已经支持的上游查询。
type jmDiscoverChannel struct {
	label string // 中文频道名。
	order string // 上游排序代码。
	time  string // 上游时间范围。
}

var jmDiscoverChannels = []jmDiscoverChannel{{"最新更新", "mr", "a"}, {"本周热门", "mv", "w"}, {"本月热门", "mv", "m"}, {"高评分", "tr", "a"}}
var jmCategoriesOptions = []jmOption{{"全部分类", "0"}, {"同人", "doujin"}, {"单本", "single"}, {"短篇", "short"}, {"其他", "another"}, {"韩漫", "hanman"}, {"美漫", "meiman"}, {"Cosplay", "doujin_cosplay"}, {"3D", "3D"}, {"英文站", "english_site"}}
var jmOrderOptions = []jmOption{{"最新更新", "mr"}, {"最多浏览", "mv"}, {"最多图片", "mp"}, {"最多喜欢", "tf"}, {"评分", "tr"}, {"最多评论", "md"}}
var jmTimeOptions = []jmOption{{"全部时间", "a"}, {"今天", "t"}, {"本周", "w"}, {"本月", "m"}}

// jmSubcategories 返回适用于当前分类的子分类，供搜索与分类页共用。
func jmSubcategories(category string) []jmOption {
	subs := []jmOption{{"全部子分类", ""}}
	switch category {
	case "doujin":
		return append(subs, jmOption{"汉化", "chinese"}, jmOption{"日语", "japanese"}, jmOption{"CG", "CG"})
	case "single", "short":
		return append(subs, jmOption{"汉化", "chinese"}, jmOption{"日语", "japanese"})
	case "another":
		return append(subs, jmOption{"其他漫画", "other"}, jmOption{"3D", "3d"}, jmOption{"Cosplay", "cosplay"})
	}
	return subs
}

// jmListRoot 区分远端浏览根页与本地书架、详情和阅读页面。
func jmListRoot(kind jmPageKind) bool {
	return kind == jmBrowse || kind == jmOrbit || kind == jmDiscover || kind == jmCategories
}

// jmRootListing 返回根页唯一的分页快照，首次使用时初始化默认条件。
func (h *jmApp) jmRootListing(kind jmPageKind) *jmListing {
	if h.roots == nil {
		h.roots = map[jmPageKind]*jmListing{}
	}
	if h.roots[kind] == nil {
		h.roots[kind] = &jmListing{query: jmcomic.Query{Page: 1, Category: "0", Order: "mr", Time: "a"}}
	}
	return h.roots[kind]
}

// jmRememberInterrupted 标记被离开或切线取消的查询，返回时允许重新加载。
func (a *app) jmRememberInterrupted(h *jmApp) {
	if jmListRoot(h.kind) && h.busy {
		h.jmRootListing(h.kind).loaded = false
		h.loaded = false
	}
}

// jmRestoreRoot 恢复当前根页快照，不把其他页面游标带入本页。
func (a *app) jmRestoreRoot(h *jmApp, kind jmPageKind) {
	s := h.jmRootListing(kind)
	h.query, h.list, h.loaded, h.err = s.query, s.page, s.loaded, s.err
}

// jmLoadRoot 用不可变条件加载对应根页，旧响应不得污染其他根页。
func (a *app) jmLoadRoot(kind jmPageKind, q jmcomic.Query) {
	h := a.ensureJM()
	if h.svc == nil {
		return
	}
	a.jmStop(h)
	h.kind, h.root = kind, kind
	h.loaded, h.needsReload, h.busy, h.err = true, false, true, ""
	s := h.jmRootListing(kind)
	if s.query != q {
		s.page = jmcomic.Page{}
	}
	s.query, s.loaded, s.err = q, true, ""
	h.query, h.list = q, s.page
	gen := h.gen
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h.cancel = cancel
	svc := h.svc
	go func() {
		defer cancel()
		p, err := svc.List(ctx, q)
		a.post(func() {
			if !a.jmOwn(h, gen) || h.kind != kind {
				return
			}
			h.busy, h.cancel = false, nil
			if err != nil {
				s.err, h.err = err.Error(), err.Error()
				log.Printf("JMComic：浏览页面 %d 加载失败 %v", kind, err)
				return
			}
			s.page, h.list = p, p
			if kind == jmOrbit && h.orbitOffset >= len(p.Items) {
				h.orbitOffset = 0
			}
			log.Printf("JMComic：浏览页面 %d 已载入第 %d 页，%d 项", kind, q.Page, len(p.Items))
		})
	}()
}

// jmCycleOrbit 先切换当前页内批次，耗尽后才读取此来源的下一页。
func (a *app) jmCycleOrbit() {
	h := a.jm
	if h == nil || h.busy {
		return
	}
	if h.orbitOffset+orbitRing < len(h.list.Items) {
		h.orbitOffset += orbitRing
		h.orbitNotice = ""
	} else if h.list.HasMore {
		h.orbitOffset, h.orbitNotice = 0, ""
		q := h.query
		q.Page++
		a.jmLoadRoot(jmOrbit, q)
	} else {
		h.orbitNotice = "已看完当前来源，可重新加载或到发现浏览。"
	}
}

// jmDock 提供与红果一致的浮动导航，保留原有列表、书架和线路入口。
func (a *app) jmDock(c *ui.Context, h *jmApp) {
	if compactUI(c) {
		return
	}
	_, winH := c.Size()
	type item struct {
		label string     // 中文入口名。
		icon  *ui.SVG    // 已有导航图标。
		kind  jmPageKind // 目标根页面。
	}
	items := []item{{"引力场", iconOrbit, jmOrbit}, {"发现", iconCompass, jmDiscover}, {"分类", iconGrid, jmCategories}, {"漫画列表", iconSearch, jmBrowse}, {"漫画收藏", iconFollow, jmFavorites}, {"阅读历史", iconHistory, jmHistory}, {"线路设置", iconShuffle, jmRoutes}}
	dock := ui.Column(c.Key("jm-dock")).Absolute().Left(dockLeft).Top(max(66, (winH-350)/2)).Padding(8, 7).Gap(5).Radius(22).Clip().Background(pal.dockTint).Border(1, pal.dockBorder).Shadow(0, 16, 38, -8, pal.dockShadow).ZIndex(35)
	progress := min(max(dock.AnimateTo("expand", onOff(dock.Hovered(), float32(1), 0), ui.Snappy), 0), 1)
	dock.Width(dockCollapsedW + (dockExpandedW-dockCollapsedW)*progress)
	dock.Children(func() {
		for _, it := range items {
			if dockRow(c, fmt.Sprintf("jm-nav-%d", it.kind), it.icon, it.label, h.root == it.kind && h.kind != jmRoutes, pal.strong, min(max((progress-0.2)/0.8, 0), 1)) {
				if it.kind == jmRoutes {
					a.jmShowRoutes()
				} else {
					a.jmGoRoot(it.kind)
				}
			}
		}
	})
}

// jmOrbitSearch 渲染中央搜索及可恢复的批次操作。
func (a *app) jmOrbitSearch(c *ui.Context, h *jmApp, width float32) {
	ui.Column(c.Key("jm-orbit-hub")).Width(width).Gap(10).AlignItems(ui.Center).Label("漫画引力场搜索区").Children(func() {
		ui.Text(c, "发现下一本好漫画").FontSize(23).FontWeight(700).TextColor(pal.strong)
		ui.Row(c.Key("jm-orbit-search-row")).Width(width).Gap(8).Padding(8).Radius(16).Background(pal.searchTint).Border(1, pal.searchBorder).Children(func() {
			input := ui.TextInput(c.Key("jm-orbit-input"), &h.draft.Text).Bind(&h.searchBox).Grow(1).Height(36).Placeholder("搜索作品、作者或标签").Label("JMComic 搜索词")
			if ui.Button(c.Key("jm-orbit-search"), "搜索漫画").Clicked() || input.Submitted() {
				q := h.draft
				q.Page = 1
				a.jmLoadList(q)
			}
		})
		ui.Row(c.Key("jm-orbit-actions")).Gap(8).Children(func() {
			if ui.Button(c.Key("jm-orbit-cycle"), "换一批").Label("换一批漫画").Disabled(h.busy).Clicked() {
				a.jmCycleOrbit()
			}
			if ui.Button(c.Key("jm-orbit-hide"), onOff(h.orbitHidden, "显示周围漫画", "收起周围漫画")).Clicked() {
				h.orbitHidden = !h.orbitHidden
			}
		})
		if h.busy {
			ui.Text(c, "正在加载漫画…").FontSize(12).TextColor(pal.muted)
		} else if len(h.list.Items) == 0 {
			ui.Text(c, "当前来源没有漫画，可到发现或分类浏览。").FontSize(12).TextColor(pal.muted)
		}
		if h.orbitNotice != "" {
			ui.Text(c, h.orbitNotice).FontSize(12).TextColor(pal.muted)
			if ui.Button(c.Key("jm-orbit-refresh"), "重新加载漫画").Clicked() {
				h.orbitOffset, h.orbitNotice = 0, ""
				q := h.query
				q.Page = 1
				a.jmLoadRoot(jmOrbit, q)
			}
		}
	})
}

// jmOrbitView 使用现有双翼几何展示漫画封面，窄窗口回退为可滚动卡片。
func (a *app) jmOrbitView(c *ui.Context, h *jmApp) {
	w, height := c.Size()
	items := h.list.Items[min(h.orbitOffset, len(h.list.Items)):]
	items = items[:min(orbitRing, len(items))]
	if w < 900 || height < 650 {
		ui.Scroll(c.Key("jm-orbit-small")).Grow(1).Children(func() {
			ui.Column(c).Padding(20, 24).Gap(20).AlignItems(ui.Center).Children(func() {
				a.jmOrbitSearch(c, h, min(480, w-contentInset(c)-48))
				if !h.orbitHidden {
					ui.Row(c).Wrap().Gap(12).Children(func() {
						for _, album := range items {
							a.jmComicCard(c, h, album, 136, 176)
						}
					})
				}
			})
		})
		return
	}
	ui.Box(c.Key("jm-orbit-canvas")).Grow(1).Children(func() {
		rects := hgOrbitLayout(w, height)
		if !h.orbitHidden {
			for i, album := range items {
				r := rects[i]
				if i == 2 || i == 3 || i == 6 || i == 7 {
					r.y += 40
				}
				// 矩形高度包含封面、文字与内边距，不能只按封面尺寸摆放环绕卡片。
				ui.Box(c.Key("jm-orbit-position:" + album.ID)).Absolute().Left(max(12, r.x-contentLeft)).Top(max(0, r.y-75)).Width(r.w).Children(func() { a.jmComicCard(c, h, album, r.w, max(80, r.h-70)) })
			}
		}
		x, y, width, _ := hgOrbitHubRect(w, height)
		ui.Box(c.Key("jm-orbit-center")).Absolute().Left(x - contentLeft).Top(y - 62).ZIndex(5).Children(func() { a.jmOrbitSearch(c, h, width) })
	})
}

// jmDiscoveryView 显示有明确上游排序含义的发现频道。
func (a *app) jmDiscoveryView(c *ui.Context, h *jmApp) {
	ui.Row(c.Key("jm-discover-tabs")).Wrap().Padding(8, 24).Gap(8).Children(func() {
		for i, ch := range jmDiscoverChannels {
			if ui.Button(c.Key(fmt.Sprint("jm-discover-", i)), ch.label).Background(onOff(h.discover == i, pal.dockActiveBg, pal.raised)).TextColor(onOff(h.discover == i, pal.strong, pal.muted)).Clicked() {
				h.discover = i
				a.jmLoadRoot(jmDiscover, jmcomic.Query{Page: 1, Category: "0", Order: ch.order, Time: ch.time})
			}
		}
	})
	a.jmListView(c, h)
}

// jmCategoriesView 直接选择分类及子分类，并保留排序和时间范围。
func (a *app) jmCategoriesView(c *ui.Context, h *jmApp) {
	ui.Column(c.Key("jm-category-panel")).Padding(8, 24).Gap(8).Children(func() {
		ui.Row(c.Key("jm-category-buttons")).Wrap().Gap(6).Children(func() {
			for _, cat := range jmCategoriesOptions {
				if ui.Button(c.Key("jm-category:"+cat.value), cat.label).Label("分类 " + cat.label).Background(onOff(h.query.Category == cat.value, pal.dockActiveBg, pal.raised)).TextColor(onOff(h.query.Category == cat.value, pal.strong, pal.muted)).Clicked() {
					q := h.query
					q.Page, q.Text, q.Category, q.Subcategory = 1, "", cat.value, ""
					a.jmLoadRoot(jmCategories, q)
				}
			}
		})
		ui.Row(c.Key("jm-subcategory-buttons")).Wrap().Gap(6).Children(func() {
			for _, sub := range jmSubcategories(h.query.Category) {
				if ui.Button(c.Key("jm-subcategory:"+sub.value), sub.label).Label("子分类 " + sub.label).Background(onOff(h.query.Subcategory == sub.value, pal.dockActiveBg, pal.raised)).TextColor(onOff(h.query.Subcategory == sub.value, pal.strong, pal.muted)).Clicked() {
					q := h.query
					q.Page, q.Subcategory = 1, sub.value
					a.jmLoadRoot(jmCategories, q)
				}
			}
		})
		ui.Row(c.Key("jm-category-order")).Gap(8).Children(func() {
			q := h.query
			changed := jmSelect(c, "jm-category-sort", "分类排序", &q.Order, jmOrderOptions)
			changed = jmSelect(c, "jm-category-time", "分类时间范围", &q.Time, jmTimeOptions) || changed
			if changed {
				q.Page = 1
				a.jmLoadRoot(jmCategories, q)
			}
		})
	})
	a.jmListView(c, h)
}

// jmComicCard 将漫画卡片接入同一详情、收藏与阅读链路。
func (a *app) jmComicCard(c *ui.Context, h *jmApp, album jmcomic.Album, width, height float32) {
	ui.ButtonBase(c.Key("jm-card:"+album.ID)).Column().Width(width).Gap(7).Padding(8).Radius(12).Background(pal.raised).Border(1, pal.hairline).Label("打开漫画 " + album.Title).Children(func() {
		ui.Box(c.Key("jm-cover")).Width(width - 16).Height(height).Radius(8).Clip().Background(pal.press).Center().Children(func() {
			if bmp := h.covers.get(album.Cover); bmp != nil {
				ui.Image(c, bmp).Fill().Fit(ui.Cover)
			} else {
				ui.Icon(c, iconGrid).Size(30, 30).TextColor(pal.faint)
			}
		})
		ui.Text(c, strings.TrimSpace(album.Title)).FontSize(13).FontWeight(600).TextColor(pal.text).SingleLine().MaxWidth(width - 16)
		ui.Text(c, "JM"+album.ID).FontSize(11).TextColor(pal.faint)
	}).OnClick(func() { a.jmOpenAlbum(album.ID) })
}

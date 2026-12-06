package app

import (
	"fmt"
	"slices"
	"strings"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmOption 将高级筛选显示名称与上游代码对应。
type jmOption struct {
	label string // 中文选项名。
	value string // 请求参数值。
}

// jmSelect 使用项目既有选择控件编辑上游代码。
func jmSelect(c *ui.Context, key, label string, value *string, options []jmOption) bool {
	labels := make([]string, len(options))
	selected := options[0].label
	for i, o := range options {
		labels[i] = o.label
		if o.value == *value {
			selected = o.label
		}
	}
	changed := ui.Select(c.Key(key), &selected, labels).Width(138).Label(label).Changed()
	if changed {
		for _, o := range options {
			if o.label == selected {
				*value = o.value
				break
			}
		}
	}
	return changed
}

// jmView 渲染独立漫画页面与始终可进入的线路修复入口。
func (a *app) jmView(c *ui.Context) {
	h := a.ensureJM()
	a.jmEnsureLoaded()
	defer h.covers.sweep()
	ui.Box(c.Key("jm-root")).Fill().Background(pal.bg).Children(func() {
		a.topRight(c)
		a.jmDock(c, h)
		ui.Column(c.Key("jm-main")).Fill().PaddingStart(contentInset(c)).Children(func() {
			if !a.mobileTopBar(c) {
				ui.Row(c.Key("jm-top")).Height(topBarHeight).Padding(0, 160, 0, brandBarLeft()).Gap(12).AlignItems(ui.Center).DragWindow().Children(func() { a.brandSwitcher(c); ui.Text(c, "漫画阅读").FontSize(14).TextColor(pal.muted) })
			}
			ui.Row(c.Key("jm-nav")).Padding(4, 24).Gap(8).Wrap().Children(func() {
				if h.kind == jmDetail || h.kind == jmReader || h.kind == jmRoutes {
					if ui.Button(c.Key("jm-back"), "返回漫画页面").Clicked() {
						a.jmBack()
					}
				}
			})
			a.jmDownloadView(c)
			if h.libraryErr != "" {
				ui.Text(c, h.libraryErr).TextColor(pal.accent).FontSize(12).Margin(4, 24)
				if ui.Button(c.Key("jm-library-retry"), "重试读取书架").Margin(0, 24).Clicked() {
					a.jmRetryLibrary()
				}
			}
			if h.err != "" {
				ui.Row(c.Key("jm-error")).Padding(8, 24).Gap(12).AlignItems(ui.Center).Children(func() {
					ui.Text(c, h.err).TextColor(pal.accent).FontSize(13).Grow(1).Shrink(1)
					if h.kind != jmRoutes && h.svc != nil {
						if ui.Button(c.Key("jm-retry"), "重试漫画请求").Clicked() {
							a.jmReload()
						}
					}
				})
			}
			if h.svc == nil && h.kind != jmRoutes {
				ui.Text(c, "漫画服务尚未就绪，请打开线路设置修复配置。").TextColor(pal.muted).Margin(12, 24)
				return
			}
			switch h.kind {
			case jmOrbit:
				a.jmOrbitView(c, h)
			case jmDiscover:
				a.jmDiscoveryView(c, h)
			case jmCategories:
				a.jmCategoriesView(c, h)
			case jmRoutes:
				a.jmRoutesView(c, h)
			case jmDetail:
				a.jmDetailView(c, h)
			case jmReader:
				a.jmReaderView(c, h)
			default:
				a.jmListView(c, h)
			}
		})
	})
}

// jmSearchView 将搜索草稿明确提交为完整条件快照。
func (a *app) jmSearchView(c *ui.Context, h *jmApp) {
	ui.Column(c.Key("jm-search-panel")).Padding(8, 24).Gap(8).Children(func() {
		ui.Row(c.Key("jm-search-row")).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("jm-search-text"), &h.draft.Text).Bind(&h.searchBox).Grow(1).Height(36).Placeholder("搜索词、作者、标签或作品编号").Label("JMComic 搜索词")
			if ui.Button(c.Key("jm-search-submit"), "搜索漫画").Disabled(h.busy).Clicked() {
				q := h.draft
				q.Page = 1
				a.jmLoadList(q)
			}
			if ui.Button(c.Key("jm-advanced-toggle"), onOff(h.advanced, "收起高级搜索", "高级搜索")).Clicked() {
				h.advanced = !h.advanced
			}
		})
		if !h.advanced {
			return
		}
		ui.Row(c.Key("jm-filters")).Wrap().Gap(8).Children(func() {
			scope := fmt.Sprint(h.draft.MainTag)
			if jmSelect(c, "jm-scope", "漫画搜索范围", &scope, []jmOption{{"全部范围", "0"}, {"作品", "1"}, {"作者", "2"}, {"标签", "3"}, {"人物", "4"}}) {
				fmt.Sscan(scope, &h.draft.MainTag)
			}
			if jmSelect(c, "jm-category", "漫画分类", &h.draft.Category, jmCategoriesOptions) {
				h.draft.Subcategory = ""
			}
			jmSelect(c, "jm-subcategory", "漫画子分类", &h.draft.Subcategory, jmSubcategories(h.draft.Category))
			jmSelect(c, "jm-order", "漫画排序", &h.draft.Order, jmOrderOptions)
			jmSelect(c, "jm-time", "漫画时间范围", &h.draft.Time, jmTimeOptions)
		})
		ui.Text(c, "选择条件后点击搜索漫画。空搜索词按分类浏览，翻页保留已提交条件。").FontSize(12).TextColor(pal.faint)
	})
}

// jmListView 绘制分页浏览、收藏和历史的统一卡片入口。
func (a *app) jmListView(c *ui.Context, h *jmApp) {
	items := h.list.Items
	if jmListRoot(h.kind) {
		if h.kind == jmBrowse {
			a.jmSearchView(c, h)
		}
		ui.Row(c.Key("jm-pager")).Padding(6, 24).Gap(12).AlignItems(ui.Center).Children(func() {
			if ui.Button(c.Key("jm-list-prev"), "上一页").Label("上一页列表").Disabled(h.busy || h.query.Page <= 1).Clicked() {
				q := h.query
				q.Page--
				a.jmLoadRoot(h.kind, q)
			}
			ui.Text(c, fmt.Sprintf("第 %d 页", max(1, h.query.Page))).FontSize(13).TextColor(pal.text)
			if ui.Button(c.Key("jm-list-next"), "下一页").Label("下一页列表").Disabled(h.busy || !h.list.HasMore).Clicked() {
				q := h.query
				q.Page++
				a.jmLoadRoot(h.kind, q)
			}
			if h.list.Total > 0 {
				ui.Text(c, fmt.Sprintf("共 %d 部", h.list.Total)).FontSize(12).TextColor(pal.muted)
			}
		})
	} else {
		items = nil
		if h.library != nil {
			for _, e := range h.library.Entries(h.kind == jmFavorites) {
				items = append(items, e.Album)
			}
		}
	}
	if h.busy {
		ui.Text(c, "正在加载漫画…").TextColor(pal.muted).Margin(10, 24)
	}
	if len(items) == 0 && !h.busy {
		ui.Text(c, onOff(h.kind == jmFavorites, "还没有收藏漫画", onOff(h.kind == jmHistory, "还没有阅读记录", "没有匹配的漫画"))).TextColor(pal.muted).Margin(16, 24)
	}
	ui.Scroll(c.Key(fmt.Sprintf("jm-grid-scroll-%d-%d", h.kind, h.list.Number))).Grow(1).Children(func() {
		ui.Row(c.Key("jm-cards")).Wrap().Padding(12, 24, 28, 24).Gap(18).AlignItems(ui.Start).Children(func() {
			for _, album := range items {
				a.jmComicCard(c, h, album, 164, 192)
			}
		})
	})
}

// jmFavoriteButton 在详情及阅读页显示一致的收藏动作。
func (a *app) jmFavoriteButton(c *ui.Context, h *jmApp) {
	favorite := h.library != nil && h.library.IsFavorite(h.album.ID)
	label := onOff(favorite, "取消收藏", "收藏漫画")
	if ui.Button(c.Key("jm-favorite"), label).Disabled(h.library == nil || h.album.Title == "").Clicked() {
		a.jmFavorite()
	}
}

// jmDetailView 展示作品信息、收藏、续读和章节目录。
func (a *app) jmDetailView(c *ui.Context, h *jmApp) {
	if h.busy {
		ui.Text(c, "正在加载漫画详情…").Margin(12, 24).TextColor(pal.muted)
		return
	}
	ui.Scroll(c.Key("jm-detail-scroll")).Grow(1).Children(func() {
		ui.Column(c.Key("jm-detail")).Padding(16, 24, 32, 24).Gap(14).Children(func() {
			ui.Row(c.Key("jm-detail-header")).Gap(18).AlignItems(ui.Start).Children(func() {
				ui.Box(c.Key("jm-detail-cover")).Width(144).Height(192).Radius(8).Clip().Background(pal.press).Center().Children(func() {
					if bmp := h.covers.get(h.album.Cover); bmp != nil {
						ui.Image(c, bmp).Fill().Fit(ui.Cover).Label("漫画封面")
					} else {
						ui.Icon(c, iconGrid).Size(30, 30).TextColor(pal.faint)
					}
				})
				ui.Column(c.Key("jm-detail-summary")).Grow(1).Shrink(1).MinWidth(0).Gap(10).Children(func() {
					ui.Text(c, h.album.Title).FontSize(24).FontWeight(700).TextColor(pal.text)
					ui.Text(c, "JM"+h.album.ID+"  "+strings.Join(h.album.Authors, " / ")).FontSize(13).TextColor(pal.muted)
				})
			})
			ui.Row(c.Key("jm-detail-actions")).Gap(10).Children(func() {
				a.jmFavoriteButton(c, h)
				if ui.Button(c.Key("jm-download-album"), "下载整本").Label("下载整本漫画").Disabled(a.jmDownloadActive() || len(h.album.Chapters) == 0).Clicked() {
					a.jmStartDownloadAt(h.album, a.jmDownloadDirectory())
				}
				if ui.Button(c.Key("jm-download-options"), "下载设置").Label("漫画下载设置").Clicked() {
					a.jmOpenDownloadSettings()
				}
				if h.library != nil {
					if e, ok := h.library.Entry(h.album.ID); ok && e.Progress.ChapterID != "" {
						if ui.Button(c.Key("jm-continue"), fmt.Sprintf("继续阅读 · 第%d页", e.Progress.Page)).Label("继续阅读漫画").Clicked() {
							a.jmOpenPhoto(e.Progress.ChapterID, e.Progress.Page)
						}
					}
				}
			})
			if h.album.Description != "" {
				ui.Text(c, h.album.Description).FontSize(13).TextColor(pal.muted).MaxWidth(900)
			}
			if len(h.album.Tags) > 0 {
				ui.Text(c, strings.Join(h.album.Tags, " · ")).FontSize(12).TextColor(pal.faint)
			}
			ui.Text(c, fmt.Sprintf("章节目录 · %d 话", len(h.album.Chapters))).FontSize(17).FontWeight(600).TextColor(pal.text)
			ui.Row(c.Key("jm-chapters")).Wrap().Gap(10).Children(func() {
				for _, ch := range h.album.Chapters {
					if ui.Button(c.Key("jm-chapter:"+ch.ID), ch.Title).Label("阅读 " + ch.Title).Clicked() {
						a.jmOpenPhoto(ch.ID, 1)
					}
				}
			})
		})
	})
}

// jmReaderView 以正文和右侧竖向工具栏展示漫画阅读页。
func (a *app) jmReaderView(c *ui.Context, h *jmApp) {
	ui.Column(c.Key("jm-reader")).Grow(1).Gap(8).Children(func() {
		ui.Text(c, h.album.Title+" · "+h.photo.Title).FontSize(15).FontWeight(600).TextColor(pal.text).Margin(4, 24)
		w, _ := c.Size()
		const toolbarWidth float32 = 156
		// 两列共享可用宽度，正文缩放只影响滚动内容，不挤压右侧操作栏。
		viewportWidth := max(1, w-contentInset(c)-48-toolbarWidth-12)
		contentWidth := min(float32(960), max(1, viewportWidth-48)) * h.zoom
		ui.Row(c.Key("jm-reader-layout")).Grow(1).MinWidth(0).MinHeight(0).Gap(12).Padding(0, 24).AlignItems(ui.Stretch).Children(func() {
			ui.Column(c.Key("jm-reader-content")).Grow(1).Shrink(1).MinWidth(0).MinHeight(0).Gap(8).Children(func() {
				if h.busy || h.imageBusy {
					ui.Text(c, "正在加载正文…").TextColor(pal.muted).Margin(4, 0)
				}
				if a.jmReadingMode() == jmReadContinuous {
					a.jmContinuousView(c, h, contentWidth, viewportWidth)
					return
				}
				ui.ScrollBoth(c.Key(fmt.Sprintf("jm-page-scroll-%s-%d", h.chapterID, h.imagePage))).Grow(1).Children(func() {
					ui.Column(c.Key("jm-image-column")).MinWidth(max(viewportWidth, contentWidth+48)).Padding(8, 24, 32, 24).AlignItems(ui.Center).Children(func() {
						if h.bitmap != nil {
							iw, ih := h.bitmap.Size()
							height := contentWidth * float32(ih) / float32(max(1, iw))
							ui.Image(c, h.bitmap).Size(contentWidth, height).Fit(ui.Contain).Label("漫画正文")
						}
					})
				})
			})
			ui.Scroll(c.Key("jm-reader-sidebar")).Width(toolbarWidth).Shrink(0).MinHeight(0).Padding(0, 0, 24, 0).Children(func() {
				ui.Column(c.Key("jm-reader-tools")).Width(toolbarWidth).Gap(8).AlignItems(ui.Stretch).Children(func() {
					if ui.Button(c.Key("jm-reader-single"), "单页阅读").Width(toolbarWidth).Background(onOff(a.jmReadingMode() == jmReadSingle, pal.dockActiveBg, pal.raised)).Clicked() {
						a.jmSetReadMode(jmReadSingle)
					}
					if ui.Button(c.Key("jm-reader-continuous"), "连续阅读").Width(toolbarWidth).Background(onOff(a.jmReadingMode() == jmReadContinuous, pal.dockActiveBg, pal.raised)).Clicked() {
						a.jmSetReadMode(jmReadContinuous)
					}
					if strings.HasPrefix(h.err, "[JM_READER_SETTINGS_WRITE]") && ui.Button(c.Key("jm-reader-save-mode"), "保存阅读模式").Width(toolbarWidth).Clicked() {
						a.jmSaveReadMode(h)
					}
					if ui.Button(c.Key("jm-chapter-prev"), "上一章").Width(toolbarWidth).Disabled(h.busy || !jmHasChapter(h, -1)).Clicked() {
						a.jmStepChapter(-1)
					}
					if ui.Button(c.Key("jm-page-prev"), "上一页").Width(toolbarWidth).Label("上一页正文").Disabled(h.busy || h.imagePage <= 1).Clicked() {
						a.jmStepPage(-1)
					}
					ui.Text(c, fmt.Sprintf("第 %d / %d 页", h.imagePage, len(h.photo.Images))).FontSize(13).TextColor(pal.text).TextAlign(ui.Center).MaxLines(2)
					if ui.Button(c.Key("jm-page-next"), "下一页").Width(toolbarWidth).Label("下一页正文").Disabled(h.busy || h.imagePage >= len(h.photo.Images)).Clicked() {
						a.jmStepPage(1)
					}
					if ui.Button(c.Key("jm-chapter-next"), "下一章").Width(toolbarWidth).Disabled(h.busy || !jmHasChapter(h, 1)).Clicked() {
						a.jmStepChapter(1)
					}
					if ui.Button(c.Key("jm-zoom-out"), "缩小").Width(toolbarWidth).Label("缩小正文").Clicked() {
						h.zoom = max(0.5, h.zoom-0.2)
					}
					if ui.Button(c.Key("jm-zoom-fit"), "适宽").Width(toolbarWidth).Label("适宽阅读").Clicked() {
						h.zoom = 1
					}
					if ui.Button(c.Key("jm-zoom-in"), "放大").Width(toolbarWidth).Label("放大正文").Clicked() {
						h.zoom = min(2, h.zoom+0.2)
					}
					a.jmFavoriteButton(c, h)
					ui.Column(c.Key("jm-reader-jump")).Gap(8).AlignItems(ui.Stretch).Children(func() {
						input := ui.TextInput(c.Key("jm-reader-page-input"), &h.jumpText).Bind(&h.jumpBox).Width(toolbarWidth).Height(30).Placeholder("页码").Label("正文跳转页码")
						if ui.Button(c.Key("jm-reader-jump-submit"), "跳转页码").Width(toolbarWidth).Disabled(h.busy || len(h.photo.Images) == 0).Clicked() || input.Submitted() {
							a.jmSubmitJump()
						}
					})
				})
			})
		})
	})
}

// jmSaveRouteDraft 将单条编辑校验后加入候选草稿，不触碰生效配置。
func (a *app) jmSaveRouteDraft(h *jmApp) error {
	next := slices.Clone(h.routes)
	selected := h.selected
	r := jmcomic.Route{Name: strings.TrimSpace(h.name), URL: strings.TrimSpace(h.url)}
	if h.edit >= 0 && h.edit < len(next) {
		if selected == next[h.edit].URL {
			selected = strings.TrimRight(r.URL, "/")
		}
		next[h.edit] = r
	} else {
		next = append(next, r)
	}
	client, err := jmcomic.New(jmcomic.Config{Routes: next, CurrentURL: selected, Shunt: h.shunt})
	if err != nil {
		return err
	}
	cfg := client.Configuration()
	h.routes = cfg.Routes
	h.selected = cfg.CurrentURL
	h.edit = -1
	h.name = ""
	h.url = ""
	return nil
}

// jmRoutesView 提供地址增删改、当前地址与四条分流的显式配置。
func (a *app) jmRoutesView(c *ui.Context, h *jmApp) {
	ui.Scroll(c.Key("jm-routes-scroll")).Grow(1).Children(func() {
		ui.Column(c.Key("jm-routes-body")).Padding(16, 24, 36, 24).Gap(14).Children(func() {
			ui.Text(c, "访问地址与分流线路").FontSize(22).FontWeight(700).TextColor(pal.text)
			ui.Text(c, "地址与分流分别选择。编辑只作本地校验，点击保存并应用线路后生效。").FontSize(12).TextColor(pal.muted)
			for i, r := range slices.Clone(h.routes) {
				ui.Row(c.Key(fmt.Sprintf("jm-route-%d", i))).Padding(10).Gap(10).AlignItems(ui.Center).Radius(10).Background(pal.raised).Children(func() {
					ui.Column(c).Grow(1).Shrink(1).Gap(3).Children(func() {
						ui.Text(c, r.Name+onOff(h.selected == r.URL, " · 已选择", "")).FontSize(13).FontWeight(600).TextColor(pal.text)
						ui.Text(c, r.URL).FontSize(12).TextColor(pal.muted).SingleLine()
					})
					if ui.Button(c.Key("jm-route-select"), "选择").Label("选择地址 " + r.Name).Clicked() {
						h.selected = r.URL
					}
					if ui.Button(c.Key("jm-route-edit"), "编辑").Label("编辑地址 " + r.Name).Clicked() {
						h.edit = i
						h.name = r.Name
						h.url = r.URL
					}
					if ui.Button(c.Key("jm-route-delete"), "删除").Label("删除地址 " + r.Name).Disabled(len(h.routes) <= 1).Clicked() {
						h.routes = slices.Delete(slices.Clone(h.routes), i, i+1)
						if h.selected == r.URL {
							h.selected = h.routes[0].URL
						}
						h.edit = -1
						h.name = ""
						h.url = ""
					}
				})
			}
			ui.Row(c.Key("jm-address-editor")).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
				ui.TextInput(c.Key("jm-route-name-input"), &h.name).Bind(&h.nameBox).Width(160).Height(34).Placeholder("地址名称").Label("JMComic 地址名称")
				ui.TextInput(c.Key("jm-route-url-input"), &h.url).Bind(&h.urlBox).Width(350).Height(34).Placeholder("https://...").Label("JMComic 地址内容")
				if ui.Button(c.Key("jm-route-store"), onOff(h.edit >= 0, "保存地址草稿", "添加地址")).Clicked() {
					if err := a.jmSaveRouteDraft(h); err != nil {
						h.err = err.Error()
					} else {
						h.err = ""
					}
				}
			})
			ui.Row(c.Key("jm-shunts")).Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "分流线路").FontSize(13).TextColor(pal.text)
				for n := 1; n <= 4; n++ {
					if ui.Button(c.Key(fmt.Sprint("jm-shunt-", n)), fmt.Sprintf("线路%d%s", n, onOff(h.shunt == n, " ✓", ""))).Label(fmt.Sprintf("分流线路 %d", n)).Clicked() {
						h.shunt = n
					}
				}
			})
			ui.Row(c.Key("jm-route-actions")).Gap(10).Wrap().Children(func() {
				if ui.Button(c.Key("jm-route-apply"), "保存并应用线路").Clicked() {
					if h.name != "" || h.url != "" {
						if err := a.jmSaveRouteDraft(h); err != nil {
							h.err = err.Error()
							return
						}
					}
					if err := a.jmApplyRoutes(); err != nil {
						h.err = err.Error()
					}
				}
				if ui.Button(c.Key("jm-route-defaults"), "恢复默认地址").Clicked() {
					h.routes = jmcomic.DefaultRoutes()
					h.selected = h.routes[0].URL
					h.shunt = 1
					h.edit = -1
					h.name = ""
					h.url = ""
					h.err = ""
				}
				if ui.Button(c.Key("jm-route-publication"), "获取备用中转地址").Clicked() {
					c.OpenURL(jmcomic.PublicationURL)
				}
			})
			ui.Text(c, "备用入口如返回中转页，请从浏览器取得实际内容地址后填写。系统不会自动扫描或替换手动选择。").FontSize(12).TextColor(pal.faint)
		})
	})
}

package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/hub"
	"github.com/egoist/mygo/ui"
)

// huangguoRouting 是设置页和播放器实际调用的线路管理契约。
type huangguoRouting interface {
	CurrentURL() string
	Routes() []huangguo.Route
	SetRoutes([]huangguo.Route, string) error
	SetRoute(string) error
	RefreshRoutes(context.Context) ([]huangguo.Route, error)
}

// huangguoRouteEditor 将未保存输入与已生效线路隔离。
type huangguoRouteEditor struct {
	original string         // 编辑前的线路地址，用于定位配置项。
	route    huangguo.Route // 名称、地址及用途的待保存副本。
	nameBox  ui.Handle      // 名称输入框焦点。
	urlBox   ui.Handle      // 地址输入框焦点。
}

// huangguoLogo 使用本地绘制的黄果图标，避免运行时下载品牌图片。
var huangguoLogo = func() *ui.Bitmap {
	pic := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			dx, dy := x-32, y-35
			if dx*dx+dy*dy < 24*24 {
				pic.SetNRGBA(x, y, color.NRGBA{R: 245, G: 185, B: 42, A: 255})
			}
			if x >= 32 && x <= 44 && y >= 8 && y <= 16 && x+y >= 46 && x+y <= 56 {
				pic.SetNRGBA(x, y, color.NRGBA{R: 84, G: 144, B: 53, A: 255})
			}
			if x >= 21 && x <= 24 && y >= 26 && y <= 38 {
				pic.SetNRGBA(x, y, color.NRGBA{R: 255, G: 240, B: 185, A: 255})
			}
		}
	}
	return ui.NewBitmap(pic)
}()

// huangguoRuntimeDir 将黄果开发运行时文件限制在工作目录的 runtime 下。
func huangguoRuntimeDir() string {
	dir, err := os.Getwd()
	if err != nil {
		return filepath.Join("runtime", "huangguo")
	}
	// 测试从包目录运行时仍向上寻找项目根目录，避免生成 internal/app/runtime。
	for root := dir; ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			return filepath.Join(root, "runtime", "huangguo")
		}
		if filepath.Dir(root) == root {
			break
		}
	}
	return filepath.Join(dir, "runtime", "huangguo")
}

// isDramaMode 判断当前是否使用共享原生短剧界面。
func (a *app) isDramaMode() bool { return a.mode == modeHongguo || a.mode == modeHuangguo }

// hubSource 返回状态自身的来源，零值继续代表既有红果状态。
func (h *hgApp) hubSource() hub.Source {
	if h != nil && h.source == hub.Huangguo {
		return hub.Huangguo
	}
	return hub.Hongguo
}

// stashDramaState 保存当前短剧状态，使两个平台可以独立恢复页面和进度。
func (a *app) stashDramaState() {
	if a.dramaModes == nil {
		a.dramaModes = make(map[appMode]*hgApp)
	}
	if a.hg == nil {
		return
	}
	m := modeHongguo
	if a.hg.hubSource() == hub.Huangguo {
		m = modeHuangguo
	}
	a.dramaModes[m] = a.hg
}

// dramaForSource 查找指定来源的已初始化状态。
func (a *app) dramaForSource(src hub.Source) *hgApp {
	if a.hg != nil && a.hg.hubSource() == src {
		return a.hg
	}
	m := onOff(src == hub.Huangguo, modeHuangguo, modeHongguo)
	return a.dramaModes[m]
}

// dramaStates 按品牌顺序返回已初始化的状态，避免 Hub 重复列出活动指针。
func (a *app) dramaStates() []*hgApp {
	return []*hgApp{a.dramaForSource(hub.Hongguo), a.dramaForSource(hub.Huangguo)}
}

// ownsDrama 允许浏览响应更新各自所属的后台平台状态。
func (a *app) ownsDrama(h *hgApp) bool {
	return h != nil && (a.hg == h || a.dramaForSource(h.hubSource()) == h)
}

// ensureDramaSource 初始化 Hub 所需的平台，随后恢复前台状态。
func (a *app) ensureDramaSource(mode appMode) *hgApp {
	if h := a.dramaForSource(onOff(mode == modeHuangguo, hub.Huangguo, hub.Hongguo)); h != nil {
		return h
	}
	a.stashDramaState()
	activeMode, active := a.mode, a.hg
	a.mode, a.hg = mode, nil
	h := a.ensureHG()
	a.stashDramaState()
	a.mode, a.hg = activeMode, active
	return h
}

// ensureHuangguo 创建独立的匿名客户端、本地观看历史和封面缓存。
func (a *app) ensureHuangguo() *hgApp {
	if a.hg != nil && a.hg.hubSource() == hub.Huangguo {
		return a.hg
	}
	if h := a.dramaModes[modeHuangguo]; h != nil {
		a.hg = h
		return h
	}
	h := newHGApp(hg.Config{Direct: true})
	h.source = hub.Huangguo
	h.discChannel = "真人剧" // 黄果发现页默认选中 AI短剧目录。
	cfg := huangguo.Config{RuntimeDir: huangguoRuntimeDir(), BaseURL: a.huangguoURL, Routes: slices.Clone(a.huangguoRoutes)}
	newSvc := a.newHuangguoService
	if newSvc == nil {
		newSvc = func(c huangguo.Config) (hg.Service, error) { return huangguo.New(c) }
	}
	svc, err := newSvc(cfg)
	if err != nil {
		h.err = err.Error()
		log.Printf("黄果 HG_APP_INIT：客户端初始化失败：%v", err)
	} else {
		h.svc = svc
		if route, ok := svc.(huangguoRouting); ok {
			a.huangguoURL, a.huangguoRoutes = route.CurrentURL(), route.Routes()
		}
	}
	path := ""
	if a.settingsFile != "" {
		path = filepath.Join(filepath.Dir(a.settingsFile), "huangguo-history.json")
	}
	h.hist, err = hg.NewHistoryStore(path)
	if err != nil {
		h.err = "HG_HISTORY_OPEN：读取黄果观看记录失败"
		log.Printf("黄果 %s", h.err)
		h.hist, _ = hg.NewHistoryStore("")
	}
	h.res, _ = hg.NewReservationStore("")
	h.auth.checked = true
	a.hg = h
	a.stashDramaState()
	h.initImages(a)
	return h
}

// closeDramaModes 关闭所有短剧状态并完成各自历史落盘。
func (a *app) closeDramaModes() {
	a.huangguoCancelDownloads()
	a.stashDramaState()
	for _, h := range a.dramaStates() {
		if h != nil {
			a.hg = h
			a.hgClose()
		}
	}
	a.hg = nil
	a.dramaModes = nil
}

// dramaChannelLabel 为共享频道键提供当前平台的真实分类名称。
func (a *app) dramaChannelLabel(key string) string {
	if a.mode == modeHuangguo {
		switch key {
		case "推荐":
			return "AI短剧"
		case "真人剧":
			return "AI短剧"
		case "漫剧":
			return "AI漫剧"
		}
	}
	return key
}

// huangguoAPI 返回黄果配置接口，Hub 后台初始化不会改变前台页面。
func (a *app) huangguoAPI() (huangguoRouting, error) {
	h := a.ensureDramaSource(modeHuangguo)
	if h == nil || h.svc == nil {
		return nil, errors.New("HG_ROUTE_SERVICE：黄果服务未就绪")
	}
	r, ok := h.svc.(huangguoRouting)
	if !ok {
		return nil, errors.New("HG_ROUTE_CAPABILITY：当前服务无法管理线路")
	}
	return r, nil
}

// huangguoSwitchRoute 切线后重新解析同一集，保留实际进度和暂停状态。
func (a *app) huangguoSwitchRoute(raw string) error {
	r, err := a.huangguoAPI()
	if err != nil {
		return err
	}
	if err = r.SetRoute(raw); err != nil {
		return err
	}
	a.huangguoRefreshGen++
	a.huangguoRefreshing = false
	a.huangguoURL, a.huangguoRoutes = r.CurrentURL(), r.Routes()
	log.Printf("黄果 HG_ROUTE_SWITCH：手动切换线路 %s", a.huangguoURL)
	if a.mode == modeHuangguo && a.hg != nil {
		h := a.hg
		h.closeStackPrefetch()
		if hp := h.player; hp != nil {
			if ep, ok := hp.currentEpisode(); ok {
				hp.routePaused = hp.paused
				pos := hp.currentPos()
				if pos <= 0 {
					pos = hp.resume
				}
				a.hgCheckpoint(true)
				hp.closePrefetch()
				hp.releasePlayer()
				hp.finished = false
				a.hgLoadEpisodeStream(hp, ep, nil, nil, "", pos, hgPlaybackStart{})
			}
		} else {
			a.hgRetryIfErrored()
		}
	}
	a.saveSettings()
	return nil
}

// huangguoApplyRoutes 验证页面编辑后的完整配置，失败不影响客户端已有线路。
func (a *app) huangguoApplyRoutes(next []huangguo.Route, current string) error {
	h := a.ensureDramaSource(modeHuangguo)
	if h == nil {
		return errors.New("HG_ROUTE_SERVICE：黄果服务未就绪")
	}
	svc := h.svc
	// 损坏的旧配置可能使客户端初始化失败；用编辑后的配置重建，不要求先连上旧线路。
	if svc == nil {
		cfg := huangguo.Config{RuntimeDir: huangguoRuntimeDir(), BaseURL: current, Routes: slices.Clone(next)}
		var err error
		if a.newHuangguoService != nil {
			svc, err = a.newHuangguoService(cfg)
		} else {
			svc, err = huangguo.New(cfg)
		}
		if err != nil {
			return err
		}
	}
	r, ok := svc.(huangguoRouting)
	if !ok {
		return errors.New("HG_ROUTE_CAPABILITY：当前服务无法管理线路")
	}
	previous := r.CurrentURL()
	if err := r.SetRoutes(slices.Clone(next), current); err != nil {
		return err
	}
	if h.svc == nil {
		h.svc, h.err = svc, ""
		h.initImages(a)
		log.Printf("黄果 HG_ROUTE_REPAIR：已使用新线路恢复客户端")
	}
	a.huangguoURL, a.huangguoRoutes = r.CurrentURL(), r.Routes()
	a.huangguoRefreshGen++
	a.huangguoRefreshing = false
	// 配置变化后丢弃旧线路预热结果，当前流持有自身不可变的认证快照。
	h.closeStackPrefetch()
	if h.player != nil {
		h.player.closePrefetch()
	}
	if previous != a.huangguoURL {
		return a.huangguoSwitchRoute(a.huangguoURL)
	}
	log.Printf("黄果 HG_ROUTE_SAVE：已保存 %d 条线路", len(a.huangguoRoutes))
	a.saveSettings()
	return nil
}

// huangguoSaveRoute 校验完整候选配置后保存编辑，当前线路改址时继续播放同一集。
func (a *app) huangguoSaveRoute(original string, route huangguo.Route) error {
	next := slices.Clone(a.huangguoRoutes)
	i := slices.IndexFunc(next, func(r huangguo.Route) bool { return r.URL == original })
	if i < 0 {
		return errors.New("HG_ROUTE_EDIT_MISSING：该线路已变化，请重新编辑")
	}
	next[i] = route
	current := a.huangguoURL
	if current == original {
		current = route.URL
	}
	return a.huangguoApplyRoutes(next, current)
}

// huangguoRefreshRoutes 仅在用户点击后解析已配置发布入口的地址链接。
func (a *app) huangguoRefreshRoutes() {
	if a.huangguoRefreshing {
		return
	}
	r, err := a.huangguoAPI()
	if err != nil {
		a.toast = err.Error()
		return
	}
	a.huangguoRefreshing = true
	a.huangguoRefreshGen++
	gen := a.huangguoRefreshGen
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		routes, err := r.RefreshRoutes(ctx)
		cancel()
		a.post(func() {
			if gen != a.huangguoRefreshGen {
				return
			}
			a.huangguoRefreshing = false
			if err != nil {
				a.toast = err.Error()
				return
			}
			a.huangguoRoutes = routes
			a.toast = fmt.Sprintf("黄果线路已刷新，共 %d 条", len(routes))
			a.saveSettings()
		})
	}()
}

// huangguoRoutePicker 在普通页面和播放器选集抽屉内提供手动线路选择。
func (a *app) huangguoRoutePicker(c *ui.Context) {
	routes := a.huangguoRoutes
	labels := []string{}
	urls := []string{}
	label := ""
	for i, r := range routes {
		if r.Kind == "publication" {
			continue
		}
		v := fmt.Sprintf("%d · %s", i+1, r.Name)
		labels = append(labels, v)
		urls = append(urls, r.URL)
		if r.URL == a.huangguoURL {
			label = v
		}
	}
	if len(labels) == 0 {
		return
	}
	ui.Row(c.Key("huangguo-route-row")).Gap(6).AlignItems(ui.Center).PaddingX(8).Children(func() {
		ui.Text(c, "线路").FontSize(12).TextColor(pal.muted)
		if ui.Select(c.Key("huangguo-route"), &label, labels).Width(170).Label("黄果播放线路").Changed() {
			if i := slices.Index(labels, label); i >= 0 {
				if err := a.huangguoSwitchRoute(urls[i]); err != nil {
					a.toast = err.Error()
				}
			}
		}
		if ui.Button(c.Key("huangguo-route-settings"), "管理").Label("管理黄果线路").Clicked() {
			a.openSettings(settingsHuangguo)
		}
	})
}

// huangguoSettings 渲染当前线路、候选地址维护和显式刷新操作。
func (a *app) huangguoSettings(c *ui.Context, group func(string, func()), row func(string, string, func())) {
	if len(a.huangguoRoutes) == 0 {
		a.huangguoRoutes = huangguo.DefaultRoutes()
	}
	if e := a.huangguoEditor; e != nil {
		group("编辑线路", func() {
			row("名称", "保存后显示在切换菜单中", func() {
				ui.TextInputBase(c.Key("huangguo-edit-name"), &e.route.Name).Bind(&e.nameBox).Width(210).Height(30).Label("黄果线路名称")
			})
			row("地址", "HTTPS 站点根地址", func() {
				ui.TextInputBase(c.Key("huangguo-edit-url"), &e.route.URL).Bind(&e.urlBox).Width(210).Height(30).Label("黄果线路地址")
			})
			row("用途", "备用入口可手动选择；发布页用于发现地址", func() {
				kinds, labels := []string{"content", "entry", "publication"}, []string{"内容站", "备用入口", "地址发布页"}
				index := max(0, slices.Index(kinds, e.route.Kind))
				label := labels[index]
				if ui.Select(c.Key("huangguo-edit-kind"), &label, labels).Width(150).Label("黄果线路用途").Changed() {
					e.route.Kind = kinds[slices.Index(labels, label)]
				}
			})
			row("保存修改", "校验失败会保留原配置", func() {
				ui.Row(c).Gap(6).Children(func() {
					if ui.Button(c.Key("huangguo-edit-save"), "保存线路").Clicked() {
						if err := a.huangguoSaveRoute(e.original, e.route); err != nil {
							a.toast = err.Error()
						} else {
							a.huangguoEditor = nil
							a.toast = "黄果线路已保存"
						}
					}
					if ui.Button(c.Key("huangguo-edit-cancel"), "取消编辑").Clicked() {
						a.huangguoEditor = nil
					}
				})
			})
		})
	}
	group("访问线路", func() {
		row("当前内容线路", a.huangguoURL, func() { a.huangguoRoutePicker(c) })
		row("候选线路", "从备用入口和发布页发现内容地址", func() {
			if ui.Button(c.Key("huangguo-refresh"), onOff(a.huangguoRefreshing, "刷新中…", "刷新地址")).Disabled(a.huangguoRefreshing).Clicked() {
				a.huangguoRefreshRoutes()
			}
		})
		for i, r := range slices.Clone(a.huangguoRoutes) {
			kindLabel := "内容站"
			switch r.Kind {
			case "entry":
				kindLabel = "备用入口"
			case "publication":
				kindLabel = "地址发布页"
			}
			row(r.Name, r.URL+" · "+kindLabel, func() {
				if ui.Button(c.Key(fmt.Sprintf("huangguo-edit-%d", i)), "编辑").Label("编辑线路 " + r.Name).Clicked() {
					a.huangguoEditor = &huangguoRouteEditor{original: r.URL, route: r}
				}
				if ui.Button(c.Key(fmt.Sprintf("huangguo-remove-%d", i)), "删除").Disabled(r.URL == a.huangguoURL).Clicked() {
					next := slices.Delete(slices.Clone(a.huangguoRoutes), i, i+1)
					if err := a.huangguoApplyRoutes(next, a.huangguoURL); err != nil {
						a.toast = err.Error()
					}
				}
			})
		}
		row("添加内容地址", "HTTPS 站点根地址，保存后可在上方切换", func() {
			ui.Column(c).Gap(5).Children(func() {
				ui.TextInputBase(c.Key("huangguo-add-input"), &a.huangguoDraft).Bind(&a.huangguoDraftBox).Width(210).Height(30).Placeholder("https://...").Label("黄果新线路地址")
				if ui.Button(c.Key("huangguo-add"), "添加线路").Clicked() {
					url := strings.TrimSpace(a.huangguoDraft)
					next := append(slices.Clone(a.huangguoRoutes), huangguo.Route{Name: fmt.Sprintf("自定义 %d", len(a.huangguoRoutes)+1), URL: url, Kind: "content"})
					if err := a.huangguoApplyRoutes(next, a.huangguoURL); err != nil {
						a.toast = err.Error()
					} else {
						a.huangguoDraft = ""
					}
				}
			})
		})
		row("内置地址", "恢复最初配置的四个入口", func() {
			if ui.Button(c.Key("huangguo-defaults"), "恢复内置线路").Clicked() {
				defaults := huangguo.DefaultRoutes()
				if err := a.huangguoApplyRoutes(defaults, defaults[0].URL); err != nil {
					a.toast = err.Error()
				}
			}
		})
	})
	group("视频保存", func() {
		row("缓存目录", "缓存全剧默认写入此目录；留空使用系统 Downloads/MyDouyin-Huangguo", func() {
			ui.Row(c.Key("huangguo-save-dir-wrap")).Width(320).Height(32).PaddingX(10).Gap(6).AlignItems(ui.Center).
				Background(pal.searchTint).Border(1, onOff(c.Focused(a.huangguoSaveDirBox), pal.focusBorder, pal.searchBorder)).Children(func() {
				ui.TextInputBase(c.Key("huangguo-save-dir"), &a.huangguoSaveDir).Bind(&a.huangguoSaveDirBox).Grow(1).
					Placeholder(huangguoDefaultSaveDir()).FontSize(12).Label("黄果视频缓存目录")
			})
			if ui.Button(c.Key("huangguo-pick-save-dir"), "选择目录").Clicked() {
				a.huangguoPickSaveDir()
			}
			if ui.Button(c.Key("huangguo-open-save-dir"), "打开目录").Clicked() {
				if err := a.huangguoEnsureDownloadDir(); err != nil {
					a.toast = "打不开黄果缓存目录：" + err.Error()
				}
			}
		})
		row("当前目录", a.huangguoDownloadStatusText(), nil)
		row("FFmpeg MP4封装", "下载解密完成后，用 FFmpeg 无转码封装本地 MP4。留空使用原生下载；可填 PATH 中的 ffmpeg 命令或可执行文件绝对路径。", func() {
			ui.Column(c).Width(260).Gap(6).Children(func() {
				ui.Row(c.Key("huangguo-ffmpeg-wrap")).Width(260).Height(32).PaddingX(10).AlignItems(ui.Center).
					Background(pal.searchTint).Border(1, onOff(c.Focused(a.huangguoFFmpegBox), pal.focusBorder, pal.searchBorder)).Children(func() {
					ui.TextInputBase(c.Key("huangguo-ffmpeg"), &a.huangguoFFmpegPath).Bind(&a.huangguoFFmpegBox).Grow(1).
						Placeholder("留空使用原生下载").FontSize(12).Label("黄果 FFmpeg 路径")
				})
				ui.Row(c).Gap(6).Children(func() {
					if ui.Button(c.Key("huangguo-pick-ffmpeg"), "选择文件").Label("选择 FFmpeg 可执行文件").Clicked() {
						a.huangguoPickFFmpeg()
					}
					if ui.Button(c.Key("huangguo-clear-ffmpeg"), "清空").Label("清空 FFmpeg 路径").Disabled(strings.TrimSpace(a.huangguoFFmpegPath) == "").Clicked() {
						a.huangguoFFmpegPath = ""
						a.saveSettings()
						log.Printf("黄果 HG_DOWNLOAD_FFMPEG_CONFIG：已恢复原生下载")
					}
				})
			})
		})
	})
	group("当前支持范围", func() {
		row("公开解析", "支持 AI短剧、AI漫剧、搜索、选集与播放；评论、弹幕、账号和加密封面暂不支持。", func() {})
	})
}

// dramaMediaClient 按当前分集获取不可变 CDN 认证快照，避免下一集预热覆盖。
func dramaMediaClient(svc hg.Service, pb hg.Playback) *http.Client {
	if c, ok := svc.(interface{ PlaybackClient(string) *http.Client }); ok {
		return c.PlaybackClient(pb.EpisodeID)
	}
	return svc.MediaClient()
}

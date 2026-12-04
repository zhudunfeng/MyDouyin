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
			return "全部"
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
func (a *app) huangguoApplyRoutes() bool {
	r, err := a.huangguoAPI()
	if err == nil {
		err = r.SetRoutes(slices.Clone(a.huangguoRoutes), a.huangguoURL)
	}
	if err != nil {
		a.toast = err.Error()
		return false
	}
	a.huangguoURL, a.huangguoRoutes = r.CurrentURL(), r.Routes()
	a.huangguoRefreshGen++
	a.huangguoRefreshing = false
	a.saveSettings()
	return true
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
		if r.Kind != "" && r.Kind != "content" {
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
	group("访问线路", func() {
		row("当前内容线路", a.huangguoURL, func() { a.huangguoRoutePicker(c) })
		row("候选线路", "入口和发布页仅用于发现内容地址", func() {
			if ui.Button(c.Key("huangguo-refresh"), onOff(a.huangguoRefreshing, "刷新中…", "刷新地址")).Disabled(a.huangguoRefreshing).Clicked() {
				a.huangguoRefreshRoutes()
			}
		})
		for i, r := range slices.Clone(a.huangguoRoutes) {
			row(r.Name, r.URL+" · "+r.Kind, func() {
				if ui.Button(c.Key(fmt.Sprintf("huangguo-remove-%d", i)), "删除").Disabled(r.URL == a.huangguoURL).Clicked() {
					next := slices.Delete(slices.Clone(a.huangguoRoutes), i, i+1)
					api, err := a.huangguoAPI()
					if err == nil {
						err = api.SetRoutes(next, a.huangguoURL)
					}
					if err != nil {
						a.toast = err.Error()
					} else {
						a.huangguoRoutes = api.Routes()
						a.huangguoRefreshGen++
						a.saveSettings()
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
					api, err := a.huangguoAPI()
					if err == nil {
						err = api.SetRoutes(next, a.huangguoURL)
					}
					if err != nil {
						a.toast = err.Error()
					} else {
						a.huangguoRoutes = api.Routes()
						a.huangguoDraft = ""
						a.huangguoRefreshGen++
						a.saveSettings()
					}
				}
			})
		})
		row("内置地址", "恢复最初配置的四个入口", func() {
			if ui.Button(c.Key("huangguo-defaults"), "恢复内置线路").Clicked() {
				api, err := a.huangguoAPI()
				defaults := huangguo.DefaultRoutes()
				if err == nil {
					err = api.SetRoutes(defaults, defaults[0].URL)
				}
				if err != nil {
					a.toast = err.Error()
				} else {
					a.huangguoRoutes = api.Routes()
					if err = a.huangguoSwitchRoute(api.CurrentURL()); err != nil {
						a.toast = err.Error()
					}
				}
			}
		})
	})
	group("当前支持范围", func() {
		row("公开解析", "使用 UAV-Downloader 的分类、搜索、分集与 HLS 协议；评论、弹幕、账号和加密封面暂不支持。", func() {})
	})
}

// dramaMediaClient 按当前分集获取不可变 CDN 认证快照，避免下一集预热覆盖。
func dramaMediaClient(svc hg.Service, pb hg.Playback) *http.Client {
	if c, ok := svc.(interface{ PlaybackClient(string) *http.Client }); ok {
		return c.PlaybackClient(pb.EpisodeID)
	}
	return svc.MediaClient()
}

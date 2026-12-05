package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"douyin/internal/hub"
	"douyin/internal/jptt"
	"douyin/internal/tvbox"
	"github.com/egoist/mygo/ui"
)

// jpttLoadSearch 复用原生列表展示站点搜索分页，并保留HTTP与解析错误。
func (a *app) jpttLoadSearch(t *tvApp, s *tvSearchState, reset bool) {
	if t == nil || t.svc == nil || s == nil || s.paged == nil {
		return
	}
	l := s.paged
	if reset {
		l.reset()
	}
	if l.loading || (!reset && l.loaded && !l.hasMore) {
		return
	}
	site, ok := t.activeSite()
	if !ok {
		return
	}
	l.loading, l.err, s.running = true, "", true
	gen, listGen, page, svc := s.gen, l.gen, l.page, t.svc
	base := t.requestContext()
	go func() {
		ctx, cancel := context.WithTimeout(base, tvSearchTimeout)
		res, err := svc.Search(ctx, site, s.query, page)
		cancel()
		a.post(func() {
			if !a.ownsTV(t) || s.gen != gen || l.gen != listGen {
				return
			}
			l.loading, s.running = false, false
			if err != nil {
				l.err = tvErrorText(err)
				return
			}
			if res == nil {
				res = &tvbox.PageResult{}
			}
			l.loaded = true
			added := l.appendUnique(tvTagSite(res.Items, site))
			l.page++
			l.hasMore = added > 0 && (res.HasMore || (res.PageCount > 0 && page < res.PageCount))
		})
	}()
}

// jpttRouting 是桌面创建客户端后读取已验证配置的最小契约。
type jpttRouting interface {
	CurrentURL() string
	Routes() []jptt.Route
	Site() tvbox.Site
}

// jpttRouteEditor 将未保存名称与地址和活动线路隔离。
type jpttRouteEditor struct {
	original string     // 编辑前的规范化地址。
	route    jptt.Route // 待保存的名称与页面地址。
	nameBox  ui.Handle  // 名称输入框焦点。
	urlBox   ui.Handle  // 地址输入框焦点。
}

// isTVMode 判断当前是否使用共享的原生影视界面。
func (a *app) isTVMode() bool { return a.mode == modeTVBox || a.mode == modeJPTTVideo }

// jpttInputFocused 防止线路与会话编辑时触发播放器快捷键。
func (a *app) jpttInputFocused(c *ui.Context) bool {
	if c.Focused(a.jpttDraftBox) || c.Focused(a.jpttCookieBox) || c.Focused(a.jpttUABox) {
		return true
	}
	return a.jpttEditor != nil && (c.Focused(a.jpttEditor.nameBox) || c.Focused(a.jpttEditor.urlBox))
}

// hubSource 返回状态自身来源，旧状态的零值继续代表 MyTV。
func (t *tvApp) hubSource() hub.Source {
	if t != nil && t.source == hub.JPTTVideo {
		return hub.JPTTVideo
	}
	return hub.TVBox
}

// stashTVState 把活动影视状态登记到所属来源。
func (a *app) stashTVState() {
	if a.tvModes == nil {
		a.tvModes = map[appMode]*tvApp{}
	}
	if a.tv != nil {
		m := modeTVBox
		if a.tv.hubSource() == hub.JPTTVideo {
			m = modeJPTTVideo
		}
		a.tvModes[m] = a.tv
	}
}

// tvForSource 查询来源状态，不改变当前界面。
func (a *app) tvForSource(src hub.Source) *tvApp {
	if a.tv != nil && a.tv.hubSource() == src {
		return a.tv
	}
	m := modeTVBox
	if src == hub.JPTTVideo {
		m = modeJPTTVideo
	}
	return a.tvModes[m]
}

// ownsTV 允许浏览响应更新仍登记的后台状态。
func (a *app) ownsTV(t *tvApp) bool { return t != nil && a.tvForSource(t.hubSource()) == t }

// activeTV 限制播放器与前台操作只属于当前模式。
func (a *app) activeTV(t *tvApp) bool { return a.isTVMode() && a.tv == t && a.ownsTV(t) }

// requestContext 返回状态所属线路的请求上下文，兼容测试中的旧零值状态。
func (t *tvApp) requestContext() context.Context {
	if t != nil && t.requestCtx != nil {
		return t.requestCtx
	}
	return context.Background()
}

// ensureTVSource 初始化指定影视来源，不切换活动指针或模式。
func (a *app) ensureTVSource(m appMode) *tvApp {
	a.stashTVState()
	if t := a.tvModes[m]; t != nil {
		return t
	}
	var t *tvApp
	if m == modeJPTTVideo {
		t = a.newJPTT()
	} else {
		t = a.newMyTV()
	}
	a.tvModes[m] = t
	return t
}

// jpttConfig 为新配置绑定选定线路独有的会话快照。
func (a *app) jpttConfig(routes []jptt.Route, current, proxy string) (jptt.Config, error) {
	if current == "" {
		if len(routes) > 0 {
			current = routes[0].URL
		} else {
			current = jptt.DefaultRoutes()[0].URL
		}
	}
	normalized, err := jptt.NormalizeRoute(current)
	if err != nil {
		return jptt.Config{}, err
	}
	return jptt.Config{BaseURL: normalized, Routes: slices.Clone(routes), ProxyURL: strings.TrimSpace(proxy), UserAgent: a.jpttUserAgent, Cookie: a.jpttSessions[normalized]}, nil
}

// buildJPTT 创建并校验完整客户端，失败时不修改正在使用的配置。
func (a *app) buildJPTT(routes []jptt.Route, current, proxy string) (tvbox.Service, jpttRouting, error) {
	newSvc := a.newJPTTService
	if newSvc == nil {
		newSvc = func(c jptt.Config) (tvbox.Service, error) { return jptt.New(c) }
	}
	cfg, err := a.jpttConfig(routes, current, proxy)
	if err != nil {
		return nil, nil, err
	}
	svc, err := newSvc(cfg)
	if err != nil {
		return nil, nil, err
	}
	r, ok := svc.(jpttRouting)
	if !ok {
		return nil, nil, errors.New("JPTT_APP_CAPABILITY：客户端缺少页面线路能力")
	}
	return svc, r, nil
}

// newJPTT 创建独立站点、历史收藏和图片缓存，不探测真实站点。
func (a *app) newJPTT() *tvApp {
	dir := ""
	if a.settingsFile != "" {
		dir = filepath.Join(filepath.Dir(a.settingsFile), "jpttvideo")
	}
	t := newTVApp(tvbox.Config{ProfileDir: dir, ProxyURL: a.proxyURL}, nil, tvbox.NewStore(dir))
	t.source, t.root = hub.JPTTVideo, tvRootVod
	svc, r, err := a.buildJPTT(a.jpttRoutes, a.jpttURL, a.proxyURL)
	if err != nil {
		t.configErr = err.Error()
		log.Printf("JPTTVideo JPTT_APP_INIT：客户端初始化失败：%v", err)
		return t
	}
	t.svc = svc
	t.loaded = &tvbox.LoadedConfig{Sites: []tvbox.Site{r.Site()}}
	t.activeSiteKey = r.Site().Key
	a.jpttURL, a.jpttRoutes = r.CurrentURL(), r.Routes()
	a.jpttCookieDraft, a.jpttUADraft = a.jpttSessions[a.jpttURL], a.jpttUserAgent
	t.initImages(a)
	return t
}

// jpttApplyRoutes 先校验再替换服务，使旧会话和旧请求保持各自快照。
func (a *app) jpttApplyRoutes(routes []jptt.Route, current string) error {
	if len(routes) == 0 {
		return errors.New("JPTT_APP_ROUTE_EMPTY：至少保留一条访问线路")
	}
	svc, r, err := a.buildJPTT(routes, current, a.proxyURL)
	if err != nil {
		return err
	}
	a.jpttApplyClient(svc, r)
	return nil
}

// jpttApplyClient 发布已完整校验的客户端快照，供线路和现有代理入口共同调用。
func (a *app) jpttApplyClient(svc tvbox.Service, r jpttRouting) {
	t := a.ensureTVSource(modeJPTTVideo)
	if a.activeTV(t) {
		a.tvCheckpoint(true)
	}
	// 新代次作废所有浏览结果，清除加载标志，避免后台请求永远停在加载状态。
	if t.requestCancel != nil {
		t.requestCancel()
	}
	t.requestCtx, t.requestCancel = context.WithCancel(context.Background())
	t.configGen++
	t.releaseExtProxy()
	t.resetSite()
	for _, p := range t.stack {
		if p.search != nil {
			p.search.gen++
			p.search.running = false
			if p.search.paged != nil {
				p.search.paged.reset()
			}
		}
	}
	if tp := t.player; tp != nil {
		pos, paused := tp.currentPos(), tp.paused
		if pos <= 0 {
			pos = tp.resume
		}
		if tp.restorePaused != nil {
			paused = *tp.restorePaused
		}
		tp.releasePlayer()
		tp.detailGen++
		tp.detailLoaded, tp.detailLoading, tp.detailErr = false, false, ""
		tp.res, tp.errMsg = nil, ""
		tp.resume = pos
		tp.restorePaused = &paused
	}
	if t.img != nil {
		t.img.clear()
	}
	t.svc, t.configErr = svc, ""
	t.loaded = &tvbox.LoadedConfig{Sites: []tvbox.Site{r.Site()}}
	t.activeSiteKey = r.Site().Key
	if t.player != nil {
		t.player.site = r.Site()
	}
	a.jpttURL, a.jpttRoutes = r.CurrentURL(), r.Routes()
	a.jpttCookieDraft, a.jpttUADraft = a.jpttSessions[a.jpttURL], a.jpttUserAgent
	t.initImages(a)
	a.saveSettings()
	log.Printf("JPTTVideo JPTT_APP_ROUTES：已应用 %d 条线路，当前 %s", len(a.jpttRoutes), a.jpttURL)
	if a.activeTV(t) {
		if t.player != nil {
			a.tvLoadDetail(t.player)
		} else if top := t.top(); top != nil && top.search != nil {
			a.tvSearch(top.search.query)
		} else {
			a.tvEnsureActiveLoaded()
		}
	}
}

// jpttSwitchRoute 手动切换页面线路，保留同一影片的暂停和进度。
func (a *app) jpttSwitchRoute(raw string) error {
	found := slices.ContainsFunc(a.jpttRoutes, func(r jptt.Route) bool { return r.URL == raw })
	if !found {
		return errors.New("JPTT_APP_ROUTE_UNKNOWN：选择的线路不存在")
	}
	return a.jpttApplyRoutes(a.jpttRoutes, raw)
}

// jpttSaveRoute 新增或编辑一条地址，编辑当前项时同步选中地址。
func (a *app) jpttSaveRoute(original string, route jptt.Route) error {
	next, current := slices.Clone(a.jpttRoutes), a.jpttURL
	if original == "" {
		next = append(next, route)
	} else {
		i := slices.IndexFunc(next, func(r jptt.Route) bool { return r.URL == original })
		if i < 0 {
			return errors.New("JPTT_APP_ROUTE_EDIT_MISSING：待编辑线路已被移除")
		}
		next[i] = route
		if current == original {
			current = route.URL
		}
	}
	return a.jpttApplyRoutes(next, current)
}

// jpttDeleteRoute 删除线路，删除当前项后选择第一条剩余线路。
func (a *app) jpttDeleteRoute(raw string) error {
	i := slices.IndexFunc(a.jpttRoutes, func(r jptt.Route) bool { return r.URL == raw })
	if i < 0 {
		return errors.New("JPTT_APP_ROUTE_DELETE_MISSING：待删除线路已不存在")
	}
	if len(a.jpttRoutes) == 1 {
		return errors.New("JPTT_APP_ROUTE_LAST：不能删除最后一条线路")
	}
	next := slices.Delete(slices.Clone(a.jpttRoutes), i, i+1)
	current := a.jpttURL
	if current == raw {
		current = next[0].URL
	}
	if err := a.jpttApplyRoutes(next, current); err != nil {
		return err
	}
	delete(a.jpttSessions, raw)
	a.saveSettings()
	return nil
}

// jpttRouteSelector 在列表与播放页面展示相同的手动线路控件。
func (a *app) jpttRouteSelector(c *ui.Context, key string) {
	if a.mode != modeJPTTVideo {
		return
	}
	labels, selected := []string{}, ""
	for _, r := range a.jpttRoutes {
		label := r.Name + " · " + r.URL
		labels = append(labels, label)
		if r.URL == a.jpttURL {
			selected = label
		}
	}
	if ui.Select(c.Key(key), &selected, labels).Width(245).Label("JPTTVideo访问线路").Changed() {
		if i := slices.Index(labels, selected); i >= 0 {
			if err := a.jpttSwitchRoute(a.jpttRoutes[i].URL); err != nil {
				a.toast = err.Error()
			}
		}
	}
	if ui.Button(c.Key(key+"-settings"), "线路设置").Clicked() {
		a.openSettings(settingsJPTT)
	}
}

// jpttSettings 提供候选地址增改删、恢复默认及用户自填会话入口。
func (a *app) jpttSettings(c *ui.Context, group func(string, func()), row func(string, string, func())) {
	t := a.ensureTVSource(modeJPTTVideo)
	group("访问线路", func() {
		if t.configErr != "" {
			row("配置错误", t.configErr, nil)
		}
		for _, route := range slices.Clone(a.jpttRoutes) {
			r := route
			row(r.Name, r.URL, func() {
				if ui.Button(c.Key("jptt-use:"+r.URL), onOff(r.URL == a.jpttURL, "当前线路", "使用")).Disabled(r.URL == a.jpttURL).Label("使用JPTT线路 " + r.Name).Clicked() {
					if err := a.jpttSwitchRoute(r.URL); err != nil {
						a.toast = err.Error()
					}
				}
				if ui.Button(c.Key("jptt-edit:"+r.URL), "编辑").Label("编辑JPTT线路 " + r.Name).Clicked() {
					a.jpttEditor = &jpttRouteEditor{original: r.URL, route: r}
				}
				if ui.Button(c.Key("jptt-delete:"+r.URL), "删除").Label("删除JPTT线路 " + r.Name).Clicked() {
					if err := a.jpttDeleteRoute(r.URL); err != nil {
						a.toast = err.Error()
					}
				}
			})
		}
		if e := a.jpttEditor; e != nil {
			row("编辑线路", "保存后立即应用；HTTPS 根地址或 /cn 路径", func() {
				ui.Column(c).Gap(5).Children(func() {
					ui.TextInputBase(c.Key("jptt-edit-name"), &e.route.Name).Bind(&e.nameBox).Width(245).Height(30).Label("JPTT线路名称")
					ui.TextInputBase(c.Key("jptt-edit-url"), &e.route.URL).Bind(&e.urlBox).Width(245).Height(30).Label("JPTT线路地址")
					if ui.Button(c.Key("jptt-edit-save"), "保存线路").Clicked() {
						if err := a.jpttSaveRoute(e.original, e.route); err != nil {
							a.toast = err.Error()
						} else {
							a.jpttEditor = nil
						}
					}
				})
			})
		}
		row("添加地址", "允许 HTTPS 根地址及 /cn 语言路径", func() {
			ui.Column(c).Gap(5).Children(func() {
				ui.TextInputBase(c.Key("jptt-add-input"), &a.jpttDraft).Bind(&a.jpttDraftBox).Width(245).Height(30).Placeholder("https://...").Label("JPTT新线路地址")
				if ui.Button(c.Key("jptt-add"), "添加线路").Clicked() {
					if err := a.jpttSaveRoute("", jptt.Route{Name: fmt.Sprintf("自定义 %d", len(a.jpttRoutes)+1), URL: a.jpttDraft}); err != nil {
						a.toast = err.Error()
					} else {
						a.jpttDraft = ""
					}
				}
			})
		})
		row("默认地址", "恢复三条内置访问地址", func() {
			if ui.Button(c.Key("jptt-defaults"), "恢复默认线路").Clicked() {
				routes := jptt.DefaultRoutes()
				if err := a.jpttApplyRoutes(routes, routes[0].URL); err != nil {
					a.toast = err.Error()
				}
			}
		})
	})
	group("页面会话（可选）", func() {
		row("当前线路 Cookie", "仅发送到当前页面域；遇到验证页时可填写自己的合法会话。", func() {
			ui.TextInputBase(c.Key("jptt-cookie"), &a.jpttCookieDraft).Bind(&a.jpttCookieBox).Width(245).Height(30).Password().Label("JPTT当前线路Cookie")
		})
		row("User-Agent", "留空使用默认浏览器标识", func() {
			ui.TextInputBase(c.Key("jptt-ua"), &a.jpttUADraft).Bind(&a.jpttUABox).Width(245).Height(30).Label("JPTT浏览器标识")
		})
		row("应用会话", "线路之间分别保存 Cookie，媒体请求不携带页面 Cookie。", func() {
			if ui.Button(c.Key("jptt-session-save"), "应用页面会话").Clicked() {
				previous := maps.Clone(a.jpttSessions)
				oldUA := a.jpttUserAgent
				a.jpttUserAgent = a.jpttUADraft
				if a.jpttSessions == nil {
					a.jpttSessions = map[string]string{}
				}
				a.jpttSessions[a.jpttURL] = a.jpttCookieDraft
				if err := a.jpttApplyRoutes(a.jpttRoutes, a.jpttURL); err != nil {
					a.jpttSessions, a.jpttUserAgent = previous, oldUA
					a.toast = err.Error()
				}
			}
		})
	})
	group("播放", func() {
		row("外部播放器", "沿用原生播放器的外部播放能力与请求头代理", func() {
			if a.mode != modeJPTTVideo {
				if ui.Button(c.Key("jptt-enter-settings"), "进入 JPTTVideo").Clicked() {
					a.switchMode(modeJPTTVideo)
				}
				return
			}
			if ui.Button(c.Key("jptt-player-pick"), "选择程序").Clicked() {
				a.tvPickExternalPlayer()
			}
		})
	})
}

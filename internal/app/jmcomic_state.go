package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"time"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmPageKind 明确表示当前漫画页面，避免详情与阅读状态冲突。
type jmPageKind uint8

const (
	jmBrowse     jmPageKind = iota // 分类及搜索分页。
	jmFavorites                    // 本地收藏。
	jmHistory                      // 阅读历史。
	jmDetail                       // 作品详情及目录。
	jmReader                       // 正文逐页阅读。
	jmRoutes                       // 访问地址与分流配置。
	jmOrbit                        // 中央搜索与环绕封面首页。
	jmDiscover                     // 最新与热门发现。
	jmCategories                   // 分类与子分类直达。
)

// jmApp 是漫画页面状态的唯一主线程所有者。
type jmApp struct {
	svc         jmcomic.Service           // 独立漫画服务。
	library     *jmcomic.Library          // 本地收藏与续读书架。
	libraryErr  string                    // 书架读取错误，损坏文件不自动覆盖。
	kind        jmPageKind                // 当前页面。
	root        jmPageKind                // 返回详情前的列表根页面。
	routeBack   jmPageKind                // 线路页面关闭后恢复的页面。
	draft       jmcomic.Query             // 未提交的高级搜索条件。
	query       jmcomic.Query             // 已提交的分页条件。
	list        jmcomic.Page              // 上次成功的列表结果。
	loaded      bool                      // 是否已启动本次列表加载。
	album       jmcomic.Album             // 当前作品详情。
	photo       jmcomic.Photo             // 当前正文及不可变图片参数。
	chapterID   string                    // 当前目标章节编号。
	imagePage   int                       // 当前图片页码，从一开始。
	bitmap      *ui.Bitmap                // 只保留当前页正文位图。
	zoom        float32                   // 阅读显示宽度倍率。
	err         string                    // 当前可操作的错误。
	busy        bool                      // 目录或详情请求是否在途。
	imageBusy   bool                      // 正文图片是否在途。
	gen         uint64                    // 页面请求代次。
	imageGen    uint64                    // 图片请求代次。
	cancel      context.CancelFunc        // 页面请求取消函数。
	imageCancel context.CancelFunc        // 图片请求取消函数。
	covers      *images                   // 受限的封面图片加载器。
	searchBox   ui.Handle                 // 搜索输入焦点。
	nameBox     ui.Handle                 // 地址名称输入焦点。
	urlBox      ui.Handle                 // 地址内容输入焦点。
	routes      []jmcomic.Route           // 配置页候选草稿。
	selected    string                    // 配置页选中地址草稿。
	shunt       int                       // 配置页分流草稿。
	edit        int                       // 正在编辑的地址序号，负一表示新增。
	name        string                    // 当前地址名称草稿。
	url         string                    // 当前地址内容草稿。
	advanced    bool                      // 是否展开高级搜索面板。
	needsReload bool                      // 前台加载被中断后，返回时重新请求内容。
	roots       map[jmPageKind]*jmListing // 各浏览根页独立查询与分页快照。
	orbitOffset int                       // 引力场当前页内的批次起点。
	orbitHidden bool                      // 引力场是否收起周围封面。
	orbitNotice string                    // 引力场到达当前来源末尾的提示。
	discover    int                       // 当前发现频道下标。
	reader      *jmReaderState            // 连续正文的唯一页缓存与列表状态。
	readerSlots chan struct{}             // 跨阅读模式共享的正文请求上限。
	jumpText    string                    // 用户输入的目标正文页码。
	jumpBox     ui.Handle                 // 阅读页码输入框焦点。
}

// ensureJM 创建漫画服务和书架，不在未进入漫画时发起网络请求。
func (a *app) ensureJM() *jmApp {
	if a.jm != nil {
		return a.jm
	}
	q := jmcomic.Query{Page: 1, Category: "0", Order: "mr", Time: "a"}
	h := &jmApp{kind: jmOrbit, root: jmOrbit, draft: q, query: q, zoom: 1, edit: -1, imagePage: 1, roots: map[jmPageKind]*jmListing{}, readerSlots: make(chan struct{}, 2)}
	a.jm = h
	factory := a.newJMService
	if factory == nil {
		factory = func(cfg jmcomic.Config) (jmcomic.Service, error) { return jmcomic.New(cfg) }
	}
	svc, err := factory(jmcomic.Config{Routes: slices.Clone(a.jmRoutes), CurrentURL: a.jmURL, Shunt: a.jmShunt})
	if err != nil {
		h.err = err.Error()
	} else {
		h.svc = svc
		a.jmInitCovers(h)
	}
	file := ""
	if a.settingsFile != "" {
		file = filepath.Join(filepath.Dir(a.settingsFile), "jmcomic-library.json")
	}
	h.library, err = jmcomic.OpenLibrary(file)
	if err != nil {
		h.libraryErr = err.Error()
		log.Printf("JMComic：书架初始化失败 %v", err)
	}
	return h
}

// jmInitCovers 为当前服务建立有界封面加载器。
func (a *app) jmInitCovers(h *jmApp) {
	svc := h.svc
	h.covers = newImages(func(raw string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return svc.Cover(ctx, raw)
	}, a.post)
	h.covers.failed = func(err error) { log.Printf("JMComic：封面加载失败 %v", err) }
}

// jmStop 失效所有前台请求并释放正文，迟到结果不得覆盖新页面。
func (a *app) jmStop(h *jmApp) {
	if h == nil {
		return
	}
	a.jmRememberInterrupted(h)
	h.gen++
	h.imageGen++
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	if h.imageCancel != nil {
		h.imageCancel()
		h.imageCancel = nil
	}
	h.busy = false
	h.imageBusy = false
	h.bitmap = nil
	a.jmClearReader(h)
}

// jmSuspend 在切换模式或退出时清理前台资源，保留续读位置。
func (a *app) jmSuspend() {
	if a.jm == nil {
		return
	}
	a.jm.needsReload = a.jm.needsReload || a.jm.busy
	a.jmStop(a.jm)
	a.jm.covers.clear()
}

// jmClose 关闭漫画状态，所有持久化操作已在用户动作时完成。
func (a *app) jmClose() { a.jmSuspend(); a.jm = nil }

// jmOwn 判断异步响应是否仍属于当前活动的漫画页面。
func (a *app) jmOwn(h *jmApp, gen uint64) bool {
	return a.mode == modeJMComic && a.jm == h && h.gen == gen
}

// jmEnsureLoaded 在首次进入或恢复阅读时只启动必要请求。
func (a *app) jmEnsureLoaded() {
	h := a.ensureJM()
	if h.svc == nil {
		return
	}
	if h.needsReload && h.kind != jmRoutes && !h.busy {
		h.needsReload = false
		a.jmReload()
		return
	}
	if jmListRoot(h.kind) && !h.loaded && !h.busy {
		a.jmLoadRoot(h.kind, h.query)
	} else if h.kind == jmReader && !h.busy && !h.imageBusy && h.bitmap == nil && h.err == "" {
		if len(h.photo.Images) > 0 {
			if a.jmReadingMode() == jmReadSingle {
				a.jmLoadImage()
			} else if h.reader == nil {
				a.jmStartContinuous(h)
			}
		} else if h.chapterID != "" {
			a.jmOpenPhoto(h.chapterID, h.imagePage)
		}
	}
}

// jmLoadList 使用条件快照加载指定分页。
func (a *app) jmLoadList(q jmcomic.Query) {
	a.jmLoadRoot(jmBrowse, q)
}

// jmOpenAlbum 从卡片或书架打开同一作品详情链路。
func (a *app) jmOpenAlbum(id string) {
	h := a.ensureJM()
	if h.svc == nil {
		return
	}
	// 同编号列表封面是已展示的作品摘要，详情缺图时不能丢失或串到另一作品。
	summary := jmcomic.Album{ID: id}
	if h.album.ID == id {
		summary = h.album
	}
	if h.library != nil {
		if entry, ok := h.library.Entry(id); ok {
			summary = entry.Album
		}
	}
	for _, item := range h.list.Items {
		if item.ID == id && item.Cover != "" {
			summary = item
			break
		}
	}
	a.jmStop(h)
	h.kind = jmDetail
	h.needsReload = false
	h.album = summary
	h.err = ""
	h.busy = true
	gen := h.gen
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h.cancel = cancel
	svc := h.svc
	go func() {
		defer cancel()
		album, err := svc.Album(ctx, id)
		a.post(func() {
			if !a.jmOwn(h, gen) {
				return
			}
			h.busy = false
			h.cancel = nil
			if err != nil {
				h.err = err.Error()
				log.Printf("JMComic：详情加载失败 %v", err)
				return
			}
			if album.Cover == "" {
				album.Cover = summary.Cover
			}
			h.album = album
			if h.library != nil {
				// 只更新已有作品资料，不能因刷新封面改变收藏状态和最后阅读时间。
				if err := h.library.UpdateAlbum(album); err != nil {
					h.err = err.Error()
					log.Printf("JMComic：作品 %s 书架资料更新失败 %v", album.ID, err)
				}
			}
		})
	}()
}

// jmOpenPhoto 加载章节并在返回后夹取要恢复的合法页码。
func (a *app) jmOpenPhoto(id string, page int) {
	h := a.ensureJM()
	if h.svc == nil {
		return
	}
	a.jmStop(h)
	h.kind = jmReader
	h.needsReload = false
	h.chapterID = id
	h.photo = jmcomic.Photo{}
	h.imagePage = max(1, page)
	h.busy = true
	h.err = ""
	gen := h.gen
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h.cancel = cancel
	svc := h.svc
	go func() {
		defer cancel()
		photo, err := svc.Photo(ctx, id)
		a.post(func() {
			if !a.jmOwn(h, gen) {
				return
			}
			h.busy = false
			h.cancel = nil
			if err != nil {
				h.err = err.Error()
				log.Printf("JMComic：章节加载失败 %v", err)
				return
			}
			if photo.AlbumID != h.album.ID {
				h.err = "[JM_READER_ALBUM] 章节不属于当前作品"
				return
			}
			h.photo = photo
			h.imagePage = min(max(1, page), len(photo.Images))
			if a.jmReadingMode() == jmReadContinuous {
				a.jmStartContinuous(h)
			} else {
				a.jmLoadImage()
			}
		})
	}()
}

// jmCheckpoint 保存实际选中的章节与页码，失败时明确显示提示。
func (a *app) jmCheckpoint() {
	h := a.jm
	if h == nil || h.library == nil || h.chapterID == "" {
		return
	}
	if err := h.library.SetProgress(h.album, jmcomic.Progress{ChapterID: h.chapterID, Page: h.imagePage}); err != nil {
		h.err = err.Error()
		log.Printf("JMComic：阅读进度保存失败 %v", err)
	}
}

// jmLoadImage 按需只解码当前页并用独立代次拒绝旧图片。
func (a *app) jmLoadImage() {
	h := a.jm
	if h == nil || h.svc == nil || h.imagePage < 1 || h.imagePage > len(h.photo.Images) {
		return
	}
	if h.imageCancel != nil {
		h.imageCancel()
	}
	h.imageGen++
	imageGen, gen := h.imageGen, h.gen
	h.bitmap = nil
	h.err = ""
	h.imageBusy = true
	im := h.photo.Images[h.imagePage-1]
	svc := h.svc
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h.imageCancel = cancel
	go func() {
		defer cancel()
		var b []byte
		var err error
		select {
		case h.readerSlots <- struct{}{}:
			defer func() { <-h.readerSlots }()
			b, err = svc.Image(ctx, im)
		case <-ctx.Done():
			err = ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = &jmcomic.Error{Code: "JM_REQUEST_TIMEOUT", Message: "正文请求等待超时，请重试。"}
		}
		var bitmap *ui.Bitmap
		if err == nil {
			if err = ctx.Err(); err == nil {
				bitmap, err = ui.DecodeBitmap(b)
			}
		}
		a.post(func() {
			if !a.jmOwn(h, gen) || h.imageGen != imageGen {
				return
			}
			h.imageBusy = false
			h.imageCancel = nil
			if err != nil {
				h.err = "[JM_READER_IMAGE] 正文图片加载失败，请重试。"
				if _, ok := err.(*jmcomic.Error); ok {
					h.err = err.Error()
				}
				log.Printf("JMComic：正文页加载失败 %v", err)
				return
			}
			h.bitmap = bitmap
			a.jmCheckpoint()
		})
	}()
}

// jmStepPage 翻动正文页，越过章节边界时由明确的章节控件处理。
func (a *app) jmStepPage(delta int) {
	h := a.jm
	if h == nil {
		return
	}
	page := h.imagePage + delta
	if page < 1 || page > len(h.photo.Images) {
		return
	}
	h.imagePage = page
	if a.jmReadingMode() == jmReadContinuous {
		a.jmJumpReader(page)
	} else {
		a.jmLoadImage()
	}
}

// jmStepChapter 查找当前作品目录中的相邻章节。
func (a *app) jmStepChapter(delta int) {
	h := a.jm
	if h == nil {
		return
	}
	for i, ch := range h.album.Chapters {
		if ch.ID == h.chapterID {
			j := i + delta
			if j >= 0 && j < len(h.album.Chapters) {
				a.jmOpenPhoto(h.album.Chapters[j].ID, 1)
			}
			return
		}
	}
}

// jmHasChapter 判断相邻章节是否存在，避免可点击但无效果的目录按钮。
func jmHasChapter(h *jmApp, delta int) bool {
	for i, ch := range h.album.Chapters {
		if ch.ID == h.chapterID {
			return i+delta >= 0 && i+delta < len(h.album.Chapters)
		}
	}
	return false
}

// jmFavorite 将收藏动作保存到同一书架。
func (a *app) jmFavorite() {
	h := a.jm
	if h == nil || h.library == nil {
		return
	}
	if err := h.library.SetFavorite(h.album, !h.library.IsFavorite(h.album.ID)); err != nil {
		h.err = err.Error()
		log.Printf("JMComic：收藏保存失败 %v", err)
	}
}

// jmBack 恢复阅读、详情或线路页面的前一层。
func (a *app) jmBack() {
	h := a.jm
	if h == nil {
		return
	}
	a.jmStop(h)
	h.err = ""
	switch h.kind {
	case jmRoutes:
		h.kind = h.routeBack
	case jmReader:
		h.kind = jmDetail
	default:
		h.kind = h.root
	}
	if jmListRoot(h.kind) {
		a.jmRestoreRoot(h, h.kind)
	}
	a.jmEnsureLoaded()
}

// jmGoRoot 在浏览、收藏和历史页面之间切换。
func (a *app) jmGoRoot(kind jmPageKind) {
	h := a.ensureJM()
	a.jmRememberInterrupted(h)
	a.jmStop(h)
	h.kind = kind
	h.root = kind
	h.err = ""
	if jmListRoot(kind) {
		a.jmRestoreRoot(h, kind)
	}
	a.jmEnsureLoaded()
}

// jmShowRoutes 使用草稿隔离未保存的地址编辑。
func (a *app) jmShowRoutes() {
	h := a.ensureJM()
	if h.kind == jmRoutes {
		return
	}
	h.routeBack = h.kind
	h.needsReload = h.needsReload || h.busy
	a.jmStop(h)
	h.kind = jmRoutes
	h.err = ""
	h.routes = slices.Clone(a.jmRoutes)
	if h.svc != nil {
		cfg := h.svc.Configuration()
		h.routes = cfg.Routes
		h.selected = cfg.CurrentURL
		h.shunt = cfg.Shunt
	} else {
		h.selected = a.jmURL
		h.shunt = a.jmShunt
	}
	if len(h.routes) == 0 {
		h.routes = jmcomic.DefaultRoutes()
	}
	if h.selected == "" {
		h.selected = h.routes[0].URL
	}
	if h.shunt == 0 {
		h.shunt = 1
	}
	h.edit = -1
	h.name = ""
	h.url = ""
}

// jmApplyRoutes 校验整组草稿后应用，并同步确认设置文件写入结果。
func (a *app) jmApplyRoutes() error {
	h := a.ensureJM()
	if len(h.routes) == 0 {
		return fmt.Errorf("[JM_ROUTES_EMPTY] 请至少保留一个访问地址")
	}
	validated, err := jmcomic.New(jmcomic.Config{Routes: h.routes, CurrentURL: h.selected, Shunt: h.shunt})
	if err != nil {
		return err
	}
	cfg := validated.Configuration()
	if h.svc == nil {
		factory := a.newJMService
		if factory == nil {
			factory = func(c jmcomic.Config) (jmcomic.Service, error) { return jmcomic.New(c) }
		}
		h.svc, err = factory(cfg)
		if err != nil {
			return err
		}
		a.jmInitCovers(h)
	} else if err = h.svc.SetRoutes(cfg.Routes, cfg.CurrentURL, cfg.Shunt); err != nil {
		return err
	}
	a.jmStop(h)
	h.covers.clear()
	h.photo = jmcomic.Photo{} // 配置变化后不能继续使用旧线路的正文会话。
	h.orbitOffset, h.orbitNotice = 0, ""
	for _, listing := range h.roots {
		listing.loaded, listing.err, listing.page = false, "", jmcomic.Page{}
	}
	h.needsReload = true
	a.jmRoutes = slices.Clone(cfg.Routes)
	a.jmURL = cfg.CurrentURL
	a.jmShunt = cfg.Shunt
	if a.settingsFile != "" {
		if err = a.flushSettings(); err != nil {
			log.Printf("JMComic：线路设置写入失败 %v", err)
			return fmt.Errorf("[JM_SETTINGS_WRITE] 线路已生效，但设置未保存，请检查目录权限后重试")
		}
	}
	h.kind = h.routeBack
	h.err = ""
	a.jmReload()
	log.Printf("JMComic：线路配置已应用，分流 %d", cfg.Shunt)
	return nil
}

// jmRetryLibrary 在用户修复权限或文件后重新读取书架，绝不覆盖损坏原件。
func (a *app) jmRetryLibrary() {
	h := a.ensureJM()
	file := ""
	if a.settingsFile != "" {
		file = filepath.Join(filepath.Dir(a.settingsFile), "jmcomic-library.json")
	}
	library, err := jmcomic.OpenLibrary(file)
	if err != nil {
		h.libraryErr = err.Error()
		log.Printf("JMComic：重试读取书架失败 %v", err)
		return
	}
	h.library = library
	h.libraryErr = ""
	log.Printf("JMComic：漫画书架已重新读取")
}

// jmReload 保持作品、章节和页码并重新请求当前页面。
func (a *app) jmReload() {
	h := a.jm
	if h == nil {
		return
	}
	switch h.kind {
	case jmDetail:
		a.jmOpenAlbum(h.album.ID)
	case jmReader:
		a.jmOpenPhoto(h.chapterID, h.imagePage)
	case jmBrowse, jmOrbit, jmDiscover, jmCategories:
		a.jmLoadRoot(h.kind, h.query)
	}
}

// jmInputFocused 防止漫画输入触发全局播放器及模式快捷键。
func (a *app) jmInputFocused(c *ui.Context) bool {
	h := a.jm
	return a.mode == modeJMComic && h != nil && (c.Focused(h.searchBox) || c.Focused(h.nameBox) || c.Focused(h.urlBox) || c.Focused(h.jumpBox))
}

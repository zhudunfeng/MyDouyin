package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"douyin/internal/jmcomic"
	"github.com/egoist/mygo/ui"
)

// jmReadMode 区分页式阅读与当前章节连续滚动。
type jmReadMode string

const (
	jmReadSingle     jmReadMode = "single"     // 单页阅读，兼容旧配置。
	jmReadContinuous jmReadMode = "continuous" // 当前章节纵向连续阅读。
)

// jmReaderPageStatus 表示每页可观察的加载状态，失败后只接受手动重试。
type jmReaderPageStatus uint8

const (
	jmPageUnloaded jmReaderPageStatus = iota // 尚未加载或已驱逐。
	jmPageLoading                            // 已占用一个正文请求槽。
	jmPageReady                              // 正文位图已经可以展示。
	jmPageFailed                             // 可由本页重试的失败。
	jmPageDeferred                           // 当前预算不足，成为当前页后可继续加载。
)

const jmReaderPixelBudget int64 = 128 << 20 // 仅约束持有位图的像素估算，不代表进程或 GPU 内存。

// jmReaderPage 将图片的尺寸元数据与可驱逐的位图分开保存。
type jmReaderPage struct {
	status     jmReaderPageStatus // 当前页状态。
	bitmap     *ui.Bitmap         // 清晰正文位图，驱逐时去掉引用。
	width      int                // 已知原图宽度，驱逐后保留。
	height     int                // 已知原图高度，稳定占位比例。
	err        string             // 可直接展示的本页错误。
	cancel     context.CancelFunc // 本页请求的取消函数。
	token      uint64             // 防止同页重试的旧响应写回。
	deferredAt int                // 预算不足时暂停预载，当前阅读页改变后才重试。
}

// jmReaderState 只由主线程持有，后台任务只能提交结果。
type jmReaderState struct {
	list       ui.ListState          // 虚拟列表的行锚点与滚动位置。
	pages      map[int]*jmReaderPage // 按一开始的正文页号索引，元数据可保留整章。
	wanted     map[int]bool          // 当前可见区与邻页的有限请求集合。
	jump       int                   // 等待实际布局抵达的目标页，零表示正常滚动。
	jumpIssued bool                  // 目标跳转是否已提交给布局。
	width      float32               // 上一帧正文宽度，缩放后按当前页锚定。
	checkpoint int                   // 本章节最后保存的实际阅读页。
	first      int                   // 当前真实可见范围的首个页号。
	last       int                   // 当前真实可见范围的末个页号。
}

// jmParseReadMode 对旧设置和未知值使用单页兼容值。
func jmParseReadMode(raw string) jmReadMode {
	if raw == string(jmReadContinuous) {
		return jmReadContinuous
	}
	return jmReadSingle
}

// jmReadingMode 返回标准化的阅读偏好。
func (a *app) jmReadingMode() jmReadMode { return jmParseReadMode(string(a.jmReadMode)) }

// jmClearReader 取消连续任务并去掉全部大图引用，旧结果由所有者检查拒绝。
func (a *app) jmClearReader(h *jmApp) {
	if h.reader != nil {
		for _, p := range h.reader.pages {
			if p.cancel != nil {
				p.cancel()
			}
			p.bitmap = nil
		}
	}
	h.reader = nil
}

// jmStartContinuous 创建章节专属虚拟列表，并以当前页发出一次定位。
func (a *app) jmStartContinuous(h *jmApp) {
	if len(h.photo.Images) == 0 {
		return
	}
	r := &jmReaderState{pages: map[int]*jmReaderPage{}, wanted: map[int]bool{}, jump: h.imagePage}
	r.list.Key = func(row int) any { return fmt.Sprintf("%s:%d", h.chapterID, row) }
	if h.bitmap != nil {
		w, height := h.bitmap.Size()
		r.pages[h.imagePage] = &jmReaderPage{status: jmPageReady, bitmap: h.bitmap, width: w, height: height}
	}
	h.reader = r
	h.imageBusy = false
}

// jmSetReadMode 切换模式时保留当前章节页，并独立保存阅读偏好。
func (a *app) jmSetReadMode(mode jmReadMode) {
	h := a.jm
	if h == nil {
		return
	}
	if a.jmReadingMode() == mode {
		a.jmSaveReadMode(h)
		return
	}
	// 先读取真实可见页，尚未完成的跳转保持用户指定目标。
	if h.reader != nil && h.reader.jump == 0 {
		first, last := h.reader.list.Visible()
		if last >= first {
			h.imagePage = min(max(1, first+1), len(h.photo.Images))
		}
	}
	var current *ui.Bitmap
	if h.reader != nil {
		if p := h.reader.pages[h.imagePage]; p != nil {
			current = p.bitmap
		}
	} else {
		current = h.bitmap
	}
	if h.imageCancel != nil {
		h.imageCancel()
		h.imageCancel = nil
	}
	h.imageGen++
	a.jmClearReader(h)
	h.bitmap, h.imageBusy, h.err = current, false, ""
	a.jmReadMode = mode
	if mode == jmReadContinuous {
		a.jmStartContinuous(h)
	} else if h.bitmap == nil && !h.busy {
		a.jmLoadImage()
	}
	a.jmSaveReadMode(h)
	log.Printf("JMComic：阅读模式已切换为 %s，保留第 %d 页", mode, h.imagePage)
}

// jmSaveReadMode 同步保存模式，失败后保留可明确重试的设置错误。
func (a *app) jmSaveReadMode(h *jmApp) {
	if a.settingsFile != "" {
		if err := a.flushSettings(); err != nil {
			h.err = "[JM_READER_SETTINGS_WRITE] 阅读模式已生效，但设置保存失败，请检查目录后重新保存。"
			log.Printf("JMComic：阅读模式保存失败 %v", err)
			return
		}
	}
	if len(h.err) >= len("[JM_READER_SETTINGS_WRITE]") && h.err[:len("[JM_READER_SETTINGS_WRITE]")] == "[JM_READER_SETTINGS_WRITE]" {
		h.err = ""
	}
}

// jmJumpReader 在连续模式中按行锚点跳页，不重取章节或重置全部正文。
func (a *app) jmJumpReader(page int) {
	h := a.jm
	if h == nil || len(h.photo.Images) == 0 {
		return
	}
	page = min(max(1, page), len(h.photo.Images))
	h.imagePage = page
	if h.reader == nil {
		a.jmStartContinuous(h)
	}
	h.reader.jump, h.reader.jumpIssued = page, false
	h.bitmap = nil
}

// jmSubmitJump 验证输入页码并跳转，输入错误使用独立错误码。
func (a *app) jmSubmitJump() {
	h := a.jm
	page, err := strconv.Atoi(h.jumpText)
	if err != nil || page < 1 || page > len(h.photo.Images) {
		h.err = "[JM_READER_PAGE] 请输入当前章节范围内的页码。"
		return
	}
	h.err = ""
	if a.jmReadingMode() == jmReadContinuous {
		a.jmJumpReader(page)
	} else {
		h.imagePage = page
		a.jmLoadImage()
	}
}

// jmReaderEntry 按需建立页元数据，不会为整章创建请求或位图。
func (r *jmReaderState) jmReaderEntry(page int) *jmReaderPage {
	if r.pages[page] == nil {
		r.pages[page] = &jmReaderPage{}
	}
	return r.pages[page]
}

// jmReaderTrim 驱逐最远的大图，保留尺寸以避免重新滚回时高度变化。
func (a *app) jmReaderTrim(h *jmApp) {
	r := h.reader
	if r == nil {
		return
	}
	for {
		count, bytes := 0, int64(0)
		victim, distance := 0, -1
		victimOffscreen := false
		for page, p := range r.pages {
			if p.bitmap == nil {
				continue
			}
			count++
			bytes += int64(p.width) * int64(p.height) * 4
			d := page - h.imagePage
			if d < 0 {
				d = -d
			}
			offscreen := page < r.first || page > r.last
			if page != h.imagePage && (victim == 0 || offscreen && !victimOffscreen || offscreen == victimOffscreen && d > distance) {
				victim, distance = page, d
				victimOffscreen = offscreen
			}
		}
		if count <= max(6, r.last-r.first+1) && bytes <= jmReaderPixelBudget || victim == 0 {
			return
		}
		p := r.pages[victim]
		p.bitmap, p.status = nil, jmPageDeferred
		p.deferredAt = h.imagePage
	}
}

// jmReaderSchedule 仅对真实可见区及邻页启动最多两个请求，失败页等待明确重试。
func (a *app) jmReaderSchedule(h *jmApp, first, last int) {
	r := h.reader
	if r == nil {
		return
	}
	current := h.imagePage
	if r.first != first || r.last != last {
		// 视口变化后重新评估预算，旧窗口延后标记不能永久阻止可见页。
		for _, p := range r.pages {
			p.deferredAt = 0
		}
	}
	r.first, r.last = first, last
	order := []int{current}
	for page := first; page <= last; page++ {
		if page != current {
			order = append(order, page)
		}
	}
	for _, page := range []int{last + 1, first - 1} {
		if page >= 1 && page <= len(h.photo.Images) {
			order = append(order, page)
		}
	}
	r.wanted = map[int]bool{}
	for _, page := range order {
		r.wanted[page] = true
	}
	for page, p := range r.pages {
		if p.status == jmPageLoading && !r.wanted[page] && p.cancel != nil {
			p.cancel()
		}
	}
	a.jmReaderTrim(h)
	for _, page := range order {
		p := r.jmReaderEntry(page)
		if p.status == jmPageDeferred && (page == current || p.deferredAt != current) {
			p.status = jmPageUnloaded
		}
		if p.status != jmPageUnloaded {
			continue
		}
		if page != current && p.deferredAt == current {
			continue
		}
		// 已知超大邻页只有成为当前页后才再加载，避免预算驱逐后逐帧重下。
		if page != current {
			if cp := r.pages[current]; cp != nil && cp.bitmap != nil && int64(cp.width)*int64(cp.height)*4+int64(p.width)*int64(p.height)*4 > jmReaderPixelBudget {
				p.status, p.deferredAt = jmPageDeferred, current
				continue
			}
		}
		select {
		case h.readerSlots <- struct{}{}:
			a.jmReaderLoad(h, r, page, p)
		default:
			return
		}
	}
}

// jmReaderLoad 使用不可变图片条件在后台下载与解码，回主线程时核对多层归属。
func (a *app) jmReaderLoad(h *jmApp, r *jmReaderState, page int, p *jmReaderPage) {
	p.status, p.err = jmPageLoading, ""
	p.token++
	token, gen, imageGen := p.token, h.gen, h.imageGen
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	p.cancel = cancel
	im, svc := h.photo.Images[page-1], h.svc
	go func() {
		defer cancel()
		b, err := svc.Image(ctx, im)
		var bitmap *ui.Bitmap
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			bitmap, err = ui.DecodeBitmap(b)
		}
		if err == nil {
			err = ctx.Err()
		}
		<-h.readerSlots
		a.post(func() {
			if !a.jmOwn(h, gen) || h.reader != r || h.imageGen != imageGen || p.token != token {
				return
			}
			p.cancel = nil
			if errors.Is(err, context.Canceled) || !r.wanted[page] {
				p.status = jmPageUnloaded
				return
			}
			if err != nil {
				p.status, p.err = jmPageFailed, "[JM_READER_IMAGE] 正文图片加载失败，请重试此页。"
				var typed *jmcomic.Error
				if errors.As(err, &typed) {
					p.err = typed.Error()
				}
				log.Printf("JMComic：连续正文第 %d 页加载失败 %v", page, err)
				return
			}
			p.width, p.height = bitmap.Size()
			if int64(p.width)*int64(p.height)*4 > jmReaderPixelBudget {
				p.status, p.err = jmPageFailed, "[JM_READER_PIXELS] 正文图片超过阅读内存预算。"
				return
			}
			p.status, p.bitmap = jmPageReady, bitmap
			a.jmReaderTrim(h)
		})
	}()
}

// jmContinuousView 按页虚拟渲染，只有实际可见的就绪页会写入续读位置。
func (a *app) jmContinuousView(c *ui.Context, h *jmApp, width, viewportWidth float32) {
	if h.reader == nil {
		a.jmStartContinuous(h)
	}
	r := h.reader
	if r == nil {
		return
	}
	_, winH := c.Size()
	if r.width != 0 && r.width != width && r.jump == 0 {
		r.jump, r.jumpIssued = h.imagePage, false
	}
	r.width = width
	first, last := r.list.Visible()
	if r.jump != 0 {
		if !r.jumpIssued {
			r.list.ScrollTo(r.jump-1, ui.Start)
			r.jumpIssued = true
		} else if last >= first && first == r.jump-1 {
			r.jump = 0
		}
	}
	if last < first || r.jump != 0 {
		first, last = h.imagePage-1, h.imagePage-1
	} else {
		h.imagePage = min(max(1, first+1), len(h.photo.Images))
	}
	first, last = min(first+1, len(h.photo.Images)), min(last+1, len(h.photo.Images))
	a.jmReaderSchedule(h, first, last)
	p := r.jmReaderEntry(h.imagePage)
	h.bitmap, h.imageBusy = p.bitmap, p.status == jmPageLoading || p.status == jmPageUnloaded
	if r.jump == 0 && p.status == jmPageReady && r.checkpoint != h.imagePage {
		a.jmCheckpoint()
		r.checkpoint = h.imagePage
	}
	ui.List(c.Key("jm-continuous-list"), &r.list, len(h.photo.Images)+1, func(row int) {
		if row == len(h.photo.Images) {
			// 尾部至少留出一屏空间，使最后一张短页也能按页首定位，不依赖顶部控件高度。
			ui.Column(c).Height(winH).Padding(24).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "本章已读完").FontSize(15).TextColor(pal.muted)
				if jmHasChapter(h, 1) && ui.Button(c, "阅读下一章").Clicked() {
					a.jmStepChapter(1)
				}
			})
			return
		}
		page := row + 1
		entry := r.jmReaderEntry(page)
		height := width * 1.45
		if entry.width > 0 {
			height = width * float32(entry.height) / float32(entry.width)
		}
		ui.Column(c.Key(fmt.Sprint("jm-reader-row-", page))).Padding(6, 24, 12, 24).AlignItems(ui.Center).Gap(6).Children(func() {
			ui.Text(c, fmt.Sprintf("第 %d 页", page)).FontSize(11).TextColor(pal.faint)
			ui.Box(c.Key("jm-page-frame")).Width(width).Height(height).Background(pal.raised).Children(func() {
				if entry.bitmap != nil {
					ui.Image(c, entry.bitmap).Size(width, height).Fit(ui.Contain).Label(fmt.Sprintf("漫画正文 第%d页", page))
				} else {
					ui.Column(c).Fill().Padding(16).Gap(10).Children(func() {
						if entry.status == jmPageFailed {
							ui.Text(c, entry.err).MaxWidth(width - 32).TextColor(pal.accent)
							if ui.Button(c, "重试此页").Label(fmt.Sprintf("重试正文第%d页", page)).Clicked() {
								entry.status, entry.err = jmPageUnloaded, ""
							}
						} else {
							text := fmt.Sprintf("正在加载第 %d 页…", page)
							if entry.status == jmPageDeferred {
								text = "正文缓存预算已满，滚动到此页后加载。"
							}
							ui.Text(c, text).TextColor(pal.muted)
						}
					})
				}
			})
		})
	}).Grow(1).RowWidth(max(viewportWidth, width+48)).Label("连续漫画正文")
}

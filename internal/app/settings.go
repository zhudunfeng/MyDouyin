package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"douyin/internal/aisub"
	"douyin/internal/dy"
	"douyin/internal/huangguo"
	"douyin/internal/jmcomic"
	"douyin/internal/jptt"
	"douyin/internal/yt"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// settings are what the app keeps between launches: the choices of the
// settings dialog, and of the bar under the video that are the same ones
// (连播, the bullet comments, the definition, the volume). They live beside
// the login's cookies.
type settings struct {
	JPTTRoutes      []jptt.Route      `json:"jpttRoutes,omitempty"`      // JPTTVideo 候选页面线路。
	JPTTURL         string            `json:"jpttURL,omitempty"`         // JPTTVideo 当前访问地址。
	JPTTSessions    map[string]string `json:"jpttSessions,omitempty"`    // 各访问地址的用户会话。
	JPTTUserAgent   string            `json:"jpttUserAgent,omitempty"`   // 页面与媒体浏览器标识。
	JMComicRoutes   []jmcomic.Route   `json:"jmcomicRoutes,omitempty"`   // 漫画候选访问地址。
	JMComicURL      string            `json:"jmcomicURL,omitempty"`      // 漫画当前访问地址。
	JMComicShunt    int               `json:"jmcomicShunt,omitempty"`    // 漫画分流线路。
	JMComicReadMode string            `json:"jmcomicReadMode,omitempty"` // 漫画阅读模式。
	JMComicSaveDir  string            `json:"jmcomicSaveDir,omitempty"`  // 漫画整本下载的默认根目录。
	AutoNext        bool              `json:"autoNext"`
	SkipLive        bool              `json:"skipLive,omitempty"`
	LoudnessNorm    bool              `json:"loudnessNorm,omitempty"` // 音量均衡
	Danmaku         bool              `json:"danmaku"`
	DanmakuSpeed    float64           `json:"danmakuSpeed,omitempty"`
	DanmakuSize     float32           `json:"danmakuSize,omitempty"`
	DanmakuWeight   int               `json:"danmakuWeight,omitempty"`
	DanmakuStroke   string            `json:"danmakuStroke,omitempty"`
	DanmakuOpacity  float32           `json:"danmakuOpacity,omitempty"`
	DanmakuArea     float32           `json:"danmakuArea,omitempty"`
	DanmakuMerge    *bool             `json:"danmakuMerge,omitempty"` // nil or true folds repeats into one, as 来了×12
	DanmakuBlock    []string          `json:"danmakuBlock,omitempty"` // words whose bullet comments are not shown
	Quality         string            `json:"quality"`                // "" or 智能 for Douyin's pick
	LiveQuality     string            `json:"liveQuality,omitempty"`  // "" or 智能 for live default
	Volume          float64           `json:"volume"`
	PlaybackSpeed   float64           `json:"playbackSpeed"`
	SpeedStep       float64           `json:"speedStep,omitempty"` // 调速步进 of the speed keys
	Muted           bool              `json:"muted"`
	AutoUpdate      bool              `json:"autoUpdate"`
	Theme           string            `json:"theme,omitempty"` // "", "light", or "dark"
	Mode            string            `json:"mode,omitempty"`
	HuangguoURL     string            `json:"huangguoURL,omitempty"`     // 黄果当前线路。
	HuangguoRoutes  []huangguo.Route  `json:"huangguoRoutes,omitempty"`  // 黄果可配置候选线路。
	HuangguoSaveDir string            `json:"huangguoSaveDir,omitempty"` // 黄果视频缓存与默认保存目录。
	HGDirect        *bool             `json:"hgDirect,omitempty"`
	HGSignerURL     string            `json:"hgSignerURL,omitempty"`
	HGSignerToken   string            `json:"hgSignerToken,omitempty"`
	HGFeedScope     string            `json:"hgFeedScope,omitempty"`    // what 红果刷剧 plays: "" for all, 真人剧 or 漫剧
	HGFeedEpisodes  bool              `json:"hgFeedEpisodes,omitempty"` // 刷剧's wheel and ↑/↓ go to the next episode, not drama
	HGSourceReader  bool              `json:"hgSourceReader,omitempty"` // Media Engine here rejected 红果's HEVC (#52)
	ProxyURL        string            `json:"proxyUrl,omitempty"`       // TikTok's proxy, http(s):// or socks5://; "" finds the system's
	TikTokRegion    string            `json:"tiktokRegion,omitempty"`   // e.g. "US", "JP", "GB"
	Subtitles       *bool             `json:"subtitles,omitempty"`      // nil or true shows WebVTT subtitles on TikTok
	SubTranslate    *bool             `json:"subTranslate,omitempty"`   // nil or true translates non-Chinese subtitles to Chinese
	SubtitleSize    float32           `json:"subtitleSize,omitempty"`   // 字幕大小, a scale of subSizes; 0 for 标准
	SeeThrough      float64           `json:"seeThrough,omitempty"`     // the pinned window's and 小窗's 透明度, 0 to maxSeeThrough
	CloseToTray     bool              `json:"closeToTray,omitempty"`    // 关闭窗口时缩到托盘 rather than quit
	KeepOverlays    bool              `json:"keepOverlays,omitempty"`   // 沉浸播放 off: Douyin's overlays stay while it plays (#143)
	Companion       bool              `json:"companion,omitempty"`      // 客厅伴侣服务: serve paired MyDouyin TVs on the LAN
	UIScale         float32           `json:"uiScale,omitempty"`        // 界面大小, one of uiScales; 0 for 100%
	YTQuality       int               `json:"ytQuality,omitempty"`      // MyYouTube's 固定画质, a height of ytQualities; 0 for 自动 (#128)
	YTTheater       bool              `json:"ytTheater,omitempty"`      // MyYouTube opens videos in 剧场 (#130)
	AISub           *aisub.Config     `json:"aiSub,omitempty"`          // AI 实时字幕用户自填接口配置
	AISubAuto       bool              `json:"aiSubAuto,omitempty"`      // 无自带字幕时自动启用 AI 字幕

	HuangguoFFmpegPath string `json:"huangguoFFmpegPath,omitempty"` // 黄果本地 MP4 封装程序路径或 PATH 命令。

	// KeyBindings are the shortcuts bound to other keys than their defaults,
	// by keyAction id, as "speedUp": "Shift+Period"; "" for none.
	KeyBindings map[string]string `json:"keyBindings,omitempty"`
}

func (s settings) equal(other settings) bool {
	d1, d2 := true, true
	if s.HGDirect != nil {
		d1 = *s.HGDirect
	}
	if other.HGDirect != nil {
		d2 = *other.HGDirect
	}
	eqBoolPtr := func(a, b *bool, def bool) bool {
		va, vb := def, def
		if a != nil {
			va = *a
		}
		if b != nil {
			vb = *b
		}
		return va == vb
	}
	eqAISub := func(a, b *aisub.Config) bool {
		var va, vb aisub.Config
		if a != nil {
			va = a.Normalized()
		}
		if b != nil {
			vb = b.Normalized()
		}
		return va == vb
	}
	return s.AutoNext == other.AutoNext &&
		s.JMComicReadMode == other.JMComicReadMode &&
		s.JMComicSaveDir == other.JMComicSaveDir &&
		s.JMComicURL == other.JMComicURL && s.JMComicShunt == other.JMComicShunt && slices.Equal(s.JMComicRoutes, other.JMComicRoutes) &&
		s.SkipLive == other.SkipLive &&
		s.LoudnessNorm == other.LoudnessNorm &&
		s.Danmaku == other.Danmaku &&
		s.DanmakuSpeed == other.DanmakuSpeed &&
		s.DanmakuSize == other.DanmakuSize &&
		s.DanmakuWeight == other.DanmakuWeight &&
		s.DanmakuStroke == other.DanmakuStroke &&
		s.DanmakuOpacity == other.DanmakuOpacity &&
		s.DanmakuArea == other.DanmakuArea &&
		eqBoolPtr(s.DanmakuMerge, other.DanmakuMerge, true) &&
		slices.Equal(s.DanmakuBlock, other.DanmakuBlock) &&
		s.Quality == other.Quality &&
		s.LiveQuality == other.LiveQuality &&
		s.Volume == other.Volume &&
		s.PlaybackSpeed == other.PlaybackSpeed &&
		s.SpeedStep == other.SpeedStep &&
		s.Muted == other.Muted &&
		s.AutoUpdate == other.AutoUpdate &&
		s.Theme == other.Theme &&
		s.Mode == other.Mode &&
		s.HuangguoURL == other.HuangguoURL && slices.Equal(s.HuangguoRoutes, other.HuangguoRoutes) && s.HuangguoSaveDir == other.HuangguoSaveDir &&
		s.HuangguoFFmpegPath == other.HuangguoFFmpegPath &&
		d1 == d2 &&
		s.HGSignerURL == other.HGSignerURL &&
		s.HGSignerToken == other.HGSignerToken &&
		s.HGFeedScope == other.HGFeedScope &&
		s.HGFeedEpisodes == other.HGFeedEpisodes &&
		s.HGSourceReader == other.HGSourceReader &&
		s.ProxyURL == other.ProxyURL &&
		s.TikTokRegion == other.TikTokRegion &&
		eqBoolPtr(s.Subtitles, other.Subtitles, true) &&
		eqBoolPtr(s.SubTranslate, other.SubTranslate, true) &&
		s.SubtitleSize == other.SubtitleSize &&
		s.SeeThrough == other.SeeThrough &&
		s.CloseToTray == other.CloseToTray &&
		s.KeepOverlays == other.KeepOverlays &&
		s.Companion == other.Companion &&
		s.UIScale == other.UIScale &&
		s.YTQuality == other.YTQuality &&
		s.YTTheater == other.YTTheater &&
		eqAISub(s.AISub, other.AISub) &&
		s.AISubAuto == other.AISubAuto &&
		maps.Equal(s.KeyBindings, other.KeyBindings)
}

// defaultSettings are a first launch's. HGDirect stays nil so unmarshaling
// cannot mutate a shared pointer and absent values default to true.
var defaultSettings = settings{Danmaku: true, Volume: 1, PlaybackSpeed: 1, AutoUpdate: true}

// settingsFile is where they are kept; "" without a configuration
// directory, as in a test.
func settingsFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "Douyin", "settings.json")
}

// loadSettings reads the settings, the defaults for what is not there, and
// puts them in place.
func (a *app) loadSettings(file string) {
	s := defaultSettings
	if b, err := os.ReadFile(file); err == nil {
		json.Unmarshal(b, &s) // a damaged file leaves the defaults
	} else if !errors.Is(err, os.ErrNotExist) {
		a.toast = "设置没读出来：" + err.Error()
	}
	hgDirect := true
	if s.HGDirect != nil {
		hgDirect = *s.HGDirect
	}
	a.autoNext, a.dmOff, a.quality, a.liveQuality, a.upd.auto = s.AutoNext, !s.Danmaku, s.Quality, s.LiveQuality, s.AutoUpdate
	a.setSkipLive(s.SkipLive)
	a.setDanmakuStyle(danmakuStyle{
		Speed:   s.DanmakuSpeed,
		Size:    s.DanmakuSize,
		Weight:  s.DanmakuWeight,
		Stroke:  s.DanmakuStroke,
		Opacity: s.DanmakuOpacity,
		Area:    s.DanmakuArea,
	})
	a.dmMergeOff = s.DanmakuMerge != nil && !*s.DanmakuMerge
	a.setDanmakuBlock(s.DanmakuBlock)
	a.orbit.theme = s.Theme
	a.mode = parseAppMode(s.Mode)
	a.jpttURL, a.jpttRoutes = s.JPTTURL, slices.Clone(s.JPTTRoutes)
	a.jpttSessions, a.jpttUserAgent = maps.Clone(s.JPTTSessions), s.JPTTUserAgent
	a.jmRoutes = slices.Clone(s.JMComicRoutes)
	a.jmURL = s.JMComicURL
	a.jmShunt = s.JMComicShunt
	a.jmReadMode = jmParseReadMode(s.JMComicReadMode)
	a.jmSaveDir = strings.TrimSpace(s.JMComicSaveDir)
	a.jmSaveDirDraft = a.jmSaveDir
	a.huangguoURL, a.huangguoRoutes = s.HuangguoURL, slices.Clone(s.HuangguoRoutes)
	a.huangguoSaveDir = strings.TrimSpace(s.HuangguoSaveDir)
	a.huangguoFFmpegPath = strings.TrimSpace(s.HuangguoFFmpegPath)
	a.hgDirect = hgDirect
	a.hgSignerURL = strings.TrimSpace(s.HGSignerURL)
	a.hgSignerToken = strings.TrimSpace(s.HGSignerToken)
	if slices.ContainsFunc(hgFeedScopes, func(sc struct{ label, value string }) bool { return sc.value == s.HGFeedScope }) {
		a.hgFeedScope = s.HGFeedScope
	}
	a.hgFeedEpisodes = s.HGFeedEpisodes
	a.hgSourceReader = s.HGSourceReader
	a.applyThemeSource()
	a.loudnessNorm = s.LoudnessNorm
	loudnessNormNow.Store(a.loudnessNorm)
	a.setVolume(s.Volume, s.Muted)
	a.setSpeed(s.PlaybackSpeed)
	a.speedStep = s.SpeedStep
	a.setKeyBindings(resolveKeys(s.KeyBindings))
	a.subtitlesOff = s.Subtitles != nil && !*s.Subtitles
	a.subTranslateOff = s.SubTranslate != nil && !*s.SubTranslate
	a.subSize = s.SubtitleSize
	a.seeThrough = min(maxSeeThrough, max(0, s.SeeThrough))
	a.closeToTray = s.CloseToTray
	a.keepOverlay = s.KeepOverlays
	a.comp.on = s.Companion // started once the hub's log is open (Run)
	if slices.Contains(uiScales, s.UIScale) {
		a.uiScale = s.UIScale
	}
	if slices.Contains(ytQualities, s.YTQuality) {
		a.ytQuality = s.YTQuality
	}
	a.ytTheater = s.YTTheater
	if s.AISub != nil {
		a.aiSub.cfg = s.AISub.Normalized()
	} else {
		a.aiSub.cfg = aisub.Config{}
	}
	a.aiSub.autoEnable = s.AISubAuto
	a.applyTikTokRegion(s.TikTokRegion)
	if s.ProxyURL != "" {
		if err := a.applyProxySetting(s.ProxyURL); err != nil {
			a.toast = "代理设置无效：" + err.Error()
		}
	}
	a.settingsFile, a.saved = file, a.current()
}

// current is the settings as they are now.
func (a *app) current() settings {
	hgDirect := a.hgDirect
	dm := a.danmakuStyle()
	region := a.ttRegion
	if region == "" || region == "US" {
		region = ""
	}
	var subs, subTr, dmMerge *bool
	if a.dmMergeOff {
		f := false
		dmMerge = &f
	}
	if a.subtitlesOff {
		f := false
		subs = &f
	}
	if a.subTranslateOff {
		f := false
		subTr = &f
	}
	var aiSubCfg *aisub.Config
	if norm := a.aiSub.cfg.Normalized(); !norm.IsZero() {
		aiSubCfg = &norm
	}
	return settings{
		JPTTURL: a.jpttURL, JPTTRoutes: slices.Clone(a.jpttRoutes), JPTTSessions: maps.Clone(a.jpttSessions), JPTTUserAgent: a.jpttUserAgent,
		JMComicRoutes: slices.Clone(a.jmRoutes), JMComicURL: a.jmURL, JMComicShunt: a.jmShunt,
		JMComicReadMode: string(a.jmReadingMode()),
		JMComicSaveDir:  strings.TrimSpace(a.jmSaveDir),
		AutoNext:        a.autoNext,
		SkipLive:        a.skipLive,
		LoudnessNorm:    a.loudnessNorm,
		Danmaku:         !a.dmOff,
		DanmakuSpeed:    dm.Speed,
		DanmakuSize:     dm.Size,
		DanmakuWeight:   dm.Weight,
		DanmakuStroke:   dm.Stroke,
		DanmakuOpacity:  dm.Opacity,
		DanmakuArea:     dm.Area,
		DanmakuMerge:    dmMerge,
		DanmakuBlock:    a.dmBlock,
		Quality:         a.quality,
		LiveQuality:     a.liveQuality,
		Volume:          a.volume,
		PlaybackSpeed:   a.playSpeed(),
		SpeedStep:       a.playSpeedStep(),
		Muted:           a.muted,
		AutoUpdate:      a.upd.auto,
		Theme:           a.orbit.theme,
		Mode:            a.mode.String(),
		HuangguoURL:     a.huangguoURL, HuangguoRoutes: slices.Clone(a.huangguoRoutes), HuangguoSaveDir: strings.TrimSpace(a.huangguoSaveDir),
		HGDirect:       &hgDirect,
		HGSignerURL:    strings.TrimSpace(a.hgSignerURL),
		HGSignerToken:  strings.TrimSpace(a.hgSignerToken),
		HGFeedScope:    a.hgFeedScope,
		HGFeedEpisodes: a.hgFeedEpisodes,
		HGSourceReader: a.hgSourceReader,
		ProxyURL:       a.proxyURL,
		TikTokRegion:   region,
		Subtitles:      subs,
		SubTranslate:   subTr,
		SubtitleSize:   a.subSize,
		SeeThrough:     a.seeThrough,
		CloseToTray:    a.closeToTray,
		KeepOverlays:   a.keepOverlay,
		Companion:      a.comp.on,
		UIScale:        onOff(a.uiScale == 1, 0, a.uiScale),
		YTQuality:      a.ytQuality,
		YTTheater:      a.ytTheater,
		AISub:          aiSubCfg,
		AISubAuto:      a.aiSub.autoEnable,
		KeyBindings:    a.keyOverrides,

		HuangguoFFmpegPath: strings.TrimSpace(a.huangguoFFmpegPath),
	}
}

type settingsWriter struct {
	mu      sync.Mutex
	writeMu sync.Mutex
	pending *settings
	timer   *time.Timer
}

// saveSettings queues the latest changed settings at the end of a frame.
func (a *app) saveSettings() {
	if a.settingsFile == "" {
		return
	}
	s := a.current()
	if s.equal(a.saved) {
		return
	}
	s.DanmakuBlock = slices.Clone(s.DanmakuBlock)
	s.KeyBindings = maps.Clone(s.KeyBindings)
	a.saved = s
	w := &a.settingsSave
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = &s
	if w.timer == nil {
		path, win := a.settingsFile, a.win
		var timer *time.Timer
		timer = time.AfterFunc(1500*time.Millisecond, func() {
			if err := w.write(path, timer); err != nil && win != nil {
				win.Update(func() { a.toast = "设置没存上：" + err.Error() })
			}
		})
		w.timer = timer
	}
}

func (a *app) flushSettings() error {
	a.saveSettings()
	return a.settingsSave.write(a.settingsFile, nil)
}

func (w *settingsWriter) write(path string, timer *time.Timer) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	w.mu.Lock()
	if timer != nil && w.timer != timer || w.pending == nil {
		w.mu.Unlock()
		return nil
	}
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	s := w.pending
	w.pending = nil
	w.mu.Unlock()

	err := writeSettings(path, s)
	if err != nil {
		w.mu.Lock()
		if w.pending == nil {
			w.pending = s
		}
		w.mu.Unlock()
	}
	return err
}

func writeSettings(path string, s *settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// qualityChoices are the settings dialog's definitions, Douyin's pick first.
var qualityChoices = []string{"智能", "4K", "2K", "1080P", "720P", "540P"}

// settingsPage is a page of the settings, which the dialog's side lists.
type settingsPage int

const (
	settingsPlay settingsPage = iota
	settingsAISub
	settingsDanmaku
	settingsHongguo
	settingsTV
	settingsKeys
	settingsAccount
	settingsUpdate
	settingsHuangguo // 黄果线路配置页。
	settingsJMComic  // 漫画整本下载设置页。
	settingsJPTT     // JPTTVideo 页面线路设置。
)

var settingsPageNames = [...]string{"播放", "AI 字幕", "弹幕", "红果短剧", "MyTV", "快捷键", "账号", "更新", "黄果短剧", "JMComic 漫画", "JPTTVideo"}

// openSettings opens the settings on page p rather than the mode's own.
func (a *app) openSettings(p settingsPage) {
	a.settingsOpen, a.settingsWasOpen, a.settingsPage = true, true, p
}

// settingsDialog is the settings, over the window while open: its pages
// listed down the side, the one chosen beside them in cards of rows. It
// opens on the mode's own page.
func (a *app) settingsDialog(c *ui.Context) {
	if a.settingsOpen && !a.settingsWasOpen {
		switch a.mode {
		case modeJPTTVideo:
			a.settingsPage = settingsJPTT
		case modeJMComic:
			a.settingsPage = settingsJMComic
			a.jmSaveDirDraft = a.jmSaveDir
		case modeHuangguo:
			a.settingsPage = settingsHuangguo
		case modeHongguo:
			a.settingsPage = settingsHongguo
		case modeTVBox:
			a.settingsPage = settingsTV
		default:
			a.settingsPage = settingsPlay
		}
	}
	// The signer's fields apply as they lose focus, the page or the dialog
	// closing with them.
	urlFocused, tokFocused := c.Focused(a.hgSignerURLBox), c.Focused(a.hgSignerTokenBox)
	if a.mode == modeHongguo && (a.hgSignerURLFocused && !urlFocused || a.hgSignerTokenFocused && !tokFocused) && a.hg != nil && a.hgConfig() != a.hg.cfg {
		a.reconfigureHG()
	}
	a.hgSignerURLFocused, a.hgSignerTokenFocused = urlFocused, tokFocused
	_, winH := c.Size()
	ui.DialogBase(c.Key("settings"), &a.settingsOpen, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		panel.Width(720).Height(min(520, winH-48)).Radius(14).Clip().Background(pal.popover).
			Border(1, pal.popoverBd).Shadow(0, 10, 30, -6, pal.cardShadow).Label("设置")
		if compactUI(c) {
			width, _ := c.Size()
			panel.Width(max(240, width-24)).Height(max(120, winH-48))
			ui.Column(c).Fill().Padding(12).Gap(12).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					selected := settingsPageNames[a.settingsPage]
					if ui.Select(c.Key("mobile-settings-page"), &selected, settingsPageNames[:]).Grow(1).MinWidth(0).Height(42).Label("设置分类").Changed() {
						for i, name := range settingsPageNames {
							if name == selected {
								a.settingsPage = settingsPage(i)
							}
						}
					}
					if ui.Button(c.Key("mobile-settings-close"), "关闭").Height(44).Label("关闭设置").Clicked() {
						a.settingsOpen = false
					}
				})
				ui.Scroll(c.Key(fmt.Sprint("mobile-settings-body-", a.settingsPage))).Grow(1).MinHeight(0).Children(func() { a.settingsBody(c) })
			})
			return
		}
		// Window theme leaves Background transparent for the native video hole;
		// restore an opaque background inside the dialog so ui.Select popups do
		// not render transparent over the rows behind them.
		dlgTheme := *c.Theme()
		dlgTheme.Background = pal.popover
		ui.Themed(c, &dlgTheme).Grow(1).Background(ui.Transparent).Children(func() {
			ui.Row(c).Grow(1).AlignItems(ui.Stretch).Children(func() {
				ui.Column(c.Key("settings-nav")).Width(172).Padding(22, 12, 22, 12).Gap(2).
					Background(onOff(pal.dark, pal.raised, pal.bg)).Role(ui.RoleTabList).Children(func() {
					ui.Text(c, "设置").FontSize(17).FontWeight(700).TextColor(pal.strong).Padding(0, 10, 14, 10)
					for i, name := range settingsPageNames {
						p := settingsPage(i)
						if p == settingsAccount && (a.mode == modeHuangguo || (a.c == nil && a.mode != modeYouTube && a.mode != modeRenren && a.mode != modeHongguo)) {
							continue
						}
						on := p == a.settingsPage
						b := ui.ButtonBase(c.Key("settings-nav-" + name)).Role(ui.RoleTab).AccessSelected(on).Label(name).
							Height(36).PaddingX(12).Radius(8).AlignItems(ui.Center).Justify(ui.Start).FocusRing(false)
						switch {
						case on:
							b.Background(pal.press)
						case b.Hovered() || b.FocusVisible():
							b.Background(pal.hover)
						}
						b.Children(func() {
							ui.Text(c, name).FontSize(14).FontWeight(onOff(on, 600, 400)).TextColor(onOff(on, pal.strong, pal.muted))
						})
						if b.Clicked() {
							a.settingsPage = p
							if p == settingsJMComic {
								a.jmSaveDirDraft = a.jmSaveDir
							}
							if p != settingsKeys {
								a.keyRec = nil
							}
						}
					}
				})
				ui.Box(c).Width(1).Background(pal.hairline)
				ui.Column(c).Grow(1).MinWidth(0).Padding(22, 16, 0, 28).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Padding(0, barGutter, 0, 0).Margin(0, 0, 16, 0).Children(func() {
						ui.Text(c, settingsPageNames[a.settingsPage]).FontSize(15).FontWeight(700).TextColor(pal.strong).Grow(1)
						if iconButton(c.Key("close"), iconClose, 16, pal.muted, "关闭设置").Clicked() {
							a.settingsOpen = false
						}
					})
					ui.Scroll(c.Key(fmt.Sprint("settings-page", a.settingsPage))).Grow(1).Padding(0, barGutter, 24, 0).Children(func() {
						a.settingsBody(c)
					})
				})
			})
		})
	})
	if a.settingsWasOpen && !a.settingsOpen {
		a.keyRec = nil
		a.hgSignerURLFocused, a.hgSignerTokenFocused = false, false
		if a.mode == modeHongguo && a.hg != nil && a.hgConfig() != a.hg.cfg {
			a.reconfigureHG()
		}
	}
	a.settingsWasOpen = a.settingsOpen
}

// settingsBody is the rows of the page chosen, in cards.
func (a *app) settingsBody(c *ui.Context) {
	rows := 0 // in the card being built, each after the first under a line
	group := func(title string, body func()) {
		if title != "" {
			ui.Text(c, title).FontSize(12).FontWeight(600).TextColor(pal.faint).Margin(18, 4, 8, 4)
		}
		ui.Column(c).Radius(12).Background(pal.hover).Children(func() {
			rows = 0
			body()
		})
	}
	row := func(label, note string, control func()) {
		if rows > 0 {
			ui.Box(c).Height(1).Background(pal.hairline)
		}
		rows++
		settingRow := ui.Row(c).Gap(16).AlignItems(ui.Center).MinHeight(52).Padding(10, 16)
		if compactUI(c) {
			settingRow.Column().AlignItems(ui.Stretch).Gap(8)
		}
		settingRow.Children(func() {
			ui.Column(c).Gap(3).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, label).FontSize(14).TextColor(pal.text)
				if note != "" {
					ui.Text(c, note).FontSize(12).TextColor(pal.faint)
				}
			})
			if control != nil {
				control()
			}
		})
	}
	field := func(key string, box *ui.Handle, text *string, placeholder, label string) {
		ui.Row(c.Key(key+"-wrap")).Width(230).Height(32).PaddingX(10).Radius(8).AlignItems(ui.Center).
			Background(pal.searchTint).Border(1, onOff(c.Focused(*box), pal.focusBorder, pal.searchBorder)).Children(func() {
			in := ui.TextInputBase(c.Key(key), text).Bind(box).Grow(1).Placeholder(placeholder).FontSize(12.5).Label(label)
			if in.Submitted() {
				a.reconfigureHG()
				a.toast = "已应用红果签名配置"
			}
		})
	}
	switch a.settingsPage {
	case settingsPlay:
		q := a.quality
		if q == "" {
			q = "智能"
		}
		group("", func() {
			row("连播", "播完自动下一个", func() { ui.Switch(c.Key("autoNext"), &a.autoNext).Label("连播开关") })
			row("跳过直播", "推荐、关注等视频流自动跳过直播间（「直播」页不受影响）", func() {
				on := a.skipLive
				if ui.Switch(c.Key("skipLive"), &on).Label("跳过直播开关").Changed() {
					a.setSkipLive(on)
				}
			})
			row("沉浸播放", "抖音播放时鼠标不动 2.5 秒，自动隐藏控制栏、简介和右侧按钮", func() {
				on := !a.keepOverlay
				if ui.Switch(c.Key("immersive"), &on).Label("沉浸播放开关").Changed() {
					a.keepOverlay = !on
				}
			})
			row("音量均衡", "自动平衡不同视频和直播间的响度差异", func() {
				on := a.loudnessNorm
				if ui.Switch(c.Key("loudnessNorm"), &on).Label("音量均衡开关").Changed() {
					a.setLoudnessNorm(on)
				}
			})
			row("全局倍速", "切换及重启后保留，直播除外", func() {
				choices := speeds
				if sp := a.playSpeed(); !slices.Contains(speeds, sp) { // set by the speed keys
					i := slices.IndexFunc(speeds, func(p float64) bool { return p < sp })
					if i < 0 {
						i = len(speeds)
					}
					choices = slices.Insert(slices.Clone(speeds), i, sp)
				}
				labels := make([]string, len(choices))
				for i, speed := range choices {
					labels[i] = fmt.Sprintf("%gx", speed)
				}
				label := fmt.Sprintf("%gx", a.playSpeed())
				if ui.Select(c.Key("playbackSpeed"), &label, labels).Width(120).Label("全局倍速选择").Changed() {
					a.setSpeed(choices[slices.Index(labels, label)])
				}
			})
			row("调速步进", "加速、减速快捷键每按一次变化多少", func() {
				labels := make([]string, len(speedSteps))
				for i, step := range speedSteps {
					labels[i] = fmt.Sprintf("%gx", step)
				}
				label := fmt.Sprintf("%gx", a.playSpeedStep())
				if ui.Select(c.Key("speedStep"), &label, labels).Width(120).Label("调速步进选择").Changed() {
					a.speedStep = speedSteps[slices.Index(labels, label)]
				}
			})
			row("字幕大小", "所有播放页的字幕，会随画面大小自动缩放；播放时也能在字幕菜单里调", func() {
				labels := make([]string, len(subSizes))
				label := "标准"
				for i, s := range subSizes {
					labels[i] = s.label
					if s.scale == a.subtitleScale() {
						label = s.label
					}
				}
				if ui.Select(c.Key("subtitleSize"), &label, labels).Width(120).Label("字幕大小选择").Changed() {
					a.subSize = subSizes[slices.Index(labels, label)].scale
				}
			})
			row("清晰度", "智能：按网速自动选择", func() {
				if ui.Select(c.Key("quality"), &q, qualityChoices).Width(120).Label("清晰度").Changed() {
					a.setQuality(q)
				}
			})
		})
		group("窗口", func() {
			row("界面大小", "文字和按钮一起放大缩小，也可按 "+zoomKeyName, func() {
				labels := make([]string, len(uiScales))
				label := ""
				for i, s := range uiScales {
					labels[i] = fmt.Sprintf("%d%%", int(math.Round(float64(s)*100)))
					if s == a.zoomScale() {
						label = labels[i]
					}
				}
				if ui.Select(c.Key("uiScale"), &label, labels).Width(120).Label("界面大小选择").Changed() {
					a.uiScale = uiScales[slices.Index(labels, label)]
				}
			})
			row("透明度", "窗口置顶和小窗时生效，也可按 "+seeThroughKeyName+" 或右键置顶按钮", func() {
				tenths := math.Round(a.seeThrough * 10) // whole steps: a step of 0.1 snaps 0.7 down to 0.6
				ui.Row(c).Gap(10).AlignItems(ui.Center).Children(func() {
					if ui.Slider(c.Key("seeThrough"), &tenths, 0, maxSeeThrough*10).Step(1).Width(160).Label("窗口透明度").Changed() {
						a.setSeeThrough(tenths / 10)
					}
					ui.Text(c, fmt.Sprintf("%d%%", int(math.Round(a.seeThrough*100)))).FontSize(13).TextColor(pal.muted).Width(36)
				})
			})
			row("关闭窗口时缩到托盘", "视频会先暂停；点托盘图标重新打开，右键托盘图标退出", func() {
				ui.Switch(c.Key("closeToTray"), &a.closeToTray).Label("关闭窗口时缩到托盘")
			})
		})
		group("客厅电视", func() { a.companionRows(c, row) })
		if a.mode == modeYouTube {
			group("MyYouTube", func() {
				row("固定画质", "每条视频都从这一档起播；视频没有这一档时用不超过它的最高一档", func() {
					labels := make([]string, len(ytQualities))
					label := ""
					for i, h := range ytQualities {
						labels[i] = yt.QualityLabel(h, 0)
						if h == a.ytQuality {
							label = labels[i]
						}
					}
					if ui.Select(c.Key("ytQuality"), &label, labels).Width(120).Label("YouTube 固定画质").Changed() {
						a.ytSetQuality(ytQualities[slices.Index(labels, label)])
					}
				})
				row("默认剧场模式", "打开视频就铺满窗口，侧栏收起；播放条上的「剧场」按钮也会改这一项", func() {
					ui.Switch(c.Key("ytTheater"), &a.ytTheater).Label("默认剧场模式开关")
				})
			})
		}
		if a.isTikTok() || a.mode == modeYouTube {
			subOn := !a.subtitlesOff
			trOn := !a.subTranslateOff
			group("字幕", func() {
				row("显示字幕", "自动加载并显示视频多语言字幕", func() {
					if ui.Switch(c.Key("subtitles"), &subOn).Label("显示字幕开关").Changed() {
						a.subtitlesOff = !subOn
					}
				})
				row("字幕自动译为中文", "外语字幕自动翻译为中文显示", func() {
					if ui.Switch(c.Key("subTranslate"), &trOn).Label("字幕自动译为中文开关").Changed() {
						a.subTranslateOff = !trOn
					}
				})
			})
		}
	case settingsAISub:
		a.aiSubSettings(c, group, row)
	case settingsDanmaku:
		on := !a.dmOff
		group("", func() {
			row("显示弹幕", "", func() {
				if ui.Switch(c.Key("danmaku"), &on).Label("显示弹幕开关").Changed() {
					a.dmOff = !on
				}
			})
		})
		merge := !a.dmMergeOff
		group("过滤", func() {
			row("合并重复弹幕", "同一句在飞过屏幕期间只出一条，显示成「来了×12」", func() {
				if ui.Switch(c.Key("dmMerge"), &merge).Label("合并重复弹幕开关").Changed() {
					a.dmMergeOff = !merge
				}
			})
			row("屏蔽词", "弹幕里有这些词就不显示，只存在这台电脑上", func() {
				ui.Row(c.Key("dmBlock-wrap")).Width(230).Height(32).PaddingX(10).Radius(8).AlignItems(ui.Center).
					Background(pal.searchTint).Border(1, onOff(c.Focused(a.dmBlockBox), pal.focusBorder, pal.searchBorder)).Children(func() {
					in := ui.TextInputBase(c.Key("dmBlock"), &a.dmBlockText).Bind(&a.dmBlockBox).Grow(1).Placeholder("输入词，回车添加").FontSize(12.5).Label("添加屏蔽词")
					if in.Submitted() && strings.TrimSpace(a.dmBlockText) != "" {
						a.setDanmakuBlock(append(slices.Clone(a.dmBlock), a.dmBlockText))
						a.dmBlockText = ""
					}
				})
			})
			if len(a.dmBlock) == 0 {
				return
			}
			ui.Row(c.Key("dmBlock-list")).Wrap().Gap(6).Padding(0, 16, 14, 16).Children(func() {
				for i, w := range a.dmBlock {
					b := ui.ButtonBase(c.Key("dmBlock:"+w)).Row().Height(26).PaddingX(10).Gap(5).Radius(13).AlignItems(ui.Center).
						FocusRing(false).Label("移除屏蔽词 "+w).Border(1, pal.hairline)
					b.Background(onOff(b.Hovered() || b.FocusVisible(), pal.press, pal.pillBg))
					b.Children(func() {
						ui.Text(c, w).FontSize(12.5).TextColor(pal.text).SingleLine()
						ui.Icon(c, iconClose).Size(10, 10).TextColor(pal.muted)
					})
					if b.Clicked() {
						a.setDanmakuBlock(slices.Delete(slices.Clone(a.dmBlock), i, i+1))
					}
				}
			})
		})
		dm := a.danmakuStyle()
		styleRow := func(key, title, label string, labels []string, set func(v string)) {
			row(title, "", func() {
				if ui.Select(c.Key(key), &label, labels).Width(120).Label("弹幕" + title).Changed() {
					set(label)
					a.setDanmakuStyle(dm)
				}
			})
		}
		group("样式", func() {
			styleRow("dmStroke", "描边", dmLabelFor(dmStrokeChoices, dm.Stroke, "重墨"), dmChoiceLabels(dmStrokeChoices), func(v string) {
				dm.Stroke = dmValueFor(dmStrokeChoices, v, defaultDanmakuStyle.Stroke)
			})
			styleRow("dmSize", "字号", dmLabelFor(dmSizeChoices, dm.Size, "标准"), dmChoiceLabels(dmSizeChoices), func(v string) {
				dm.Size = dmValueFor(dmSizeChoices, v, defaultDanmakuStyle.Size)
			})
			styleRow("dmWeight", "字重", dmLabelFor(dmWeightChoices, dm.Weight, "粗体"), dmChoiceLabels(dmWeightChoices), func(v string) {
				dm.Weight = dmValueFor(dmWeightChoices, v, defaultDanmakuStyle.Weight)
			})
			styleRow("dmOpacity", "不透明度", dmLabelFor(dmOpacityChoices, dm.Opacity, "100%"), dmChoiceLabels(dmOpacityChoices), func(v string) {
				dm.Opacity = dmValueFor(dmOpacityChoices, v, defaultDanmakuStyle.Opacity)
			})
			styleRow("dmArea", "显示区域", dmLabelFor(dmAreaChoices, dm.Area, "半屏"), dmChoiceLabels(dmAreaChoices), func(v string) {
				dm.Area = dmValueFor(dmAreaChoices, v, defaultDanmakuStyle.Area)
			})
			styleRow("dmSpeed", "速度", dmLabelFor(dmSpeedChoices, dm.Speed, "1x"), dmChoiceLabels(dmSpeedChoices), func(v string) {
				dm.Speed = dmValueFor(dmSpeedChoices, v, defaultDanmakuStyle.Speed)
			})
		})
	case settingsHongguo:
		group("", func() {
			row("绕过系统代理", "红果接口和视频直连", func() {
				if ui.Switch(c.Key("hgDirect"), &a.hgDirect).Label("红果直连开关").Changed() {
					a.reconfigureHG()
				}
			})
			a.hgAccountSettingsRow(c, row)
			row("匿名设备", "出问题时可以重置", func() {
				b := ui.Button(c.Key("hg-reset-device"), onOff(a.hgResetBusy, "重置中…", "重置"))
				if a.hgResetBusy {
					b.Disabled(true)
				} else if b.Clicked() {
					a.resetHGDevice()
				}
			})
		})
		group("签名服务", func() {
			row("地址", "留空使用内置签名", func() {
				field("hgSignerURL", &a.hgSignerURLBox, &a.hgSignerURL, "https://...", "红果签名服务地址")
			})
			row("Token", "可选", func() {
				field("hgSignerToken", &a.hgSignerTokenBox, &a.hgSignerToken, "Token", "红果签名服务 Token")
			})
		})
	case settingsHuangguo:
		a.huangguoSettings(c, group, row)
	case settingsJMComic:
		a.jmDownloadSettings(c)
	case settingsTV:
		a.tvSettings(c, group, row)
	case settingsJPTT:
		a.jpttSettings(c, group, row)
	case settingsKeys:
		pill := func(e ui.Element, name string, color ui.Color) {
			e.Height(26).PaddingX(10).Radius(6).AlignItems(ui.Center).Background(pal.raised).Border(1, color).Children(func() {
				ui.Text(c, name).FontSize(12.5).FontWeight(600).TextColor(pal.text).SingleLine()
			})
		}
		for _, g := range keyGroups {
			group(g.title, func() {
				for _, k := range g.fixed {
					row(k.what, "", func() { pill(ui.Row(c), k.name, pal.hairline) })
				}
				for _, id := range g.acts {
					act := keyActions[id]
					r := a.keyRec
					if r == nil || r.id != id {
						desc := ""
						if id == actBoss {
							desc = onOff(a.bossErr != "", a.bossErr, "暂停并藏起窗口，再按一次回来；在别的程序里也能按")
						}
						row(act.what, desc, func() {
							b := ui.ButtonBase(c.Key("key-" + act.id)).FocusRing(false).Label("修改" + act.what + "的快捷键")
							pill(b, a.bound(id).name, onOff(b.Hovered(), pal.accent, pal.hairline))
							if b.Clicked() {
								a.keyRec = &keyRecording{id: id, focus: true, other: actNone}
							}
						})
						continue
					}
					row(act.what, r.note, func() {
						// It holds the focus, so that Escape comes to it before 设置,
						// which would close.
						rec := ui.Row(c.Key("key-rec")).Gap(8).Focusable().FocusRing(false).Label("录制" + act.what + "的快捷键").ObserveInput(a.recordKey)
						rec.OnShortcut(0, ui.KeyEscape, func() { a.keyRec = nil })
						if r.focus {
							rec.Focus()
							r.focus = false
						} else if rec.FocusLeft() {
							a.keyRec = nil
						}
						if r.other == actNone {
							pill(rec, "按下新的快捷键，Esc 取消，⌫ 清除", pal.accent)
							return
						}
						rec.Children(func() {
							if ui.Button(c.Key("key-swap"), "交换").Clicked() {
								a.bindKey(id, r.combo)
								a.keyRec = nil
							}
							if ui.Button(c.Key("key-cancel"), "取消").Clicked() {
								a.keyRec = nil
							}
						})
					})
				}
			})
		}
		group("", func() {
			row("恢复默认快捷键", "所有快捷键回到初始设置", func() {
				b := ui.Button(c.Key("keys-reset"), "恢复默认")
				if a.keyOverrides == nil {
					b.Disabled(true)
				} else if b.Clicked() {
					a.resetKeys()
				}
			})
		})
	case settingsAccount:
		if a.mode == modeHongguo {
			group("", func() {
				a.hgAccountSettingsRow(c, row)
			})
			return
		}
		if a.mode == modeRenren {
			r := a.ensureRR()
			who := "没登录"
			if r.signedIn {
				who = rrFirstNonEmpty(r.account.Nickname, "已登录")
				if r.account.IsVIP {
					who += " · VIP"
				}
			}
			group("", func() {
				row("人人视频账号", who, func() {
					if !r.signedIn {
						if ui.Button(c.Key("rr-settings-login"), "登录人人视频").Clicked() {
							a.settingsOpen = false
							a.rrOpenLogin()
						}
					} else if ui.Button(c.Key("rr-settings-logout"), "退出登录").Clicked() {
						a.settingsOpen = false
						a.rrLogout()
					}
				})
			})
			return
		}
		if a.mode == modeYouTube {
			y := a.ensureYT()
			who := "没登录"
			if y.signedIn {
				who = ytFirstNonEmpty(y.account.Name, y.account.Handle, "已登录")
			}
			group("", func() {
				row("YouTube 账号", who, func() {
					if !y.signedIn {
						if ui.Button(c.Key("yt-settings-login"), "登录 YouTube").Clicked() {
							a.settingsOpen = false
							a.ytOpenLogin()
						}
					} else if ui.Button(c.Key("yt-settings-logout"), "退出登录").Clicked() {
						a.settingsOpen = false
						a.ytLogout()
					}
				})
			})
			group("海外网络代理（TikTok / YouTube 共用）", func() {
				row("代理", "留空自动检测系统代理，支持 http:// 与 socks5://", func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.TextInput(c.Key("proxyUrl"), &a.proxyDraft).Width(176).Height(28).
							Placeholder("自动（系统代理）").Label("海外网络代理")
						if ui.Button(c.Key("proxyApply"), "应用").Clicked() {
							if err := a.applyProxySetting(a.proxyDraft); err != nil {
								a.toast = err.Error()
							} else if a.proxyURL == "" {
								a.toast = "海外代理改回自动检测系统代理"
							} else {
								a.toast = "海外代理已生效：" + a.proxyURL
							}
						}
					})
				})
			})
			break
		}
		who := "没登录"
		if a.signedIn {
			who = a.me.Name
		}
		acctLabel := onOff(a.isTikTok(), "TikTok 账号", "抖音账号")
		group("", func() {
			row(acctLabel, who, func() {
				if !a.signedIn {
					loginLabel := onOff(a.isTikTok(), "登录 TikTok", "扫码登录")
					if ui.Button(c.Key("login"), loginLabel).Clicked() {
						a.settingsOpen = false
						if a.isTikTok() {
							a.openTikTokLogin()
						} else {
							a.openLogin()
						}
					}
				} else if ui.Button(c.Key("logout"), "退出登录").Clicked() {
					a.settingsOpen = false
					if a.isTikTok() && a.tt != nil {
						_ = a.tt.Logout()
						clearTikTokWebCookies()
						a.signedIn = false
						a.me = dy.User{}
						a.mine = nil
						a.mineTab = ""
						a.ttFollows, a.ttFollowMsg = nil, ""
						a.ttWeb.destroy()
						a.toast = "已退出 TikTok"
					} else {
						a.logout()
					}
				}
			})
		})
		if !a.isTikTok() { // the rest is TikTok's alone
			break
		}
		regionChoice := a.ttRegion
		if regionChoice == "" {
			regionChoice = "US"
		}
		regionChoices := []string{"US", "JP", "GB", "SG", "KR", "TW"}
		group("海外网络（TikTok / YouTube 共用）", func() {
			row("代理", "给 TikTok / YouTube 共用；留空自动用系统代理，支持 http:// 与 socks5://", func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.TextInput(c.Key("proxyUrl"), &a.proxyDraft).Width(176).Height(28).
						Placeholder("自动（系统代理）").Label("TikTok 代理")
					if ui.Button(c.Key("proxyApply"), "应用").Clicked() {
						if err := a.applyProxySetting(a.proxyDraft); err != nil {
							a.toast = err.Error()
						} else if a.proxyURL == "" {
							a.toast = "TikTok 改回自动用系统代理"
						} else {
							a.toast = "TikTok 代理已生效：" + a.proxyURL
						}
					}
				})
			})
			row("TikTok 区域", "设置请求语言与地区提示", func() {
				if ui.Select(c.Key("ttRegion"), &regionChoice, regionChoices).Width(92).Label("TikTok 区域").Changed() {
					a.applyTikTokRegion(regionChoice)
					if a.isTikTok() && a.ttFeed != nil {
						a.refresh(a.ttFeed)
					}
				}
			})
		})
	case settingsUpdate:
		version := "开发版"
		if v := mygo.App.Version(); v != "" {
			version = "版本 " + v
		}
		// 诊断信息 is what a report needs, beside the version it starts with.
		diag := func() {
			row("诊断信息", "反馈问题时附上：版本、系统、显卡、最近的日志和闪退记录", func() {
				if ui.Button(c.Key("diag-folder"), "打开文件夹").Clicked() {
					if err := mygo.Shell.OpenPath(logDir()); err != nil {
						a.toast = "打不开日志文件夹：" + err.Error()
					}
				}
				if ui.Button(c.Key("diag-copy"), "复制").Clicked() {
					a.copyDiagnostics()
				}
			})
		}
		u := &a.upd
		if u.check == nil {
			group("", func() {
				row(version, "这个版本不是正式打包的，不能自动更新", nil)
				diag()
			})
			return
		}
		status := ""
		switch {
		case u.checking:
			status = "正在检查…"
		case u.busy && u.progress < 1:
			status = "正在下载 " + percent(u.progress)
		case u.busy:
			status = "正在安装"
		case u.ready:
			status = "v" + u.found.Version + " 已下载好，重启后生效"
		case u.err != "":
			status = u.err
		case u.found != nil:
			status = "发现新版本 v" + u.found.Version
		case u.checkErr != "":
			status = u.checkErr
		case u.latest:
			status = "已是最新版本"
		}
		group("", func() {
			row(version, status, func() {
				if u.ready {
					if ui.Button(c.Key("relaunch"), "立即重启").Clicked() {
						a.relaunchUpdated()
					}
					return
				}
				if u.found != nil && !u.busy {
					if ui.Button(c.Key("install"), "查看更新").Clicked() {
						a.settingsOpen = false
						u.dialogOpen = true
					}
					return
				}
				b := ui.Button(c.Key("check"), "检查更新")
				if u.checking || u.busy {
					b.Disabled(true)
				} else if b.Clicked() {
					a.checkUpdate(true)
				}
			})
			row("自动检查更新", "启动时及每 6 小时", func() { ui.Switch(c.Key("autoUpdate"), &u.auto).Label("自动检查更新") })
			diag()
		})
	}
}

// Package app is the window: the recommend feed, one video at a time, scrolled
// with the wheel or arrow keys, and searches opened over it.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/ui"

	"douyin/internal/bili"
	"douyin/internal/dy"
	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/hub"
	"douyin/internal/jmcomic"
	"douyin/internal/jptt"
	"douyin/internal/media"
	"douyin/internal/rr"
	"douyin/internal/tiktok"
	"douyin/internal/tvbox"
	"douyin/internal/yt"
)

// slot holds a feed entry, its playback state, and its player while visible.
type slot struct {
	v dy.Video
	players
	loading     bool
	cached      bool // seeded from disk fast-start cache: refresh PlayURL before playing
	cancel      context.CancelFunc
	loadGen     int
	gone        bool // dropped while loading: close what arrives
	err         error
	liveFreshAt time.Time // when LiveRoom last refreshed this live slot's streams
	liveFrom    int       // the first of liveCandidates to open: those before showed no picture
	saved       string    // what saving to Downloads came to: "" before the click

	liking, saving bool // a like or a save of it on its way to Douyin

	resume     time.Duration // where to go on from once opened again
	seekTarget time.Duration
	seeking    bool
	dmGen      int // counts seeks: bullet comments loaded before one are let go

	danmaku   []dy.Danmaku  // the bullet comments loaded, in time order
	dm        dmField       // where they fly
	dmTo      time.Duration // how far into the video they are loaded
	dmLoading bool
	lastAt    time.Duration // where the view last saw it, which a loop goes back from
	reported  bool          // queued to tell Douyin it was watched (watched.go)
	comments  *sheet        // its comments, fetched ahead once it played a moment

	clock       albumClock // a 图文 post's slideshow (album.go)
	photosFresh bool       // its pictures were read again once one failed to load

	subRawCues      []tiktok.SubtitleCue
	subTransCues    []tiktok.SubtitleCue
	subTrack        int
	subPicked       bool
	subLoading      bool
	subTranslating  bool
	subTransFailed  bool
	subLoadedURL    string
	descTrans       string
	descShowTrans   bool
	descTranslating bool
}

// players are what plays a video once it is opened: vp shows it, ap plays
// its sound if it has any, dec decodes a file, live a stream.
type players struct {
	file *media.File
	vp   videoPlayer
	ap   *audio.Player // nil when the clip has no audio, and for a stream, whose sound live plays
	dec  *paced        // vp's decoder for a file, whose clock stands in for a missing audio's
	live *media.Live   // AVPlayer for a streamed video or live room
	// stream is which of liveCandidates a live room plays, more whether
	// others are left after it.
	stream int
	more   bool
	// album is a 图文 post opened, which shows its pictures rather than vp;
	// music plays its music, nil for a post without (album.go).
	album bool
	music musicPlayer
	// shownErr is the error the screen last showed for this load, logged
	// once (logShown).
	shownErr string
}

// close stops and lets go of whatever of pl there is.
func (pl players) close() {
	// Next may be waiting on a paused stream; stop it before VideoPlayer waits for it.
	if pl.live != nil {
		pl.live.Close()
	}
	if pl.vp != nil {
		pl.vp.Close() // closes its decoder, a stream with it
	}
	if pl.ap != nil {
		pl.ap.Close()
	}
	if pl.music != nil {
		pl.music.Close()
	}
	if pl.file != nil {
		pl.file.Close()
	}
}

// paced is a video's decoder whose frames last as long as the speed says:
// their own time divided by it. It counts the video's time it has decoded,
// a clock where the video has no sound to give one. It moves to another
// time as the player plays it again: asked to (seek), it says the video
// ended, which a looping player answers with Rewind, and Rewind goes there.
type paced struct {
	*media.VideoDecoder
	speed *atomic.Uint64 // the float64 bits, read on the player's goroutine
	done  atomic.Int64   // the video's time decoded, at its own speed
	to    atomic.Int64   // where to go, plus one; 0 for nowhere
}

// seek has the player go on from t, a few frames on.
func (p *paced) seek(t time.Duration) { p.to.Store(int64(t) + 1) }

func (p *paced) Next() (ui.VideoFrame, error) {
	if p.to.Load() != 0 {
		return ui.VideoFrame{}, io.EOF
	}
	f, err := p.VideoDecoder.Next()
	p.done.Add(int64(f.Duration))
	if s := math.Float64frombits(p.speed.Load()); s > 0 {
		f.Duration = time.Duration(float64(f.Duration) / s)
	}
	return f, err
}

func (p *paced) Rewind() error {
	if to := p.to.Swap(0); to != 0 {
		p.done.Store(to - 1)
		return p.VideoDecoder.RewindTo(time.Duration(to - 1))
	}
	p.done.Store(0)
	return p.VideoDecoder.Rewind()
}

// at is how far s has played: its sound's position, else what its video
// has decoded, a few frames ahead of the one shown.
func (s *slot) at() time.Duration {
	switch {
	case s.live != nil:
		if p, ok := s.vp.(*streamPlayer); ok {
			p.update()
		}
		return s.live.Position()
	case s.ap != nil:
		return s.ap.Position()
	case s.dec != nil:
		return time.Duration(s.dec.done.Load())
	}
	return s.resume
}

// speeds are the choices of the speed menu, fastest first: Douyin's, with
// 1.75x between them and 2.5x and 3x above them (#50).
var speeds = []float64{3, 2.5, 2, 1.75, 1.5, 1.25, 1, 0.75}

const (
	ahead               = 2 // fetch another page before reaching the end of the list
	maxEmptySkipBatches = 4 // consecutive all-live batches before auto-refetch pauses
)

// page is a list of videos: the picks (精选) or the recommend feed at the
// bottom, and search results or a user's videos opened over it. A grid page
// shows covers until one is clicked, then plays as the feed does, until
// Escape brings the covers back.
type page struct {
	title        string
	next         dy.Pager[dy.Video]
	list         []*slot
	grid         bool
	playing      bool   // a grid page playing its idx
	liveOnly     bool   // dedicated 直播 page: never filtered by skipLive
	sheetAway    *sheet // the panel the live room at idx put away: the next video opens it again (#29)
	gridList     ui.ListState
	idx          int
	fetching     bool
	emptyBatches int  // consecutive upstream batches emptied by skipLive
	gen          int  // counts refreshes: a page fetched before one is dropped
	done         bool // next returned its last page
	msg          string
	paused       bool       // playback state while another page is open
	authorID     string     // an author's works, where is_top is meaningful
	covers       coverShape // the shape of the covers Douyin serves this list, which its cards take

	restart func() dy.Pager[dy.Video] // a root's list from the top, as refresh takes it; nil goes on with next

	// A video played from 引力场 plays over its source's list, which fetches
	// for both (playFromOrbit); fromGen is the source's gen then: refreshed
	// since, its list is another.
	from    *page
	fromGen int

	user  *dy.User  // an author's page: their profile atop the videos, once loaded
	users []dy.User // a search's: the accounts found, atop the videos

	// verifyPath is the read the app's page asks to pass Douyin's
	// verification when next is held back for it (dy.ErrVerify), a search's;
	// verified, that it passed once: held back again, it is not asked again.
	verifyPath string
	verified   bool
}

// stageHUD tracks auto-hide state for the video stage overlays (controls,
// caption, rail) and cursor.
type stageHUD struct {
	slot           *slot
	activeAt       time.Time
	pointerX       float32
	pointerY       float32
	wasOver        bool
	overlayHovered bool
}

// want updates stage pointer activity for s and reports whether the HUD should
// be visible and how long until it should auto-hide.
func (h *stageHUD) want(s *slot, now time.Time, px, py float32, over, pinned bool) (show bool, hideIn time.Duration) {
	if h.slot != s {
		h.slot = s
		h.activeAt = now
	}
	switch {
	case over && (!h.wasOver || px != h.pointerX || py != h.pointerY):
		h.activeAt = now
		h.pointerX, h.pointerY = px, py
	case !over && h.wasOver:
		h.activeAt = time.Time{}
	}
	h.wasOver = over
	if pinned {
		return true, 0
	}
	if h.activeAt.IsZero() {
		return false, 0
	}
	elapsed := now.Sub(h.activeAt)
	if elapsed < controlsHideAfter {
		return true, controlsHideAfter - elapsed
	}
	return false, 0
}

// app is read and changed on the main thread: by the view, and by goroutines through post.
type app struct {
	mobileMenuOpen      bool                                          // 手机触摸导航抽屉是否打开。
	jm                  *jmApp                                        // 漫画页面及阅读状态的独立所有者。
	jmRoutes            []jmcomic.Route                               // 漫画可配置候选地址。
	jmURL               string                                        // 漫画当前手动选择的地址。
	jmShunt             int                                           // 漫画当前分流线路。
	jmReadMode          jmReadMode                                    // 漫画单页或连续阅读偏好。
	jmSaveDir           string                                        // 漫画默认下载根目录，空值使用系统下载目录。
	jmSaveDirDraft      string                                        // 默认漫画下载目录的未提交草稿。
	jmSaveDirBox        ui.Handle                                     // 漫画下载目录输入焦点。
	jmSaveDirErr        string                                        // 漫画下载目录配置或保存失败提示。
	jmDownload          *jmDownloadTask                               // 独立于前台页面的唯一整本下载任务。
	newJMService        func(jmcomic.Config) (jmcomic.Service, error) // 漫画服务工厂，测试注入离线传输。
	win                 *mygo.Window
	mainVideo, pipVideo nativeSurface
	c                   *dy.Client
	dir                 string
	cacheDir            string            // persistent cache root (empty in tests unless explicitly configured)
	pages               []*page           // the window shows the last
	stacks              map[*page][]*page // each root's pages, as they were when another root was shown, by root
	query               string            // the search box every mode shows, one text for all
	paused              bool
	held                *slot // at most one paused video behind a grid or child page
	preload             nextVideo
	lastNav             time.Time
	slide               *slide    // the step to the video shown, sliding in over the last, or nil
	slides              int       // steps so far, each slide's own
	swipeAt             time.Time // the last trackpad scroll of the swipe on the stage
	picturePress        picturePress
	sheet               *sheet // the comments open beside the video, or nil
	group               groupPreview
	picViewer           picViewer
	liveChat            *liveRoomView

	searchBox      ui.Handle
	toast          string     // a message to show once
	indicator      indicator  // the speed or volume a key set, in the stage's middle (#26)
	me             dy.User    // the account logged in, once known
	follows        []dy.User  // the accounts it follows, atop 关注
	followMsg      string     // why they did not load
	followLive     []dy.Video // the followed accounts currently broadcasting
	followLiveSync syncGate

	// saveToasts are a download's progress and outcome, each changing the
	// toast of its ID in place, for the view to add (#57).
	saveToasts []ui.Toast

	dySync, ttSync accountSync    // when each platform's account and follows were last fetched (platform.go)
	relations      relationDialog // the 关注 / 粉丝 lists, opened from the counts (orbit.go)

	picks, feed  *page                    // the roots: 精选's covers, 推荐's videos one by one
	home         *page                    // 引力场: centered search with orbiting covers
	orbitPicks   *page                    // 引力场's own deduplicated, infinitely refreshable 精选 stream
	picksIDs     sync.Map                 // video IDs already shown in sidebar 精选 (race-free lookup from orbit pager)
	orbit        orbitState               // 引力场 state (orbit.go)
	winBg        string                   // the window's background color, as last set (view)
	img          *images                  // covers and avatars
	imgFailShown bool                     // a TikTok picture's failure was told once (imageFailed)
	emoji        map[string]string        // Douyin's emoji by name, as [微笑], once a text asked for them (emojiSpans)
	emojiList    []dy.Emoji               // Douyin's emojis in official order for the picker
	emojiLoading bool                     // emoji list request in flight
	emojiCache   map[emojiKey]emojiCached // parsed emoji spans, bounded and cleared when emoji loads
	dmShapes     danmakuShapeCache
	biliLinks    map[string][]bili.CommentSegment

	// 图文 posts (album.go): their pictures' cache of their own, the
	// slideshows' clock (a test puts its Tester's), and how their music
	// opens (nil without a window, where a test puts its own).
	photos    *images
	now       func() time.Time
	openMusic func(ctx context.Context, url string, opts media.StreamOptions, start, end time.Duration) (musicPlayer, error)
	// clip is the 实况 clip of the picture shown, at most one open, and
	// openLivePhoto how it opens (nil without a window, a test's own).
	// clipPreload warms at most one next 实况 clip without opening a decoder.
	clip             *liveClip
	clipPreload      clipPreload
	openLivePhoto    func(ctx context.Context, url string, opts media.StreamOptions, preload *media.WarmVideo) (players, error)
	preloadLivePhoto func(ctx context.Context, url string, opts media.StreamOptions) *media.WarmVideo

	// The dock's other roots, each a grid; nil where there is no client.
	follow, friends, live, drama *page
	mine                         map[string]*page // 我的's tabs, by name, once the account is known
	mineTab                      string

	tab      int           // 精选's tab shown, a dy.Tabs ID
	tabPages map[int]*page // 精选's tabs opened, kept as they were scrolled

	notes  *notes // the notifications open beside the page, or nil
	unread int
	hot    []dy.Hot // the hot search list, under the search box
	sugs   []string // what Douyin suggests for sugFor, under the search box
	sugFor string
	sugSeq int  // the search box's changes, the last of which a suggestion waits for
	dms    *dms // the direct messages open beside the page, or nil

	speed          float64     // 1 as recorded
	speedStep      float64     // 调速步进, one of speedSteps; 0 for the default
	keys           keyBindings // every action's keys (shortcuts.go); zero for the defaults
	keyOverrides   map[string]string
	keyRec         *keyRecording // 快捷键 waiting for a key, nil otherwise
	speedBits      atomic.Uint64 // speed for the decoders
	speedDue       time.Time     // when the speed the keys set reaches the players; zero once it has
	fwd            forward       // → held down (shortcuts.go)
	autoNext       bool          // 连播: the next video once one ends, rather than again
	skipLive       bool          // 跳过直播: skip live rooms in mixed feeds (not 直播 tab)
	loudnessNorm   bool          // 音量均衡: level every stream's loudness
	comp           companionSvc  // 客厅伴侣服务 (companion.go)
	dmOff          bool          // bullet comments hidden
	dmStyle        danmakuStyle  // bullet-comment speed, font size, stroke, opacity
	dmMergeOff     bool          // repeats each shown, rather than folded into one as 来了×12
	dmBlock        []string      // words whose bullet comments are not shown, kept on this computer
	dmBlockText    string        // the blocked word being written in the settings
	dmBlockBox     ui.Handle
	dmBadges       map[dmBadgeKey]*dmBadge // merged comments' count pills, by count and size
	dmSprites      dmSpriteCache           // cached GPU canvases for flying bullet comments
	dmSettingsOpen bool                    // the bar's danmaku style popover

	quality     string  // the definition chosen, "" or "智能" for Douyin's pick
	liveQuality string  // the live room definition chosen, "" or "智能" for live default
	ytQuality   int     // MyYouTube's 固定画质: the height each video starts at, 0 for 自动 (#128)
	ytTheater   bool    // MyYouTube opens videos in 剧场, as its 剧场 button last left it (#130)
	volume      float64 // 0 to 1
	muted       bool
	clear       bool    // 清屏: the video alone, without its text, rail or bullet comments
	keepOverlay bool    // 沉浸播放 off: Douyin's bar, caption and rail stay while it plays (#143)
	theater     bool    // 网页全屏: the video fills the window, the dock and bars away
	theaterPrev bool    // theater as it was when full screen came on, which leaving it by toggle restores (#24)
	topLeftEnd  float32 // the top bar's left group's right edge, as laid out last (searchField)
	topRightX   float32 // the top-right buttons' left edge, as laid out last
	accountRect ui.Rect // the account card's box as laid out last, which the pointer may cross into from the picture (orbit.go)
	accountMute bool    // a press put the account card away until the pointer leaves the picture
	autoTheater bool    // 网页全屏 came on as the window shrank, and goes as it grows (syncMinSize)
	wasSmall    bool    // the window was smaller than the regular layout needs, as last laid out
	regularSize [2]int  // the window's size as the regular layout last had it
	minSize     [2]int  // the least size last given the window
	qualityOpen bool    // the bar's menus
	speedOpen   bool
	volumeOpen  bool
	pip         *mygo.Window // 小窗, which shows the current video over other windows
	pipOn       bool
	alwaysOnTop bool    // 窗口置顶: session-only, resets to false on restart
	seeThrough  float64 // how see-through the pinned window and 小窗 are, 0 (opaque) to maxSeeThrough (#15)
	// closeToTray keeps the app in the tray when the window closes (#33);
	// quitting is set once a quit is under way, which closes it all the same.
	closeToTray bool
	quitting    bool
	uiScale     float32 // 界面大小, one of uiScales; 0 for 100% (#37)
	tray        *mygo.Tray
	// 老板键 (#48): bossHidden while it hid the window, bossResume plays
	// on what it paused; bossAcc is the key it took system wide, bossErr
	// why it could not.
	bossHidden       bool
	bossResume       func()
	bossAcc, bossErr string
	dmText           string // the bullet comment being written
	dmBox            ui.Handle
	later            map[string]bool // the videos in 稍后再看, by ID, as far as known
	laterBusy        map[string]bool // those with a change on its way
	// sendDanmaku and setLater write to Douyin; a test puts its own.
	sendDanmaku func(id string, at time.Duration, text string) error
	setLater    func(id string, on bool) error
	dragging    bool    // the progress pressed, being dragged
	dragAt      float32 // where along it, 0 to 1

	stageHUD stageHUD // Stage HUD (controls, caption, rail, cursor) auto-hide state (ui.go).

	posted chan func() // what post runs, in a test without a window

	collectFolders *collectFolderMenu

	// The rail's share panel: open, its search, whom Douyin's panel offers
	// (loaded as it opens, or why not), and how sending a video to an
	// account went, by video and account ID: "sending", "done".
	shareOpen    bool
	shareQuery   string
	shareBox     ui.Handle
	shareFriends []dy.Sharee
	shareLoading bool
	shareMsg     string
	shared       map[string]string
	// friendsToShare and sendShare are dy's ShareFriends and ShareTo; a test
	// puts its own.
	friendsToShare func() ([]dy.Sharee, error)
	sendShare      func(v dy.Video, u dy.Sharee) error

	markNotInterested func(id string) error
	setRecommended    func(id string, on bool) error
	videoFeedback     map[string]*videoFeedbackState
	feedbackNotice    *videoFeedbackNotice

	// setLiked, setSaved, and setFollowed write to Douyin; a test puts its own.
	// setSaved takes the whole item: Douyin wants its AwemeType (68 for a 图文
	// post), TikTok its author's secUid.
	setLiked           func(id string, on bool) error
	setSaved           func(v dy.Video, on bool) error
	setFollowed        func(uid, secUID string, on bool) (int, error)
	followState        map[string]int  // latest follow_status by sec_uid (0, 1, 2)
	followBusy         map[string]bool // follow/unfollow request in flight by sec_uid
	followConfirmation followConfirmation
	// likeComment likes a comment or a reply of a video, or takes it back; a test puts its own.
	likeComment func(videoID, cid string, reply, on bool) error
	// publishComment posts a comment or reply; a test puts its own.
	publishComment func(req dy.PublishCommentReq) (dy.Comment, error)
	// uploadCommentImage uploads a comment image to ImageX; a test puts its own.
	uploadCommentImage func(data []byte, fileName, userID string, measured dy.CommentImage) (dy.CommentImage, error)
	// replies pages through a comment's replies; a test puts its own.
	replies       func(videoID, commentID string) dy.Pager[dy.Comment]
	openAuthorFn  func(p *page, name, id string) // test override for openAuthor
	fetchLiveRoom func(ctx context.Context, webRID string) (dy.Video, error)
	openLive      func(ctx context.Context, url string, native bool) (players, error)
	// keepAwake keeps the computer, and with display the display, from
	// sleeping until release; a test puts its own.
	keepAwake func(reason string, display bool) (release func())
	// awake releases what keeps the computer awake while a video plays,
	// which also kept the display on if awakeDisplay (syncAwake).
	awake        func()
	awakeDisplay bool

	listen   bool    // 听抖音: the cover in the picture's place, the sound on
	moreOpen bool    // the rail's 更多 menu
	upd      updates // checking for new versions and installing them (update.go)

	// sendWatched tells Douyin a video was watched; a test puts its own (watched.go).
	sendWatched func(id, authorUID string, awemeType int) error
	watched     []dy.Video // watched, not yet told
	telling     []dy.Video // the batch being told, nil when none
	watchTimer  *time.Timer
	historyWait int    // 观看历史's gen while it waits for them to be told to load (freshHistory), 0 none
	historyFind string // what is typed in 观看历史's search field (#61)

	settingsOpen bool         // the settings dialog (settings.go)
	settingsPage settingsPage // the page of it shown
	settingsFile string       // where the settings are kept, "" not to keep them
	saved        settings     // latest settings queued for disk
	settingsSave settingsWriter

	hub     *hub.Log   // the cross-mode watch timeline and recent searches (hub_ui.go)
	hubUI   hubUIState // its 历史 / 全部来源搜索 panel
	hubRev  int        // counts what was recorded, so the panel reloads after one
	hubLast hub.Item   // the item recorded last, which a relaunch for an update opens again (#131)

	mode               appMode
	brandMenuOpen      bool
	hg                 *hgApp
	dramaModes         map[appMode]*hgApp                        // 各短剧模式的独立状态。
	huangguoURL        string                                    // 黄果手动选定地址。
	huangguoRoutes     []huangguo.Route                          // 页面维护的黄果候选线路。
	huangguoSaveDir    string                                    // 黄果视频缓存和默认保存目录。
	huangguoFFmpegPath string                                    // 黄果本地 MP4 封装程序，留空沿用原生下载。
	huangguoDraft      string                                    // 新线路输入内容。
	huangguoDraftBox   ui.Handle                                 // 新线路输入框焦点。
	huangguoSaveDirBox ui.Handle                                 // 黄果保存目录输入框焦点。
	huangguoFFmpegBox  ui.Handle                                 // 黄果 FFmpeg 路径输入框焦点。
	huangguoEditor     *huangguoRouteEditor                      // 已保存线路的独立编辑草稿。
	huangguoRefreshing bool                                      // 官方线路刷新是否进行中。
	huangguoRefreshGen uint64                                    // 过滤过时的线路刷新响应。
	newHuangguoService func(huangguo.Config) (hg.Service, error) // 可替换的黄果服务工厂。
	huangguoDownloads  map[string]*huangguoDownloadTask          // 黄果按剧集 ID 去重的下载任务。
	bili               *biliApp
	yt                 *ytApp
	ytWeb              ytWeb
	rr                 *rrApp
	tv                 *tvApp
	tvModes            map[appMode]*tvApp                       // MyTV 与 JPTTVideo 各自拥有的浏览、播放和存储状态。
	jpttURL            string                                   // JPTTVideo 当前选定线路。
	jpttRoutes         []jptt.Route                             // JPTTVideo 候选页面线路。
	jpttSessions       map[string]string                        // 用户自填会话，按规范化线路地址隔离。
	jpttUADraft        string                                   // 尚未应用的浏览器标识草稿。
	jpttUserAgent      string                                   // 用户自填页面与媒体浏览器标识。
	jpttEditor         *jpttRouteEditor                         // 未提交的线路编辑草稿。
	jpttDraft          string                                   // 新增线路地址草稿。
	jpttDraftBox       ui.Handle                                // 新增地址输入框焦点。
	jpttCookieDraft    string                                   // 当前线路会话草稿。
	jpttCookieBox      ui.Handle                                // 会话输入框焦点。
	jpttUABox          ui.Handle                                // 浏览器标识输入框焦点。
	newJPTTService     func(jptt.Config) (tvbox.Service, error) // 离线测试可替换的JPTT客户端工厂。

	// MyTikTok's state (platform.go, tt_web.go).
	tt                   *tiktok.Client
	ttWeb                ttWeb
	proxyURL             string
	proxyDraft           string
	ttRegion             string
	ttFeed               *page
	ttFollow             *page
	ttFollows            []dy.User // the TikTok accounts followed, atop its 关注
	ttFollowMsg          string    // why they did not load
	ttLive               *page
	dySnap               *platformSnapshot
	ttSnap               *platformSnapshot
	subtitlesOff         bool
	subSize              float32 // 字幕大小, a scale of subSizes; 0 for 标准
	subTranslateOff      bool
	subtitleLang         string
	subtitleOpen         bool
	aiSub                aiSubState
	fetchSubtitle        func(string) ([]tiktok.SubtitleCue, error)
	translateCues        func([]tiktok.SubtitleCue, string) ([]tiktok.SubtitleCue, error)
	translateText        func(string, string) (string, error)
	hgDirect             bool
	hgSignerURL          string
	hgSignerToken        string
	hgFeedScope          string // what 红果刷剧 plays, one of hgFeedScopes' values (#62)
	hgFeedEpisodes       bool   // 刷剧's wheel and ↑/↓ go to another episode before another drama (#62)
	hgSourceReader       bool   // Media Engine here rejected 红果's HEVC: open episodes with Source Reader (#52)
	hgSignerURLBox       ui.Handle
	hgSignerTokenBox     ui.Handle
	hgSignerURLFocused   bool
	hgSignerTokenFocused bool
	settingsWasOpen      bool // as of the last frame, so the dialog knows it opened or closed
	hgResetBusy          bool
	hevc                 hevcFix                                              // the one-click HEVC Video Extension install, Windows only
	installHEVCExt       func(context.Context, bool, func(int)) (bool, error) // test hook; nil means media.InstallHEVC
	douyinStarted        bool
	newHGService         func(hg.Config) (hg.Service, error) // test hook for lazy Hongguo service creation
	newHGAccount         func(hg.Service) hgAccountAPI       // test hook for the Hongguo account service
	openHGStream         func(ctx context.Context, rawURL string, opts media.StreamOptions, native bool) (players, error)
	newBiliService       func(bili.Config) bili.Service // test hook for lazy Bilibili service creation
	openBiliStream       func(ctx context.Context, rawURL string, opts media.StreamOptions, native bool) (players, error)
	newYTService         func(yt.Config) yt.Service // test hook for lazy YouTube service creation
	openYTStream         func(ctx context.Context, rawURL string, opts media.StreamOptions, native bool) (players, error)
	prepareYTSABR        func(ctx context.Context, svc yt.Service, ws *yt.WatchSession) (string, []byte, error)
	// saveYTSABR is media.DownloadSABR; a test puts its own. ytSaving are the
	// videos being saved, by ID, so a second click does not start another.
	saveYTSABR           func(ctx context.Context, client *http.Client, headers map[string]string, src media.SABRSource, dst string, progress func(done, total time.Duration)) error
	ytSaving             map[string]bool
	newRRService         func(rr.Config) rr.Service // test hook for lazy Renren Video service creation
	openRRStream         func(ctx context.Context, rawURL string, opts media.StreamOptions, native bool) (players, error)
	openExternalURL      func(rawURL string) error // test hook for external browser launches
	newTVService         func(tvbox.Config) tvbox.Service
	openTVStream         func(ctx context.Context, rawURL string, opts media.StreamOptions, native, vod bool) (players, error)
	launchExternalPlayer func(p tvbox.ExternalPlayer, url, title string, headers map[string]string) error // defaults to tvbox.LaunchExternalPlayer

	web       web  // the app's Douyin page, which logs in and writes (web.go)
	signedIn  bool // WebKit holds a login
	loginOpen bool // Douyin's login shows over the window
	loginGen  int  // counts the logins shown, each waited for once
	login     login
}

// notes is the notifications, loaded a page at a time.
type notes struct {
	items    []dy.Notice
	next     dy.Pager[dy.Notice]
	fetching bool
	done     bool
	msg      string
}

// dms is the inbox, and the chat open in it, -1 for the list. works are
// the works its chats share, by ID, read as a chat opens: what the cards
// show of them that the messages leave out, and what a click plays at once;
// one asked for and not yet read has no ID.
type dms struct {
	chats   []dy.Chat
	open    int
	loading bool
	msg     string
	works   map[string]dy.Video
}

// openChat shows chat i of the inbox and reads the works it shares, the
// latest first, as the latest are what shows.
func (a *app) openChat(d *dms, i int) {
	d.open = i
	if d.works == nil {
		d.works = map[string]dy.Video{}
	}
	var ids []string
	msgs := d.chats[i].Msgs
	for j := len(msgs) - 1; j >= 0; j-- {
		if id := msgs[j].Share.ID; id != "" {
			if _, asked := d.works[id]; !asked {
				d.works[id] = dy.Video{}
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	go func() {
		for _, id := range ids {
			if v, err := a.c.Video(id); err == nil {
				a.post(func() { d.works[id] = v })
			}
		}
	}()
}

// playShare opens what a message shares: at once once read, else when it is.
func (a *app) playShare(d *dms, s dy.Share) {
	if v := d.works[s.ID]; v.ID != "" {
		a.open(&page{title: "视频", done: true, list: []*slot{{v: v}}})
		return
	}
	a.openVideoByID(s.ID, a.c.Video)
}

// openDMs shows the direct messages, in the place of the comments and the
// notifications; reading them marks nothing read.
func (a *app) openDMs() {
	a.sheet, a.notes = nil, nil
	d := &dms{open: -1, loading: true}
	a.dms = d
	go func() {
		chats, err := a.c.Chats()
		a.post(func() {
			d.loading, d.chats = false, chats
			if err != nil {
				d.msg = err.Error()
			}
		})
	}()
}

// openNotes shows the notifications, in the place of the comments.
func (a *app) openNotes() {
	a.sheet, a.dms, a.unread = nil, nil, 0
	a.notes = &notes{next: a.c.Notices()}
	a.moreNotes()
}

func (a *app) moreNotes() {
	n := a.notes
	if n == nil || n.fetching || n.done {
		return
	}
	n.fetching = true
	go func() {
		ns, err := n.next()
		a.post(func() {
			n.fetching = false
			if err != nil {
				n.msg = err.Error()
				return
			}
			n.msg, n.done = "", len(ns) == 0
			n.items = append(n.items, ns...)
		})
	}()
}

// mineTabs are 我的's tabs, in order.
var mineTabs = []string{"作品", "喜欢", "收藏", "观看历史", "稍后再看"}

// isMine tells whether p is one of 我的's tabs.
func (a *app) isMine(p *page) bool {
	for _, q := range a.mine {
		if p == q {
			return true
		}
	}
	return false
}

// showMine shows 我的, at its tab name, as it was left; 观看历史 shown from
// elsewhere loads anew.
func (a *app) showMine(name string) {
	if p := a.mine[name]; p != nil {
		a.mineTab = name
		if name == "观看历史" && a.pages[0] != p {
			a.freshHistory()
		}
		a.root(p)
	}
}

// findInHistory opens the videos of 观看历史 whose caption or author holds
// every word of query, paging through it from the top on a pager of its
// own, so that 观看历史 itself stays as it was scrolled (#61).
func (a *app) findInHistory(query string) {
	h := a.mine["观看历史"]
	words := strings.Fields(strings.ToLower(query))
	if h == nil || h.restart == nil || len(words) == 0 {
		return
	}
	q := &page{title: "观看历史里的「" + strings.Join(strings.Fields(query), " ") + "」", grid: true, covers: h.covers}
	q.next = historyMatches(h.restart(), words, func(n int) {
		a.post(func() {
			if q.fetching {
				q.msg = fmt.Sprintf("已找过 %d 条观看记录…", n)
			}
		})
	})
	a.open(q)
}

// historyMatches pages through src giving only the videos whose caption or
// author holds every one of words (lower-cased). A page of src with none goes
// on to the next, since an empty page ends a list; scanned is told how many
// videos it has looked at so far.
func historyMatches(src dy.Pager[dy.Video], words []string, scanned func(int)) dy.Pager[dy.Video] {
	n := 0
	return func() ([]dy.Video, error) {
		for {
			vs, err := src()
			if err != nil || len(vs) == 0 {
				return nil, err
			}
			n += len(vs)
			var out []dy.Video
			for _, v := range vs {
				text := strings.ToLower(v.Desc + "\n" + v.Author)
				if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(text, w) }) {
					out = append(out, v)
				}
			}
			if len(out) > 0 {
				return out, nil
			}
			scanned(n)
		}
	}
}

// showTab shows 精选's tab id, as it was left if it was open before.
func (a *app) showTab(id int) {
	p := a.tabPages[id]
	if p == nil {
		p = picksPage(a.c, "精选", id)
		a.tabPages[id] = p
	}
	a.tab, a.picks = id, p
	a.root(p)
}

// like likes s's video, or takes the like back: at once on screen, then on
// Douyin, the screen put back if Douyin did not take it.
func (a *app) like(s *slot) {
	a.write(s, &s.liking, &s.v.Liked, &s.v.Likes, a.setLiked, "点赞")
}

// collect saves s's video (收藏), or takes it out, as like does; save is
// keeping its file in Downloads.
func (a *app) collect(s *slot) {
	if a.setSaved == nil {
		return
	}
	save, v := a.setSaved, s.v
	a.write(s, &s.saving, &s.v.Saved, &s.v.Collects, func(_ string, on bool) error { return save(v, on) }, "收藏")
}

func (a *app) douyinFollowingUser(secUID string) dy.User {
	if secUID != "" && !a.isTikTok() {
		for _, u := range a.follows {
			if u.ID == secUID {
				return u
			}
		}
	}
	return dy.User{}
}

// followStatus also uses membership in 关注 when an entry carries no positive relation.
func (a *app) followStatus(secUID string, fallback int) int {
	if st, ok := a.followState[secUID]; ok {
		return st
	}
	if fallback == 0 {
		if u := a.douyinFollowingUser(secUID); u.ID != "" {
			return max(1, u.FollowStatus)
		}
	}
	return fallback
}

const followConfirmationTime = 800 * time.Millisecond

type followConfirmation struct {
	slot  *slot
	until time.Time
}

// toggleFollow follows or unfollows a user from a video or their profile page,
// syncing the result across all views referencing the same secUID.
func (a *app) toggleFollow(secUID, uid, name string, fallback int) {
	if secUID == "" || (a.me.ID != "" && secUID == a.me.ID) || a.followBusy[secUID] {
		return
	}
	if !a.signedIn {
		a.openActiveLogin()
		return
	}
	send := a.setFollowed
	if send == nil && a.c != nil {
		send = a.c.SetFollowed
	}
	if send == nil {
		return
	}
	prev, hadOverride := a.followState[secUID]
	want := a.followStatus(secUID, fallback) == 0
	if uid == "" {
		uid = a.douyinFollowingUser(secUID).UID
	}
	optimistic := 0
	step := -1
	if want {
		optimistic = 1
		step = 1
	}
	if a.followState == nil {
		a.followState = map[string]int{}
	}
	if a.followBusy == nil {
		a.followBusy = map[string]bool{}
	}
	a.followState[secUID] = optimistic
	a.followBusy[secUID] = true
	a.adjustProfileFollowers(secUID, step)

	isTT := a.isTikTok()
	ttClient := a.tt
	var video *slot
	nav := a.lastNav
	if want && a.mode == modeDouyin {
		video = a.shownVideo()
	}
	go func() {
		targetUID := uid
		if targetUID == "" {
			if isTT && ttClient != nil {
				if u, err := ttClient.Profile(secUID); err == nil {
					targetUID = u.UID
				}
			} else if !isTT && a.c != nil {
				if u, err := a.c.Profile(secUID); err == nil {
					targetUID = u.UID
				}
			}
		}
		st, err := send(targetUID, secUID, want)
		a.post(func() {
			delete(a.followBusy, secUID)
			if err != nil {
				if hadOverride {
					a.followState[secUID] = prev
				} else {
					delete(a.followState, secUID)
				}
				a.adjustProfileFollowers(secUID, -step)
				a.toast = onOff(want, "关注", "取消关注") + "没成功：" + err.Error()
				switch {
				case errors.Is(err, tiktok.ErrNeedLogin):
					a.signedIn = false
					a.openTikTokLogin()
				case errors.Is(err, dy.ErrNeedLogin):
					a.recheckLogin(onOff(want, "关注", "取消关注"))
				}
				return
			}
			a.followState[secUID] = st
			if a.me.Following+step >= 0 {
				a.me.Following += step
			}
			if want {
				if video != nil && video.v.AuthorID == secUID && a.mode == modeDouyin && a.shownVideo() == video && a.lastNav == nav {
					a.followConfirmation = followConfirmation{video, a.clockNow().Add(followConfirmationTime)}
				}
				if name != "" {
					a.toast = "已关注 " + name
				} else {
					a.toast = "已关注"
				}
			} else {
				a.toast = "已取消关注"
			}
			// 关注's list has changed: fetched now, or as 关注 is next entered.
			if a.isTikTok() == isTT {
				a.accountSync().follows.at = time.Time{}
				a.refreshFollows()
			}
		})
	}()
}

func (a *app) adjustProfileFollowers(secUID string, delta int) {
	for _, p := range a.pages {
		if p.user != nil && p.user.ID == secUID && p.user.Followers+delta >= 0 {
			p.user.Followers += delta
		}
	}
	for _, stack := range a.stacks {
		for _, p := range stack {
			if p.user != nil && p.user.ID == secUID && p.user.Followers+delta >= 0 {
				p.user.Followers += delta
			}
		}
	}
}

func (a *app) write(s *slot, busy, on *bool, n *int, send func(string, bool) error, what string) {
	if *busy || send == nil || s.v.Live != nil {
		return
	}
	want, step := !*on, 1
	if !want {
		step = -1
	}
	*on, *n, *busy = want, *n+step, true
	id := s.v.ID
	go func() {
		err := send(id, want)
		a.post(func() {
			*busy = false
			if err != nil {
				*on, *n = !want, *n-step
				a.toast = onOff(want, "", "取消") + what + "没成功：" + err.Error()
				switch {
				case errors.Is(err, tiktok.ErrNeedLogin):
					a.signedIn = false
					a.openTikTokLogin()
				case errors.Is(err, tiktok.ErrVerify):
					a.verifyTikTok(id, nil)
				case errors.Is(err, dy.ErrNeedLogin):
					a.recheckLogin(onOff(want, "", "取消") + what)
				}
			}
		})
	}()
}

// find is the comment or the reply of sh with the given ID, or nil.
func (sh *sheet) find(id string) *dy.Comment {
	for i := range sh.items {
		if sh.items[i].ID == id {
			return &sh.items[i]
		}
	}
	for _, th := range sh.threads {
		for i := range th.items {
			if th.items[i].ID == id {
				return &th.items[i]
			}
		}
	}
	return nil
}

// toggleCommentLike likes the comment of sh with the given ID, or takes the like
// back, as like does a video's: at once on screen, put back if Douyin did
// not take it.
func (a *app) toggleCommentLike(sh *sheet, id string, reply bool) {
	cm := sh.find(id)
	if cm == nil || sh.liking[id] || a.likeComment == nil {
		return
	}
	want, step := !cm.Liked, 1
	if !want {
		step = -1
	}
	cm.Liked, cm.Likes = want, cm.Likes+step
	if sh.liking == nil {
		sh.liking = map[string]bool{}
	}
	sh.liking[id] = true
	video := sh.v.ID
	go func() {
		err := a.likeComment(video, id, reply, want)
		a.post(func() {
			delete(sh.liking, id)
			if err == nil {
				return
			}
			if cm := sh.find(id); cm != nil { // the list may have grown meanwhile: find it again
				cm.Liked, cm.Likes = !want, cm.Likes-step
			}
			a.toast = onOff(want, "", "取消") + "赞评论没成功：" + err.Error()
			switch {
			case errors.Is(err, tiktok.ErrNeedLogin):
				a.signedIn = false
				a.openTikTokLogin()
			case errors.Is(err, tiktok.ErrVerify):
				a.verifyTikTok(video, nil)
			case errors.Is(err, dy.ErrNeedLogin):
				a.recheckLogin(onOff(want, "", "取消") + "赞评论")
			}
		})
	}()
}

func (a *app) recheckLogin(what string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		st := a.web.checkSignedIn(ctx)
		cancel()
		a.post(func() {
			a.applyLoginRecheck(what, st)
		})
	}()
}

func (a *app) applyLoginRecheck(what string, st loginCheck) {
	if st != loginCheckInvalid {
		a.toast = what + "没成功：抖音没接受，登录还在，请稍后再试"
		return
	}
	a.signedIn = false
	a.openLogin()
}

// loadShareFriends asks again whom Douyin's share panel offers, as the
// panel opens: they change as the user messages people (#53).
func (a *app) loadShareFriends() {
	if a.friendsToShare == nil || a.shareLoading {
		return
	}
	a.shareLoading = true
	go func() {
		us, err := a.friendsToShare()
		a.post(func() {
			a.shareLoading = false
			if err != nil {
				a.shareMsg = "朋友列表没载入：" + err.Error()
				return
			}
			a.shareFriends, a.shareMsg = us, ""
		})
	}()
}

// shareTo sends v to u in a direct message, the panel's button showing how
// it goes; one that fails can be tried again, and says why.
func (a *app) shareTo(v dy.Video, u dy.Sharee) {
	if a.sendShare == nil {
		return
	}
	if a.shared == nil {
		a.shared = map[string]string{}
	}
	key := v.ID + "|" + u.ID
	a.shared[key] = "sending"
	go func() {
		err := a.sendShare(v, u)
		a.post(func() {
			if err != nil {
				delete(a.shared, key)
				a.toast = "没分享给" + u.Name + "：" + err.Error()
				return
			}
			a.shared[key] = "done"
		})
	}()
}

// seek has s's video go on from t: its picture a few frames on, its sound
// at once, its bullet comments loaded again from there.
func (a *app) seek(s *slot, t time.Duration) {
	if s.dec == nil && (s.live == nil || s.v.Live != nil) {
		return
	}
	t = max(0, min(t, s.v.Duration-time.Second))
	if s.live != nil {
		s.live.Seek(t)
	} else {
		s.dec.seek(t)
	}
	if s.ap != nil {
		s.ap.Seek(t)
	}
	s.lastAt = t // not a loop, which 连播 would take for the end
	s.seekTarget, s.seeking = t, true
	s.clearDanmaku()
	s.dmTo, s.dmLoading = max(0, t-a.dmVideoFlight())/(32*time.Second)*(32*time.Second), false
	s.dmGen++
}

// setQuality reopens in q at the saved position, canceling obsolete loads.
func (a *app) setQuality(q string) {
	if q == a.quality {
		return
	}
	a.quality = q
	if a.held != nil {
		a.release(a.held)
	}
	for _, p := range a.pages {
		for _, s := range p.list {
			if s.v.Live == nil {
				a.release(s)
			}
		}
	}
	a.fill()
}

// setLiveQuality reopens live rooms in q, keeping fresh room streams intact.
func (a *app) setLiveQuality(q string) {
	if q == a.liveQuality {
		return
	}
	a.liveQuality = q
	if a.held != nil && a.held.v.Live != nil {
		a.held.liveFrom = 0 // the chosen stream comes first
		a.release(a.held)
	}
	for _, p := range a.pages {
		for _, s := range p.list {
			if s.v.Live != nil {
				s.liveFrom = 0
				a.release(s)
			}
		}
	}
	a.fill()
}

// volumeNow is the volume streams play at, which the player of a stream
// reads as it plays; the view sets it.
var volumeNow atomicFloat

// loudnessNormNow is whether streams level their loudness (音量均衡): a
// stream takes it as it opens, and again whenever its sound is set.
var loudnessNormNow atomic.Bool

// atomicFloat is a float64 that goroutines read and write.
type atomicFloat struct{ bits atomic.Uint64 }

func (f *atomicFloat) Load() float64   { return math.Float64frombits(f.bits.Load()) }
func (f *atomicFloat) Store(v float64) { f.bits.Store(math.Float64bits(v)) }

// loudness is the gain the sound plays at: the volume, or none when muted.
func (a *app) loudness() float64 {
	if a.muted {
		return 0
	}
	return a.volume
}

// setVolume sets the sound of every video, muted or at v from 0 to 1.
func (a *app) setVolume(v float64, muted bool) {
	a.volume, a.muted = max(0, min(1, v)), muted
	g := a.loudness()
	volumeNow.Store(g)
	for _, p := range a.pages {
		for _, s := range p.list {
			if s.ap != nil {
				s.ap.SetVolume(g)
			}
			if s.live != nil {
				s.live.SetLoudnessNorm(loudnessNormNow.Load())
				s.live.SetVolume(g)
			}
			if s.music != nil {
				s.music.SetLoudnessNorm(loudnessNormNow.Load())
				s.music.SetVolume(g)
			}
		}
	}
	if a.clip != nil {
		if a.clip.pl.ap != nil {
			a.clip.pl.ap.SetVolume(g)
		}
		if a.clip.pl.live != nil {
			a.clip.pl.live.SetLoudnessNorm(loudnessNormNow.Load())
			a.clip.pl.live.SetVolume(g)
		}
	}
	a.hgApplyVolume(g, muted)
	a.biliApplyVolume(g, muted)
	a.ytApplyVolume(g, muted)
	a.rrApplyVolume(g, muted)
	a.tvApplyVolume(g, muted)
}

// setLoudnessNorm turns 音量均衡 on or off for every stream, open or not.
func (a *app) setLoudnessNorm(on bool) {
	a.loudnessNorm = on
	loudnessNormNow.Store(on)
	a.setVolume(a.volume, a.muted) // each player sets its sound with loudnessNormNow
}

// toggleLater puts v in 稍后再看, or takes it out: at once on screen, then
// on Douyin, the screen put back if Douyin did not take it.
func (a *app) toggleLater(v dy.Video) {
	if a.setLater == nil || a.isTikTok() || a.laterBusy[v.ID] || v.Live != nil { // setLater is Douyin's
		return
	}
	if a.later == nil {
		a.later, a.laterBusy = map[string]bool{}, map[string]bool{}
	}
	on := !a.later[v.ID]
	a.later[v.ID], a.laterBusy[v.ID] = on, true
	go func() {
		err := a.setLater(v.ID, on)
		a.post(func() {
			delete(a.laterBusy, v.ID)
			if err != nil {
				a.later[v.ID] = !on
				a.toast = onOff(on, "加入", "移出") + "稍后再看没成功：" + err.Error()
				return
			}
			a.toast = onOff(on, "已加入稍后再看", "已移出稍后再看")
		})
	}()
}

// sendBullet posts what is written as a bullet comment on s's video, where
// it plays: it flies at once, and goes back off it if Douyin refused it.
func (a *app) sendBullet(s *slot) {
	text := strings.TrimSpace(a.dmText)
	if text == "" || a.sendDanmaku == nil || s.v.Live != nil {
		return
	}
	if n := len([]rune(text)); n > 50 {
		a.toast = fmt.Sprintf("弹幕最多 50 个字，现在 %d 个", n)
		return
	}
	at := s.at()
	d := dy.Danmaku{At: at + 300*time.Millisecond, Text: text}
	i := sort.Search(len(s.danmaku), func(i int) bool { return s.danmaku[i].At > d.At })
	s.danmaku = slices.Insert(s.danmaku, i, d)
	s.dm.own = d
	a.dmText, a.dmOff = "", false
	id := s.v.ID
	go func() {
		err := a.sendDanmaku(id, at, text)
		a.post(func() {
			if err != nil {
				if j := slices.Index(s.danmaku, d); j >= 0 {
					s.danmaku = slices.Delete(s.danmaku, j, j+1)
				}
				a.toast = "弹幕没发出去：" + err.Error()
				return
			}
			a.toast = "弹幕已发送"
		})
	}()
}

// setPip opens 小窗, which plays the current video over other windows, or
// closes it; the main window shows the video's cover meanwhile.
func (a *app) setPip(on bool) {
	if mobilePlatform && on {
		a.toast = "[MOBILE_UI_001] 当前移动宿主暂不支持系统小窗播放"
		log.Print(a.toast)
		return
	}
	if on == a.pipOn {
		return
	}
	a.pipOn = on
	if !on {
		a.pipVideo.hide()
		if a.pip != nil {
			w := a.pip
			a.pip = nil
			w.Close()
		}
		a.redraw()
		return
	}
	if a.win == nil { // a test's view
		return
	}
	a.pip = mygo.NewWindow(mygo.WindowOptions{
		Title:           "MyDouyin 小窗",
		Width:           480,
		Height:          270,
		MinWidth:        240,
		MinHeight:       135,
		StateKey:        "pip",
		Frameless:       true,
		BackgroundColor: "#000000",
		Content:         ui.View(a.pipView),
	})
	a.pip.SetAlwaysOnTop(true)
	a.pip.SetOpacity(1 - a.seeThrough)
	w := a.pip
	w.OnClosed(func() {
		if a.pip == w { // closed from its own window
			a.pipVideo.hide()
			a.pip, a.pipOn = nil, false
			a.redraw()
		}
	})
}

// syncAlwaysOnTop applies the main window's always-on-top state without
// changing workspace visibility (stays on the current macOS Space).
// A pinned window is as see-through as the user set, an unpinned one opaque.
func (a *app) syncAlwaysOnTop() {
	if a.win != nil {
		a.win.SetAlwaysOnTop(a.alwaysOnTop)
		a.win.SetOpacity(1 - onOff(a.alwaysOnTop, a.seeThrough, 0))
	}
	if a.pip != nil {
		a.pip.SetOpacity(1 - a.seeThrough)
	}
}

const maxSeeThrough = 0.7

// seeThroughSteps are the pin button's menu's, opaque first.
var seeThroughSteps = []float64{0, 0.2, 0.4, 0.6}

func seeThroughLabel(v float64) string {
	if v == 0 {
		return "不透明"
	}
	return fmt.Sprintf("透明度 %d%%", int(math.Round(v*100)))
}

// setSeeThrough makes the windows on top v see-through, in tenths, for
// watching over other work (#15), as the keys, the pin button's menu and
// the settings' slider do.
func (a *app) setSeeThrough(v float64) {
	a.seeThrough = min(maxSeeThrough, max(0, math.Round(v*10)/10))
	a.syncAlwaysOnTop()
}

// pickSeeThrough sets it from the keys or the pin button's menu, and out of
// 小窗 pins the main window if it is to be see-through, as one under the
// others has no use for it.
func (a *app) pickSeeThrough(v float64) {
	if a.pip == nil && v > 0.05 {
		a.alwaysOnTop = true
	}
	a.setSeeThrough(v)
	a.toast = seeThroughLabel(a.seeThrough)
}

// toggleAlwaysOnTop pins the main window over the others, or not, for this
// session.
func (a *app) toggleAlwaysOnTop() {
	a.alwaysOnTop = !a.alwaysOnTop
	a.syncAlwaysOnTop()
	a.toast = onOff(a.alwaysOnTop, "已置顶窗口，"+seeThroughKeyName+" 调透明度", "已取消置顶")
}

// minSpeed and maxSpeed bound the speed; the menus' speeds are presets in it.
const minSpeed, maxSpeed = 0.25, 4.0

// setSpeed plays every video at s, kept within the bounds to the hundredth,
// and the ones to come. What is not a speed plays at 1x.
func (a *app) setSpeed(s float64) {
	a.speed = clampSpeed(s)
	a.speedDue = time.Time{}
	a.applyRate()
}

func clampSpeed(s float64) float64 {
	if math.IsNaN(s) || math.IsInf(s, 0) || s <= 0 {
		return 1
	}
	return math.Round(min(max(s, minSpeed), maxSpeed)*100) / 100
}

// speedSettle is how long the speed keys wait for another press before the
// players take the speed, so a run of presses changes each rate once (#26).
const speedSettle = 120 * time.Millisecond

// keySpeed records the speed a key chose; settleSpeed plays it once the
// presses stop.
func (a *app) keySpeed(s float64) {
	a.speed = clampSpeed(s)
	a.speedDue = time.Now().Add(speedSettle)
}

// settleSpeed plays the speed the keys chose once speedSettle has passed
// since the last press. Run every frame.
func (a *app) settleSpeed(c *ui.Context) {
	if a.speedDue.IsZero() {
		return
	}
	if wait := time.Until(a.speedDue); wait > 0 {
		c.After(wait)
		return
	}
	a.speedDue = time.Time{}
	a.applyRate()
}

// applyRate plays every video at rate(), and the ones to come.
func (a *app) applyRate() {
	r := a.rate()
	a.speedBits.Store(math.Float64bits(r))
	for _, p := range a.pages {
		for _, sl := range p.list {
			if sl.ap != nil {
				sl.ap.SetSpeed(r)
			}
			if sl.live != nil && sl.v.Live == nil {
				sl.live.SetSpeed(r)
			}
		}
	}
	a.hgApplySpeed(r)
	a.biliApplySpeed(r)
	a.ytApplySpeed(r)
	a.rrApplySpeed(r)
	a.tvApplySpeed(r)
}

func (s *slot) pruneDanmaku(at, flightDur time.Duration) {
	if flightDur <= 0 {
		flightDur = flight
	}
	gone := at - flightDur - s.dm.linger
	if i := sort.Search(len(s.danmaku), func(i int) bool { return s.danmaku[i].At >= gone }); i > 0 {
		for _, d := range s.danmaku[:i] {
			if s.dm.held[d] != nil { // flies behind its time: the layer lets go of it once gone
				continue
			}
			delete(s.dm.lane, d)
			delete(s.dm.group, d)
		}
		s.danmaku = slices.Delete(s.danmaku, 0, i)
		for k, g := range s.dm.repeat {
			if g.until < at {
				delete(s.dm.repeat, k)
			}
		}
	}
}

// loadDanmaku loads s's bullet comments for the next 32 seconds, as Douyin's
// page does, once the video nears where they end.
func (a *app) loadDanmaku(s *slot, at time.Duration) {
	flightDur := a.dmVideoFlight()
	s.pruneDanmaku(at, flightDur)
	if !s.dmLoading { // Skip windows missed while hidden, keeping comments still in flight.
		s.dmTo = max(s.dmTo, max(0, at-flightDur)/(32*time.Second)*(32*time.Second))
	}
	if a.dmOff || a.c == nil || s.dmLoading || s.dmTo >= s.v.Duration || at+5*time.Second < s.dmTo {
		return
	}
	s.dmLoading = true
	from, gen := s.dmTo, s.dmGen
	go func() {
		ds, err := a.c.Danmaku(s.v.ID, s.v.Duration, from, from+32*time.Second)
		a.post(func() {
			if gen != s.dmGen { // a seek came meanwhile
				return
			}
			s.dmLoading = false
			if err != nil {
				log.Printf("danmaku %s: %v", s.v.ID, err)
				s.dmTo = s.v.Duration // not again for this video
				return
			}
			s.danmaku, s.dmTo = append(s.danmaku, ds...), from+32*time.Second
		})
	}()
}

type commentRowKind uint8

const (
	rowComment commentRowKind = iota
	rowReply
	rowReplyActions
	rowFooter
)

type commentRow struct {
	kind commentRowKind
	ci   int
	ri   int
}

// sheet is the comments of the current video, loaded a page at a time.
type sheet struct {
	total    int
	items    []dy.Comment
	next     dy.Pager[dy.Comment]
	fetching bool
	done     bool
	msg      string
	verified bool // Douyin's verification passed for comments once: not asked again
	list     ui.ListState
	rows     []commentRow

	threads map[string]*thread       // the replies of comments, by comment ID, once asked for
	liking  map[string]bool          // the comments, by ID, whose like is on its way
	trans   map[string]*commentTrans // TikTok comments' translations, by comment ID, once asked for (#51)
	draft   commentDraft             // the comment being composed at the bottom of the panel

	// tab is the tab asked for, which the tabs mark at once. While fading,
	// from is still on screen until it has faded out (commentPanel).
	tab              sheetTab
	from             sheetTab
	fading           bool
	v                dy.Video
	mix, author, rel *sheetFeed // the other tabs' videos, loaded once each shows (feed)

	searchPrompt dy.SearchPrompt // the 大家都在搜 word atop the comments
	searchAsked  bool            // Douyin asked for one, v carrying none
}

// sheetTab is what the panel beside the video shows, in Douyin's order.
type sheetTab uint8

const (
	sheetTabComments sheetTab = iota
	sheetTabMix
	sheetTabAuthor
	sheetTabRelated
)

// sheetTabs are the tabs' labels, and what each says with no videos.
var sheetTabs = [...]struct{ label, empty string }{
	sheetTabComments: {"评论", ""},
	sheetTabMix:      {"合集", "合集里还没有视频"},
	sheetTabAuthor:   {"TA的作品", "还没有作品"},
	sheetTabRelated:  {"相关推荐", "没有相关推荐"},
}

// tabShows reports whether tab t has a place beside v.
func (a *app) tabShows(t sheetTab, v dy.Video) bool {
	switch t {
	case sheetTabMix:
		return !a.isTikTok() && v.Mix.ID != ""
	case sheetTabAuthor:
		return v.AuthorID != ""
	case sheetTabRelated:
		return !a.isTikTok()
	}
	return true
}

// sheetFeed is the videos of a tab beside the comments, loaded a page at a
// time. Once one of them plays from the tab, page plays them and fetches
// for both: a pager gives each page once, so two fetching would each miss
// what the other got.
type sheetFeed struct {
	items       []dy.Video
	next        dy.Pager[dy.Video]
	busy        bool
	done        bool
	msg         string
	startCursor int64 // the episodes skipped: a series opened at a late one starts near it
	page        *page

	// TA的作品's: its author, asked for once and filled in when Douyin
	// answers (loadAuthorProfile), and where the grid is scrolled to.
	profile *dy.User
	list    ui.ListState
}

// feed is the videos of tab t, made empty the first time.
func (sh *sheet) feed(t sheetTab) *sheetFeed {
	var f **sheetFeed
	switch t {
	case sheetTabMix:
		f = &sh.mix
	case sheetTabAuthor:
		f = &sh.author
	case sheetTabRelated:
		f = &sh.rel
	default:
		return nil
	}
	if *f == nil {
		*f = &sheetFeed{}
		if t == sheetTabMix && sh.v.Mix.Episode > 15 {
			(*f).startCursor = int64(sh.v.Mix.Episode - 4)
		}
	}
	return *f
}

// videos is f's list, its page's once one plays it, and whether more are
// loading, all there, or failed.
func (f *sheetFeed) videos() (vs []dy.Video, busy, done bool, msg string) {
	p := f.page
	if p == nil {
		return f.items, f.busy, f.done, f.msg
	}
	if len(p.list) != len(f.items) {
		f.items = f.items[:0]
		for _, s := range p.list {
			f.items = append(f.items, s.v)
		}
	}
	return f.items, p.fetching, p.done || p.next == nil, p.msg
}

// thread is a comment's replies, shown under it while open, loaded a page
// at a time.
type thread struct {
	video, cid string // the comment's
	items      []dy.Comment
	next       dy.Pager[dy.Comment]
	open       bool
	fetching   bool
	done       bool
	msg        string
	verified   bool // Douyin's verification passed for it once: not asked again
}

// videoSheet reuses the tabs and any prefetched comments for this video.
func (a *app) videoSheet(s *slot) *sheet {
	if s.comments == nil {
		var next dy.Pager[dy.Comment]
		if a.isTikTok() && a.tt != nil {
			next = a.tt.Comments(s.v.ID)
		} else if a.c != nil {
			next = a.c.Comments(s.v.ID)
		}
		s.comments = &sheet{total: s.v.Comments, next: next, done: next == nil, v: s.v, searchPrompt: s.v.CommentSearch}
	}
	return s.comments
}

func (a *app) comments(s *slot) {
	a.notes, a.dms = nil, nil
	a.sheet = a.videoSheet(s)
	a.showSheetTab(a.sheet, sheetTabComments)
}

func (a *app) toggleVideoSheet(s *slot, tab sheetTab) {
	if s.v.Live != nil || !a.tabShows(tab, s.v) {
		return
	}
	switch {
	case a.sheet == nil:
		a.notes, a.dms = nil, nil
		a.sheet = a.videoSheet(s)
		a.showSheetTab(a.sheet, tab)
	case a.sheet.tab == tab:
		a.sheet = nil
	default:
		a.pickSheetTab(a.sheet, tab)
	}
}

// followSheet opens the panel beside s as prev was beside the video before:
// on its tab, where s has it, with the series and the works prev loaded
// where s shares them. A live room has no panel.
func (a *app) followSheet(s *slot, prev *sheet) {
	if s == nil || s.v.Live != nil {
		a.sheet = nil
		return
	}
	if prev == nil {
		a.comments(s)
		return
	}
	a.notes, a.dms = nil, nil
	sh := a.videoSheet(s)
	a.sheet = sh
	if prev == sh {
		return
	}
	if prev.mix != nil && prev.v.Mix.ID != "" && prev.v.Mix.ID == sh.v.Mix.ID {
		sh.mix = prev.mix
	}
	if prev.author != nil && prev.v.AuthorID != "" && prev.v.AuthorID == sh.v.AuthorID {
		sh.author = prev.author
	}
	a.showSheetTab(sh, prev.tab)
}

// showSheetTab shows tab t of sh, the comments where sh's video has no such tab,
// its videos loading the first time.
func (a *app) showSheetTab(sh *sheet, t sheetTab) {
	if !a.tabShows(t, sh.v) {
		t = sheetTabComments
	}
	sh.tab, sh.fading, sh.draft.emojiOpen = t, false, false
	if t == sheetTabComments {
		if len(sh.items) == 0 && sh.next != nil {
			a.moreComments(sh)
		}
		if a.signedIn && !a.isTikTok() {
			a.web.warm()
		}
	} else if f := sh.feed(t); len(f.items) == 0 && f.page == nil {
		a.moreFeed(sh, t)
	}
}

// pickSheetTab shows tab t of sh as its tab was pressed: the tab on screen
// fades out before t fades in. A press before it has faded goes to its own
// tab from the one still on screen.
func (a *app) pickSheetTab(sh *sheet, t sheetTab) {
	shown := sh.shown()
	a.showSheetTab(sh, t)
	sh.from, sh.fading = shown, shown != sh.tab
}

// shown is the tab on screen: the one fading out, else the one asked for.
func (sh *sheet) shown() sheetTab { return onOff(sh.fading, sh.from, sh.tab) }

// loadAuthorProfile asks once for the profile atop sh's TA的作品. The
// author's feed holds it, and the videos stepped through by the same
// author share that feed (followSheet), so they don't ask again.
func (a *app) loadAuthorProfile(sh *sheet) {
	f := sh.feed(sheetTabAuthor)
	if f.profile != nil || sh.v.AuthorID == "" {
		return
	}
	var get func(string) (dy.User, error)
	switch {
	case a.isTikTok() && a.tt != nil:
		tt, handle := a.tt, sh.v.AuthorHandle
		get = func(id string) (dy.User, error) { return tt.ProfileWithHandle(id, handle) }
	case !a.isTikTok() && a.c != nil:
		get = a.c.Profile
	default:
		return
	}
	u, id := &dy.User{}, sh.v.AuthorID
	f.profile = u
	go func() {
		if got, err := get(id); err == nil {
			a.post(func() { *u = got })
		}
	}()
}

// loadCommentSearchPrompt asks Douyin for the 大家都在搜 word of sh's video,
// once, when its feed entry carried none.
func (a *app) loadCommentSearchPrompt(sh *sheet) {
	if sh.searchAsked || sh.searchPrompt.Word != "" || a.isTikTok() || a.c == nil || sh.v.ID == "" {
		return
	}
	sh.searchAsked = true
	c, id := a.c, sh.v.ID
	go func() {
		if p, err := c.CommentSearchPrompt(id); err == nil && p.Word != "" {
			a.post(func() { sh.searchPrompt = p })
		}
	}()
}

// prefetchComments fetches the first page of s's comments: Douyin takes some
// 0.3–0.45 s to give them (measured 2026-11-19), which the panel waited
// out empty. Not before s has played a moment, so as not to ask for every
// video flicked past.
func (a *app) prefetchComments(s *slot) {
	if s.comments != nil || s.v.Live != nil {
		return
	}
	var next dy.Pager[dy.Comment]
	if a.isTikTok() && a.tt != nil {
		next = a.tt.Comments(s.v.ID)
	} else if a.c != nil {
		next = a.c.Comments(s.v.ID)
	}
	if next == nil {
		return
	}
	s.comments = &sheet{total: s.v.Comments, next: next, v: s.v, searchPrompt: s.v.CommentSearch}
	a.moreComments(s.comments)
}

// toggleReplies shows the replies to cm under it, or hides them.
func (a *app) toggleReplies(cm dy.Comment) {
	sh := a.sheet
	if sh.threads == nil {
		sh.threads = map[string]*thread{}
	}
	th := sh.threads[cm.ID]
	if th == nil {
		th = &thread{video: sh.v.ID, cid: cm.ID, next: a.replies(sh.v.ID, cm.ID)}
		sh.threads[cm.ID] = th
	}
	th.open = !th.open
	if th.open && len(th.items) == 0 {
		a.moreReplies(th)
	}
}

// moreReplies loads the next page of th.
func (a *app) moreReplies(th *thread) {
	if th.fetching || th.done {
		return
	}
	th.fetching = true
	go func() {
		cs, err := th.next()
		a.post(func() {
			th.fetching = false
			if err != nil {
				th.msg = err.Error()
				switch {
				case errors.Is(err, tiktok.ErrVerify):
					if th.verified {
						th.msg = "验证过了，TikTok 仍限制回复加载，稍后可点「展开」重试"
						th.verified = false
					} else {
						th.msg = "TikTok 需要验证，完成后会自动载入"
						a.verifyTikTok(th.video, func() { th.verified = true; a.moreReplies(th) })
					}
				case !errors.Is(err, dy.ErrVerify):
				case th.verified: // passed, and held back still: asking again would only flash the verification
					th.msg = "验证过了，抖音仍没给回复，稍后点「展开」再试"
					th.verified = false
				default:
					th.msg += "，完成后会自动载入"
					a.verify("/aweme/v1/web/comment/list/reply/?device_platform=webapp&aid=6383&channel=channel_pc_web&item_id="+th.video+
						"&comment_id="+th.cid+"&cut_version=1&cursor=0&count=20&item_type=0", func() { th.verified = true; a.moreReplies(th) })
				}
				return
			}
			th.msg, th.done, th.verified = "", len(cs) == 0, false
			th.items = append(th.items, cs...)
		})
	}()
}

// feedPager is where tab t's videos beside sh's come from; nil without a
// client. The logged-in user's own works come back none asked for as
// another's (MyPosts).
func (a *app) feedPager(sh *sheet, t sheetTab, start int64) dy.Pager[dy.Video] {
	if a.isTikTok() {
		if t == sheetTabAuthor && a.tt != nil {
			return a.tt.Posts(sh.v.AuthorID)
		}
		return nil
	}
	if a.c == nil {
		return nil
	}
	switch t {
	case sheetTabMix:
		return a.c.MixVideosFrom(sh.v.Mix.ID, start)
	case sheetTabAuthor:
		if sh.v.AuthorID == a.me.ID {
			return a.c.MyPosts(sh.v.AuthorID)
		}
		return a.c.Posts(sh.v.AuthorID)
	case sheetTabRelated:
		return a.c.Related(sh.v.ID)
	}
	return nil
}

// ttPostsHeldBack is what an author's videos say when TikTok answers them
// empty, as it does a device it has flagged: its own web page shows the
// profile with no videos and no captcha to pass, past five minutes and a
// new ttwid, while For You and the comments still load (#60, 2026-12-03).
// Nothing the app asks gets them, so it says so, not TikTok's raw reply.
const ttPostsHeldBack = "TikTok 暂时不让这台设备看 TA 的作品（TikTok 网页上也一样），稍后再试"

// moreFeed loads the next page of tab t's videos, through the page playing
// them once there is one.
func (a *app) moreFeed(sh *sheet, t sheetTab) {
	f := sh.feed(t)
	if f.page != nil {
		a.more(f.page)
		return
	}
	if f.busy || f.done {
		return
	}
	if f.next == nil {
		if f.next = a.feedPager(sh, t, f.startCursor); f.next == nil {
			f.done = true
			return
		}
	}
	f.busy = true
	next := f.next
	go func() {
		vs, err := next()
		a.post(func() {
			f.busy = false
			p := f.page // took the list over while this loaded: it is its
			if p != nil {
				p.fetching = false
			}
			if err != nil {
				f.msg = err.Error()
				if errors.Is(err, tiktok.ErrVerify) {
					f.msg = ttPostsHeldBack
				}
				if p != nil {
					p.msg = f.msg
				}
				return
			}
			f.msg, f.done = "", len(vs) == 0
			if p == nil {
				f.items = append(f.items, vs...)
				return
			}
			p.done = f.done
			for _, v := range vs {
				p.list = append(p.list, &slot{v: v})
			}
		})
	}()
}

// earlierEpisodes lists sh's series from its first episode, rather than
// near the one playing.
func (a *app) earlierEpisodes(sh *sheet) {
	sh.mix = &sheetFeed{}
	a.moreFeed(sh, sheetTabMix)
}

// playSheetVideo plays video i of tab t, the panel staying open on it: in
// the page already playing that list, else in a page of it, which goes on
// with more as it nears their end. 相关推荐 opens its page without the panel.
func (a *app) playSheetVideo(sh *sheet, t sheetTab, i int) {
	f := sh.feed(t)
	if p := a.cur(); p == f.page && p.plays() && i < len(p.list) {
		p.idx, p.emptyBatches, a.paused = i, 0, false
		a.followSheet(p.list[i], sh)
		a.fill()
		return
	}
	p := &page{title: "相关推荐", idx: i, next: f.next, done: f.done || f.next == nil, fetching: f.busy}
	if q := f.page; q != nil { // played before, from a page since left
		p.next, p.done, p.fetching = q.next, q.done || q.next == nil, q.fetching
	}
	for _, v := range f.items {
		p.list = append(p.list, &slot{v: v})
	}
	switch t {
	case sheetTabMix:
		p.title = "合集：" + sh.v.Mix.Name
	case sheetTabAuthor:
		p.title, p.authorID = "@"+sh.v.Author, sh.v.AuthorID
	}
	a.open(p)
	if t == sheetTabRelated {
		return
	}
	f.page = p
	a.followSheet(p.list[i], sh)
}

// openMix opens v's series, unless p is it already.
func (a *app) openMix(p *page, v dy.Video) {
	if title := "合集：" + v.Mix.Name; p.title != title {
		a.open(&page{title: title, next: a.c.MixVideos(v.Mix.ID), grid: true})
	}
}

func (a *app) moreComments(sh *sheet) {
	if sh == nil || sh.fetching || sh.done {
		return
	}
	sh.fetching = true
	go func() {
		cs, err := sh.next()
		a.post(func() {
			sh.fetching = false
			if err != nil {
				sh.msg = err.Error()
				switch {
				case errors.Is(err, tiktok.ErrVerify):
					if sh.verified {
						sh.msg = "验证过了，TikTok 仍限制评论加载，稍后可点「重试」或在设置中登录 TikTok"
						sh.verified = false
					} else if a.sheet == sh {
						sh.msg = "TikTok 需要验证，完成后会自动载入"
						a.verifyTikTok(sh.v.ID, func() { sh.verified = true; a.moreComments(sh) })
					}
				case !errors.Is(err, dy.ErrVerify):
				case sh.verified:
					sh.msg = "验证过了，抖音仍没给评论，稍后点「重试」再试"
					sh.verified = false
				default:
					if a.sheet == sh {
						sh.msg += "，完成后会自动载入"
						a.verify("/aweme/v1/web/comment/list/?device_platform=webapp&aid=6383&channel=channel_pc_web&aweme_id="+sh.v.ID+
							"&cursor=0&count=20&item_type=0&insert_ids=&whale_cut_token=&cut_version=1&rcFT=", func() { sh.verified = true; a.moreComments(sh) })
					}
				}
				return
			}
			sh.msg, sh.done, sh.verified = "", len(cs) == 0, false
			sh.items = append(sh.items, cs...)
		})
	}()
}

// escape leaves a chat for the inbox, closes what is open beside the page,
// or else the page on top.
func (a *app) escape() {
	if a.mobileMenuOpen {
		a.mobileMenuOpen = false
		return
	}
	if a.hubUI.open {
		a.hubUI.open = false
		return
	}
	if a.ttWeb.layout {
		a.ttWeb.layout = false
		return
	}
	if a.brandMenuOpen {
		a.brandMenuOpen = false
		return
	}
	if a.picViewer.open {
		a.picViewer.open = false
		return
	}
	if a.upd.dialogOpen {
		a.upd.dialogOpen = false
		return
	}
	if a.settingsOpen {
		a.settingsOpen = false
		return
	}
	if a.mode == modeJMComic {
		a.jmBack()
		return
	}
	if a.isDramaMode() {
		if a.hgCloseAuthDialogs() {
			return
		}
		if a.theater || a.fullScreen() {
			a.setFullScreen(false)
			return
		}
		if a.hg != nil && a.hg.player != nil {
			hp := a.hg.player
			if hp.qualityOpen || hp.speedOpen || hp.volumeOpen || hp.dmSettingsOpen {
				hp.qualityOpen, hp.speedOpen, hp.volumeOpen, hp.dmSettingsOpen = false, false, false, false
				return
			}
		}
		if a.hg != nil && a.hg.root == hgRootOrbit && len(a.hg.stack) == 0 && a.hg.orbit.hotOpen {
			a.hg.orbit.hotOpen = false
			return
		}
		a.hgPop()
		return
	}
	if a.mode == modeBili {
		if a.bili != nil {
			if a.bili.loginOpen {
				a.biliCloseLogin()
				return
			}
			if a.bili.accountOpen {
				a.bili.accountOpen = false
				return
			}
		}
		if a.theater || a.fullScreen() {
			a.setFullScreen(false)
			return
		}
		if a.bili != nil && a.bili.player != nil {
			bp := a.bili.player
			if bp.favOpen {
				bp.favOpen = false
				return
			}
			if bp.qualityOpen || bp.speedOpen || bp.volumeOpen || bp.dmSettingsOpen || bp.subtitleOpen || bp.coinOpen {
				bp.qualityOpen, bp.speedOpen, bp.volumeOpen, bp.dmSettingsOpen, bp.subtitleOpen, bp.coinOpen = false, false, false, false, false, false
				return
			}
		}
		if a.bili != nil && a.bili.live != nil {
			lp := a.bili.live
			if lp.qualityOpen || lp.volumeOpen || lp.dmSettingsOpen {
				lp.qualityOpen, lp.volumeOpen, lp.dmSettingsOpen = false, false, false
				return
			}
		}
		a.biliPop()
		return
	}
	if a.mode == modeYouTube {
		if a.yt != nil {
			if a.yt.loginOpen {
				a.ytCloseLogin()
				return
			}
			if a.yt.accountOpen {
				a.yt.accountOpen = false
				return
			}
		}
		if a.theater || a.fullScreen() {
			a.setFullScreen(false)
			return
		}
		if a.yt != nil && a.yt.player != nil {
			yp := a.yt.player
			if yp.qualityOpen || yp.speedOpen || yp.volumeOpen || yp.subtitleOpen {
				yp.qualityOpen, yp.speedOpen, yp.volumeOpen, yp.subtitleOpen = false, false, false, false
				return
			}
		}
		a.ytPop()
		return
	}
	if a.mode == modeRenren {
		if a.rr != nil {
			if a.rr.loginOpen {
				a.rrCloseLogin()
				return
			}
			if a.rr.accountOpen {
				a.rr.accountOpen = false
				return
			}
		}
		if a.theater || a.fullScreen() {
			a.setFullScreen(false)
			return
		}
		if a.rrPlayerEscape() {
			return
		}
		a.rrPop()
		return
	}
	if a.isTVMode() {
		a.tvEscape()
		return
	}
	if a.dmSettingsOpen || a.subtitleOpen || a.qualityOpen || a.speedOpen || a.volumeOpen || a.moreOpen || a.shareOpen {
		a.dmSettingsOpen, a.subtitleOpen, a.qualityOpen, a.speedOpen, a.volumeOpen, a.moreOpen, a.shareOpen = false, false, false, false, false, false, false
		return
	}
	if chat := a.liveChat; chat != nil && chat.gifts.open {
		chat.gifts.open = false
		return
	}
	if a.group.open {
		a.group.open = false
		return
	}
	if a.relations.open {
		a.relations.open = false
		return
	}
	if a.sheet != nil && a.sheet.draft.emojiOpen {
		a.sheet.draft.emojiOpen = false
		return
	}
	if a.theater { // out of 网页全屏 or full screen first
		a.setFullScreen(false)
		return
	}
	if a.dms != nil && a.dms.open >= 0 {
		a.dms.open = -1
		return
	}
	if a.sheet != nil || a.notes != nil || a.dms != nil {
		a.sheet, a.notes, a.dms = nil, nil, nil
		return
	}
	if a.isHome(a.cur()) && a.orbit.hotOpen {
		a.orbit.hotOpen = false
		return
	}
	a.back()
}

func (a *app) cur() *page { return a.pages[len(a.pages)-1] }

// plays reports whether p shows a video rather than its covers.
func (p *page) plays() bool { return !p.grid || p.playing }

// isLiveOnly reports whether p (or its orbit source) is a dedicated live tab.
func (p *page) isLiveOnly() bool {
	return p != nil && (p.liveOnly || (p.from != nil && p.from.liveOnly))
}

// skipsLive reports whether live rooms should be filtered out of p.
func (a *app) skipsLive(p *page) bool {
	return a.skipLive && p != nil && !p.isLiveOnly()
}

// setSkipLive enables or disables automatic skipping of live rooms across mixed
// video feeds while leaving dedicated live tabs untouched.
func (a *app) setSkipLive(on bool) {
	a.skipLive = on
	if !on {
		return
	}
	var cur *page
	if len(a.pages) > 0 {
		cur = a.cur()
	}
	curTouched := false
	orbitTouched := false
	orbitSrc := a.orbitSourcePage(a.orbit.source)
	seen := map[*page]bool{}
	var prune func(p *page)
	prune = func(p *page) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		if p.from != nil {
			prune(p.from)
		}
		if !a.skipsLive(p) {
			return
		}
		oldCurWasLive := p.idx >= 0 && p.idx < len(p.list) && p.list[p.idx].v.Live != nil
		removedBefore := 0
		pruned := 0
		kept := p.list[:0]
		for i, s := range p.list {
			if s.v.Live != nil {
				a.release(s)
				if i < p.idx {
					removedBefore++
				}
				pruned++
				continue
			}
			kept = append(kept, s)
		}
		if pruned == 0 {
			return
		}
		clear(p.list[len(kept):])
		p.list = kept
		p.idx -= removedBefore
		if p.idx < 0 {
			p.idx = 0
		}
		switch {
		case len(p.list) == 0:
			p.idx = 0
			if p.grid && p.done {
				p.playing = false
			}
		case p.idx >= len(p.list):
			if p.done {
				p.idx = len(p.list) - 1
			} else {
				p.idx = len(p.list)
			}
		}
		if p == orbitSrc {
			if a.orbit.offset >= len(p.list) {
				a.orbit.offset = 0
			}
			orbitTouched = true
		}
		if p == cur {
			if oldCurWasLive {
				a.sheet = nil
				a.paused = false
				a.slide = nil
			}
			curTouched = true
		}
	}
	pruneSnap := func(snap *platformSnapshot) {
		if snap == nil {
			return
		}
		for _, p := range snap.pages {
			prune(p)
		}
		for _, stack := range snap.stacks {
			for _, p := range stack {
				prune(p)
			}
		}
		for _, p := range snap.mine {
			prune(p)
		}
	}

	for _, p := range a.pages {
		prune(p)
	}
	for _, stack := range a.stacks {
		for _, p := range stack {
			prune(p)
		}
	}
	for _, p := range []*page{a.feed, a.picks, a.orbitPicks, a.follow, a.friends, a.drama, a.ttFeed, a.ttFollow} {
		prune(p)
	}
	for _, p := range a.tabPages {
		prune(p)
	}
	for _, p := range a.mine {
		prune(p)
	}
	pruneSnap(a.dySnap)
	pruneSnap(a.ttSnap)

	if curTouched && len(a.pages) > 0 {
		a.fill()
		a.syncLiveRoom(a.cur())
	} else if orbitTouched && cur != nil && a.isHome(cur) {
		a.ensureOrbitLoaded()
	}
}

func (a *app) post(fn func()) {
	if a.win == nil { // a test's view without a window: its own queue, if it keeps one
		if a.posted != nil {
			a.posted <- fn
		}
		return
	}
	a.win.Update(func() {
		fn()
		if a.pip != nil {
			a.pip.Invalidate()
		}
	})
}

// more fetches the next page of p's list.
func (a *app) more(p *page) {
	if p.from != nil {
		p = p.from
	}
	if p.fetching || p.done || (a.skipsLive(p) && p.emptyBatches >= maxEmptySkipBatches) {
		return
	}
	p.fetching = true
	next, gen := p.next, p.gen
	go func() {
		vs, err := next()
		a.post(func() {
			if gen != p.gen {
				return
			}
			p.fetching = false
			if err != nil {
				log.Printf("%s: %s: %v", a.mode, p.title, err)
				p.msg = err.Error()
				switch {
				case errors.Is(err, tiktok.ErrVerify) && p.authorID != "":
					p.msg = ttPostsHeldBack
				case errors.Is(err, tiktok.ErrNoSuchAPI): // asking again gets the same: stop, not retry each frame
					p.msg, p.done = "TikTok 网页版已经没有这个列表的接口了，暂时看不了", true
				case errors.Is(err, tiktok.ErrLiveList): // asking again only repeats it: stop, keeping the reason up
					p.done = true
				case !errors.Is(err, dy.ErrVerify) || p.verifyPath == "":
				case p.verified: // passed, and held back still: asking again would only flash the verification
					p.msg, p.verified = "验证过了，抖音仍没给结果，稍后再搜一次", false
				default:
					p.msg += "，完成后会自动载入"
					a.verify(p.verifyPath, func() { p.verified = true; a.more(p) })
				}
				return
			}
			p.msg, p.done, p.verified = "", len(vs) == 0, false
			existing := make(map[string]bool, len(p.list))
			for _, s := range p.list {
				if s.v.ID != "" {
					existing[s.v.ID] = true
				}
			}
			added := 0
			for _, v := range vs {
				if a.skipsLive(p) && v.Live != nil {
					continue
				}
				if v.ID != "" && existing[v.ID] {
					continue
				}
				if v.ID != "" {
					existing[v.ID] = true
					if p == a.picks {
						a.picksIDs.Store(v.ID, struct{}{})
					}
				}
				p.list = append(p.list, &slot{v: v})
				added++
			}
			if added > 0 {
				p.emptyBatches = 0
			}
			a.onOrbitSourceLoaded(p, added)
			var c *page
			if len(a.pages) > 0 {
				c = a.cur()
			}
			if added == 0 && !p.done && a.skipsLive(p) && p.emptyBatches < maxEmptySkipBatches {
				p.emptyBatches++
				if p.emptyBatches == maxEmptySkipBatches {
					p.msg = "接连几批都是直播，已先停下。再点一次左侧栏可刷新"
				}
				if p.emptyBatches < maxEmptySkipBatches && (c == p || (c != nil && c.from == p) || (c != nil && a.isHome(c) && p == a.orbitSourcePage(a.orbit.source))) {
					a.more(p)
				}
			}
			if c == p || (c != nil && c.from == p) { // a page opened over p while it loaded prepares nothing of p
				a.fill()
			}
		})
	}()
}

// fill only opens the visible video. The next item can preload its track data
// without creating another decoder.
func (a *app) fill() {
	if !a.isShortVideo() {
		return
	}
	p := a.cur()
	if f := p.from; f != nil {
		if f.gen == p.fromGen {
			if len(p.list) < len(f.list) {
				p.list = append(p.list, f.list[len(p.list):]...)
			}
		} else {
			p.from, p.done = nil, true
		}
	}
	defer a.preloadNextVideo(p)
	if !p.plays() { // covers, the grid asking for more as it scrolls; only 精选's first plays
		if a.isHome(p) {
			a.ensureOrbitLoaded()
			a.sync()
			return
		}
		for i, s := range p.list {
			if i == 0 && p == a.picks && !s.v.IsAlbum() { // a 图文 post's card shows its cover
				a.prepare(s)
			} else if s != a.held {
				a.release(s)
			}
		}
		if len(p.list) == 0 {
			a.more(p)
		}
		a.sync()
		return
	}
	for i, s := range p.list {
		if i != p.idx && s != a.held {
			a.release(s)
		}
	}
	if p.idx < len(p.list) {
		s := p.list[p.idx]
		if a.held == s {
			a.held = nil
		}
		a.prepare(s)
	}
	if len(p.list)-p.idx <= ahead+2 {
		a.more(p)
	}
	a.sync()
}

// hold keeps one paused on-demand player for an immediate return. A live room
// reopens at the current live edge, so there is no playback position to retain.
func (a *app) hold(s *slot) {
	if !s.opened() || s.v.Live != nil {
		return
	}
	if a.held != nil && a.held != s {
		a.release(a.held)
	}
	a.held = s
	s.pause()
	s.clock.stop(a.clockNow())
}

// open preserves the current video while browsing a child page.
func (a *app) open(p *page) {
	old := a.cur()
	old.paused = a.paused
	if old.plays() && old.idx < len(old.list) {
		a.hold(old.list[old.idx])
	}
	for _, s := range old.list {
		if s != a.held {
			a.release(s)
		}
	}
	a.pages = append(a.pages, p)
	a.sheet = nil
	a.paused = false
	a.fill()
}

// picksPage is 精选's tab id, which refresh takes from the top again.
func picksPage(c *dy.Client, title string, id int) *page {
	return &page{title: title, next: c.Picks(id), grid: true, restart: func() dy.Pager[dy.Video] { return c.Picks(id) }}
}

// root shows r with the pages that were over it when another root was
// shown; pressed with pages over it, r alone; r shown already, it is
// refreshed, as Douyin's sidebar does pressed again; the dock does the same.
func (a *app) root(r *page) {
	if r == a.follow || r == a.ttFollow { // who is followed may have changed elsewhere
		a.refreshMe()
		a.refreshFollows()
	}
	if len(a.pages) == 1 && a.cur() == r {
		if r.grid && r.playing {
			a.back() // to the covers first
		} else {
			a.refresh(r)
		}
		return
	}
	a.cur().paused = a.paused
	if a.held != nil {
		a.release(a.held)
	}
	for _, p := range a.pages {
		for _, s := range p.list {
			a.release(s)
		}
	}
	pages := []*page{r}
	if a.pages[0] != r {
		if a.stacks == nil {
			a.stacks = map[*page][]*page{}
		}
		a.stacks[a.pages[0]] = a.pages
		if s := a.stacks[r]; s != nil {
			pages = s
		}
	}
	delete(a.stacks, r)
	a.pages, a.sheet, a.paused = pages, nil, pages[len(pages)-1].paused
	a.emojiCache = nil
	a.dmShapes = danmakuShapeCache{}
	a.clearDanmakuCanvases()
	a.fill()
}

// refresh empties p and loads it anew, from the top where it has a restart:
// what comes is new, as Douyin's lists are recommendations (2026-11-19,
// 精选 and 关注 shared nothing with the page before).
func (a *app) refresh(p *page) {
	a.empty(p)
	a.sheet, a.paused = nil, false
	a.fill()
}

// empty drops p's list, which loads anew once p shows.
func (a *app) empty(p *page) {
	p.gen++
	p.fetching = false
	p.emptyBatches = 0
	for _, s := range p.list {
		a.release(s)
	}
	if p.restart != nil {
		p.next = p.restart()
	}
	p.list, p.idx, p.playing, p.done, p.msg, p.paused = nil, 0, false, false, "", false
	p.gridList = ui.ListState{}
}

// play plays p's video i, from its covers.
func (a *app) play(p *page, i int) {
	p.idx, p.playing, a.paused, a.sheet = i, true, false, nil
	a.fill()
}

// loadAccount fetches the account logged in and all it follows, for the dock and 关注.
// shortcut: loads every account followed at once; page it on scroll if lists of thousands matter.
func (a *app) loadAccount() {
	go func() {
		me, err := a.c.Self()
		var us []dy.User
		later, _ := a.c.WatchLater()() // the first page, enough to mark most
		unread, _ := a.c.Unread()
		if err == nil {
			us, err = allUsers(a.c.Following(me.ID))
		}
		a.post(func() {
			a.setFollows(false, us, err)
			if a.isTikTok() {
				if a.dySnap == nil {
					a.dySnap = &platformSnapshot{}
				}
				a.dySnap.me = me
				if me.ID != "" && a.dySnap.mine == nil {
					list := func(title string, from func() dy.Pager[dy.Video]) *page {
						return &page{title: title, next: from(), grid: true, restart: from, covers: portraitCovers}
					}
					posts := list("作品", func() dy.Pager[dy.Video] { return a.c.MyPosts(me.ID) })
					posts.authorID = me.ID
					a.dySnap.mine = map[string]*page{
						"作品":   posts,
						"喜欢":   list("喜欢", func() dy.Pager[dy.Video] { return a.c.Liked(me.ID) }),
						"收藏":   list("收藏", a.c.Collected),
						"观看历史": list("观看历史", a.c.History),
						"稍后再看": list("稍后再看", a.c.WatchLater),
					}
					a.dySnap.mineTab = "作品"
				}
				return
			}
			a.me, a.unread = me, unread
			if me.ID != "" {
				a.resumeWatched(me.ID)
			}
			if a.later == nil {
				a.later, a.laterBusy = map[string]bool{}, map[string]bool{}
			}
			for _, v := range later {
				a.later[v.ID] = true
			}
			if me.ID != "" && a.mine == nil {
				list := func(title string, from func() dy.Pager[dy.Video]) *page {
					return &page{title: title, next: from(), grid: true, restart: from, covers: portraitCovers}
				}
				posts := list("作品", func() dy.Pager[dy.Video] { return a.c.MyPosts(me.ID) })
				posts.authorID = me.ID
				a.mine = map[string]*page{
					"作品":   posts,
					"喜欢":   list("喜欢", func() dy.Pager[dy.Video] { return a.c.Liked(me.ID) }),
					"收藏":   list("收藏", a.c.Collected),
					"观看历史": list("观看历史", a.c.History),
					"稍后再看": list("稍后再看", a.c.WatchLater),
				}
				a.mineTab = "作品"
			}
		})
	}()
}

// back closes the page on top and goes on with the one under it.
// A grid page playing goes back to its covers first.
func (a *app) back() {
	if p := a.cur(); p.grid && p.playing {
		p.paused = a.paused
		if p.idx < len(p.list) {
			a.hold(p.list[p.idx])
		}
		p.playing, a.sheet = false, nil
		a.fill()
		return
	}
	if len(a.pages) == 1 {
		return
	}
	for _, s := range a.cur().list {
		a.release(s)
	}
	a.pages[len(a.pages)-1] = nil
	a.pages = a.pages[:len(a.pages)-1]
	a.sheet = nil
	a.paused = a.cur().paused
	a.fill()
}

func (a *app) prepare(s *slot) {
	s.gone = false // back in range while still loading: keep what arrives
	if s.loading || s.opened() || s.err != nil {
		return
	}
	s.loading = true
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.loadGen++
	if s.v.IsAlbum() {
		a.prepareAlbum(ctx, s)
		return
	}
	gen, v, quality, resume, from, cached := s.loadGen, s.v, a.quality, s.resume, s.liveFrom, s.cached
	var fetchLive func(context.Context, string) (dy.Video, error)
	if v.Live != nil {
		quality = a.liveQuality
		lv := *v.Live
		v.Live = &lv
		if v.Live.WebRID != "" && (s.liveFreshAt.IsZero() || time.Since(s.liveFreshAt) > 2*time.Minute) {
			fetchLive = a.fetchLiveRoom
			if fetchLive == nil && a.c != nil {
				fetchLive = a.c.LiveRoom
			}
		}
	}
	var preload *media.WarmVideo
	if v.Live == nil && a.preload.slot == s && a.preload.url == videoQuality(v, quality).URL {
		preload = a.preload.asset
		a.preload = nextVideo{}
	}
	go func() {
		var fresh *dy.Video
		var freshAt time.Time
		var liveRefreshErr error
		var refreshedVideo *dy.Video
		if cached && v.Live == nil && v.ID != "" && v.PlayURL == "" && a.c != nil {
			if fv, ferr := a.c.Video(v.ID); ferr == nil && fv.PlayURL != "" {
				v = fv
				refreshedVideo = &fv
			}
		}
		if fetchLive != nil {
			rctx, rcancel := context.WithTimeout(ctx, 6*time.Second)
			fv, ferr := fetchLive(rctx, v.Live.WebRID)
			rcancel()
			if errors.Is(ferr, dy.ErrLiveEnded) {
				a.post(func() {
					if gen != s.loadGen || s.gone {
						cancel()
						return
					}
					s.loading, s.cancel = false, nil
					cancel()
					if s.v.Live != nil {
						s.v.Live.Ended = true
					}
					s.err = dy.ErrLiveEnded
					a.fill()
				})
				return
			}
			if ferr != nil && len(liveCandidates(v, quality, media.PreferH264)) == 0 {
				liveRefreshErr = ferr
			}
			if ferr == nil && fv.Live != nil {
				fresh = &fv
				freshAt = time.Now()
				lv := *fv.Live
				v.Live = &lv
				v.Qualities = fv.Qualities
			}
		}
		var pl players
		err := liveRefreshErr
		if err == nil {
			pl, err = a.build(ctx, v, quality, resume, from, preload)
		}
		if err != nil && cached && refreshedVideo == nil && v.Live == nil && v.ID != "" && a.c != nil && ctx.Err() == nil {
			if fv, ferr := a.c.Video(v.ID); ferr == nil && fv.PlayURL != "" {
				v = fv
				refreshedVideo = &fv
				pl, err = a.build(ctx, v, quality, resume, from, nil)
			}
		}
		a.post(func() {
			if gen != s.loadGen || s.gone {
				pl.close()
				cancel()
				return
			}
			if fresh != nil && s.v.Live != nil && fresh.Live != nil {
				// Update Live fields in place so a.liveChat.room == s.v.Live stays intact.
				if s.v.Desc == "" {
					s.v.Desc = fresh.Desc
				}
				if s.v.Poster == "" {
					s.v.Poster = fresh.Poster
				}
				if fresh.Live.RoomID != "" {
					s.v.Live.RoomID = fresh.Live.RoomID
				}
				if fresh.Live.OwnerID != "" {
					s.v.Live.OwnerID = fresh.Live.OwnerID
				}
				if fresh.Live.Viewers != "" {
					s.v.Live.Viewers = fresh.Live.Viewers
				}
				s.v.Live.HLS = fresh.Live.HLS
				s.v.Live.H264HLS = fresh.Live.H264HLS
				s.v.Live.DefaultQuality = fresh.Live.DefaultQuality
				s.v.Live.Ended = fresh.Live.Ended
				s.v.Live.Streams = fresh.Live.Streams
				s.v.Qualities = fresh.Qualities
				if err == nil {
					s.liveFreshAt = freshAt
				}
			}
			if refreshedVideo != nil {
				s.v = *refreshedVideo
			}
			s.cached = false
			s.loading, s.cancel = false, nil
			cancel()
			s.players, s.err = pl, err
			if err == nil {
				s.lastAt, s.resume = 0, 0
				s.seekTarget, s.seeking = resume, resume > 0 && s.live != nil
			}
			if s.live != nil && s.v.Live == nil {
				s.live.SetSpeed(a.rate())
			}
			a.fill()
		})
	}()
}

// save downloads the video at the chosen quality to Downloads, through the
// platform's own client: streaming does not retain a full file. A toast
// tells how far it is, then what it came to.
func (a *app) save(s *slot) {
	if s.v.IsAlbum() {
		a.savePhotos(s, true)
		return
	}
	dir, err := downloadsDir()
	if err != nil {
		s.saved = "下载失败：" + err.Error()
		return
	}
	s.saved = "保存中…"
	u := videoQuality(s.v, a.quality).URL
	dst := filepath.Join(dir, fileName("抖音", s.v))
	download := a.c.Download
	if a.isTikTok() && a.tt != nil {
		dst = filepath.Join(dir, fileName("TikTok", s.v))
		download = a.tt.Download
	}
	id := "save:" + dst
	a.saveToasts = append(a.saveToasts, ui.Toast{ID: id, Title: "下载中…", Timeout: -1})
	go func() {
		shown := ""
		err := download(u, dst, func(done, total int64) {
			if title := downloadProgress(done, total); title != shown {
				shown = title
				a.post(func() {
					if s.saved == "保存中…" {
						a.saveToasts = append(a.saveToasts, ui.Toast{ID: id, Title: title, Timeout: -1})
					}
				})
			}
		})
		a.post(func() {
			if err != nil {
				s.saved = "下载失败：" + err.Error()
			} else {
				s.saved = "已存到 下载/" + filepath.Base(dst)
			}
			a.saveToasts = append(a.saveToasts, ui.Toast{ID: id, Title: s.saved})
		})
	}()
}

// downloadProgress is what a download's toast says: the share done, by
// whole percents so that it changes a hundred times at most, and the size.
func downloadProgress(done, total int64) string {
	const mb = 1 << 20
	if total <= 0 {
		return fmt.Sprintf("下载中 %.0f MB", float64(done)/mb)
	}
	return fmt.Sprintf("下载中 %d%%（共 %.1f MB）", done*100/total, float64(total)/mb)
}

// fileName is a video's name in Downloads: its platform, author and id,
// without the characters a file name cannot have.
func fileName(platform string, v dy.Video) string {
	name := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < ' ' {
			return '_'
		}
		return r
	}, v.Author)
	return platform + "-" + name + "-" + v.ID + ".mp4"
}

var qualityRank = map[string]int{"4K": 5, "2K": 4, "1080P": 3, "720P": 2, "540P": 1}

// videoQuality is what v plays in for the definition chosen: the one named,
// else the best below it, as 1080P for 4K where the video has none, else
// Douyin's pick (智能), which has no name. The bar shows its name.
func videoQuality(v dy.Video, quality string) dy.Quality {
	pick := dy.Quality{URL: v.PlayURL}
	if quality == "" || quality == "智能" {
		return pick
	}
	for _, q := range v.Qualities {
		if q.Name == quality {
			return q
		}
	}
	if want := qualityRank[quality]; want > 0 {
		var best dy.Quality
		for _, q := range v.Qualities {
			if r := qualityRank[q.Name]; r > 0 && r <= want && r > qualityRank[best.Name] {
				best = q
			}
		}
		if best.URL != "" {
			return best
		}
	}
	return pick
}

func liveCandidates(v dy.Video, quality string, preferH264 bool) []string {
	if v.Live == nil {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	add := func(u string) bool {
		if u == "" || seen[u] {
			return false
		}
		seen[u] = true
		out = append(out, u)
		return true
	}
	addStream := func(st dy.LiveStream) bool {
		if len(out) == 0 {
			// The room's pick plays as FLV, nearest its edge (#41), each
			// with its HLS after it: a FLV that fails falls back to HLS
			// within the 4 streams build tries.
			f := add(st.FLV)
			a := add(st.URL)
			bf := add(st.BackupFLV)
			b := add(st.BackupURL)
			return f || a || bf || b
		}
		a := add(st.URL)
		b := add(st.BackupURL)
		return a || b
	}
	// addURL adds an HLS as the stream it is of, where it is one.
	addURL := func(u string) bool {
		for _, st := range v.Live.Streams {
			if u != "" && st.URL == u {
				return addStream(st)
			}
		}
		return add(u)
	}
	if quality != "" && quality != "智能" {
		for _, st := range v.Live.Streams {
			if st.Name == quality {
				addStream(st)
				break
			}
		}
	}
	hasH264 := false
	if preferH264 {
		if def := v.Live.DefaultQuality; def != "" {
			for _, st := range v.Live.Streams {
				if st.Name == def && st.H264 {
					if addStream(st) || st.URL != "" || st.BackupURL != "" {
						hasH264 = true
					}
					break
				}
			}
		}
		for _, st := range v.Live.Streams {
			if st.H264 {
				if addStream(st) || st.URL != "" || st.BackupURL != "" {
					hasH264 = true
				}
			}
		}
		if addURL(v.Live.H264HLS) || v.Live.H264HLS != "" {
			hasH264 = true
		}
	} else {
		if def := v.Live.DefaultQuality; def != "" {
			for _, st := range v.Live.Streams {
				if st.Name == def {
					addStream(st)
					break
				}
			}
		}
		for _, st := range v.Live.Streams {
			addStream(st)
		}
	}
	addURL(v.Live.HLS)
	if !preferH264 || !hasH264 {
		for _, st := range v.Live.Streams {
			addStream(st)
		}
	}
	return out
}

func (a *app) openLiveCandidate(ctx context.Context, url string, native bool) (players, error) {
	var pl players
	var err error
	opts := a.liveOptions()
	opts.LoudnessNorm = loudnessNormNow.Load()
	if native {
		pl.live, err = media.OpenNativeWithOptions(ctx, url, opts, false)
	} else {
		pl.live, err = media.OpenLiveWithOptions(ctx, url, opts)
	}
	if err != nil {
		return players{}, err
	}
	stream := pl.live
	stop := context.AfterFunc(ctx, func() { stream.Close() })
	newPlayer := newStreamPlayer
	if native {
		newPlayer = newNativePlayer
	}
	vp, err := newPlayer(stream, false)
	stop() // a close it did not stop has begun: ctx is done
	if err == nil {
		pl.vp = vp
		err = ctx.Err()
	} else if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		pl.close()
		return players{}, err
	}
	vp.room = true
	pl.vp.Pause()
	if !native {
		stream.Pause()
	}
	return pl, nil
}

// build opens v; a live room from the stream of its liveCandidates at from.
func (a *app) build(ctx context.Context, v dy.Video, quality string, resume time.Duration, from int, preload *media.WarmVideo) (pl players, err error) {
	if preload != nil {
		defer preload.Close()
	}
	if err = ctx.Err(); err != nil {
		return
	}
	native := a.win != nil && media.NativeAvailable
	if v.Live != nil {
		candidates := liveCandidates(v, quality, media.PreferH264)
		if len(candidates) == 0 {
			return players{}, errors.New("media: empty stream address")
		}
		if len(candidates) > 4 {
			candidates = candidates[:4]
		}
		open := a.openLive
		if open == nil {
			open = a.openLiveCandidate
		}
		lastErr := errors.New("media: no stream of the room showed a picture")
		for i := from; i < len(candidates); i++ {
			if err = ctx.Err(); err != nil {
				return players{}, err
			}
			attemptCtx := ctx
			var attemptCancel context.CancelFunc
			if i < len(candidates)-1 {
				attemptCtx, attemptCancel = context.WithTimeout(ctx, 8*time.Second)
			}
			pl, err = open(attemptCtx, candidates[i], native)
			if attemptCancel != nil {
				attemptCancel()
			}
			if err == nil {
				pl.stream, pl.more = i, i < len(candidates)-1
				return pl, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return players{}, ctx.Err()
			}
		}
		return players{}, lastErr
	}
	url, opts := videoQuality(v, quality).URL, a.vodOptions(v)
	// A native player shows AVPlayerLayer, TikTok's too: a stream opened
	// with pixels for it would keep a BGRA pool it never reads.
	var stream *media.Live
	if preload != nil {
		stream, _ = preload.OpenContext(ctx, native)
	}
	if stream == nil {
		if stream, err = openVOD(ctx, url, opts, native); err != nil {
			return players{}, err
		}
	}
	return vodPlayers(ctx, stream, native, resume)
}

// openVOD opens an on-demand video's stream: for AVPlayerLayer where native,
// else for its pictures.
func openVOD(ctx context.Context, url string, opts media.StreamOptions, native bool) (*media.Live, error) {
	if native {
		return media.OpenNativeWithOptions(ctx, url, opts, true)
	}
	return media.OpenVideoWithOptions(ctx, url, opts)
}

// vodPlayers is what plays stream, an on-demand video, looping: paused at
// resume, or nothing once ctx is done, the stream closed.
func vodPlayers(ctx context.Context, stream *media.Live, native bool, resume time.Duration) (players, error) {
	pl := players{live: stream}
	stop := context.AfterFunc(ctx, func() { stream.Close() })
	if resume > 0 {
		stream.Seek(resume)
	}
	newPlayer := newStreamPlayer
	if native {
		newPlayer = newNativePlayer
	}
	vp, err := newPlayer(stream, true)
	stop() // a close it did not stop has begun: ctx is done
	if err == nil {
		pl.vp = vp
		err = ctx.Err()
	}
	if err != nil {
		pl.close()
		return players{}, err
	}
	pl.vp.Pause()
	stream.Pause()
	return pl, nil
}

// A room that never produced a picture tries the next candidate. Once it
// has played, reopen at the live edge with the room's current stream URLs.
func (a *app) switchStream(s *slot) bool {
	if s.v.Live == nil || s.vp == nil || a.paused {
		return false
	}
	vp := s.vp
	ready, cause := videoPictureReady(vp), vp.Err()
	if cause == nil && (ready || !s.more || pictureWait(vp) <= 8*time.Second) {
		return false
	}
	a.post(func() {
		if s.vp == vp && !a.paused {
			if ready {
				if vp.Err() == nil {
					return
				}
				log.Printf("douyin: reconnect live room %s: %v", s.v.Live.WebRID, cause)
				s.liveFreshAt, s.liveFrom = time.Time{}, 0
			} else {
				s.liveFrom = s.stream + 1
			}
			a.release(s)
			a.prepare(s)
		}
	})
	return true
}

// release remembers progress and cancels work that can no longer be shown.
func (a *app) release(s *slot) {
	if a.held == s {
		a.held = nil
	}
	s.gone = s.loading
	if s.cancel != nil {
		s.cancel()
		s.cancel, s.loading = nil, false
		s.loadGen++
	}
	if s.vp != nil && s.v.Live == nil {
		s.resume = s.at()
		if s.seeking && s.live != nil && s.live.Seeking() {
			s.resume = s.seekTarget
		}
	}
	s.players.close()
	s.players = players{}
	s.clock.stop(a.clockNow())
	if a.clip != nil && a.clip.s == s {
		a.closeClip()
	}
	if a.clipPreload.slot == s {
		a.clipPreload.close()
	}
	s.err = nil
	s.clearDanmaku()
	if s.comments != nil && a.sheet != s.comments {
		s.comments = nil
	}
	s.dmLoading, s.seeking = false, false
	s.dmTo = max(0, s.resume-a.dmVideoFlight()) / (32 * time.Second) * (32 * time.Second)
	s.dmGen++
}

// sync plays the current video and holds the others; 精选's covers play
// their first video, silent.
func (a *app) sync() {
	if !a.isShortVideo() {
		return
	}
	p := a.cur()
	now := a.clockNow()
	for i, s := range p.list {
		switch {
		case !s.opened():
		case !p.plays() && i == 0 && p == a.picks && !s.v.IsAlbum(): // a 图文 post's card is its cover
			s.play(false)
		case i == p.idx && !a.paused && p.plays():
			s.play(true)
			s.clock.run(now)
		default:
			s.pause()
			s.clock.stop(now)
		}
	}
	a.syncClip()
	a.syncPhotos(p)
}

// syncAwake keeps the computer from sleeping while the video shown plays,
// and the display on too unless it plays as sound alone (听抖音), as each
// frame finds it: a pause, an error or leaving the video lets them sleep.
func (a *app) syncAwake() {
	on, display := false, false
	switch {
	case a.isShortVideo():
		if p := a.cur(); p.plays() && p.idx < len(p.list) {
			s := p.list[p.idx]
			on, display = s.vp != nil && s.vp.Playing() || s.albumOpen() && s.clock.running(), !a.listen
		}
	case a.hgPlaying() && a.hg.player != nil:
		vp := a.hg.player.pl.vp
		on, display = vp != nil && vp.Playing(), true
	case a.biliPlaying() && a.bili.player != nil:
		vp := a.bili.player.pl.vp
		on, display = vp != nil && vp.Playing(), true
	case a.biliLivePlaying() && a.bili.live != nil:
		vp := a.bili.live.pl.vp
		on, display = vp != nil && vp.Playing(), true
	case a.ytPlaying() && a.yt.player != nil:
		vp := a.yt.player.pl.vp
		on, display = vp != nil && vp.Playing(), true
	case a.rrPlaying() && a.rr.player != nil:
		vp := a.rr.player.pl.vp
		on, display = vp != nil && vp.Playing(), true
	case (a.tvPlaying() || a.tvLivePlaying()) && a.tv.player != nil:
		vp := a.tv.player.pl.vp
		on, display = vp != nil && vp.Playing(), true
	}
	if on == (a.awake != nil) && (!on || display == a.awakeDisplay) {
		return
	}
	if a.awake != nil {
		a.awake()
		a.awake = nil
	}
	hold := a.keepAwake
	if hold == nil && a.win != nil {
		hold = mygo.Power.KeepAwake
	}
	if on && hold != nil {
		a.awake, a.awakeDisplay = hold("播放视频", display), display
	}
}

// play plays pl's picture, and its sound if sound, else none of it.
func (pl players) play(sound bool) {
	if pl.vp != nil {
		pl.vp.Play()
	}
	if pl.music != nil {
		pl.music.SetLoudnessNorm(loudnessNormNow.Load())
		pl.music.SetMuted(!sound)
		pl.music.SetVolume(volumeNow.Load())
		pl.music.Play()
	}
	if pl.live != nil {
		pl.live.SetLoudnessNorm(loudnessNormNow.Load())
		pl.live.SetMuted(!sound)
		pl.live.SetVolume(volumeNow.Load())
		pl.live.Play()
	}
	if pl.ap != nil {
		if sound {
			pl.ap.Play()
		} else {
			pl.ap.Pause()
		}
	}
}

func (pl players) pause() {
	if pl.vp != nil {
		pl.vp.Pause()
	}
	if pl.music != nil {
		pl.music.Pause()
	}
	if pl.live != nil {
		pl.live.Pause()
	}
	if pl.ap != nil {
		pl.ap.Pause()
	}
}

// step moves to the next (+1) or previous (-1) video. A wheel's momentum sends
// events for a second after the finger lifts, so one step per 400 ms.
func (a *app) step(d int) {
	now := time.Now()
	if now.Sub(a.lastNav) < 400*time.Millisecond {
		return
	}
	a.stepVideo(a.cur(), d, now)
}

func (a *app) stepVideo(p *page, d int, now time.Time) {
	i := p.idx + d
	if p.plays() && i >= 0 && i < len(p.list) {
		a.moveVideo(p, i, d, now)
	}
}

func (a *app) moveVideo(p *page, i, d int, now time.Time) {
	a.lastNav = now
	prev := a.sheet
	if prev == nil {
		prev = p.sheetAway
	}
	p.sheetAway = nil
	if p.idx < len(p.list) && i < len(p.list) {
		a.slides++
		a.slide = &slide{n: a.slides, from: p.list[p.idx].v.Poster, to: p.list[i], dir: d}
	}
	p.idx, p.emptyBatches, a.paused = i, 0, false
	if p.from != nil {
		p.from.emptyBatches = 0
	}
	if i >= len(p.list) {
		a.slide, a.sheet = nil, nil
	} else if prev != nil {
		a.followSheet(p.list[i], prev)
		if a.sheet == nil { // a live room, which has no panel
			p.sheetAway = prev
		}
	}
	a.fill()
}

// advanceAfterFrame lets a manual selection made after this frame take precedence.
func (a *app) advanceAfterFrame(p *page, s *slot) {
	a.post(func() {
		if !a.autoNext || a.paused || !a.isShortVideo() || a.cur() != p || !p.plays() || p.idx >= len(p.list) || p.list[p.idx] != s {
			return
		}
		a.lastNav = time.Time{}
		a.step(1)
	})
}

// watch follows where s plays, at, and reports whether it has looped back
// to its start with 连播 on: the next video is to play instead.
func (a *app) watch(s *slot, at time.Duration) bool {
	if s.seeking {
		// AVPlayer seeks asynchronously; the old position is not a loop.
		if s.live != nil {
			if s.live.Seeking() {
				return false
			}
		} else if at < s.seekTarget-500*time.Millisecond || at > s.seekTarget+500*time.Millisecond {
			return false
		}
		s.seeking, s.lastAt = false, at
		return false
	}
	if at >= time.Second {
		a.prefetchComments(s)
	}
	if !s.reported && at >= watchedAfter {
		s.reported = true
		a.markWatched(s.v)
	}
	looped := at+time.Second < s.lastAt
	if looped {
		s.clearDanmaku()
		s.dmTo, s.dmLoading = 0, false
		s.dmGen++
	}
	s.lastAt = at
	return looped && a.autoNext
}

func (a *app) toggle() {
	a.paused = !a.paused
	a.sync()
	a.preloadNextVideo(a.cur())
}

// search opens the videos found for q, and the accounts above them; from
// Douyin's 直播 tab or a search of it, the rooms on air found for q.
func (a *app) search(q string) {
	if q = strings.TrimSpace(q); q != "" {
		a.query = q
		if a.hub != nil {
			a.hub.RecordSearch(q, a.shortVideoSource())
		}
		if !a.isTikTok() && len(a.pages) > 0 && a.cur().isLiveOnly() {
			a.open(&page{title: "直播搜索：" + q, next: a.c.SearchLive(q), grid: true, liveOnly: true, covers: liveCovers, verifyPath: dy.SearchLiveVerifyPath(q)})
			return
		}
		if a.isTikTok() && a.tt != nil {
			p := &page{title: "搜索：" + q, next: a.tt.Search(q), grid: true}
			a.open(p)
			go func() {
				if us, err := a.tt.SearchUsers(q); err == nil {
					a.post(func() { p.users = us })
				}
			}()
			return
		}
		p := &page{title: "搜索：" + q, next: a.c.Search(q), grid: true, verifyPath: dy.SearchVerifyPath(q)}
		a.open(p)
		go func() {
			if us, err := a.c.SearchUsers(q); err == nil {
				a.post(func() { p.users = us })
			}
		}()
	}
}

// suggest asks Douyin what it suggests for the search box's text once the
// typing rests a moment.
func (a *app) suggest() {
	if a.isTikTok() || a.c == nil {
		return
	}
	a.sugSeq++
	seq, q := a.sugSeq, strings.TrimSpace(a.query)
	if q == "" || q == a.sugFor {
		return
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		a.post(func() {
			if seq != a.sugSeq {
				return // typed on
			}
			go func() {
				ws, err := a.c.Suggest(q)
				if err == nil {
					a.post(func() { a.sugs, a.sugFor = ws, q })
				}
			}()
		})
	}()
}

// openAuthor opens a user's videos, their profile above, unless p is that
// page already.
func (a *app) openAuthor(p *page, name, id string) {
	a.openAuthorHandle(p, name, id, "")
}

// openAuthorHandle is openAuthor with an optional handle (TikTok uniqueId)
// for falling back to /@handle when /api/user/detail/ returns empty.
func (a *app) openAuthorHandle(p *page, name, id, handle string) {
	if id == "" || p.authorID == id {
		return
	}
	if a.openAuthorFn != nil {
		a.openAuthorFn(p, name, id)
		return
	}
	if a.isTikTok() && a.tt != nil {
		q := &page{title: "@" + name, authorID: id, next: a.tt.Posts(id), grid: true, covers: portraitCovers}
		a.open(q)
		go func() {
			if u, err := a.tt.ProfileWithHandle(id, handle); err == nil {
				a.post(func() { q.user = &u })
			}
		}()
		return
	}
	if a.c != nil {
		q := &page{title: "@" + name, authorID: id, next: a.c.Posts(id), grid: true, covers: portraitCovers}
		a.open(q)
		go func() {
			if u, err := a.c.Profile(id); err == nil {
				a.post(func() { q.user = &u })
			}
		}()
	}
}

// selfCheck (DY_SHOT=dir) walks through what the last change touched, as
// clicks would, saves a shot of each step and quits: now the replies, which
// go through the page kept warm while the comments show. For each video
// DY_SHOT_VIDEOS names, comma separated, it opens the comments, expands the
// replies of the first comment that has some at once and of the second one
// past webIdle, logs how long each took, and saves a shot after each
// (1-1.png, 1-2.png…). A verification Douyin asks for waits for the user.
func (a *app) selfCheck(dir string) {
	time.Sleep(3 * time.Second) // the feed up
	for in, start := false, time.Now(); !in && time.Since(start) < 30*time.Second; time.Sleep(200 * time.Millisecond) {
		a.call(func() { in = a.signedIn }) // the page is warmed for a login only
	}
	for i, id := range strings.Split(os.Getenv("DY_SHOT_VIDEOS"), ",") {
		v, err := a.c.Video(id)
		if err != nil {
			log.Println("video:", err)
			os.Exit(1)
		}
		var sh *sheet
		a.call(func() {
			mygo.App.Focus() // a window under others is not drawn, nor its shot
			s := &slot{v: v}
			a.open(&page{title: "评论", done: true, list: []*slot{s}})
			a.comments(s)
			sh = a.sheet
		})
		var withReplies []dy.Comment
		for start := time.Now(); len(withReplies) < 2 && time.Since(start) < 15*time.Second; time.Sleep(100 * time.Millisecond) {
			a.call(func() {
				withReplies = withReplies[:0]
				for _, cm := range sh.items {
					if cm.Replies > 0 {
						withReplies = append(withReplies, cm)
					}
				}
			})
		}
		for j, wait := range []time.Duration{0, webIdle + 2*time.Second} {
			if j >= len(withReplies) {
				log.Printf("self check: %s: %d comments with replies, wanted %d", id, len(withReplies), j+1)
				os.Exit(1)
			}
			time.Sleep(wait)
			cm := withReplies[j]
			var th *thread
			var n int
			var msg string
			var asked, asking bool
			start := time.Now()
			a.call(func() { a.toggleReplies(cm); th = sh.threads[cm.ID] })
			for time.Since(start) < 2*time.Minute {
				a.call(func() { n, msg, asking = len(th.items), th.msg, a.loginOpen && a.login.verify })
				asked = asked || asking
				if n > 0 || msg != "" && !asking {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			log.Printf("self check: %s replies %d (waited %v): %d in %v, verification asked %v, msg %q",
				id, j+1, wait, n, time.Since(start).Round(10*time.Millisecond), asked, msg)
			b, err := a.capture(a.win)
			if err == nil {
				err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d-%d.png", i+1, j+1)), b, 0o644)
			}
			log.Println("shot", i+1, j+1, err)
		}
	}
	os.Exit(0)
}

// ytCheck (DY_YT_CHECK=id,id…) opens each YouTube video in turn as a click
// would, logs when its picture first shows, then seeks to 60% (DY_YT_SEEK=s
// to that second) as the progress bar does and logs when the picture plays
// on from there, or with DY_YT_PLAY=s plays on to that second unseeked, and
// quits. DY_YT_SAVE=1 downloads each instead, as the 下载 button does
// (#58). DY_YT_SHOT=file.png saves the home first, once its avatars are in. Run it with HOME pointed at a copy holding youtube-session.json and
// settings in the YouTube mode, so the user's own logins are not touched.
func (a *app) ytCheck(ids []string) {
	time.Sleep(2 * time.Second) // the window up
	wait := func(what string, start time.Time, limit time.Duration, done func(yp *ytPlayer) bool) bool {
		for time.Since(start) < limit {
			var ok bool
			var msg string
			a.call(func() {
				if yp := a.yt.player; yp != nil {
					ok, msg = done(yp), yp.errMsg
				}
			})
			if ok {
				log.Printf("yt check: %s after %v", what, time.Since(start).Round(10*time.Millisecond))
				return true
			}
			if msg != "" {
				log.Printf("yt check: %s failed after %v: %s", what, time.Since(start).Round(10*time.Millisecond), msg)
				return false
			}
			time.Sleep(20 * time.Millisecond)
		}
		log.Printf("yt check: %s not within %v", what, limit)
		return false
	}
	if shot := os.Getenv("DY_YT_SHOT"); shot != "" { // the home, once its avatars are in
		a.call(func() { mygo.App.Focus(); a.switchMode(modeYouTube) })
		for start := time.Now(); time.Since(start) < 20*time.Second; time.Sleep(200 * time.Millisecond) {
			var n, with int
			a.call(func() {
				for _, v := range a.yt.home.items {
					n++
					if v.AuthorAvatar != "" {
						with++
					}
				}
			})
			if n > 0 && with == n {
				break
			}
		}
		time.Sleep(2 * time.Second) // the avatar pictures down
		b, err := a.capture(a.win)
		if err == nil {
			err = os.WriteFile(shot, b, 0o644)
		}
		log.Println("yt check: home shot", err)
	}
	for _, id := range ids {
		start := time.Now()
		a.call(func() {
			mygo.App.Focus()
			a.switchMode(modeYouTube)
			a.ytOpenVideo(yt.Video{ID: id})
		})
		if !wait(id+" first picture", start, time.Minute, func(yp *ytPlayer) bool { return videoPictureReady(yp.pl.vp) }) {
			os.Exit(1)
		}
		if os.Getenv("DY_YT_SAVE") != "" { // downloads it as the 下载 button does, and logs how long that took
			start := time.Now()
			a.call(func() { a.ytDownload(a.yt.player) })
			for saving := true; saving && time.Since(start) < time.Hour; time.Sleep(200 * time.Millisecond) {
				a.call(func() { saving = a.ytSaving[id] })
			}
			continue
		}
		if sec, err := strconv.Atoi(os.Getenv("DY_YT_PLAY")); err == nil {
			until := time.Duration(sec) * time.Second
			if !wait(fmt.Sprintf("%s plays to %v", id, until), time.Now(), until+30*time.Second, func(yp *ytPlayer) bool {
				return yp.pl.live != nil && yp.pl.live.Position() > until
			}) {
				os.Exit(1)
			}
			continue
		}
		time.Sleep(3 * time.Second)
		var target time.Duration
		start = time.Now()
		a.call(func() {
			yp := a.yt.player
			target = yp.duration() * 6 / 10
			if sec, err := strconv.Atoi(os.Getenv("DY_YT_SEEK")); err == nil {
				target = time.Duration(sec) * time.Second
			}
			yp.jump(target)
		})
		shot := os.Getenv("DY_YT_SEEK_SHOT") // the window as the seek waits, once its spinner shows
		if !wait(fmt.Sprintf("%s plays on from %v", id, target.Round(time.Second)), start, time.Minute, func(yp *ytPlayer) bool {
			if yp.seekWait.waits && time.Since(start) > seekSpinnerAfter+150*time.Millisecond && shot != "" {
				b, err := a.capture(a.win)
				if err == nil {
					err = os.WriteFile(shot, b, 0o644)
				}
				log.Printf("yt check: seek shot at %v: %v", time.Since(start).Round(10*time.Millisecond), err)
				shot = ""
			}
			return !yp.seeking && !yp.seekWait.waits && yp.pl.live != nil && yp.pl.live.Position() > target+time.Second
		}) {
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func (a *app) startDouyinServices() {
	if a.douyinStarted || a.win == nil || a.c == nil {
		return
	}
	a.douyinStarted = true
	if len(a.pages) > 0 && a.isHome(a.cur()) {
		a.prefetchOrbitCovers()
		a.ensureOrbitLoaded()
	}
	a.startLogin()
	go func() {
		if hot, err := a.c.HotSearch(); err == nil {
			a.post(func() { a.hot = hot })
		}
	}()
}

// Run opens the window and blocks until it closes.
func Run() error {
	// One runs: two would share the login, and Douyin's scripts in each page
	// renew the device's signing keys, which Douyin then holds the other's
	// writes against, answering 用户未登录 and ending the session (2026-11-17,
	// a login lost after test builds ran beside the installed app).
	if !mobilePlatform && !mygo.App.RequestSingleInstanceLock() {
		log.Println("douyin: already running")
		return nil
	}
	mygo.App.OnSecondInstance(func([]string, string) { mygo.App.Focus() })
	startLog(logDir()) // after the lock: a second instance would rotate the first's log
	c, err := dy.New()
	if err != nil {
		return err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	a := &app{c: c, dir: filepath.Join(cache, "Douyin", "videos"), cacheDir: filepath.Join(cache, "Douyin"),
		feed: &page{title: "推荐", next: c.Feed}, tabPages: map[int]*page{}}
	a.picks = picksPage(c, "精选", 0)
	a.tabPages[0] = a.picks
	a.home = &page{title: "引力场", grid: true}
	a.orbitPicks = a.orbitPicksPage(c)
	a.orbit = orbitState{source: orbitPicks}
	a.loadOrbitCache()
	a.follow = &page{title: "关注", next: c.FollowFeed(), grid: true, restart: c.FollowFeed}
	a.friends = &page{title: "朋友", next: c.FriendFeed(), grid: true, restart: c.FriendFeed}
	a.live = &page{title: "直播", next: c.LiveRooms(), grid: true, liveOnly: true, restart: c.LiveRooms, covers: liveCovers}
	a.drama = picksPage(c, "短剧", 300214) // 精选's 小剧场: Douyin's own 短剧 page comes rendered, with no list to read
	a.pages = []*page{a.home}
	a.img = newImages(a.fetchImage, a.post)
	a.img.failed = a.imageFailed
	a.img.cacheDir = a.coverCacheDir()
	a.img.releasePixels = true
	a.photos = newImages(a.fetchImage, a.post)
	a.photos.keep, a.photos.budget, a.photos.releasePixels = photoKeep, photoBudget, true
	a.openMusic = openMusic
	a.openLivePhoto = a.openLiveClip
	a.setLiked, a.setSaved, a.likeComment = c.SetLiked, douyinSave(c), c.SetCommentLiked
	a.setFollowed = c.SetFollowed
	a.publishComment, a.uploadCommentImage = c.PublishComment, c.UploadCommentImage
	a.replies = c.Replies
	a.friendsToShare = c.ShareFriends
	a.sendShare = func(v dy.Video, u dy.Sharee) error { return c.ShareTo(v, u, false) }
	a.markNotInterested, a.setRecommended = c.MarkNotInterested, c.SetRecommended
	a.setLater = c.SetWatchLater
	a.sendWatched = c.Watched
	a.sendDanmaku = func(id string, at time.Duration, text string) error {
		if a.me.UID == "" {
			return errors.New("账号还没载入")
		}
		return c.SendDanmaku(id, a.me.UID, at, text)
	}
	a.web.a = a
	a.ttWeb.a = a
	a.ytWeb.a = a
	c.SetWeb(&a.web)
	a.loadSettings(settingsFile())
	a.openHubLog()
	a.setCompanion(a.comp.on)
	os.RemoveAll(a.dir) // leftovers of a crashed run
	if os.Getenv("DY_LIVE_WRITE") != "" {
		mygo.App.SetActivationPolicy(mygo.ActivationPolicyProhibited)
	}
	a.installZoomMenu()
	// A click on a notification of a reserved series coming out opens it; one
	// that launched the app comes before the window, which opens it then.
	var launchNotice string
	mygo.App.OnNotificationClick(func(id string) {
		if a.win == nil {
			launchNotice = id
			return
		}
		if a.hgOpenReleaseNotice(id) {
			mygo.App.Focus()
			a.win.Invalidate()
		}
	})
	mygo.App.WhenReady(func() {
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:     a.windowTitle(),
			Hidden:    os.Getenv("DY_LIVE_WRITE") != "",
			Width:     1280,
			Height:    820,
			MinWidth:  minWinW,
			MinHeight: minWinH,
			StateKey:  "main",
			// As MySpotify's: no title bar, the window buttons inset at the top left.
			TitleBarStyle:        mygo.TitleBarHidden,
			TitleBarHeight:       topBarHeight,
			TrafficLightPosition: &mygo.Point{X: 18, Y: 18},
			BackgroundColor:      onOff(a.orbit.theme == "dark" || a.orbit.theme == "" && mygo.Theme.IsDark(), darkPal.bgHex, lightPal.bgHex),
			Content:              ui.View(a.view),
		})
		if err := bindMobileMedia(a.win); err != nil {
			log.Printf("移动媒体初始化失败：%v", err)
			a.toast = err.Error()
		}
		// loadSettings ran before the window, when applyThemeSource could not
		// reach the native parts: without this, Windows' caption buttons are
		// drawn for the system's appearance, black on a dark page (#57, #59).
		a.applyThemeSource()
		stopReleases := a.hgWatchReleases()
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { a.quitting = true })
		a.applyBossKey()
		a.win.OnClose(func(e *mygo.CloseEvent) {
			if !mobilePlatform && a.keepInTray() {
				e.PreventDefault()
				a.hideToTray()
			}
		})
		// Leaving the window, the user may look for what was watched on the phone.
		a.win.OnBlur(a.sendWatchedNow)
		a.win.OnClosed(func() {
			stopReleases()
			a.closeDramaModes()
			a.jmClose()
			a.jmShutdownDownload()
			a.biliClose()
			a.ytClose()
			a.rrClose()
			a.tvClose()
			a.stopCompanion()
			a.keepWatched()
			if a.hub != nil {
				_ = a.hub.Flush()
			}
			a.preload.close()
			a.clipPreload.close()
			a.closeLiveRoom()
			if a.watchTimer != nil {
				a.watchTimer.Stop()
				a.watchTimer = nil
			}
			a.web.closed = true
			a.web.destroy()
			a.ttWeb.closed = true
			a.ttWeb.destroy()
			a.ytWeb.closed = true
			a.ytWeb.destroy()
			for _, p := range a.pages {
				for _, s := range p.list {
					a.release(s)
				}
			}
			a.closeAISubSession()
			a.setPip(false)
			if err := a.flushSettings(); err != nil {
				log.Printf("settings: %v", err)
			}
		})
		a.win.OnLeaveFullScreen(func() {
			a.syncAlwaysOnTop()
		})
		switch a.mode {
		case modeJMComic:
			a.ensureJM()
			a.jmEnsureLoaded()
		case modeHongguo, modeHuangguo:
			a.ensureHG()
			a.hgEnsureActiveLoaded()
		case modeBili:
			a.ensureBili()
			a.biliEnsureActiveLoaded()
		case modeYouTube:
			a.ensureYT()
			a.ytEnsureActiveLoaded()
			a.ytPrewarm()
		case modeRenren:
			a.ensureRR()
			a.rrEnsureActiveLoaded()
		case modeTVBox, modeJPTTVideo:
			a.ensureTV()
			a.tvEnsureActiveLoaded()
		case modeTikTok: // from Douyin's state, which it puts aside
			a.mode = modeDouyin
			a.switchMode(modeTikTok)
		default:
			a.startDouyinServices()
		}
		if launchNotice != "" {
			a.hgOpenReleaseNotice(launchNotice)
		}
		a.resumeLaunch(os.Args[1:])
		if !mobilePlatform {
			a.watchUpdates()
		}
		if f := stallFile(); f != "" {
			go watchMainThread(context.Background(), func(fn func()) { go mygo.RunOnMain(fn) }, f, mainStallAfter)
		}
		mygo.Theme.OnUpdated(func() { a.post(func() {}) })
		if dir := os.Getenv("DY_SHOT"); dir != "" {
			go a.selfCheck(dir)
		}
		if id := os.Getenv("DY_LIVE_WRITE"); id != "" {
			go a.liveWriteCheck(id)
		}
		if id := os.Getenv("DY_WATCHED_CHECK"); id != "" {
			go a.watchedCheck(id)
		}
		if ids := os.Getenv("DY_YT_CHECK"); ids != "" {
			go a.ytCheck(strings.Split(ids, ","))
		}
	})
	log.Println("douyin: running")
	return mygo.App.Run()
}

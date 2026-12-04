package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"douyin/internal/hg"
	"douyin/internal/hub"
	"douyin/internal/media"
)

func init() { constructors[ModeHongguo] = newHongguoMode }

// newHGService builds MyHongguo's catalog client; tests swap in a fake.
var newHGService = func(c hg.Config) (hg.Service, error) { return hg.New(c) }

// newHGAccount is the signed-in side over svc, nil when svc cannot hold an
// account (no profile directory, or not the real client).
var newHGAccount = func(svc hg.Service, profileDir string) hgAccount {
	if c, ok := svc.(*hg.Client); ok && profileDir != "" {
		return hg.NewAccountService(c)
	}
	return nil
}

// hgAccount is what MyHongguo uses of *hg.AccountService.
type hgAccount interface {
	LoggedIn() bool
	CurrentAccount() hg.Account
	Logout() error
	QRGenerate(ctx context.Context) (hg.QRCode, error)
	QRPoll(ctx context.Context, attemptID string) (hg.QRPollResult, error)
	QRComplete(ctx context.Context, attemptID string) (hg.Account, error)
	UploadCloudProgress(ctx context.Context, p hg.CloudProgress) error
	SetCloudFavorite(ctx context.Context, seriesID string, add bool) ([]hg.CloudFavorite, error)
}

// hongguoMode is MyHongguo: 红果短剧 through internal/hg, with the desktop's
// local watch history (hongguo-history.json) and the official QR account.
type hongguoMode struct {
	base
	e      *env
	svc    hg.Service
	hist   *hg.HistoryStore
	acct   hgAccount
	source Mode // 共享短剧流程的数据来源；空值保持红果兼容。

	series   *adaptCache[hg.Series]
	episodes *adaptCache[[]hg.Episode]

	mu         sync.Mutex
	lastUpload map[string]time.Time
}

func newHongguoMode(e *env) (adapter, error) {
	svc, err := newHGService(hg.Config{ProfileDir: e.profileDir})
	if err != nil {
		return nil, err
	}
	histPath := ""
	if e.profileDir != "" {
		histPath = filepath.Join(e.profileDir, "hongguo-history.json")
	}
	hist, err := hg.NewHistoryStore(histPath)
	if err != nil {
		hist, _ = hg.NewHistoryStore("")
	}
	return &hongguoMode{
		e: e, svc: svc, hist: hist, acct: newHGAccount(svc, e.profileDir),
		series:     newAdaptCache[hg.Series](64),
		episodes:   newAdaptCache[[]hg.Episode](16),
		lastUpload: map[string]time.Time{},
	}, nil
}

func (h *hongguoMode) signedIn() bool { return h.acct != nil && h.acct.LoggedIn() }

// sourceMode 返回当前短剧来源，避免复用流程时串写红果的封面和历史。
func (h *hongguoMode) sourceMode() Mode {
	if h.source != "" {
		return h.source
	}
	return ModeHongguo
}

func (h *hongguoMode) Info(context.Context) ModeInfo {
	return ModeInfo{Ready: true, SignedIn: h.signedIn()}
}

const (
	hgChRecommend = "recommend"
	hgChLive      = "live_action"
	hgChComic     = "comic"
	hgChRank      = "rank"
	hgChTrack     = "track"
)

// hgDiscoverChannel is the Discover channel each tab reads, as the
// desktop's hgDiscoverChannels.
var hgDiscoverChannel = map[string]string{hgChRecommend: "推荐", hgChLive: "真人剧", hgChComic: "漫剧"}

func (h *hongguoMode) Channels(context.Context) ([]ChannelTab, error) {
	return []ChannelTab{
		{ID: hgChRecommend, Title: "推荐", Kind: "grid"},
		{ID: hgChLive, Title: "真人剧", Kind: "grid"},
		{ID: hgChComic, Title: "漫剧", Kind: "grid"},
		{ID: hgChRank, Title: "榜单", Kind: "grid"},
		{ID: hgChTrack, Title: "追剧", Kind: "mine"},
	}, nil
}

func (h *hongguoMode) Feed(ctx context.Context, q FeedQuery) (FeedPage, error) {
	ch := q.Channel
	if ch == "" {
		ch = hgChRecommend
	}
	if name, ok := hgDiscoverChannel[ch]; ok {
		p, err := h.svc.Discover(ctx, name, q.Cursor)
		if err != nil {
			return FeedPage{}, hgError(err)
		}
		return FeedPage{Items: h.cards(p.Items), NextCursor: hgNext(p.HasMore, p.Cursor), HasMore: p.HasMore && p.Cursor != ""}, nil
	}
	switch ch {
	case hgChRank:
		return h.rank(ctx, q)
	case hgChTrack:
		return h.track(), nil
	}
	return FeedPage{}, errNotFound("未知频道：" + q.Channel)
}

func hgNext(more bool, cursor string) string {
	if !more {
		return ""
	}
	return cursor
}

// rank is 榜单: the content and board filters come from the site's page.
func (h *hongguoMode) rank(ctx context.Context, q FeedQuery) (FeedPage, error) {
	p, err := h.svc.ShortRank(ctx, q.Filter.Get("content"), q.Filter.Get("board"), q.Cursor)
	if err != nil {
		return FeedPage{}, hgError(err)
	}
	out := FeedPage{NextCursor: hgNext(p.HasMore, p.Cursor), HasMore: p.HasMore && p.Cursor != "", Items: []MediaCard{}}
	content := FilterGroup{Key: "content", Label: "内容"}
	board := FilterGroup{Key: "board", Label: "榜单"}
	for _, c := range p.Contents {
		content.Options = append(content.Options, FilterOption{Value: c.ID, Label: c.Name})
		if c.ID == p.Content || (p.Content == "" && c.Selected) {
			for _, b := range c.Boards {
				board.Options = append(board.Options, FilterOption{Value: b.ID, Label: b.Name})
			}
		}
	}
	for _, g := range []FilterGroup{content, board} {
		if len(g.Options) > 0 {
			out.Filters = append(out.Filters, g)
		}
	}
	for _, it := range p.Items {
		if it.SeriesID == "" {
			continue
		}
		c := h.card(hg.Series{ID: it.SeriesID, Title: it.Title, CoverURL: it.CoverURL, Score: it.Score, Abstract: it.Intro, EpisodeCount: it.EpisodeCount})
		c.Author, c.AuthorID = it.Actor, it.UserID
		if it.Position > 0 {
			c.Badge = "TOP " + strconv.Itoa(it.Position)
		}
		out.Items = append(out.Items, c)
	}
	return out, nil
}

// track is 追剧: what this device follows and what it watched.
func (h *hongguoMode) track() FeedPage {
	var favs, recent []MediaCard
	for _, e := range h.hist.Favorites() {
		favs = append(favs, h.entryCard(e))
	}
	for _, e := range h.hist.Recent() {
		recent = append(recent, h.entryCard(e))
	}
	return FeedPage{Shelves: []Shelf{
		{ID: "favorites", Title: "我的追剧", Aspect: Aspect3x4, Items: adaptCards(favs)},
		{ID: "recent", Title: "最近观看", Aspect: Aspect3x4, Items: adaptCards(recent)},
	}}
}

func (h *hongguoMode) entryCard(e hg.WatchEntry) MediaCard {
	c := h.card(hg.Series{ID: e.SeriesID, Title: e.Title, CoverURL: e.CoverURL, EpisodeCount: e.EpisodeCount})
	c.Episode, c.ProgressSec = e.EpisodeIndex, int(e.Position.Seconds())
	if e.EpisodeIndex > 0 {
		c.Subtitle = "看到第" + strconv.Itoa(e.EpisodeIndex) + "集"
	}
	if !e.UpdatedAt.IsZero() {
		at := e.UpdatedAt.UTC()
		c.WatchedAt = &at
	}
	return c
}

func (h *hongguoMode) cards(ss []hg.Series) []MediaCard {
	out := make([]MediaCard, 0, len(ss))
	for _, s := range ss {
		if s.ID != "" {
			out = append(out, h.card(s))
		}
	}
	return out
}

// hgCoverFormat says whether a cover is HEIC, which the TV decodes itself.
func hgCoverFormat(u string) string {
	if strings.Contains(strings.ToLower(u), "heic") {
		return "heic"
	}
	return "auto"
}

func (h *hongguoMode) card(s hg.Series) MediaCard {
	badge := s.Category
	if s.IsUpcoming() {
		badge = "待上线"
	}
	return MediaCard{
		Source: h.sourceMode(), ID: s.ID, Title: s.Title, Subtitle: s.DisplayStatus(),
		Author: strings.Join(s.Actors, " "), Cover: h.e.ImageURL(h.sourceMode(), s.CoverURL),
		CoverFormat: hgCoverFormat(s.CoverURL), Aspect: Aspect3x4, Badge: badge, Score: s.Score,
		TotalEpisodes: s.EpisodeCount, IsVertical: true, Extra: map[string]any{"contentType": s.ContentType},
	}
}

// hgError turns the client's failures into what the TV can act on.
func hgError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, hg.ErrNotLoggedIn) {
		return ErrNeedLogin("需要登录红果账号")
	}
	info := hg.ClassifyError(err)
	switch info.Kind {
	case hg.ErrKindContentUnavailable, hg.ErrKindCodecUnsupported:
		return ErrUnsupported(adaptFirst(info.Message, err.Error()))
	case hg.ErrKindNone:
		return err
	}
	if info.Message != "" {
		return &Error{Status: http.StatusBadGateway, Code: "upstream", Message: info.Message, Action: ActionRetry}
	}
	return err
}

func (h *hongguoMode) getSeries(ctx context.Context, id string) (hg.Series, error) {
	if s, ok := h.series.get(id); ok {
		return s, nil
	}
	s, err := h.svc.GetSeries(ctx, id)
	if err != nil {
		return s, hgError(err)
	}
	if s.ID == "" {
		s.ID = id
	}
	h.series.put(id, s)
	return s, nil
}

func (h *hongguoMode) listEpisodes(ctx context.Context, id string) ([]hg.Episode, error) {
	if eps, ok := h.episodes.get(id); ok {
		return eps, nil
	}
	eps, err := h.svc.ListEpisodes(ctx, id)
	if err != nil {
		return nil, hgError(err)
	}
	h.episodes.put(id, eps)
	return eps, nil
}

// seriesAndEpisodes reads both at once.
func (h *hongguoMode) seriesAndEpisodes(ctx context.Context, id string) (hg.Series, []hg.Episode, error) {
	if id == "" {
		return hg.Series{}, nil, errBadRequest("缺少 id")
	}
	var (
		s    hg.Series
		eps  []hg.Episode
		serr error
		eerr error
		wg   sync.WaitGroup
	)
	wg.Add(2)
	go func() { defer wg.Done(); s, serr = h.getSeries(ctx, id) }()
	go func() { defer wg.Done(); eps, eerr = h.listEpisodes(ctx, id) }()
	wg.Wait()
	if serr != nil {
		return s, nil, serr
	}
	return s, eps, eerr
}

func hgEpisodes(eps []hg.Episode) []Episode {
	out := make([]Episode, 0, len(eps))
	for i, ep := range eps {
		title := ep.Title
		if title == "" {
			title = "第" + strconv.Itoa(max(ep.Index, i+1)) + "集"
		}
		out = append(out, Episode{Index: i, ID: ep.ID, Title: title, DurationSec: int(ep.Duration.Seconds())})
	}
	return out
}

const hgRoute = "route-0"

func (h *hongguoMode) Detail(ctx context.Context, q DetailQuery) (Detail, error) {
	s, eps, err := h.seriesAndEpisodes(ctx, q.ID)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{
		Card: h.card(s), Description: s.Abstract, Tags: s.Tags, Actors: s.Actors,
		Routes:        []Route{{ID: hgRoute, Name: "选集", Episodes: hgEpisodes(eps)}},
		ResumeRouteID: hgRoute, CanCollect: true, Collected: h.hist.IsFavorited(s.ID),
	}
	if !s.PublishAt.IsZero() {
		d.Year = strconv.Itoa(s.PublishAt.Year())
	}
	if e, ok := h.hist.Get(s.ID); ok {
		if i := slices.IndexFunc(eps, func(ep hg.Episode) bool { return ep.ID == e.EpisodeID }); i >= 0 {
			d.ResumeEpisodeIndex = i
		} else if e.EpisodeIndex > 0 {
			d.ResumeEpisodeIndex = e.EpisodeIndex - 1
		}
		d.ResumePositionSec = int(e.Position.Seconds())
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if rec, err := h.svc.SeriesRecommend(rctx, s.ID); err == nil {
		d.Related = h.cards(rec)
	}
	return d, nil
}

func (h *hongguoMode) Comments(ctx context.Context, id, cursor string) (CommentPage, error) {
	p, err := h.svc.ListSeriesComments(ctx, id, cursor)
	if err != nil {
		return CommentPage{}, hgError(err)
	}
	out := CommentPage{Items: []Comment{}, NextCursor: hgNext(p.HasMore, p.Cursor), HasMore: p.HasMore && p.Cursor != ""}
	for _, c := range p.Items {
		out.Items = append(out.Items, Comment{
			ID: c.ID, Author: c.Author, Avatar: c.AvatarURL, Text: c.Text, TimeText: adaptTimeText(c.CreatedAt),
			LikeCount: c.Likes, ReplyCount: c.ReplyCount,
		})
	}
	return out, nil
}

func (h *hongguoMode) Search(ctx context.Context, q, cursor string) (SearchSection, error) {
	p, err := h.svc.Search(ctx, q, cursor, hg.SearchAll)
	if err != nil {
		return SearchSection{}, hgError(err)
	}
	return SearchSection{Items: h.cards(p.Items), NextCursor: hgNext(p.HasMore, p.Cursor)}, nil
}

func (h *hongguoMode) Suggest(ctx context.Context, q string) ([]string, error) {
	return h.svc.Suggest(ctx, q)
}

func (h *hongguoMode) Hot(ctx context.Context) ([]string, error) {
	hs, err := h.svc.HotSearch(ctx)
	if err != nil {
		return nil, err
	}
	out := append([]string(nil), hs.Guesses...)
	for _, b := range hs.Boards {
		for _, it := range b.Items {
			if it.Word != "" && !slices.Contains(out, it.Word) {
				out = append(out, it.Word)
			}
		}
	}
	return out, nil
}

// hgAttemptTimeout bounds one DASH rendition when another follows it.
const hgAttemptTimeout = 12 * time.Second

// hgPreferH264 picks an H.264 rendition where Hongguo offers one, as the
// desktop does (media.PreferH264, which internal/media leaves undefined on
// Android): every TV decodes it, not every TV decodes HEVC.
const hgPreferH264 = true

func (h *hongguoMode) Play(ctx context.Context, scope *PlayScope, req PlayRequest) (PlaySession, error) {
	s, eps, err := h.seriesAndEpisodes(ctx, req.ID)
	if err != nil {
		return PlaySession{}, err
	}
	if len(eps) == 0 {
		if s.IsUpcoming() {
			return PlaySession{}, ErrUnsupported("这部剧还没上线")
		}
		return PlaySession{}, ErrUpstream(errors.New("没有可播放的剧集"))
	}
	idx := min(max(req.EpisodeIndex, 0), len(eps)-1)
	if req.EpisodeID != "" {
		if i := slices.IndexFunc(eps, func(ep hg.Episode) bool { return ep.ID == req.EpisodeID }); i >= 0 {
			idx = i
		}
	}
	ep := eps[idx]
	pb, err := h.svc.ResolvePlayback(ctx, ep.ID)
	if err != nil {
		return PlaySession{}, hgError(err)
	}
	var key []byte
	if pb.Protected {
		if key, err = hg.DecodeKeyHex(pb.KeyHex); err != nil {
			return PlaySession{}, ErrUpstream(err)
		}
	}
	out := PlaySession{
		ID: s.ID, Title: s.Title, Author: strings.Join(s.Actors, " "),
		Cover: h.e.ImageURL(h.sourceMode(), s.CoverURL), IsVertical: true, AspectRatio: 9.0 / 16,
		DurationSec: int(adaptFirstDur(pb.Duration, ep.Duration).Seconds()),
		Routes:      []RouteRef{{ID: hgRoute, Name: "选集", Active: true}},
		Episodes:    hgEpisodes(eps), CurrentEpisodeIndex: idx,
		Danmaku: DanmakuInfo{Supported: true, Mode: "vod",
			Endpoint: "/api/v1/danmaku?" + url.Values{"source": {string(h.sourceMode())}, "id": {s.ID}, "ep": {strconv.Itoa(idx)}}.Encode()},
		Actions: PlayActions{CanCollect: true, Collected: h.hist.IsFavorited(s.ID)},
	}
	out.Subtitle = out.Episodes[idx].Title
	chosen, err := h.openStream(ctx, scope, pb, req.Quality, key, &out)
	if err != nil {
		return PlaySession{}, err
	}
	if chosen.Width > 0 && chosen.Height > 0 {
		out.AspectRatio = float64(chosen.Width) / float64(chosen.Height)
		out.IsVertical = chosen.Height > chosen.Width
	}
	seen := map[string]bool{}
	for _, st := range hg.OrderedStreams(pb, "", hgPreferH264) {
		def := adaptFirst(st.Definition, st.Quality)
		if def == "" || seen[def] {
			continue
		}
		seen[def] = true
		out.Qualities = append(out.Qualities, Quality{ID: def, Label: def, Active: def == adaptFirst(chosen.Definition, chosen.Quality)})
	}
	if e, ok := h.hist.Get(s.ID); ok {
		if pos, ok := e.Positions[ep.ID]; ok {
			out.ResumePositionSec = int(pos.Seconds())
		} else if e.EpisodeID == ep.ID {
			out.ResumePositionSec = int(e.Position.Seconds())
		}
	}
	if idx+1 < len(eps) {
		next := h.card(s)
		next.Episode, next.Subtitle = idx+2, out.Episodes[idx+1].Title
		out.NextCard = &next
	}
	return out, nil
}

func adaptFirstDur(ds ...time.Duration) time.Duration {
	for _, d := range ds {
		if d > 0 {
			return d
		}
	}
	return 0
}

// openStream registers pb as the desktop opens it: with a separate audio
// track each rendition in turn as split DASH (CENC-decrypted, bridged to
// HLS), else the best single stream with its decrypt key.
func (h *hongguoMode) openStream(ctx context.Context, scope *PlayScope, pb hg.Playback, quality string, key []byte, out *PlaySession) (hg.Stream, error) {
	client := h.svc.MediaClient()
	// 黄果 CDN 凭据按分集冻结，避免下一集预解析覆盖当前集请求头。
	if scoped, ok := h.svc.(interface{ PlaybackClient(string) *http.Client }); ok {
		client = scoped.PlaybackClient(pb.EpisodeID)
	}
	ordered := hg.OrderedStreams(pb, quality, hgPreferH264)
	if len(ordered) == 0 {
		return hg.Stream{}, ErrUpstream(errors.New("没有可用的播放流地址"))
	}
	if audio := hgURLs(pb.AudioURL, pb.AudioBackupURL); len(audio) > 0 {
		var lastErr error
		for i, st := range ordered {
			video := hgURLs(st.URL, st.BackupURL)
			if len(video) == 0 {
				continue
			}
			src := &media.DASHSource{
				Video: media.DASHTrack{URLs: video, InitRange: st.InitRange, IndexRange: st.IndexRange, Bandwidth: int(st.Bitrate),
					Codecs: st.Codec, Width: st.Width, Height: st.Height, DecryptKey: key},
				Audio:    &media.DASHTrack{URLs: audio, InitRange: pb.AudioInitRange, IndexRange: pb.AudioIndexRange, DecryptKey: key},
				Duration: pb.Duration,
			}
			actx, cancel := ctx, context.CancelFunc(func() {})
			if i < len(ordered)-1 {
				actx, cancel = context.WithTimeout(ctx, hgAttemptTimeout)
			}
			u, err := scope.Stream(actx, video[0], media.StreamOptions{Client: client, DASH: src}, true)
			cancel()
			if err == nil {
				out.StreamURL, out.StreamType = u, "hls"
				return st, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = errors.New("没有可用的播放流地址")
		}
		return hg.Stream{}, ErrUpstream(lastErr)
	}
	chosen, cands := hg.SelectStream(pb, quality, hgPreferH264)
	if len(cands) == 0 {
		return hg.Stream{}, ErrUpstream(errors.New("没有可用的播放流地址"))
	}
	u, err := scope.Stream(ctx, cands[0], media.StreamOptions{Client: client, DecryptKey: key}, true)
	if err != nil {
		return hg.Stream{}, err
	}
	out.StreamURL, out.StreamType = u, "progressive"
	if chosen.HLS || adaptStreamType(cands[0]) == "hls" {
		out.StreamType = "hls"
	}
	return chosen, nil
}

func hgURLs(urls ...string) []string {
	var out []string
	for _, raw := range urls {
		if u := strings.TrimSpace(raw); u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// hgDanmakuPages bounds how many pages one segment reads.
const hgDanmakuPages = 5

func (h *hongguoMode) Danmaku(ctx context.Context, id string, ep, seg int) ([]DanmakuItem, error) {
	eps, err := h.listEpisodes(ctx, id)
	if err != nil {
		return nil, err
	}
	if ep < 0 || ep >= len(eps) {
		return nil, errBadRequest("没有这一集")
	}
	from, to := time.Duration(seg)*adaptDanmakuSeg, time.Duration(seg+1)*adaptDanmakuSeg
	out := []DanmakuItem{}
	seen := map[string]bool{}
	cursor := ""
	for range hgDanmakuPages {
		p, err := h.svc.ListDanmaku(ctx, id, eps[ep].ID, from.Milliseconds(), cursor)
		if err != nil {
			if len(out) > 0 {
				break
			}
			return nil, hgError(err)
		}
		past := false
		for _, d := range p.Items {
			text := strings.TrimSpace(d.Text)
			if d.At >= to {
				past = true
			}
			if text == "" || d.At < from || d.At >= to || seen[d.ID+text] {
				continue
			}
			seen[d.ID+text] = true
			out = append(out, DanmakuItem{TimeSec: d.At.Seconds(), Text: text, Color: "#FFFFFF", Mode: 1, Size: 25})
		}
		if past || !p.HasMore || p.Cursor == "" || p.Cursor == cursor {
			break
		}
		cursor = p.Cursor
	}
	slices.SortStableFunc(out, func(a, b DanmakuItem) int {
		switch {
		case a.TimeSec < b.TimeSec:
			return -1
		case a.TimeSec > b.TimeSec:
			return 1
		}
		return 0
	})
	return out, nil
}

// Interact is 追剧 (collect): on this device, and on the account when signed
// in, as the desktop's hgToggleFavorite and hgSyncFavorite.
func (h *hongguoMode) Interact(ctx context.Context, in Interaction) (PlayActions, error) {
	if in.Action != "collect" {
		return PlayActions{}, ErrUnsupported("红果短剧只支持追剧")
	}
	s, err := h.getSeries(ctx, in.ID)
	if err != nil {
		return PlayActions{}, err
	}
	if h.hist.IsFavorited(s.ID) != in.On {
		if _, err := h.hist.ToggleFavorite(s); err != nil {
			return PlayActions{}, err
		}
	}
	if h.signedIn() {
		_, _ = h.acct.SetCloudFavorite(ctx, s.ID, in.On)
	}
	return PlayActions{CanCollect: true, Collected: h.hist.IsFavorited(s.ID)}, nil
}

// hgUploadEvery is how often an episode's progress goes to the account.
const hgUploadEvery = 15 * time.Second

// Report keeps the progress in the local history the desktop shares, and
// sends it to the account when signed in.
func (h *hongguoMode) Report(ctx context.Context, r ProgressReport) error {
	s, eps, err := h.seriesAndEpisodes(ctx, r.ID)
	if err != nil {
		return err
	}
	if r.EpisodeIndex < 0 || r.EpisodeIndex >= len(eps) {
		return nil
	}
	ep := eps[r.EpisodeIndex]
	if ep.Index <= 0 {
		ep.Index = r.EpisodeIndex + 1
	}
	pos := time.Duration(r.PositionSec) * time.Second
	if err := h.hist.RecordProgressAsync(s, ep, pos); err != nil {
		return err
	}
	if !h.signedIn() || pos <= 0 {
		return nil
	}
	now := time.Now()
	h.mu.Lock()
	last := h.lastUpload[s.ID+"/"+ep.ID]
	if !r.Finished && now.Sub(last) < hgUploadEvery {
		h.mu.Unlock()
		return nil
	}
	h.lastUpload[s.ID+"/"+ep.ID] = now
	h.mu.Unlock()
	bookType := hg.BookTypeForContent(ep.ContentType)
	if bookType == 0 {
		bookType = hg.BookTypeForContent(s.ContentType)
	}
	return h.acct.UploadCloudProgress(ctx, hg.CloudProgress{
		Series: s, EpisodeID: ep.ID, EpisodeIndex: ep.Index, Position: pos,
		Duration: time.Duration(r.DurationSec) * time.Second, UpdatedAt: now,
		EpisodeCount: s.EpisodeCount, BookType: bookType,
	})
}

func (h *hongguoMode) Image(ctx context.Context, raw string) ([]byte, string, bool, error) {
	data, err := h.svc.Image(ctx, raw)
	if err != nil {
		return nil, "", false, err
	}
	return data, hgImageType(data), true, nil
}

// hgImageType names HEIC, which http.DetectContentType does not know.
func hgImageType(data []byte) string {
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		switch string(data[8:12]) {
		case "heic", "heix", "hevc", "hevx", "mif1", "msf1":
			return "image/heic"
		case "avif", "avis":
			return "image/avif"
		}
	}
	return http.DetectContentType(data)
}

func (h *hongguoMode) Auth(context.Context) AuthState {
	st := AuthState{CanQR: h.acct != nil}
	if h.signedIn() {
		st.SignedIn, st.Account = true, h.acct.CurrentAccount().Name
	}
	return st
}

// QRStart's code comes from Hongguo as an image, so qrUrl carries it as a
// data: URL for the TV to show as it is.
func (h *hongguoMode) QRStart(ctx context.Context) (QRStart, error) {
	if h.acct == nil {
		return QRStart{}, ErrUnsupported("红果账号需要可写的配置目录")
	}
	qr, err := h.acct.QRGenerate(ctx)
	if err != nil {
		return QRStart{}, hgError(err)
	}
	exp := 120
	if !qr.ExpiresAt.IsZero() {
		exp = max(int(time.Until(qr.ExpiresAt).Seconds()), 0)
	}
	return QRStart{
		SessionID: qr.AttemptID, QRURL: hgDataURL(qr.ImageBytes), ExpiresInSec: exp,
		Hint: "打开红果短剧 App 扫码登录",
	}, nil
}

func hgDataURL(img []byte) string {
	if len(img) == 0 {
		return ""
	}
	return "data:" + http.DetectContentType(img) + ";base64," + base64.StdEncoding.EncodeToString(img)
}

func (h *hongguoMode) QRPoll(ctx context.Context, id string) (QRPoll, error) {
	if h.acct == nil {
		return QRPoll{}, ErrUnsupported("红果账号需要可写的配置目录")
	}
	if id == "" {
		return QRPoll{}, errBadRequest("缺少 sessionId")
	}
	res, err := h.acct.QRPoll(ctx, id)
	if errors.Is(err, hg.ErrQRAttemptGone) {
		return QRPoll{Status: QRExpired, Message: "二维码已失效，请刷新"}, nil
	}
	if err != nil {
		return QRPoll{}, hgError(err)
	}
	switch res.Status {
	case hg.QRScanned:
		return QRPoll{Status: QRScanned, Message: "已扫码，请在手机确认"}, nil
	case hg.QRRefreshed:
		// The poll has no field for the new image: the TV asks for a new code.
		return QRPoll{Status: QRExpired, Message: "二维码已更新，请重新获取"}, nil
	case hg.QRExpired:
		return QRPoll{Status: QRExpired, Message: "二维码已过期"}, nil
	case hg.QRCancelled:
		return QRPoll{Status: QRExpired, Message: "已在手机上取消，请刷新二维码"}, nil
	case hg.QRConfirmed:
		acc, err := h.acct.QRComplete(ctx, id)
		if err != nil {
			return QRPoll{Status: QRFailed, Message: err.Error()}, nil
		}
		return QRPoll{Status: QRConfirmed, Account: acc.Name}, nil
	}
	return QRPoll{Status: QRWaiting, Message: "请使用红果短剧 App 扫码登录"}, nil
}

func (h *hongguoMode) Logout(context.Context) error {
	if h.acct == nil {
		return nil
	}
	return h.acct.Logout()
}

func (h *hongguoMode) Recent(context.Context) ([]hub.Item, error) {
	entries := h.hist.Recent()
	out := make([]hub.Item, 0, len(entries))
	for _, e := range entries {
		out = append(out, hub.Item{
			Source: hubSource(h.sourceMode()), ID: e.SeriesID, Episode: e.EpisodeIndex, Title: e.Title,
			Cover: e.CoverURL, Progress: e.Position, WatchedAt: e.UpdatedAt,
		})
	}
	return out, nil
}

func (h *hongguoMode) Trim() {
	h.series.clear()
	h.episodes.clear()
}

func (h *hongguoMode) Close() { _ = h.hist.Flush() }

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"douyin/internal/hub"
	"douyin/internal/netproxy"
)

const version = "tvcore-1"

const maxBody = 4 << 20

type endpoint func(*http.Request) (any, error)

// usingModes keeps the adapters a request uses alive until it finishes.
// The body is read first, so a slow upload does not hold up an import.
func (c *Core) usingModes(fn endpoint) endpoint {
	return func(r *http.Request) (any, error) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
		if err != nil {
			return nil, errBadRequest("请求没有传完：" + err.Error())
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		c.profileMu.RLock()
		defer c.profileMu.RUnlock()
		return fn(r)
	}
}

// routes is the API of contract §6.
func (c *Core) routes() http.Handler {
	mux := http.NewServeMux()
	h := func(pattern string, fn endpoint) {
		mux.HandleFunc(pattern, c.handle(fn))
	}
	mode := func(pattern string, fn endpoint) { h(pattern, c.usingModes(fn)) }
	h("GET /api/v1/health", c.health)
	mode("GET /api/v1/modes", c.listModes)
	mux.HandleFunc("GET /api/v1/image", c.image)
	mode("GET /api/v1/modes/{mode}/channels", c.channels)
	mode("GET /api/v1/modes/{mode}/feed", c.feed)
	mode("GET /api/v1/modes/{mode}/detail", c.detail)
	mode("GET /api/v1/modes/{mode}/comments", c.comments)
	h("GET /api/v1/search", c.search)
	mode("GET /api/v1/search/suggest", c.suggest)
	h("DELETE /api/v1/search/recent", c.forgetSearch)
	mode("POST /api/v1/play", c.play)
	h("POST /api/v1/play/progress", c.progress)
	mode("POST /api/v1/play/interact", c.interact)
	mode("GET /api/v1/danmaku", c.danmaku)
	mux.HandleFunc("GET /api/v1/subtitle", c.subtitle)
	mux.HandleFunc("GET /api/v1/danmaku/ws", c.liveDanmaku)
	mode("GET /api/v1/hub/history", c.history)
	h("DELETE /api/v1/hub/history", c.deleteHistory)
	mode("GET /api/v1/tvbox/sources", c.tvSources)
	mode("POST /api/v1/tvbox/sources", c.tvAddSource)
	mode("DELETE /api/v1/tvbox/sources/{id}", c.tvRemoveSource)
	mode("POST /api/v1/tvbox/sources/{id}/activate", c.tvActivate)
	mode("GET /api/v1/tvbox/disk/list", c.tvDiskList)
	mode("GET /api/v1/tvbox/live/groups", c.tvLiveGroups)
	mode("GET /api/v1/auth/status", c.authStatus)
	mode("POST /api/v1/auth/{mode}/qr/start", c.qrStart)
	mode("GET /api/v1/auth/{mode}/qr/poll", c.qrPoll)
	mode("POST /api/v1/auth/{mode}/import", c.authImport)
	mode("POST /api/v1/auth/{mode}/logout", c.logout)
	h("GET /api/v1/settings", c.getSettings)
	mode("PUT /api/v1/settings", c.putSettings)
	h("POST /api/v1/native/proxy", c.nativeProxy)
	h("GET /api/v1/companion/discover", c.compDiscover)
	h("POST /api/v1/companion/pair", c.compPair)
	h("DELETE /api/v1/companion/pair", c.compUnpair)
	h("GET /api/v1/companion/status", c.compStatus)
	h("POST /api/v1/companion/sync", c.compSync)
	mux.HandleFunc("GET /api/v1/events", c.ws(c.env.events.serve))
	mux.HandleFunc("GET /api/v1/native/bridge", c.ws(c.env.bridge.serve))
	return c.auth(mux)
}

func (c *Core) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !c.authorized(r) {
			writeError(w, &Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "token 无效", Action: ActionNone})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// handle adapts a handler that returns a value or an error.
func (c *Core) handle(fn endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := fn(r)
		if err != nil {
			writeError(w, asError(err))
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, e *Error) {
	writeJSON(w, e.Status, map[string]*Error{"error": e})
}

func (c *Core) ws(serve func(context.Context, *websocket.Conn)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		serve(r.Context(), conn)
	}
}

func decodeBody(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(v); err != nil {
		return errBadRequest("请求格式不对：" + err.Error())
	}
	return nil
}

func (c *Core) pathMode(r *http.Request) (Mode, adapter, error) {
	m, ok := parseMode(r.PathValue("mode"))
	if !ok {
		return "", nil, errNotFound("未知模式：" + r.PathValue("mode"))
	}
	a, err := c.modeLocked(m)
	return m, a, err
}

func (c *Core) health(*http.Request) (any, error) {
	return map[string]any{
		"ok": true, "version": version, "remoteWebUrl": c.info.RemoteWebURL,
		"companionOnline": c.env.companion() != nil,
	}, nil
}

// modeInfo is m's card; its client tells whether it is signed in, so a mode
// neither built nor with a saved login answers from its static card only.
func (c *Core) modeInfo(ctx context.Context, m Mode) ModeInfo {
	info := modeMeta[m]
	a := c.signInMode(m)
	if a == nil {
		info.Ready = true
		info.NeedsProxy = m == ModeYouTube || m == ModeTikTok
		return info
	}
	live := a.Info(ctx)
	info.Ready, info.SignedIn, info.NeedsLogin, info.NeedsProxy = live.Ready, live.SignedIn, live.NeedsLogin, live.NeedsProxy
	return info
}

func (c *Core) listModes(r *http.Request) (any, error) {
	out := make([]ModeInfo, 0, len(modes))
	for _, m := range modes {
		out = append(out, c.modeInfo(r.Context(), m))
	}
	return map[string]any{"modes": out}, nil
}

func (c *Core) channels(r *http.Request) (any, error) {
	_, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	chs, err := a.Channels(r.Context())
	if err != nil {
		return nil, err
	}
	return map[string]any{"channels": chs}, nil
}

func (c *Core) feed(r *http.Request) (any, error) {
	_, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	filter, _ := url.ParseQuery(q.Get("filter"))
	return a.Feed(r.Context(), FeedQuery{Channel: q.Get("channel"), Cursor: q.Get("cursor"), Filter: filter})
}

func (c *Core) detail(r *http.Request) (any, error) {
	m, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	dq := DetailQuery{ID: q.Get("id"), SiteKey: q.Get("siteKey")}
	if dq.ID == "" {
		return nil, errBadRequest("缺少 id")
	}
	if x := q.Get("extra"); x != "" {
		if err := json.Unmarshal([]byte(x), &dq.Extra); err != nil {
			return nil, errBadRequest("extra 不是 JSON 对象")
		}
	}
	d, err := a.Detail(r.Context(), dq)
	if err != nil {
		return nil, err
	}
	c.fillResume(m, &d)
	return d, nil
}

// fillResume puts the hub's record of the item into a detail the site
// gave no resume point for.
func (c *Core) fillResume(m Mode, d *Detail) {
	if d.ResumePositionSec > 0 || d.Card.ID == "" {
		return
	}
	it, ok := c.env.hub.Get(hubSource(m), d.Card.ID)
	if !ok {
		return
	}
	d.ResumePositionSec = int(it.Progress.Seconds())
	for _, rt := range d.Routes {
		for _, ep := range rt.Episodes {
			if (it.Ref != 0 && ep.Ref == it.Ref) || (it.Ref == 0 && it.Episode > 0 && ep.Index == it.Episode-1) {
				d.ResumeRouteID, d.ResumeEpisodeIndex = rt.ID, ep.Index
			}
		}
	}
}

func (c *Core) comments(r *http.Request) (any, error) {
	_, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	if q.Get("id") == "" {
		return nil, errBadRequest("缺少 id")
	}
	return a.Comments(r.Context(), q.Get("id"), q.Get("cursor"))
}

const searchTimeout = 12 * time.Second

func (c *Core) search(r *http.Request) (any, error) {
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get("q"))
	if text == "" {
		return nil, errBadRequest("缺少搜索词")
	}
	mode := q.Get("mode")
	targets := modes
	if mode != "" && mode != "all" {
		m, ok := parseMode(mode)
		if !ok {
			return nil, errNotFound("未知模式：" + mode)
		}
		targets = []Mode{m}
	}
	c.env.hub.RecordSearch(text, searchSource(mode))
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()
	out := make([]SearchSection, len(targets))
	var wg sync.WaitGroup
	for i, m := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = c.searchMode(ctx, m, text, q.Get("cursor"))
		}()
	}
	wg.Wait()
	return map[string]any{"sections": out}, nil
}

// searchSource is the hub's source for a search's mode; "all" keeps no
// mode, which the hub files under its first.
func searchSource(mode string) hub.Source {
	if m, ok := parseMode(mode); ok {
		return hubSource(m)
	}
	return ""
}

func (c *Core) searchMode(ctx context.Context, m Mode, q, cursor string) SearchSection {
	sec := SearchSection{Source: m, Label: modeMeta[m].Label}
	c.profileMu.RLock()
	a, err := c.modeLocked(m)
	if err != nil {
		c.profileMu.RUnlock()
		sec.Error = err.Error()
		return sec
	}
	type answer struct {
		s   SearchSection
		err error
	}
	got := make(chan answer, 1)
	go func() {
		defer c.profileMu.RUnlock() // Search can outlive the request timeout.
		s, err := a.Search(ctx, q, cursor)
		got <- answer{s, err}
	}()
	select {
	case ans := <-got:
		if ans.err != nil {
			sec.Error = ans.err.Error()
			return sec
		}
		sec.Items, sec.NextCursor = ans.s.Items, ans.s.NextCursor
	case <-ctx.Done(): // Douyin's and TikTok's searches take no context
		sec.Error = hub.ErrTimeout
	}
	if sec.Items == nil {
		sec.Items = []MediaCard{}
	}
	return sec
}

func (c *Core) suggest(r *http.Request) (any, error) {
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get("q"))
	m, ok := parseMode(q.Get("mode"))
	if !ok {
		m = c.env.settings.Get().DefaultMode
	}
	out := map[string][]string{"suggestions": {}, "hot": {}, "recent": {}}
	for _, s := range c.env.hub.Searches(20) {
		out["recent"] = append(out["recent"], s.Text)
	}
	a, err := c.modeLocked(m)
	if err != nil {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if text != "" {
		if s, err := a.Suggest(ctx, text); err == nil && s != nil {
			out["suggestions"] = s
		}
	} else if h, err := a.Hot(ctx); err == nil && h != nil {
		out["hot"] = h
	}
	return out, nil
}

func (c *Core) forgetSearch(r *http.Request) (any, error) {
	c.env.hub.ForgetSearch(r.URL.Query().Get("q"))
	return map[string]bool{"ok": true}, nil
}

func (c *Core) play(r *http.Request) (any, error) {
	var req PlayRequest
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	a, err := c.modeLocked(req.Source)
	if err != nil {
		return nil, err
	}
	scope := newScope(c.env)
	s, err := a.Play(r.Context(), scope, req)
	if err != nil {
		scope.release()
		return nil, err
	}
	s.SessionID, s.Source = scope.id, req.Source
	if s.ID == "" {
		s.ID = req.ID
	}
	if s.Headers == nil {
		s.Headers = map[string]string{}
	}
	c.addSession(scope)
	return s, nil
}

func (c *Core) progress(r *http.Request) (any, error) {
	var p ProgressReport
	if err := decodeBody(r, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		p.ID = p.Card.ID
	}
	if p.Source == "" {
		p.Source = p.Card.Source
	}
	if _, ok := parseMode(string(p.Source)); !ok || p.ID == "" {
		return nil, errBadRequest("缺少 source 或 id")
	}
	it := hub.Item{
		Source: hubSource(p.Source), ID: p.ID, Episode: p.EpisodeIndex + 1, Ref: p.Ref,
		Title: p.Card.Title, Author: p.Card.Author, UID: p.Card.AuthorID, Cover: rawCover(p.Card.Cover),
		Live: p.Card.IsLive, Duration: time.Duration(p.DurationSec) * time.Second,
		Progress: time.Duration(p.PositionSec) * time.Second, WatchedAt: time.Now(),
	}
	c.env.hub.Record(it)
	c.profileMu.RLock()
	if a := c.modes[p.Source].loaded(); a != nil {
		go func() {
			defer c.profileMu.RUnlock()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = a.Report(ctx, p)
		}()
	} else {
		c.profileMu.RUnlock()
	}
	c.comp.historyChanged()
	return map[string]bool{"ok": true}, nil
}

// rawCover undoes ImageURL, so the hub keeps the site's own address.
func rawCover(u string) string {
	if !strings.Contains(u, "/api/v1/image?") {
		return u
	}
	pu, err := url.Parse(u)
	if err != nil {
		return u
	}
	return pu.Query().Get("url")
}

func (c *Core) interact(r *http.Request) (any, error) {
	var in Interaction
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	a, err := c.modeLocked(in.Source)
	if err != nil {
		return nil, err
	}
	return a.Interact(r.Context(), in)
}

func (c *Core) danmaku(r *http.Request) (any, error) {
	q := r.URL.Query()
	m, ok := parseMode(q.Get("source"))
	if !ok {
		return nil, errBadRequest("缺少 source")
	}
	a, err := c.modeLocked(m)
	if err != nil {
		return nil, err
	}
	ep, _ := strconv.Atoi(q.Get("ep"))
	seg, _ := strconv.Atoi(q.Get("seg"))
	items, err := a.Danmaku(r.Context(), q.Get("id"), ep, seg)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []DanmakuItem{}
	}
	return map[string]any{"items": items}, nil
}

func (c *Core) subtitle(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	c.env.mu.Lock()
	e, ok := c.env.subtitles[id]
	c.env.mu.Unlock()
	if !ok {
		writeError(w, errNotFound("字幕已失效"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	text, err := e.fetch(ctx)
	if err != nil {
		writeError(w, asError(err))
		return
	}
	ct := "text/vtt; charset=utf-8"
	if e.format == "srt" {
		ct = "application/x-subrip; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	_, _ = io.WriteString(w, text)
}

func (c *Core) liveDanmaku(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, ok := parseMode(q.Get("source"))
	if !ok {
		writeError(w, errBadRequest("缺少 source"))
		return
	}
	// Connecting may persist device credentials. Release the profile once
	// connected so an open live stream does not hold up companion sync.
	c.profileMu.RLock()
	connected := sync.OnceFunc(c.profileMu.RUnlock)
	defer connected()
	a, err := c.modeLocked(m)
	if err != nil {
		writeError(w, asError(err))
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ctx := conn.CloseRead(r.Context())
	err = a.LiveDanmaku(ctx, q.Get("roomId"), connected, func(it DanmakuItem) {
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = wsjson.Write(wctx, conn, it)
		cancel()
	})
	if err != nil && ctx.Err() == nil {
		conn.Close(websocket.StatusInternalError, truncate(err.Error(), 120))
		return
	}
	conn.Close(websocket.StatusNormalClosure, "")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (c *Core) history(r *http.Request) (any, error) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 60
	}
	items := c.mergedHistory(r.Context())
	if len(items) > limit {
		items = items[:limit]
	}
	cards := make([]MediaCard, 0, len(items))
	for _, it := range items {
		cards = append(cards, c.itemCard(it))
	}
	return map[string]any{"items": cards}, nil
}

// mergedHistory is the hub's log with the sites' histories of the modes
// already built, as the desktop's hub page shows it, less what the TV
// deleted.
func (c *Core) mergedHistory(ctx context.Context) []hub.Item {
	var ps []hub.Provider
	for _, m := range modes {
		if a := c.modes[m].loaded(); a != nil {
			ps = append(ps, recentProvider{m: m, a: a})
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	server, _ := hub.RecentAll(ctx, ps)
	return c.hidden.filter(c.env.hub.Visible(hub.Merge(c.env.hub.Recent(0), server)))
}

type recentProvider struct {
	m Mode
	a adapter
}

func (p recentProvider) Source() hub.Source                             { return hubSource(p.m) }
func (p recentProvider) Recent(ctx context.Context) ([]hub.Item, error) { return p.a.Recent(ctx) }
func (p recentProvider) Search(context.Context, string) ([]hub.Item, error) {
	return nil, nil
}

// itemCard is a hub item as a card.
func (c *Core) itemCard(it hub.Item) MediaCard {
	m := Mode(it.Source)
	meta := modeMeta[m]
	card := MediaCard{
		Source: m, ID: it.ID, Title: it.Title, Author: it.Author, AuthorID: it.UID,
		Cover: c.env.ImageURL(m, it.Cover), CoverFormat: "auto", Aspect: Aspect16x9,
		DurationSec: int(it.Duration.Seconds()), ProgressSec: int(it.Progress.Seconds()),
		Episode: it.Episode, Ref: it.Ref, IsLive: it.Live, IsVertical: meta.IsVertical,
		Subtitle: meta.Label, Extra: map[string]any{},
	}
	if meta.IsVertical {
		card.Aspect = Aspect9x16
	}
	if m == ModeHongguo {
		card.CoverFormat, card.Aspect = "heic", Aspect3x4
	}
	if !it.WatchedAt.IsZero() {
		at := it.WatchedAt.UTC()
		card.WatchedAt = &at
	}
	return card
}

func (c *Core) deleteHistory(r *http.Request) (any, error) {
	q := r.URL.Query()
	src, id := q.Get("source"), q.Get("id")
	switch {
	case src == "" && id == "":
		c.env.hub.Clear("")
	case id == "":
		m, ok := parseMode(src)
		if !ok {
			return nil, errNotFound("未知模式：" + src)
		}
		c.env.hub.Clear(hubSource(m))
	default:
		c.hidden.hide(hub.Item{Source: hub.Source(src), ID: id}.Key())
	}
	return map[string]bool{"ok": true}, nil
}

func (c *Core) authStatus(r *http.Request) (any, error) {
	out := map[Mode]AuthState{}
	for _, m := range modes {
		if a := c.signInMode(m); a != nil {
			out[m] = a.Auth(r.Context())
		} else {
			out[m] = AuthState{}
		}
	}
	return map[string]any{"modes": out}, nil
}

func (c *Core) qrStart(r *http.Request) (any, error) {
	_, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	return a.QRStart(r.Context())
}

func (c *Core) qrPoll(r *http.Request) (any, error) {
	m, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	p, err := a.QRPoll(r.Context(), r.URL.Query().Get("sessionId"))
	if err == nil && p.Status == QRConfirmed {
		c.env.events.Emit(EvAuthUpdated, map[string]any{"mode": m, "signedIn": true, "account": p.Account})
	}
	return p, err
}

func (c *Core) authImport(r *http.Request) (any, error) {
	m, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return c.importAuth(r.Context(), m, a, raw)
}

func (c *Core) importAuth(ctx context.Context, m Mode, a adapter, raw []byte) (AuthState, error) {
	st, err := a.ImportAuth(ctx, raw)
	if err != nil {
		return st, err
	}
	c.env.events.Emit(EvAuthUpdated, map[string]any{"mode": m, "signedIn": st.SignedIn, "account": st.Account})
	return st, nil
}

func (c *Core) logout(r *http.Request) (any, error) {
	m, a, err := c.pathMode(r)
	if err != nil {
		return nil, err
	}
	if err := a.Logout(r.Context()); err != nil {
		return nil, err
	}
	c.env.events.Emit(EvAuthUpdated, map[string]any{"mode": m, "signedIn": false, "account": ""})
	return map[string]bool{"ok": true}, nil
}

func (c *Core) getSettings(*http.Request) (any, error) { return c.env.settings.Get(), nil }

func (c *Core) putSettings(r *http.Request) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	return c.applySettings(raw)
}

// applySettings patches the settings and hands a changed proxy to the
// modes already built.
func (c *Core) applySettings(patch []byte) (Settings, error) {
	var probe struct {
		ProxyURL *string `json:"proxyUrl"`
	}
	_ = json.Unmarshal(patch, &probe)
	if probe.ProxyURL != nil {
		if _, err := netproxy.Parse(*probe.ProxyURL); err != nil {
			return Settings{}, errBadRequest(err.Error())
		}
	}
	old, cur, err := c.env.settings.Patch(patch)
	if err != nil {
		return cur, err
	}
	if old.ProxyURL != cur.ProxyURL {
		for _, l := range c.modes {
			if a := l.loaded(); a != nil {
				_ = a.SetProxy(cur.ProxyURL)
			}
		}
	}
	if old.HuangguoBaseURL != cur.HuangguoBaseURL || !slices.Equal(old.HuangguoRoutes, cur.HuangguoRoutes) {
		if mode := c.modes[ModeHuangguo]; mode != nil {
			if h, ok := mode.loaded().(*huangguoMode); ok {
				if err := h.configureRoutes(cur.HuangguoRoutes, cur.HuangguoBaseURL); err != nil {
					return cur, err
				}
			}
		}
	}
	return cur, nil
}

func (c *Core) nativeProxy(r *http.Request) (any, error) {
	var body struct {
		ProxyURL string `json:"proxyUrl"`
	}
	if err := decodeBody(r, &body); err != nil {
		return nil, err
	}
	if err := netproxy.SetRuntimeSystemProxy(body.ProxyURL); err != nil {
		return nil, errBadRequest(err.Error())
	}
	return map[string]bool{"ok": true}, nil
}

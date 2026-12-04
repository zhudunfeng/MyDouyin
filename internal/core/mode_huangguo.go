package core

import (
	"context"
	"log"
	"net/http"
	"path/filepath"
	"time"

	"douyin/internal/hg"
	"douyin/internal/huangguo"
	"douyin/internal/hub"
)

// init 注册黄果模式的按需构造入口。
func init() { constructors[ModeHuangguo] = newHuangguoMode }

// newHuangguoService 提供可替换的客户端入口，测试使用本地离线接口。
var newHuangguoService = func(cfg huangguo.Config) (hg.Service, error) { return huangguo.New(cfg) }

// huangguoMode 复用成熟的短剧适配流程，只替换站点客户端和来源标识。
type huangguoMode struct{ *hongguoMode } // 共享浏览、播放和本地追剧状态。

// newHuangguoMode 创建黄果匿名短剧模式。
func newHuangguoMode(e *env) (adapter, error) {
	runtimeDir := filepath.Join(e.dataDir, "runtime", "huangguo")
	settings := e.settings.Get()
	svc, err := newHuangguoService(huangguo.Config{RuntimeDir: runtimeDir, BaseURL: settings.HuangguoBaseURL, Routes: settings.HuangguoRoutes})
	if err != nil {
		return nil, err
	}
	histPath := ""
	if e.profileDir != "" {
		histPath = filepath.Join(e.profileDir, "huangguo-history.json")
	}
	hist, err := hg.NewHistoryStore(histPath)
	if err != nil {
		hist, _ = hg.NewHistoryStore("")
	}
	base := &hongguoMode{
		e: e, svc: svc, hist: hist, source: ModeHuangguo,
		series: newAdaptCache[hg.Series](64), episodes: newAdaptCache[[]hg.Episode](16),
		lastUpload: map[string]time.Time{},
	}
	return &huangguoMode{hongguoMode: base}, nil
}

// Info 报告真实的匿名模式状态。
func (h *huangguoMode) Info(ctx context.Context) ModeInfo {
	return ModeInfo{Ready: true, SignedIn: false}
}

// Channels 只展示上游解析器确实支持的目录及本地追剧。
func (h *huangguoMode) Channels(context.Context) ([]ChannelTab, error) {
	return []ChannelTab{{ID: hgChRecommend, Title: "AI短剧", Kind: "grid"}, {ID: hgChComic, Title: "AI漫剧", Kind: "grid"}, {ID: hgChTrack, Title: "追剧", Kind: "mine"}}, nil
}

// Feed 复用分页与本地追剧流程，并保留独立的来源标识。
func (h *huangguoMode) Feed(ctx context.Context, q FeedQuery) (FeedPage, error) {
	if q.Channel != "" && q.Channel != hgChRecommend && q.Channel != hgChLive && q.Channel != hgChComic && q.Channel != hgChTrack {
		return FeedPage{}, huangguoUnsupported("huangguo_channel_unsupported", "黄果解析器不支持该频道")
	}
	out, err := h.hongguoMode.Feed(ctx, q)
	return huangguoFeed(out), err
}

// Detail 返回短剧详情、选集及本地续播点。
func (h *huangguoMode) Detail(ctx context.Context, q DetailQuery) (Detail, error) {
	out, err := h.hongguoMode.Detail(ctx, q)
	return huangguoDetail(out), err
}

// Comments 明确报告当前解析器没有评论协议。
func (h *huangguoMode) Comments(ctx context.Context, id, cursor string) (CommentPage, error) {
	return CommentPage{}, huangguoUnsupported("huangguo_comments_unsupported", "黄果解析器暂不支持评论")
}

// Interact 仅允许本地追剧，避免向红果账号发送黄果互动。
func (h *huangguoMode) Interact(ctx context.Context, in Interaction) (PlayActions, error) {
	if in.Action != "collect" {
		return PlayActions{}, huangguoUnsupported("huangguo_interaction_unsupported", "黄果目前仅支持本地追剧")
	}
	return h.hongguoMode.Interact(ctx, in)
}

// Search 保持黄果搜索来源与播放来源一致。
func (h *huangguoMode) Search(ctx context.Context, q, cursor string) (SearchSection, error) {
	out, err := h.hongguoMode.Search(ctx, q, cursor)
	return huangguoSearch(out), err
}

// Play 复用原生流代理和续播流程，准确关闭不存在的弹幕能力。
func (h *huangguoMode) Play(ctx context.Context, scope *PlayScope, req PlayRequest) (PlaySession, error) {
	out, err := h.hongguoMode.Play(ctx, scope, req)
	out.Source = ModeHuangguo
	out.Danmaku = DanmakuInfo{}
	return out, err
}

// Danmaku 明确报告当前解析器没有弹幕协议。
func (h *huangguoMode) Danmaku(context.Context, string, int, int) ([]DanmakuItem, error) {
	return nil, huangguoUnsupported("huangguo_danmaku_unsupported", "黄果解析器暂不支持弹幕")
}

// QRStart 阻止黄果借用红果账号入口。
func (h *huangguoMode) QRStart(context.Context) (QRStart, error) {
	return QRStart{}, huangguoUnsupported("huangguo_login_unsupported", "黄果暂不支持账号登录")
}

// QRPoll 阻止黄果使用红果扫码会话。
func (h *huangguoMode) QRPoll(context.Context, string) (QRPoll, error) {
	return QRPoll{}, huangguoUnsupported("huangguo_qr_poll_unsupported", "黄果暂不支持扫码会话")
}

// ImportAuth 明确拒绝将其他平台的 Cookie 导入黄果模式。
func (h *huangguoMode) ImportAuth(context.Context, []byte) (AuthState, error) {
	return AuthState{}, huangguoUnsupported("huangguo_auth_import_unsupported", "黄果暂不支持导入登录")
}

// huangguoUnsupported 为未支持能力分配独立错误码。
func huangguoUnsupported(code, message string) *Error {
	return &Error{Status: http.StatusNotImplemented, Code: code, Message: message, Action: ActionNone}
}

// Recent 返回黄果本地历史。
func (h *huangguoMode) Recent(ctx context.Context) ([]hub.Item, error) {
	items, err := h.hongguoMode.Recent(ctx)
	for i := range items {
		items[i].Source = hub.Huangguo
	}
	return items, err
}

// configureRoutes 将设置变更传递到已经运行的客户端。
func (h *huangguoMode) configureRoutes(routes []huangguo.Route, current string) error {
	controller, ok := h.svc.(interface {
		SetRoutes([]huangguo.Route, string) error
	})
	if !ok {
		return huangguoUnsupported("huangguo_routes_unsupported", "黄果客户端不支持线路设置")
	}
	if err := controller.SetRoutes(routes, current); err != nil {
		return err
	}
	h.Trim()
	log.Printf("黄果短剧：已应用线路配置，候选数量=%d", len(routes))
	return nil
}

// huangguoFeed 保持首页、书架和列表的来源标识一致。
func huangguoFeed(in FeedPage) FeedPage {
	for i := range in.Items {
		in.Items[i].Source = ModeHuangguo
	}
	if in.Hero != nil {
		in.Hero.Source = ModeHuangguo
	}
	for i := range in.Shelves {
		for j := range in.Shelves[i].Items {
			in.Shelves[i].Items[j].Source = ModeHuangguo
		}
	}
	return in
}

// huangguoDetail 保持详情与推荐卡片的来源标识一致。
func huangguoDetail(in Detail) Detail {
	in.Card.Source = ModeHuangguo
	for i := range in.Related {
		in.Related[i].Source = ModeHuangguo
	}
	return in
}

// huangguoSearch 保持搜索分组与结果卡片的来源标识一致。
func huangguoSearch(in SearchSection) SearchSection {
	in.Source = ModeHuangguo
	for i := range in.Items {
		in.Items[i].Source = ModeHuangguo
	}
	return in
}

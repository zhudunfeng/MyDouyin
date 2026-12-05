package jptt

import (
	"context"
	"log"
	"net/url"
	"strconv"
	"strings"

	"douyin/internal/tvbox"
)

// Site 返回桌面初始化所需的唯一可搜索站点，不声明无上游契约的能力。
func (c *Client) Site() tvbox.Site {
	return tvbox.Site{Key: "jptt", Name: "JPTTVideo", Type: tvbox.SiteCMSJSON, API: c.CurrentURL(), Searchable: 1, QuickSearch: 1}
}

// validateSite 防止将其他来源的标识或请求串入 JPTT 客户端。
func validateSite(site tvbox.Site) error {
	if site.Key != "jptt" {
		return failure("JPTT_SITE_IDENTITY", "站点标识与 JPTTVideo 不一致")
	}
	return nil
}

// LoadConfig 为现有 MyTV 调用链返回静态站点配置，不获取订阅地址。
func (c *Client) LoadConfig(ctx context.Context, subURL, depotURL string) (*tvbox.LoadedConfig, error) {
	if err := ctx.Err(); err != nil {
		return nil, &Error{Code: "JPTT_CONFIG_CONTEXT", Message: "配置读取已取消", Cause: err}
	}
	return &tvbox.LoadedConfig{SourceURL: c.CurrentURL(), Sites: []tvbox.Site{c.Site()}, Diag: tvbox.LoadDiagnostics{TotalSites: 1, SupportedSites: 1}}, nil
}

// categories 只暴露 v2 已明确支持的三个真实搜索排序。
func categories() []tvbox.Category {
	return []tvbox.Category{{ID: "1", Name: "最近加入"}, {ID: "2", Name: "最新发行"}, {ID: "6", Name: "总浏览"}}
}

// Home 从最近加入搜索页构造原生推荐列表与三个排序入口。
func (c *Client) Home(ctx context.Context, site tvbox.Site) (*tvbox.HomeResult, error) {
	if err := validateSite(site); err != nil {
		return nil, err
	}
	p, err := c.searchPage(ctx, c.snapshot(), "", 1, "1")
	if err != nil {
		return nil, err
	}
	return &tvbox.HomeResult{Categories: categories(), Items: p.Items}, nil
}

// Category 将排序频道直接映射到同一搜索入口，不猜造分类 API。
func (c *Client) Category(ctx context.Context, site tvbox.Site, tid string, page int, filters map[string]string) (*tvbox.PageResult, error) {
	if err := validateSite(site); err != nil {
		return nil, err
	}
	if tid == "" {
		tid = "1"
	}
	if sort := filters["sort"]; sort != "" {
		tid = sort
	}
	if tid != "1" && tid != "2" && tid != "6" {
		return nil, failure("JPTT_SORT", "该排序方式没有上游协议支持")
	}
	return c.searchPage(ctx, c.snapshot(), "", page, tid)
}

// Search 以 v2 默认最近加入排序提交关键词和页码。
func (c *Client) Search(ctx context.Context, site tvbox.Site, keyword string, page int) (*tvbox.PageResult, error) {
	if err := validateSite(site); err != nil {
		return nil, err
	}
	return c.searchPage(ctx, c.snapshot(), strings.TrimSpace(keyword), page, "1")
}

// searchPage 使用单个线路快照解析页面，只有当前代次允许写入卡片缓存。
func (c *Client) searchPage(ctx context.Context, s requestSnapshot, keyword string, page int, sort string) (*tvbox.PageResult, error) {
	if page < 1 {
		page = 1
	}
	if page > 100000 {
		return nil, failure("JPTT_PAGE", "搜索页码超出支持范围")
	}
	target := *s.base
	target.Path = "/cn/search"
	target.RawPath = ""
	target.RawQuery = url.Values{"idx": {strconv.Itoa(page)}, "kw": {keyword}, "sort": {sort}}.Encode()
	data, final, err := c.fetch(ctx, s, &target, nil, maxPageBytes, true)
	if err != nil {
		return nil, err
	}
	cards, pageCount, more, err := parseCards(data, final, page)
	if err != nil {
		log.Print("[JPTT_LIST_PARSE] 列表页面未通过格式校验")
		return nil, err
	}
	items := make([]tvbox.Vod, 0, len(cards))
	c.mu.Lock()
	for _, v := range cards {
		items = append(items, v.vod)
		if c.generation == s.generation {
			c.cards[v.vod.ID] = v
		}
	}
	c.mu.Unlock()
	log.Printf("[JPTT_LIST_OK] 已读取第 %d 页，共 %d 个视频", page, len(items))
	return &tvbox.PageResult{Items: items, Page: page, PageCount: pageCount, HasMore: more}, nil
}

// lookupCard 读取同一快照下的真实链接，冷启动通过搜索精确代码恢复路径。
func (c *Client) lookupCard(ctx context.Context, s requestSnapshot, id string) (card, error) {
	if !validCode.MatchString(id) || id == "." || id == ".." {
		return card{}, failure("JPTT_VIDEO_ID", "视频标识无效")
	}
	c.mu.RLock()
	v, found := c.cards[id]
	if c.generation != s.generation {
		found = false
	}
	c.mu.RUnlock()
	if found {
		return v, nil
	}
	// v2 只有卡片提供详情地址，恢复历史时搜索代码而不猜测详情路由。
	target := *s.base
	target.Path = "/cn/search"
	target.RawPath = ""
	target.RawQuery = url.Values{"idx": {"1"}, "kw": {id}, "sort": {"1"}}.Encode()
	data, final, err := c.fetch(ctx, s, &target, nil, maxPageBytes, true)
	if err != nil {
		return card{}, err
	}
	parsed, _, _, err := parseCards(data, final, 1)
	if err != nil {
		return card{}, err
	}
	for _, v := range parsed {
		if v.vod.ID != id {
			continue
		}
		c.mu.Lock()
		if c.generation == s.generation {
			c.cards[id] = v
		}
		c.mu.Unlock()
		return v, nil
	}
	return card{}, failure("JPTT_VIDEO_NOT_FOUND", "当前线路未找到所选视频代码")
}

// resolveDetail 将整次详情请求绑定到同一线路，校验重定向后的代码。
func (c *Client) resolveDetail(ctx context.Context, s requestSnapshot, id string) (*detailPage, *url.URL, error) {
	v, err := c.lookupCard(ctx, s, id)
	if err != nil {
		return nil, nil, err
	}
	data, final, err := c.fetch(ctx, s, v.detail, nil, maxPageBytes, true)
	if err != nil {
		return nil, nil, err
	}
	d, err := parseDetail(data, final, v)
	if err != nil {
		return nil, nil, err
	}
	return d, final, nil
}

// Detail 返回稳定单集代码及详情元数据，不把临时媒体签名存入剧集。
func (c *Client) Detail(ctx context.Context, site tvbox.Site, vodID string) (*tvbox.VodDetail, error) {
	if err := validateSite(site); err != nil {
		return nil, err
	}
	d, _, err := c.resolveDetail(ctx, c.snapshot(), vodID)
	if err != nil {
		return nil, err
	}
	return &tvbox.VodDetail{Vod: d.vod, Routes: []tvbox.PlayRoute{{Flag: "jptt", Episodes: []tvbox.Episode{{Name: d.vod.Title, URL: vodID, Index: 0}}}}}, nil
}

// Play 每次重新解析所选代码的详情，返回新的媒体地址和匹配请求头。
func (c *Client) Play(ctx context.Context, site tvbox.Site, flag, epURL string) (*tvbox.PlayResult, error) {
	if err := validateSite(site); err != nil {
		return nil, err
	}
	if flag != "jptt" {
		return nil, failure("JPTT_PLAY_ROUTE", "播放线路标识与 JPTTVideo 不一致")
	}
	d, final, err := c.resolveDetail(ctx, c.snapshot(), epURL)
	if err != nil {
		return nil, err
	}
	log.Print("[JPTT_PLAY_OK] 已重新解析当前视频媒体地址")
	return &tvbox.PlayResult{URL: d.media, Format: "m3u8", Headers: map[string]string{"Referer": final.String(), "User-Agent": c.ua}}, nil
}

// SearchSites 只搜索 JPTT 站点并通过既有聚合回调交付结果。
func (c *Client) SearchSites(ctx context.Context, sites []tvbox.Site, keyword string, onHit func(tvbox.SearchHit)) []tvbox.SearchHit {
	var hits []tvbox.SearchHit
	for _, site := range sites {
		if site.Key != "jptt" || !site.CanSearch() {
			continue
		}
		p, err := c.Search(ctx, site, keyword, 1)
		hit := tvbox.SearchHit{SiteKey: "jptt", SiteName: "JPTTVideo"}
		if err != nil {
			hit.Err = err.Error()
		} else {
			hit.Items = p.Items
		}
		hits = append(hits, hit)
		if onHit != nil {
			onHit(hit)
		}
		break
	}
	return hits
}

// LoadLive 明确拒绝上游未提供的直播能力。
func (c *Client) LoadLive(context.Context, tvbox.LiveSource) ([]tvbox.LiveGroup, error) {
	return nil, failure("JPTT_UNSUPPORTED_LIVE", "JPTTVideo 没有直播协议")
}

// FetchImage 通过相同页面快照与代理读取经过 HTTPS 校验的封面。
func (c *Client) FetchImage(ctx context.Context, rawURL string, headers map[string]string) ([]byte, error) {
	s := c.snapshot()
	u := resolvePublic(s.base, rawURL)
	if u == nil {
		return nil, failure("JPTT_IMAGE_URL", "封面地址不是公开 HTTPS 地址")
	}
	data, _, err := c.fetch(ctx, s, u, headers, 16<<20, false)
	return data, err
}

// FetchSubtitle 复用既有字幕解析器读取调用方明确指定的公开字幕。
func (c *Client) FetchSubtitle(ctx context.Context, track tvbox.SubtitleTrack, headers map[string]string) ([]tvbox.SubtitleCue, error) {
	s := c.snapshot()
	u := resolvePublic(s.base, track.URL)
	if u == nil {
		return nil, failure("JPTT_SUBTITLE_URL", "字幕地址不是公开 HTTPS 地址")
	}
	data, _, err := c.fetch(ctx, s, u, headers, 8<<20, false)
	if err != nil {
		return nil, err
	}
	name := u.Path
	if track.Format != "" {
		name = "subtitle." + track.Format
	}
	cues := tvbox.ParseSubtitle(data, name)
	if len(cues) == 0 {
		return nil, failure("JPTT_SUBTITLE_PARSE", "字幕没有可识别的时间轴")
	}
	return cues, nil
}

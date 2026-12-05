package huangguo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"douyin/internal/hg"
	"golang.org/x/net/html"
)

var (
	validHost  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`)                      // 公网域名字符集。
	videoPath  = regexp.MustCompile(`^/video/([1-9][0-9]*)(?:/ep-([1-9][0-9]*))?/?$`)          // UAV 公开剧集路径。
	positiveID = regexp.MustCompile(`^[1-9][0-9]*$`)                                           // 无歧义的正整数标识。
	styleImage = regexp.MustCompile(`(?i)\burl\(\s*(?:"([^"]*)"|'([^']*)'|([^"'()\s]+))\s*\)`) // CSS 中真正的图片地址。
)

// cachedDetail 只持有不含播放密钥的短期目录元数据。
type cachedDetail struct {
	series   hg.Series    // 短剧基本信息。
	episodes []hg.Episode // 已公开的实际分集链接。
	savedAt  time.Time    // 缓存更新时间。
}

// cleanText 与 UAV 一样压缩空白并限制显示字段长度。
func cleanText(v string) string {
	s := strings.Join(strings.Fields(v), " ")
	r := []rune(s)
	if len(r) > 1000 {
		return string(r[:1000])
	}
	return s
}

// attr 返回指定 HTML 属性。
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// imageAttribute 优先读取真实惰性图片，逐一验证候选，最后才使用可能为占位图的 src。
func imageAttribute(n *html.Node, base string) string {
	for _, key := range []string{"data-src", "data-original", "data-lazy-src", "data-cover", "data-cover-url", "data-thumbnail", "data-poster", "data-background-image", "poster"} {
		if cover := publicImageURL(attr(n, key), base); cover != "" {
			return cover
		}
	}
	for _, key := range []string{"data-srcset", "srcset"} {
		// 无效首项不能遮盖后续公开图片，整个过程仅解析地址，不发起图片请求。
		for value := attr(n, key); ; {
			value = strings.TrimLeft(value, " \t\r\n\f,")
			if value == "" {
				break
			}
			end := strings.IndexAny(value, " \t\r\n\f")
			if end < 0 {
				end = len(value)
			}
			candidate := value[:end]
			value = value[end:]
			// URL 内的逗号属于地址本身，尤其不能把 data: 的载荷误当成相对图片地址。
			if strings.HasSuffix(candidate, ",") {
				candidate = strings.TrimRight(candidate, ",")
			} else {
				_, value, _ = strings.Cut(value, ",")
			}
			if cover := publicImageURL(candidate, base); cover != "" {
				return cover
			}
		}
	}
	// 只读取 url(...) 内部，不把 background-image 等 CSS 声明当成相对地址。
	for _, match := range styleImage.FindAllStringSubmatch(attr(n, "style"), -1) {
		for _, part := range match[1:] {
			if cover := publicImageURL(part, base); cover != "" {
				return cover
			}
		}
	}
	return publicImageURL(attr(n, "src"), base)
}

// publicImageURL 解析普通公开图片地址，拒绝脚本、凭据和非公网目标。
func publicImageURL(raw, base string) string {
	raw = strings.TrimSpace(html.UnescapeString(raw))
	if raw == "" || strings.HasPrefix(strings.ToLower(raw), "data:") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" || strings.ContainsAny(raw, "\\ \t\r\n\x00\x7f") {
		return ""
	}
	root, err := url.Parse(base)
	if err != nil {
		return ""
	}
	if !u.IsAbs() {
		u = root.ResolveReference(u)
	}
	if !publicURL(u) {
		return ""
	}
	return u.String()
}

// coverFromNode 提取卡片及其子节点明确暴露的普通图片地址。
func coverFromNode(n *html.Node, base string) string {
	if n == nil {
		return ""
	}
	if cover := imageAttribute(n, base); cover != "" {
		return cover
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if cover := coverFromNode(child, base); cover != "" {
			return cover
		}
	}
	return ""
}

// metadataImage 从结构化元数据中取出明确提供的普通图片字段。
func metadataImage(metadata map[string]any, base string) string {
	for _, key := range []string{"thumbnailUrl", "thumbnail", "image", "cover", "poster"} {
		switch value := metadata[key].(type) {
		case string:
			if cover := publicImageURL(value, base); cover != "" {
				return cover
			}
		case []any:
			for _, item := range value {
				if cover, ok := item.(string); ok {
					if cover = publicImageURL(cover, base); cover != "" {
						return cover
					}
				}
			}
		case map[string]any:
			for _, key := range []string{"url", "contentUrl"} {
				if cover, ok := value[key].(string); ok {
					if cover = publicImageURL(cover, base); cover != "" {
						return cover
					}
				}
			}
		}
	}
	return ""
}

// seriesVideoMetadata 确认 VideoObject 属于当前剧集，避免站点或推荐内容冒充剧集元数据。
func seriesVideoMetadata(node map[string]any, base, id, title string) bool {
	video := node["@type"] == "VideoObject"
	if kinds, ok := node["@type"].([]any); ok {
		video = slices.Contains(kinds, any("VideoObject"))
	}
	if !video {
		return false
	}
	matched := false
	for _, key := range []string{"url", "@id"} {
		raw := strings.TrimSpace(stringValue(node[key]))
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			return false
		}
		if key == "@id" && strings.HasPrefix(raw, "#") {
			continue
		}
		// 分享查询和 JSON-LD 片段不改变剧集身份，去除后仍必须匹配公开剧集路径。
		u.Fragment = ""
		u.RawQuery = ""
		u.ForceQuery = false
		if sid, _, ok := linkIdentity(u.String(), base); !ok || sid != id {
			return false
		}
		matched = true
	}
	return matched || cleanText(stringValue(node["name"])) == title
}

// documentCover 只接受当前视频的结构化或分享图片，普通站点分享图不覆盖列表封面。
func documentCover(doc *html.Node, base, id, title string) string {
	for _, node := range metadataGraph(doc) {
		if !seriesVideoMetadata(node, base, id, title) {
			continue
		}
		if cover := metadataImage(node, base); cover != "" {
			return cover
		}
	}
	meta := make(map[string]string)
	walk(doc, func(n *html.Node) {
		if n.Data != "meta" {
			return
		}
		property := strings.ToLower(strings.TrimSpace(attr(n, "property")))
		name := strings.ToLower(strings.TrimSpace(attr(n, "name")))
		if property == "" {
			property = name
		}
		if meta[property] == "" {
			meta[property] = strings.TrimSpace(attr(n, "content"))
		}
	})
	// 仅有 og:image/twitter:image 不能证明图片属于当前剧集，可能只是全站默认图。
	kind := strings.ToLower(meta["og:type"])
	sid, _, ok := linkIdentity(meta["og:url"], base)
	if !ok || sid != id || (kind != "video" && !strings.HasPrefix(kind, "video.")) {
		return ""
	}
	for _, key := range []string{"og:image", "twitter:image"} {
		if cover := publicImageURL(meta[key], base); cover != "" {
			return cover
		}
	}
	return ""
}

// hasAttr 判断布尔 HTML 属性是否存在。
func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

// hasClass 按完整类名匹配，避免子串误认布局。
func hasClass(n *html.Node, name string) bool {
	return slices.Contains(strings.Fields(attr(n, "class")), name)
}

// walk 遍历受响应大小限制的 HTML 节点树。
func walk(n *html.Node, fn func(*html.Node)) {
	fn(n)
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		walk(ch, fn)
	}
}

// first 找到第一个符合条件的后代节点。
func first(n *html.Node, predicate func(*html.Node) bool) *html.Node {
	if predicate(n) {
		return n
	}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if found := first(ch, predicate); found != nil {
			return found
		}
	}
	return nil
}

// ancestor 找到符合条件的祖先节点。
func ancestor(n *html.Node, predicate func(*html.Node) bool) *html.Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if predicate(p) {
			return p
		}
	}
	return nil
}

// textContent 提取纯文本，不解释或执行脚本。
func textContent(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	walk(n, func(ch *html.Node) {
		if ch.Type == html.TextNode {
			b.WriteString(ch.Data)
			b.WriteByte(' ')
		}
	})
	return strings.TrimSpace(b.String())
}

// parseDocument 拒绝验证挑战并解析公开 HTML。
func parseDocument(b []byte) (*html.Node, error) {
	doc, err := html.Parse(bytes.NewReader(b))
	if err != nil {
		return nil, failure("HG_HTML_PARSE", "公开页面解析失败")
	}
	if first(doc, func(n *html.Node) bool {
		return attr(n, "id") == "challenge-form" || (n.Data == "title" && strings.Contains(strings.ToLower(textContent(n)), "just a moment"))
	}) != nil {
		return nil, failure("HG_CHALLENGE", "当前线路需要手动完成网站验证")
	}
	return doc, nil
}

// parseEntry 只接受明确标注为线路或地址的 HTTPS 根地址锚点。
func parseEntry(b []byte) ([]string, error) {
	doc, err := parseDocument(b)
	if err != nil {
		return nil, err
	}
	var out []string
	walk(doc, func(n *html.Node) {
		if n.Data != "a" {
			return
		}
		label := strings.ToLower(textContent(n))
		labelled := false
		for _, word := range []string{"地址", "线路", "入口", "访问", "备用", "高速", "huangguo"} {
			if strings.Contains(label, word) {
				labelled = true
				break
			}
		}
		if !labelled {
			return
		}
		u, err := normalizeRoot(attr(n, "href"))
		if err == nil && !slices.Contains(out, u) {
			out = append(out, u)
		}
	})
	return out, nil
}

// seriesIdentity 校验公开目录中的短剧数字标识。
func seriesIdentity(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && positiveID.MatchString(id)
}

// episodeIdentity 验证稳定的站内剧集标识，并保留真实集号。
func episodeIdentity(id string) (string, int, error) {
	p := strings.Split(id, ":")
	if len(p) != 2 || !seriesIdentity(p[0]) || !positiveID.MatchString(p[1]) {
		return "", 0, failure("HG_EPISODE_ID", "分集标识无效")
	}
	n, err := strconv.ParseInt(p[1], 10, 32)
	if err != nil || n <= 0 {
		return "", 0, failure("HG_EPISODE_RANGE", "分集编号超出范围")
	}
	return p[0], int(n), nil
}

// linkIdentity 将同站或官方域名的分集链接转换为站内标识。
func linkIdentity(raw, base string) (string, int, bool) {
	b, _ := url.Parse(base)
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", 0, false
	}
	if u.Host != "" && u.Host != b.Host && u.Host != "huangguoai.com" && u.Host != "www.huangguoai.com" {
		return "", 0, false
	}
	if u.IsAbs() && u.Scheme != "https" {
		return "", 0, false
	}
	if strings.ContainsAny(raw, "\\ \t\r\n\x00\x7f") {
		return "", 0, false
	}
	m := videoPath.FindStringSubmatch(u.Path)
	if len(m) == 0 || !seriesIdentity(m[1]) {
		return "", 0, false
	}
	ep := 1
	if m[2] != "" {
		n, err := strconv.ParseInt(m[2], 10, 32)
		if err != nil {
			return "", 0, false
		}
		ep = int(n)
	}
	return m[1], ep, true
}

// decodeObject 以 json.Number 保留数字身份，不接受布尔值或小数替代整数。
func decodeObject(b []byte) (map[string]any, error) {
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil || out == nil {
		return nil, failure("HG_JSON_PARSE", "公开 JSON 元数据无效")
	}
	return out, nil
}

// stringValue 读取字符串或 JSON 数字字段。
func stringValue(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// initialData 只解析指定脚本节点中的 JSON，并校验请求剧集身份。
func initialData(doc *html.Node, id string, ep int) (map[string]any, error) {
	n := first(doc, func(n *html.Node) bool {
		return n.Data == "script" && attr(n, "id") == "videoInitialData" && attr(n, "type") == "application/json"
	})
	if n == nil {
		return nil, failure("HG_INITIAL_MISSING", "页面没有公开分集元数据")
	}
	b := []byte(textContent(n))
	if len(b) > 1<<20 {
		return nil, failure("HG_INITIAL_LIMIT", "公开分集元数据超过大小限制")
	}
	data, err := decodeObject(b)
	if err != nil {
		return nil, err
	}
	if stringValue(data["id"]) != id || stringValue(data["ep"]) != strconv.Itoa(ep) {
		return nil, failure("HG_INITIAL_IDENTITY", "公开分集元数据与请求不匹配")
	}
	return data, nil
}

// metadataGraph 提取与 UAV 同样接受的 WebPage 或 VideoObject 结构化元数据。
func metadataGraph(doc *html.Node) []map[string]any {
	var out []map[string]any
	walk(doc, func(n *html.Node) {
		if n.Data != "script" || attr(n, "type") != "application/ld+json" {
			return
		}
		var raw any
		if json.Unmarshal([]byte(textContent(n)), &raw) != nil {
			return
		}
		var collect func(any)
		collect = func(v any) {
			switch node := v.(type) {
			case []any:
				for _, child := range node {
					collect(child)
				}
			case map[string]any:
				kind := node["@type"]
				if kind == "WebPage" || kind == "VideoObject" {
					out = append(out, node)
				} else if kinds, ok := kind.([]any); ok {
					for _, k := range kinds {
						if k == "WebPage" || k == "VideoObject" {
							out = append(out, node)
							break
						}
					}
				}
				if graph, ok := node["@graph"]; ok {
					collect(graph)
				}
			}
		}
		collect(raw)
	})
	return out
}

// parseDate 读取上游明确提供的系列更新时间，不用创建时间冒充上新日期。
func parseDate(raw string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
		if at, err := time.ParseInLocation(layout, raw, time.FixedZone("Asia/Shanghai", 8*3600)); err == nil {
			return at
		}
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0).In(time.FixedZone("Asia/Shanghai", 8*3600))
	}
	return time.Time{}
}

// parseDetail 使用真实公开分集锚点生成选集，并删除待播或跨剧链接。
func parseDetail(b []byte, base, id string) (cachedDetail, error) {
	doc, err := parseDocument(b)
	if err != nil {
		return cachedDetail{}, err
	}
	data, err := initialData(doc, id, 1)
	if err != nil {
		return cachedDetail{}, err
	}
	s := hg.Series{ID: id, Title: cleanText(stringValue(data["title"]))}
	if s.Title == "" {
		return cachedDetail{}, failure("HG_SERIES_TITLE", "短剧标题缺失")
	}
	s.CoverURL = metadataImage(data, base)
	if s.CoverURL == "" {
		s.CoverURL = documentCover(doc, base, id, s.Title)
	}
	for _, node := range metadataGraph(doc) {
		if s.Abstract == "" {
			s.Abstract = cleanText(stringValue(node["description"]))
		}
		if s.PublishAt.IsZero() {
			s.PublishAt = parseDate(stringValue(node["dateModified"]))
		}
		if genres, ok := node["genre"].([]any); ok {
			for _, g := range genres {
				if st, ok := g.(string); ok && !slices.Contains(s.Tags, st) {
					s.Tags = append(s.Tags, cleanText(st))
				}
			}
		}
	}
	var eps []hg.Episode
	seen := map[int]bool{}
	walk(doc, func(n *html.Node) {
		if n.Data != "a" || !hasClass(n, "hg-web-play__ep") || !hasAttr(n, "href") || ancestor(n, func(p *html.Node) bool { return hasAttr(p, "data-web-play") }) == nil {
			return
		}
		sid, ep, ok := linkIdentity(attr(n, "href"), base)
		if !ok || sid != id || strconv.Itoa(ep) != attr(n, "data-ep-id") || seen[ep] {
			return
		}
		seen[ep] = true
		eps = append(eps, hg.Episode{ID: id + ":" + strconv.Itoa(ep), Index: ep, Title: fmt.Sprintf("第%d集", ep), CoverURL: s.CoverURL})
	})
	if len(eps) == 0 {
		return cachedDetail{}, failure("HG_EPISODE_EMPTY", "页面没有公开可播放的分集链接")
	}
	if len(eps) > 1000 {
		return cachedDetail{}, failure("HG_EPISODE_LIMIT", "公开分集超过安全上限")
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].Index < eps[j].Index })
	s.EpisodeCount = len(eps)
	log.Printf("黄果：剧集 %s 封面解析完成，已找到=%t", id, s.CoverURL != "")
	return cachedDetail{series: s, episodes: eps, savedAt: time.Now()}, nil
}

// detail 从短期目录缓存读取无敏感元数据，缺失时按候选线路重新解析。
func (c *Client) detail(ctx context.Context, id string) (cachedDetail, error) {
	if err := ctx.Err(); err != nil {
		return cachedDetail{}, err
	}
	if !seriesIdentity(id) {
		return cachedDetail{}, failure("HG_SERIES_ID", "短剧标识无效")
	}
	c.mu.RLock()
	got, ok := c.pages[id]
	revision := c.revision
	c.mu.RUnlock()
	if ok && time.Since(got.savedAt) < 120*time.Second {
		return got, nil
	}
	var result cachedDetail
	err := c.request(ctx, "GET", "/video/"+id+"/", 4<<20, func(b []byte, base string) error { var err error; result, err = parseDetail(b, base, id); return err })
	if err != nil {
		return cachedDetail{}, err
	}
	c.mu.Lock()
	if revision == c.revision {
		if len(c.pages) >= 128 {
			c.pages = make(map[string]cachedDetail)
		}
		c.pages[id] = result
	}
	c.mu.Unlock()
	return result, nil
}

// GetSeries 返回公开系列信息及页面明确暴露的普通封面地址。
func (c *Client) GetSeries(ctx context.Context, id string) (hg.Series, error) {
	d, err := c.detail(ctx, id)
	d.series.Tags = slices.Clone(d.series.Tags)
	return d.series, err
}

// GetSeriesBatch 按已有详情协议读取多个系列，不猜测批量接口。
func (c *Client) GetSeriesBatch(ctx context.Context, ids []string) ([]hg.Series, error) {
	out := make([]hg.Series, 0, len(ids))
	for _, id := range ids {
		s, err := c.GetSeries(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// ListEpisodes 返回真实公开分集的副本，调用方不能改写共享缓存。
func (c *Client) ListEpisodes(ctx context.Context, id string) ([]hg.Episode, error) {
	d, err := c.detail(ctx, id)
	return slices.Clone(d.episodes), err
}

// parseListing 仅解析当前列表区域的 latest 面板，排除搜索建议和推荐浮层。
func parseListing(b []byte, base, nextPath string) ([]hg.Series, bool, error) {
	doc, err := parseDocument(b)
	if err != nil {
		return nil, false, err
	}
	list := first(doc, func(n *html.Node) bool {
		return hasClass(n, "hg-list-page") && ancestor(n, func(p *html.Node) bool { return p.Data == "main" }) != nil
	})
	if list == nil {
		return nil, false, failure("HG_LIST_LAYOUT", "公开短剧列表布局无法识别")
	}
	seen := map[string]bool{}
	var out []hg.Series
	walk(list, func(card *html.Node) {
		if !hasClass(card, "hg-drama-card") {
			return
		}
		grid := ancestor(card, func(n *html.Node) bool { return hasClass(n, "hg-card-grid") })
		if grid == nil {
			return
		}
		panel := attr(grid, "data-channel-panel")
		if panel != "" && panel != "latest" {
			return
		}
		a := first(card, func(n *html.Node) bool { return n.Data == "a" && hasClass(n, "hg-drama-card__cover-link") })
		if a == nil {
			return
		}
		id, _, ok := linkIdentity(attr(a, "href"), base)
		if !ok || seen[id] {
			return
		}
		seen[id] = true
		title := first(card, func(n *html.Node) bool { return hasClass(n, "hg-drama-card__title") })
		// 卡片自身可能提供真实图片，而链接内的 src 仍为占位图；卡片旁的徽标不参与选择。
		cover := imageAttribute(card, base)
		if cover == "" {
			cover = coverFromNode(a, base)
		}
		s := hg.Series{ID: id, Title: cleanText(textContent(title)), CoverURL: cover}
		if at := first(card, func(n *html.Node) bool { return hasAttr(n, "data-ep-at") }); at != nil {
			s.PublishAt = parseDate(attr(at, "data-ep-at"))
		}
		out = append(out, s)
	})
	if len(out) > 100 {
		return nil, false, failure("HG_LIST_LIMIT", "公开列表超过 100 部短剧")
	}
	withCover := 0
	for _, s := range out {
		if s.CoverURL != "" {
			withCover++
		}
	}
	log.Printf("黄果：列表封面解析完成，短剧=%d，有封面=%d", len(out), withCover)
	next := first(doc, func(n *html.Node) bool {
		if n.Data != "a" || ancestor(n, func(p *html.Node) bool { return p.Data == "main" }) == nil {
			return false
		}
		root, _ := url.Parse(base)
		u, err := url.Parse(attr(n, "href"))
		if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return false
		}
		u = root.ResolveReference(u)
		return u.Scheme == "https" && (u.Host == root.Host || u.Host == "huangguoai.com" || u.Host == "www.huangguoai.com") && u.EscapedPath() == nextPath
	})
	return out, next != nil, nil
}

// pageNumber 解析有界分页游标。
func pageNumber(cursor string) (int, error) {
	if cursor == "" {
		return 1, nil
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 1 || n > 100000 {
		return 0, failure("HG_CURSOR", "分页游标无效")
	}
	return n, nil
}

// catalogPath 构造 UAV 确认的公开分类或搜索分页路径。
func catalogPath(path string, page int) string {
	if page <= 1 {
		return path + "/"
	}
	return path + "/" + strconv.Itoa(page) + "/"
}

// listing 通过同一条列表协议读取分类或搜索结果。
func (c *Client) listing(ctx context.Context, path, cursor string) (hg.Page[hg.Series], error) {
	page, err := pageNumber(cursor)
	if err != nil {
		return hg.Page[hg.Series]{}, err
	}
	var out hg.Page[hg.Series]
	err = c.request(ctx, "GET", catalogPath(path, page), 4<<20, func(b []byte, base string) error {
		var err error
		out.Items, out.HasMore, err = parseListing(b, base, catalogPath(path, page+1))
		return err
	})
	if out.HasMore {
		out.Cursor = strconv.Itoa(page + 1)
	}
	return out, err
}

// Discover 映射上游唯一确认的短剧与漫剧类别，推荐入口保持短剧目录语义。
func (c *Client) Discover(ctx context.Context, channel, cursor string) (hg.Page[hg.Series], error) {
	switch channel {
	case "", "推荐", "短剧", "AI短剧", "真人剧":
		return c.listing(ctx, "/ai-duanju", cursor)
	case "漫剧", "AI漫剧":
		return c.listing(ctx, "/ai-manju", cursor)
	}
	return hg.Page[hg.Series]{}, unsupported("CHANNEL")
}

// Search 使用 UAV 的公开搜索路径，不猜测分类搜索参数。
func (c *Client) Search(ctx context.Context, query, cursor string, filter hg.SearchFilter) (hg.Page[hg.Series], error) {
	if filter != hg.SearchAll {
		return hg.Page[hg.Series]{}, unsupported("SEARCH_FILTER")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return c.Discover(ctx, "短剧", cursor)
	}
	if len([]rune(query)) > 200 {
		return hg.Page[hg.Series]{}, failure("HG_SEARCH_LENGTH", "搜索关键词过长")
	}
	return c.listing(ctx, "/search/video/"+url.PathEscape(query), cursor)
}

// Suggest 公开适配器没有搜索建议协议。
func (c *Client) Suggest(context.Context, string) ([]string, error) {
	return nil, unsupported("SUGGEST")
}

// HotSearch 公开适配器没有热搜协议。
func (c *Client) HotSearch(context.Context) (hg.HotSearch, error) {
	return hg.HotSearch{}, unsupported("HOT_SEARCH")
}

// ShortRank 公开列表不能冒充排行榜。
func (c *Client) ShortRank(context.Context, string, string, string) (hg.ShortRankPage, error) {
	return hg.ShortRankPage{}, unsupported("RANK")
}

// ShortFilterPanel 提供已确认的两个目录分类。
func (c *Client) ShortFilterPanel(context.Context, string) ([]hg.FilterRow, error) {
	return []hg.FilterRow{{Key: "category", Name: "分类", Options: []hg.FilterOption{{Name: "短剧", Value: "短剧"}, {Name: "漫剧", Value: "漫剧"}}}}, nil
}

// ShortFilter 只按已确认的类别路径读取，不发送额外筛选参数。
func (c *Client) ShortFilter(ctx context.Context, genre string, selected map[string]string, cursor string) (hg.Page[hg.Series], error) {
	if selected["category"] != "" {
		genre = selected["category"]
	}
	return c.Discover(ctx, genre, cursor)
}

// NewReleases 不将系列更新时间伪装成分集上新日历。
func (c *Client) NewReleases(context.Context, string, string) (hg.NewReleasePage, error) {
	return hg.NewReleasePage{}, unsupported("NEW_RELEASES")
}

// Seasons 公开适配器没有剧季映射协议。
func (c *Client) Seasons(context.Context, string) ([]hg.Season, error) {
	return nil, unsupported("SEASONS")
}

// SeriesRecommend 公开适配器没有相关推荐解析契约。
func (c *Client) SeriesRecommend(context.Context, string) ([]hg.Series, error) {
	return nil, unsupported("RECOMMEND")
}

// Person 公开适配器没有作者详情解析契约。
func (c *Client) Person(context.Context, string) (hg.Person, error) {
	return hg.Person{}, unsupported("PERSON")
}

// PersonWorks 公开适配器没有作者作品解析契约。
func (c *Client) PersonWorks(context.Context, string, string) (hg.Page[hg.Series], error) {
	return hg.Page[hg.Series]{}, unsupported("PERSON_WORKS")
}

// ListDanmaku 公开适配器没有弹幕协议。
func (c *Client) ListDanmaku(context.Context, string, string, int64, string) (hg.DanmakuPage, error) {
	return hg.DanmakuPage{}, unsupported("DANMAKU")
}

// ListEpisodeComments 公开适配器没有分集评论协议。
func (c *Client) ListEpisodeComments(context.Context, string, string, string) (hg.CommentPage, error) {
	return hg.CommentPage{}, unsupported("EPISODE_COMMENTS")
}

// ListEpisodeReplies 公开适配器没有分集回复协议。
func (c *Client) ListEpisodeReplies(context.Context, string, string, string, string) (hg.CommentPage, error) {
	return hg.CommentPage{}, unsupported("EPISODE_REPLIES")
}

// ListSeriesComments 公开适配器没有剧评协议。
func (c *Client) ListSeriesComments(context.Context, string, string) (hg.CommentPage, error) {
	return hg.CommentPage{}, unsupported("SERIES_COMMENTS")
}

// ListSeriesReplies 公开适配器没有剧评回复协议。
func (c *Client) ListSeriesReplies(context.Context, string, string, string) (hg.CommentPage, error) {
	return hg.CommentPage{}, unsupported("SERIES_REPLIES")
}

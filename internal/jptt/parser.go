package jptt

import (
	"bytes"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"douyin/internal/tvbox"
	"golang.org/x/net/html"
)

// card 将稳定代码与当前线路真实发现的详情路径绑定。
type card struct {
	vod          tvbox.Vod // 可直接交给 MyTV UI 的卡片元信息。
	detail       *url.URL  // 来自卡片 href 的实际详情地址。
	titleMissing bool      // 列表缺少标题时允许详情页标题替换代码占位。
}

// detailPage 保存单次页面解析得到的媒体与影片元数据。
type detailPage struct {
	vod   tvbox.Vod // 已合并卡片信息的影片详情。
	media string    // 仅本次播放使用的临时媒体地址。
}

var validCode = regexp.MustCompile(`^[\pL\pN][\pL\pN._-]{0,159}$`) // 稳定 ID 仅保留详情链接最后一个安全路径段。
var yearPattern = regexp.MustCompile(`\b(?:19|20)\d{2}\b`)         // 从发行日期中提取展示年份。

// parseDocument 用标准 HTML 解析器读取离线或网络响应。
func parseDocument(data []byte) (*html.Node, error) {
	n, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, failure("JPTT_HTML_PARSE", "无法解析页面 HTML")
	}
	return n, nil
}

// walk 以前序访问 HTML 节点，不执行页面脚本。
func walk(n *html.Node, visit func(*html.Node)) {
	visit(n)
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		walk(child, visit)
	}
}

// attribute 返回节点上指定属性的原始内容。
func attribute(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// hasClass 按完整类名匹配节点，避免相似类名误命中。
func hasClass(n *html.Node, class string) bool {
	for _, v := range strings.Fields(attribute(n, "class")) {
		if v == class {
			return true
		}
	}
	return false
}

// nodeText 提取并折叠节点内可展示的中文或英文文本。
func nodeText(n *html.Node) string {
	var out strings.Builder
	walk(n, func(child *html.Node) {
		if child.Type == html.TextNode {
			out.WriteString(child.Data)
			out.WriteByte(' ')
		}
	})
	return strings.Join(strings.Fields(out.String()), " ")
}

// firstNode 返回第一个满足页面选择条件的后代。
func firstNode(root *html.Node, match func(*html.Node) bool) *html.Node {
	var found *html.Node
	walk(root, func(n *html.Node) {
		if found == nil && n.Type == html.ElementNode && match(n) {
			found = n
		}
	})
	return found
}

// firstVideoSource 在整个页面中查找视频下的首个有效媒体属性，避免预览遮蔽主视频。
func firstVideoSource(root *html.Node, key string) *html.Node {
	return firstNode(root, func(n *html.Node) bool {
		if n.Data != "source" || strings.TrimSpace(attribute(n, key)) == "" {
			return false
		}
		for parent := n.Parent; parent != nil; parent = parent.Parent {
			if parent.Type == html.ElementNode && parent.Data == "video" {
				return true
			}
		}
		return false
	})
}

// resolvePublic 将实际页面给出的相对地址统一为公开 HTTPS 地址。
func resolvePublic(base *url.URL, raw string) *url.URL {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	u = base.ResolveReference(u)
	if !publicURL(u) {
		return nil
	}
	return u
}

// codeFromURL 从已验证的详情地址提取不随访问线路改变的稳定代码。
func codeFromURL(u *url.URL) string {
	code := path.Base(strings.TrimRight(u.Path, "/"))
	if !validCode.MatchString(code) || code == "." || code == ".." {
		return ""
	}
	return code
}

// parseCards 按 v2 的 oneVideo 卡片及字段优先级解析列表。
func parseCards(data []byte, base *url.URL, page int) ([]card, int, bool, error) {
	root, err := parseDocument(data)
	if err != nil {
		return nil, 0, false, err
	}
	var cards []card
	cardCount := 0
	seen := make(map[string]bool)
	walk(root, func(n *html.Node) {
		if n.Type != html.ElementNode || !hasClass(n, "oneVideo") {
			return
		}
		cardCount++
		link := firstNode(n, func(e *html.Node) bool { return e.Data == "a" && attribute(e, "href") != "" })
		if link == nil {
			return
		}
		detail := resolvePublic(base, attribute(link, "href"))
		if detail == nil || origin(detail) != origin(base) {
			return
		}
		code := codeFromURL(detail)
		if code == "" || seen[code] {
			return
		}
		image := firstNode(n, func(e *html.Node) bool { return hasClass(e, "card-img-top") })
		if image == nil {
			image = firstNode(n, func(e *html.Node) bool { return e.Data == "img" })
		}
		title := ""
		if image != nil {
			title = strings.Join(strings.Fields(attribute(image, "alt")), " ")
		}
		if title == "" {
			if fallback := firstNode(n, func(e *html.Node) bool { return e.Data == "img" && strings.TrimSpace(attribute(e, "alt")) != "" }); fallback != nil {
				title = strings.Join(strings.Fields(attribute(fallback, "alt")), " ")
			}
		}
		titleMissing := title == ""
		if titleMissing {
			// v2 接受空标题，列表用稳定代码显示，详情仍可用页面标题补全。
			title = code
		}
		vod := tvbox.Vod{SiteKey: "jptt", SiteName: "JPTTVideo", ID: code, Title: title}
		if image != nil {
			if cover := resolvePublic(base, attribute(image, "src")); cover != nil {
				vod.CoverURL = cover.String()
			}
		}
		var duration, views string
		if e := firstNode(n, func(e *html.Node) bool { return hasClass(e, "p_duration") }); e != nil {
			duration = nodeText(e)
		}
		if e := firstNode(n, func(e *html.Node) bool { return hasClass(e, "p_views") }); e != nil {
			views = nodeText(e)
		}
		if views == "" {
			if e := firstNode(n, func(e *html.Node) bool { return hasClass(e, "views") }); e != nil {
				views = nodeText(e)
			}
		}
		vod.Remarks = strings.Trim(strings.Join([]string{duration, views}, " · "), " ·")
		cards = append(cards, card{vod: vod, detail: detail, titleMissing: titleMissing})
		seen[code] = true
	})
	if len(cards) == 0 {
		if cardCount > 0 || !explicitEmpty(root) {
			return nil, 0, false, failure("JPTT_LIST_PARSE", "页面未包含可识别的视频卡片或明确空结果")
		}
		return cards, page, false, nil
	}
	maxPage := page
	walk(root, func(n *html.Node) {
		if n.Type != html.ElementNode || n.Data != "a" {
			return
		}
		u := resolvePublic(base, attribute(n, "href"))
		if u == nil || origin(u) != origin(base) || u.Path != "/cn/search" {
			return
		}
		idx, err := strconv.Atoi(u.Query().Get("idx"))
		if err == nil && idx > maxPage && idx <= 100000 {
			maxPage = idx
		}
	})
	hasMore := maxPage > page || len(cards) >= pageSize
	if maxPage == page && hasMore {
		maxPage = 0
	}
	return cards, maxPage, hasMore, nil
}

// explicitEmpty 只接受页面明确声明的无视频结果，避免模板变化静默消失。
func explicitEmpty(root *html.Node) bool {
	text := strings.ToLower(nodeText(root))
	for _, marker := range []string{"没有找到相关视频", "未找到相关视频", "暂无视频", "没有搜索结果", "no videos found", "no results found"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// parseDetail 按 v2 字段优先级解析媒体和海报，并保留列表标题。
func parseDetail(data []byte, base *url.URL, source card) (*detailPage, error) {
	if codeFromURL(base) != source.vod.ID {
		return nil, failure("JPTT_DETAIL_IDENTITY", "详情页面标识与所选视频不一致")
	}
	root, err := parseDocument(data)
	if err != nil {
		return nil, err
	}
	video := firstNode(root, func(n *html.Node) bool { return n.Data == "video" })
	if video == nil {
		return nil, failure("JPTT_DETAIL_PARSE", "详情页面没有可识别的视频播放器")
	}
	// v2 的选择器覆盖所有 video，后置主视频的 data-src 优先于前置预览 src。
	dataSource := firstVideoSource(root, "data-src")
	mediaRaw := ""
	if dataSource != nil {
		mediaRaw = attribute(dataSource, "data-src")
	}
	if mediaRaw == "" {
		if n := firstVideoSource(root, "src"); n != nil {
			mediaRaw = attribute(n, "src")
		}
	}
	if mediaRaw == "" {
		return nil, failure("JPTT_MEDIA_MISSING", "详情页面缺少媒体地址")
	}
	media := resolvePublic(base, mediaRaw)
	if media == nil {
		return nil, failure("JPTT_MEDIA_URL", "媒体地址不是公开 HTTPS 地址")
	}
	vod := source.vod
	if vod.Title == "" || source.titleMissing {
		if n := firstNode(root, func(n *html.Node) bool { return n.Data == "title" }); n != nil {
			vod.Title = nodeText(n)
		}
	}
	if vod.Title == "" {
		vod.Title = vod.ID
	}
	coverRaw := attribute(video, "poster")
	if strings.TrimSpace(coverRaw) == "" {
		if n := firstNode(root, func(n *html.Node) bool {
			return hasClass(n, "card-img-top") && strings.TrimSpace(attribute(n, "src")) != ""
		}); n != nil {
			coverRaw = attribute(n, "src")
		}
	}
	if strings.TrimSpace(coverRaw) == "" && dataSource != nil {
		coverRaw = attribute(dataSource, "data-poster")
	}
	if cover := resolvePublic(base, coverRaw); cover != nil {
		vod.CoverURL = cover.String()
	}
	if n := firstNode(root, func(n *html.Node) bool {
		return n.Data == "meta" && strings.EqualFold(attribute(n, "name"), "description")
	}); n != nil {
		vod.Content = strings.TrimSpace(attribute(n, "content"))
	}
	var tags []string
	walk(root, func(n *html.Node) {
		if n.Type != html.ElementNode || n.Data != "a" {
			return
		}
		for p := n.Parent; p != nil; p = p.Parent {
			if hasClass(p, "tag") || hasClass(p, "tags") || hasClass(p, "video-tags") || hasClass(p, "keywords") {
				if text := nodeText(n); text != "" {
					tags = append(tags, text)
				}
				break
			}
		}
	})
	vod.TypeName = strings.Join(tags, " / ")
	if n := firstNode(root, func(n *html.Node) bool {
		return (hasClass(n, "publisher") || hasClass(n, "studio") || hasClass(n, "producer")) && nodeText(n) != ""
	}); n != nil {
		vod.Director = nodeText(n)
	}
	if n := firstNode(root, func(n *html.Node) bool {
		return hasClass(n, "p_date") || hasClass(n, "date") || hasClass(n, "publish-date")
	}); n != nil {
		date := nodeText(n)
		vod.Year = yearPattern.FindString(date)
		if date != "" {
			vod.Remarks = date
		}
	}
	return &detailPage{vod: vod, media: media.String()}, nil
}

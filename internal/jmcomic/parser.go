package jmcomic

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// visit 按文档顺序遍历静态 HTML，不执行任何脚本。
func visit(n *html.Node, fn func(*html.Node)) {
	fn(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		visit(c, fn)
	}
}

// attr 返回节点的指定属性。
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// nodeText 提取节点内可见文字。
func nodeText(n *html.Node) string {
	var b strings.Builder
	visit(n, func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			b.WriteByte(' ')
		}
	})
	return strings.Join(strings.Fields(b.String()), " ")
}

// absolute 使用响应最终地址解析相对资源地址。
func absolute(base *url.URL, raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || raw == "" {
		return ""
	}
	u = base.ResolveReference(u)
	if !publicURL(u) {
		return ""
	}
	return u.String()
}

// document 解开上游可选的 Base64 包装后解析静态文档。
func document(b []byte) (*html.Node, []byte, error) {
	if m := regexp.MustCompile(`base64DecodeUtf8\(\s*["']([A-Za-z0-9+/=]+)["']\s*\)`).FindSubmatch(b); len(m) > 0 {
		decoded, err := base64.StdEncoding.DecodeString(string(m[1]))
		if err != nil {
			return nil, nil, failure("JM_HTML_BASE64", "作品页面包装解码失败")
		}
		b = decoded
	}
	n, err := html.Parse(bytes.NewReader(b))
	if err != nil {
		return nil, nil, failure("JM_HTML_DOCUMENT", "页面内容无法解析")
	}
	return n, b, nil
}

// albumID 从作品链接中取编号。
func albumID(raw string) string {
	m := regexp.MustCompile(`/album/([0-9]+)(?:/|$|\?)`).FindStringSubmatch(raw)
	if len(m) > 1 {
		return m[1]
	}
	return ""
}

// parsePage 解析作品卡片和实际分页，验证页不会伪装空结果。
func parsePage(b []byte, base *url.URL, number int) (Page, error) {
	n, b, err := document(b)
	if err != nil {
		return Page{}, err
	}
	// 上游先检查搜索错误，推荐链接不能把错误页伪装成成功。
	var searchError bool
	visit(n, func(v *html.Node) {
		if v.Type == html.ElementNode && v.Data == "fieldset" {
			visit(v, func(child *html.Node) {
				if child.Data == "legend" && nodeText(child) != "" {
					searchError = true
				}
			})
		}
	})
	if searchError {
		return Page{}, failure("JM_LIST_SEARCH_ERROR", "站点拒绝搜索条件，请调整关键词后重试")
	}
	if challengePage(n) {
		return Page{}, failure("JM_LIST_CHALLENGE", "当前地址返回访问验证页，请在浏览器完成验证或切换线路")
	}
	// 优先保留主内容区域，后续搜索缩减不会跨到独立推荐侧栏。
	var main *html.Node
	visit(n, func(v *html.Node) {
		if main == nil && v.Type == html.ElementNode && v.Data == "main" {
			main = v
		}
	})
	if main != nil {
		n = main
		var out bytes.Buffer
		_ = html.Render(&out, n)
		b = out.Bytes()
	}
	isSearch := strings.HasPrefix(base.Path, "/search/photos")
	if isSearch {
		// 对应上游 shorten_for：只解析 well well-sm 起至结果区末尾 row 的片段。
		region := regexp.MustCompile(`(?s)<div\b[^>]*class=["']well well-sm["'][^>]*>(.*)<div\b[^>]*class=["']row["'][^>]*>`).FindSubmatch(b)
		if len(region) < 2 {
			return Page{}, failure("JM_LIST_PARSE", "当前地址未返回可识别的搜索结果区域，请切换内容地址")
		}
		n, b, err = document(region[1])
		if err != nil {
			return Page{}, err
		}
	}
	p := Page{Number: number}
	seen := map[string]bool{}
	maxPage := number
	recognized := false
	if m := regexp.MustCompile(`class=["'][^"']*text-white[^"']*["'][^>]*>\s*([0-9]+)\+?\s*</span>\s*(?:A漫|搜索結果|搜尋結果)`).FindSubmatch(b); len(m) > 1 {
		p.Total, _ = strconv.Atoi(string(m[1]))
		recognized = true
		p.TotalPages = (p.Total + 79) / 80
		// 明确的零结果不包含页面其他推荐卡片和推荐分页。
		if p.Total == 0 {
			return p, nil
		}
	}
	visit(n, func(v *html.Node) {
		if v.Type != html.ElementNode {
			return
		}
		if hasClass(v, "well-sm") {
			recognized = true
		}
		if v.Data != "a" {
			return
		}
		for parent := v.Parent; parent != nil; parent = parent.Parent {
			if parent.Data == "aside" {
				return
			}
		}
		href := attr(v, "href")
		u, err := url.Parse(href)
		if err == nil && sameResultPath(base, u) {
			if pg, err := strconv.Atoi(u.Query().Get("page")); err == nil {
				maxPage = max(maxPage, pg)
				if pg == number+1 || attr(v, "rel") == "next" && pg > number {
					p.HasMore = true
				}
			}
		}
		id := albumID(href)
		if id == "" || seen[id] {
			return
		}
		if !resultCard(v, isSearch) {
			return
		}
		a := Album{ID: id, Title: strings.TrimSpace(attr(v, "title"))}
		visit(v, func(im *html.Node) {
			if im.Type != html.ElementNode || im.Data != "img" {
				return
			}
			if a.Title == "" {
				a.Title = attr(im, "title")
				if a.Title == "" {
					a.Title = attr(im, "alt")
				}
			}
			raw := attr(im, "data-original")
			if raw == "" {
				raw = attr(im, "data-src")
			}
			if raw == "" {
				raw = attr(im, "src")
			}
			if a.Cover == "" {
				a.Cover = absolute(base, raw)
			}
		})
		if a.Title == "" {
			a.Title = nodeText(v)
		}
		if a.Title == "" {
			return
		}
		seen[id] = true
		p.Items = append(p.Items, a)
	})
	if len(p.Items) == 0 {
		if !recognized {
			return Page{}, failure("JM_LIST_PARSE", "当前地址未返回可识别的漫画列表，请切换内容地址")
		}
		if p.Total > 0 {
			return Page{}, failure("JM_LIST_ITEMS", "列表声明存在作品但未能解析卡片")
		}
	}
	if p.TotalPages == 0 && maxPage > number {
		p.TotalPages = maxPage
	}
	if p.TotalPages > number {
		p.HasMore = true
	}
	return p, nil
}

// challengePage 识别明确验证状态，后台检测脚本不代表页面被阻断。
func challengePage(n *html.Node) bool {
	blocked := false
	challengeScript := regexp.MustCompile(`(?i)/cdn-cgi/challenge-platform/(?:[a-z0-9_-]+/)*orchestrate/`)
	visit(n, func(v *html.Node) {
		if v.Type != html.ElementNode {
			return
		}
		id := strings.ToLower(attr(v, "id"))
		if id == "challenge-form" || id == "cf-challenge-running" || hasClass(v, "g-recaptcha") || hasClass(v, "h-captcha") {
			blocked = true
		}
		// JSD 会注入正常结果页；仅在脚本节点识别阻断验证入口，不扫描整页通用标记。
		if v.Data == "script" && challengeScript.MatchString(attr(v, "src")+" "+nodeText(v)) {
			blocked = true
		}
		if v.Data == "title" || v.Data == "h1" || v.Data == "h2" {
			text := strings.ToLower(nodeText(v))
			if strings.Contains(text, "cloudflare") && strings.Contains(text, "challenge") || strings.Contains(text, "restricted access") || strings.Contains(text, "just a moment") || strings.Contains(text, "verify you are human") {
				blocked = true
			}
		}
	})
	return blocked
}

// sameResultPath 仅允许同域、同列表路径且筛选条件不冲突的分页链接。
func sameResultPath(base, reference *url.URL) bool {
	target := base.ResolveReference(reference)
	if target.Scheme != base.Scheme || target.Host != base.Host || strings.TrimRight(target.Path, "/") != strings.TrimRight(base.Path, "/") {
		return false
	}
	for _, key := range []string{"search_query", "main_tag", "o", "t"} {
		if target.Query().Has(key) && base.Query().Has(key) && target.Query().Get(key) != base.Query().Get(key) {
			return false
		}
	}
	return true
}

// hasClass 按独立类名识别上游卡片标记，避免子串误匹配。
func hasClass(n *html.Node, name string) bool {
	for _, class := range strings.Fields(attr(n, "class")) {
		if class == name {
			return true
		}
	}
	return false
}

// resultCard 要求作品图片、对应标签结构及独立卡片容器，不接受任意作品链接。
func resultCard(link *html.Node, search bool) bool {
	// 先核对完整祖先链，不能因内层卡片已有标签而跳过外层推荐或导航容器。
	for parent := link.Parent; parent != nil; parent = parent.Parent {
		if parent.Data == "nav" || parent.Data == "aside" {
			return false
		}
	}
	hasImage := false
	visit(link, func(v *html.Node) {
		if v.Type == html.ElementNode && v.Data == "img" {
			hasImage = true
		}
	})
	if !hasImage {
		return false
	}
	for container := link.Parent; container != nil; container = container.Parent {
		if container.Data == "nav" || container.Data == "aside" {
			return false
		}
		ids := map[string]bool{}
		tags, love, clearfix := false, false, false
		visit(container, func(v *html.Node) {
			if v.Type != html.ElementNode {
				return
			}
			if v.Data == "a" {
				if id := albumID(attr(v, "href")); id != "" {
					ids[id] = true
				}
			}
			tags = tags || hasClass(v, "tags")
			love = love || hasClass(v, "label-loveicon")
			clearfix = clearfix || hasClass(v, "clearfix")
		})
		if len(ids) > 1 {
			return false
		}
		if search && tags || !search && love && clearfix {
			return true
		}
	}
	return false
}

// albumCover 只接受上游媒体路径中归属于当前作品的封面。
func albumCover(base *url.URL, raw, id string) string {
	resolved := absolute(base, raw)
	u, err := url.Parse(resolved)
	if err != nil || resolved == "" {
		return ""
	}
	// 上游格式为作品编号加可选尺寸后缀，避免推荐图、站点分享图和占位图串入书架。
	pattern := `^/media/albums/` + regexp.QuoteMeta(id) + `(?:_[0-9]+x[0-9]+)?\.jpg$`
	if !regexp.MustCompile(pattern).MatchString(u.Path) {
		return ""
	}
	return resolved
}

// parseAlbum 解析作品身份、封面、作者与有序章节。
func parseAlbum(b []byte, base *url.URL, expected string) (Album, error) {
	n, b, err := document(b)
	if err != nil {
		return Album{}, err
	}
	a := Album{ID: expected}
	seen := map[string]bool{}
	metaCover := ""
	if m := regexp.MustCompile(`(?:：|:)\s*JM([0-9]+)`).FindSubmatch(b); len(m) > 1 {
		a.ID = string(m[1])
	}
	if a.ID == "" {
		a.ID = albumID(base.Path)
	}
	if expected != "" && a.ID != expected {
		return Album{}, failure("JM_ALBUM_MISMATCH", "返回的作品编号与请求不一致")
	}
	visit(n, func(v *html.Node) {
		if v.Type != html.ElementNode {
			return
		}
		if attr(v, "id") == "book-name" {
			a.Title = nodeText(v)
		}
		if v.Data == "img" && a.Cover == "" {
			// 逐个核对候选归属，懒加载占位属性无效时继续尝试真实图片地址。
			for _, key := range []string{"data-original", "data-src", "src"} {
				if cover := albumCover(base, attr(v, key), a.ID); cover != "" {
					a.Cover = cover
					break
				}
			}
		}
		if v.Data == "meta" {
			switch attr(v, "property") {
			case "og:image":
				if metaCover == "" {
					metaCover = albumCover(base, attr(v, "content"), a.ID)
				}
			case "og:description":
				a.Description = attr(v, "content")
			}
		}
		if v.Data == "h2" && strings.Contains(nodeText(v), "述") && a.Description == "" {
			a.Description = nodeText(v)
		}
		if kind := attr(v, "data-type"); kind == "author" || kind == "tags" {
			visit(v, func(c *html.Node) {
				if c.Data == "a" && c.Type == html.ElementNode {
					text := nodeText(c)
					if text != "" {
						if kind == "author" {
							a.Authors = append(a.Authors, text)
						} else {
							a.Tags = append(a.Tags, text)
						}
					}
				}
			})
		}
		id := attr(v, "data-album")
		if !validID(id) || seen[id] {
			return
		}
		text := nodeText(v)
		num := len(a.Chapters) + 1
		if m := regexp.MustCompile(`第\s*([0-9]+)\s*[话話]`).FindStringSubmatch(text); len(m) > 1 {
			num, _ = strconv.Atoi(m[1])
		} else {
			return
		}
		seen[id] = true
		a.Chapters = append(a.Chapters, Chapter{ID: id, Title: text, Number: num})
	})
	if a.Title == "" || !validID(a.ID) {
		return Album{}, failure("JM_ALBUM_PARSE", "未能识别漫画详情，请检查访问地址或重试")
	}
	// 元数据只在页面没有有效主图时兜底，不受节点出现顺序影响。
	if a.Cover == "" {
		a.Cover = metaCover
	}
	if len(a.Chapters) == 0 {
		a.Chapters = []Chapter{{ID: a.ID, Title: "第1话", Number: 1}}
	}
	sort.SliceStable(a.Chapters, func(i, j int) bool { return a.Chapters[i].Number < a.Chapters[j].Number })
	return a, nil
}

// scriptValue 仅提取上游规定的简单变量值，不求值 JavaScript。
func scriptValue(b []byte, key string) string {
	m := regexp.MustCompile(`(?:var|let|const)\s+` + regexp.QuoteMeta(key) + `\s*=\s*([^;]+);`).FindSubmatch(b)
	if len(m) > 1 {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

// parsePhoto 按 page_arr 顺序创建带完整还原条件的正文图片。
func parsePhoto(b []byte, base *url.URL, expected string) (Photo, error) {
	n, b, err := document(b)
	if err != nil {
		return Photo{}, err
	}
	p := Photo{ChapterID: expected}
	origin := ""
	actual := ""
	visit(n, func(v *html.Node) {
		if v.Type != html.ElementNode {
			return
		}
		if v.Data == "title" {
			p.Title = strings.TrimSpace(strings.SplitN(nodeText(v), "|", 2)[0])
		}
		if v.Data == "meta" && attr(v, "property") == "og:url" {
			m := regexp.MustCompile(`/photo/([0-9]+)`).FindStringSubmatch(attr(v, "content"))
			if len(m) > 1 {
				actual = m[1]
			}
		}
		if v.Data == "img" {
			raw := attr(v, "data-original")
			if !strings.HasPrefix(attr(v, "id"), "album_photo") || attr(v, "data-page") != "0" {
				raw = ""
			}
			if raw == "" && strings.Contains(attr(v, "src"), "/media/albums/blank") {
				raw = attr(v, "src")
			}
			if raw != "" && origin == "" {
				u, err := url.Parse(absolute(base, raw))
				if err == nil && u.Host != "" {
					origin = u.Scheme + "://" + u.Host
				}
			}
		}
	})
	if actual != "" && actual != expected {
		return Photo{}, failure("JM_PHOTO_MISMATCH", "返回的章节编号与请求不一致")
	}
	scramble, err := strconv.Atoi(scriptValue(b, "scramble_id"))
	if err != nil || scramble < 0 {
		return Photo{}, failure("JM_PHOTO_SCRAMBLE", "章节缺少图片还原参数")
	}
	var names []string
	if err = json.Unmarshal([]byte(scriptValue(b, "page_arr")), &names); err != nil || len(names) == 0 || len(names) > 5000 {
		return Photo{}, failure("JM_PHOTO_PAGES", "章节图片列表缺失或格式无效")
	}
	if origin == "" {
		return Photo{}, failure("JM_PHOTO_ORIGIN", "章节缺少正文图片域名")
	}
	p.AlbumID = scriptValue(b, "series_id")
	if p.AlbumID == "0" || p.AlbumID == "" {
		p.AlbumID = expected
	}
	if !validID(p.AlbumID) {
		return Photo{}, failure("JM_PHOTO_ALBUM", "章节所属作品编号无效")
	}
	for _, name := range names {
		if name == "" || path.Base(name) != name || strings.ContainsAny(name, "\\?#") {
			return Photo{}, failure("JM_PHOTO_FILENAME", "章节图片文件名无效")
		}
		p.Images = append(p.Images, Image{URL: origin + "/media/photos/" + expected + "/" + url.PathEscape(name), Filename: name, ChapterID: expected, ScrambleID: scramble})
	}
	return p, nil
}

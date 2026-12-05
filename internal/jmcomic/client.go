package jmcomic

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client 独占可原子替换的路由会话。
type Client struct {
	mu     sync.RWMutex  // 保护配置及当前会话。
	cfg    Config        // 已完整校验的配置。
	active *session      // 当前不可变路由会话。
	decode chan struct{} // 限制正文全尺寸解码并发。
}

// session 将并发请求与各自的线路和 Cookie 隔离。
type session struct {
	mu     sync.RWMutex  // 保护入口最终根地址和初始化标记。
	entry  chan struct{} // 入口初始化的可取消等待队列。
	client *http.Client  // 独立 Cookie 容器的客户端。
	base   string        // 入口重定向后的内容根地址。
	shunt  int           // 本会话分流编号。
	ready  bool          // 是否已访问入口并取得 Cookie。
}

// shuntRequestKey 只标记内容请求，正文 CDN 重定向不继承分流参数。
type shuntRequestKey struct{}

// publicTransport 校验每次实际请求的公网目标。
type publicTransport struct {
	base http.RoundTripper /* 实际 HTTP 传输。 */
}

// RoundTrip 拒绝解析到本机、私网或链路地址的目标。
func (t publicTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !publicURL(r.URL) {
		return nil, failure("JM_TARGET_URL", "请求目标必须是公网 HTTPS 地址")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(r.Context(), r.URL.Hostname())
	if err != nil || len(ips) == 0 {
		return nil, failure("JM_TARGET_DNS", "无法解析访问地址，请切换线路重试")
	}
	for _, ip := range ips {
		if !publicIP(ip.IP) {
			return nil, failure("JM_TARGET_PRIVATE", "目标域名解析到非公网地址")
		}
	}
	return t.base.RoundTrip(r)
}

// publicIP 判断解析结果是否为可访问的公网地址。
func publicIP(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified()
}

// publicURL 判断 URL 的协议、认证信息和主机是否合法。
func publicURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.Fragment != "" {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip := net.ParseIP(h); ip != nil {
		return publicIP(ip)
	}
	return strings.Contains(h, ".") && !strings.HasSuffix(h, ".localhost") && !strings.HasSuffix(h, ".local") && !strings.ContainsAny(h, " \\/")
}

// normalizeConfig 先验证整组配置，防止表单半更新。
func normalizeConfig(cfg Config) (Config, error) {
	if len(cfg.Routes) == 0 {
		cfg.Routes = DefaultRoutes()
	} else {
		cfg.Routes = slices.Clone(cfg.Routes)
	}
	seen := map[string]bool{}
	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		r.Name = strings.TrimSpace(r.Name)
		u, err := url.Parse(strings.TrimSpace(r.URL))
		if err != nil || !publicURL(u) || u.RawQuery != "" || u.ForceQuery || (u.Path != "" && u.Path != "/") {
			return Config{}, failure("JM_ROUTE_URL", "访问地址必须是无路径、查询参数和认证信息的公网 HTTPS 根地址")
		}
		u.Path = ""
		u.Host = strings.ToLower(u.Host)
		r.URL = u.String()
		if r.Name == "" {
			return Config{}, failure("JM_ROUTE_NAME", "请填写访问地址名称")
		}
		if seen[r.URL] {
			return Config{}, failure("JM_ROUTE_DUPLICATE", "访问地址不能重复")
		}
		seen[r.URL] = true
	}
	if cfg.CurrentURL == "" {
		cfg.CurrentURL = cfg.Routes[0].URL
	}
	cfg.CurrentURL = strings.TrimRight(strings.TrimSpace(cfg.CurrentURL), "/")
	if !seen[cfg.CurrentURL] {
		return Config{}, failure("JM_ROUTE_CURRENT", "当前访问地址不在候选列表中")
	}
	if cfg.Shunt == 0 {
		cfg.Shunt = 1
	}
	if cfg.Shunt < 1 || cfg.Shunt > 4 {
		return Config{}, failure("JM_ROUTE_SHUNT", "分流线路只能选择一至四")
	}
	return cfg, nil
}

// New 创建客户端但不发起站点请求。
func New(cfg Config) (*Client, error) {
	cfg, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	c := &Client{decode: make(chan struct{}, 2)}
	c.apply(cfg)
	return c, nil
}

// apply 使用新的 Cookie 容器建立会话，使切换不会污染旧请求。
func (c *Client) apply(cfg Config) {
	h := http.Client{Timeout: 25 * time.Second}
	if cfg.HTTPClient != nil {
		h = *cfg.HTTPClient
	} else {
		h.Transport = publicTransport{base: http.DefaultTransport}
	}
	if h.Timeout == 0 {
		h.Timeout = 25 * time.Second
	}
	h.Jar, _ = cookiejar.New(nil)
	h.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 6 {
			return failure("JM_REDIRECT_LIMIT", "访问地址重定向过多，请更换地址")
		}
		if !publicURL(r.URL) {
			return failure("JM_REDIRECT_TARGET", "访问地址重定向到无效目标")
		}
		if cfg.Shunt > 1 && r.Context().Value(shuntRequestKey{}) == true {
			q := r.URL.Query()
			q.Set("shunt", strconv.Itoa(cfg.Shunt))
			r.URL.RawQuery = q.Encode()
		}
		return nil
	}
	c.cfg = cfg
	c.active = &session{client: &h, base: cfg.CurrentURL, shunt: cfg.Shunt, entry: make(chan struct{}, 1)}
}

// Configuration 返回当前配置副本。
func (c *Client) Configuration() Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cfg := c.cfg
	cfg.Routes = slices.Clone(cfg.Routes)
	return cfg
}

// SetRoutes 仅在所有输入合法后替换客户端配置。
func (c *Client) SetRoutes(routes []Route, current string, shunt int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg := c.cfg
	cfg.Routes = routes
	cfg.CurrentURL = current
	cfg.Shunt = shunt
	valid, err := normalizeConfig(cfg)
	if err != nil {
		return err
	}
	c.apply(valid)
	log.Printf("JMComic：已切换访问地址 %s，分流线路 %d", valid.CurrentURL, valid.Shunt)
	return nil
}

// snapshot 捕获当前请求所属的会话。
func (c *Client) snapshot() *session { c.mu.RLock(); defer c.mu.RUnlock(); return c.active }

// requestContextError 统一把超时变为中文错误码，保留主动取消的控制流含义。
func requestContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return failure("JM_REQUEST_TIMEOUT", "漫画请求超时，请重试或切换访问线路")
	}
	return err
}

// fetch 获取有界响应且不把原始页面或敏感 URL 放进错误信息。
func (s *session) fetch(ctx context.Context, raw string, limit int64, referer string) ([]byte, *url.URL, error) {
	if ctx.Err() != nil {
		return nil, nil, requestContextError(ctx.Err())
	}
	u, err := url.Parse(raw)
	if err != nil || !publicURL(u) {
		return nil, nil, failure("JM_REQUEST_URL", "无法请求该资源地址")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, failure("JM_REQUEST_CREATE", "无法建立资源请求")
	}
	r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36")
	r.Header.Set("Referer", referer)
	resp, err := s.client.Do(r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, requestContextError(ctx.Err())
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, requestContextError(err)
		}
		var specific *Error
		if errors.As(err, &specific) {
			return nil, nil, specific
		}
		return nil, nil, failure("JM_REQUEST_NETWORK", "网络请求失败，请切换地址或分流后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("JMComic：请求失败，状态码 %d", resp.StatusCode)
		return nil, nil, failure("JM_REQUEST_STATUS", "站点返回异常状态 "+strconv.Itoa(resp.StatusCode)+"，请重试或切换线路")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, requestContextError(ctx.Err())
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, requestContextError(err)
		}
		return nil, nil, failure("JM_RESPONSE_READ", "读取资源响应失败")
	}
	if int64(len(b)) > limit {
		return nil, nil, failure("JM_RESPONSE_LIMIT", "资源大小超过允许范围")
	}
	return b, resp.Request.URL, nil
}

// origin 初始化所选分流入口并在锁内取得最终来源快照。
func (s *session) origin(ctx context.Context) (string, error) {
	if ctx.Err() != nil {
		return "", requestContextError(ctx.Err())
	}
	s.mu.RLock()
	base, ready := s.base, s.ready
	s.mu.RUnlock()
	if ready {
		return base, nil
	}
	select {
	case s.entry <- struct{}{}:
		defer func() { <-s.entry }()
	case <-ctx.Done():
		return "", requestContextError(ctx.Err())
	}
	s.mu.RLock()
	base, ready = s.base, s.ready
	s.mu.RUnlock()
	if !ready {
		entry := base + "/"
		if s.shunt > 1 {
			entry += "?shunt=" + strconv.Itoa(s.shunt)
		}
		_, u, err := s.fetch(context.WithValue(ctx, shuntRequestKey{}, true), entry, 6<<20, base+"/")
		if err != nil {
			return "", err
		}
		base = u.Scheme + "://" + u.Host
		s.mu.Lock()
		s.base = base
		s.ready = true
		s.mu.Unlock()
	}
	return base, nil
}

// content 初始化入口后，在最终内容根拼接页面与分流参数。
func (s *session) content(ctx context.Context, path string, q url.Values) ([]byte, *url.URL, error) {
	base, err := s.origin(ctx)
	if err != nil {
		return nil, nil, err
	}
	if s.shunt > 1 {
		q.Set("shunt", strconv.Itoa(s.shunt))
	}
	return s.fetch(context.WithValue(ctx, shuntRequestKey{}, true), base+path+"?"+q.Encode(), 6<<20, base+"/")
}

// validID 防止作品编号进入路径后改变请求含义。
func validID(id string) bool { return regexp.MustCompile(`^[0-9]{1,18}$`).MatchString(id) }

// List 按上游契约统一加载浏览与高级搜索分页。
func (c *Client) List(ctx context.Context, q Query) (Page, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Order == "" {
		q.Order = "mr"
	}
	if q.Time == "" {
		q.Time = "a"
	}
	if q.Category == "" {
		q.Category = "0"
	}
	if q.MainTag < 0 || q.MainTag > 4 {
		return Page{}, failure("JM_QUERY_SCOPE", "搜索范围无效")
	}
	if !slices.Contains([]string{"mr", "mv", "mp", "tf", "tr", "md"}, q.Order) {
		return Page{}, failure("JM_QUERY_ORDER", "排序条件无效")
	}
	if !slices.Contains([]string{"a", "t", "w", "m"}, q.Time) {
		return Page{}, failure("JM_QUERY_TIME", "时间条件无效")
	}
	if !slices.Contains([]string{"0", "doujin", "single", "short", "another", "hanman", "meiman", "doujin_cosplay", "3D", "english_site"}, q.Category) {
		return Page{}, failure("JM_QUERY_CATEGORY", "漫画分类无效")
	}
	if q.Subcategory != "" && !slices.Contains([]string{"chinese", "japanese", "CG", "other", "3d", "cosplay"}, q.Subcategory) {
		return Page{}, failure("JM_QUERY_SUBCATEGORY", "漫画子分类无效")
	}
	path := "/albums"
	params := url.Values{"page": {strconv.Itoa(q.Page)}, "o": {q.Order}, "t": {q.Time}}
	if strings.TrimSpace(q.Text) != "" {
		path = "/search/photos"
		params.Set("search_query", strings.TrimSpace(q.Text))
		params.Set("main_tag", strconv.Itoa(q.MainTag))
	}
	if q.Category != "0" {
		path += "/" + q.Category
		if q.Subcategory != "" {
			path += "/sub/" + q.Subcategory
		}
	}
	s := c.snapshot()
	b, u, err := s.content(ctx, path, params)
	if err != nil {
		return Page{}, err
	}
	if strings.Contains(u.Path, "/album/") {
		a, err := parseAlbum(b, u, "")
		if err != nil {
			return Page{}, err
		}
		return Page{Items: []Album{a}, Number: q.Page, Total: 1, TotalPages: 1}, nil
	}
	p, err := parsePage(b, u, q.Page)
	if err != nil {
		return Page{}, err
	}
	log.Printf("JMComic：已加载漫画列表，第 %d 页，%d 项", q.Page, len(p.Items))
	return p, nil
}

// Album 加载作品详情和章节入口。
func (c *Client) Album(ctx context.Context, id string) (Album, error) {
	if !validID(id) {
		return Album{}, failure("JM_ALBUM_ID", "作品编号无效")
	}
	b, u, err := c.snapshot().content(ctx, "/album/"+id, url.Values{})
	if err != nil {
		return Album{}, err
	}
	return parseAlbum(b, u, id)
}

// Photo 加载章节并保留图片的路由与还原快照。
func (c *Client) Photo(ctx context.Context, id string) (Photo, error) {
	if !validID(id) {
		return Photo{}, failure("JM_PHOTO_ID", "章节编号无效")
	}
	s := c.snapshot()
	b, u, err := s.content(ctx, "/photo/"+id, url.Values{})
	if err != nil {
		return Photo{}, err
	}
	p, err := parsePhoto(b, u, id)
	if err != nil {
		return Photo{}, err
	}
	for i := range p.Images {
		p.Images[i].session = s
	}
	log.Printf("JMComic：已加载章节 %s，共 %d 页", id, len(p.Images))
	return p, nil
}

// Cover 只获取封面原始字节，正文必须经 Image 还原。
func (c *Client) Cover(ctx context.Context, raw string) ([]byte, error) {
	s := c.snapshot()
	base, err := s.origin(ctx)
	if err != nil {
		return nil, err
	}
	b, _, err := s.fetch(ctx, raw, 20<<20, base+"/")
	return b, err
}

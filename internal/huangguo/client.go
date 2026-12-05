// Package huangguo 按 UAV-Downloader 的公开页面与匿名播放协议适配黄果短剧。
package huangguo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"douyin/internal/hg"
)

// ErrUnsupported 表示 UAV 公开协议没有提供该能力，调用方可隐藏相应控件。
var ErrUnsupported = errors.New("黄果公开解析暂不支持此功能")

var (
	runtimeURL    = regexp.MustCompile(`(?i)https?://[^\s"'<>\)\]]+`)                                                        // 包括签名查询的完整诊断 URL。
	runtimeSecret = regexp.MustCompile(`(?i)(x-cdn-auth|x-cdn-app|auth_key|authorization|token|sig)\s*[:=]\s*[^\s"'<>\),]+`) // 诊断中禁止显示的临时凭据。
)

// Error 为每种失败保留独立错误码，禁止将签名地址或凭据拼入错误。
type Error struct {
	Code    string // 稳定且唯一的错误分类码。
	Message string // 可直接显示的中文说明。
	Cause   error  // 可供 errors.Is 检查的原因。
}

// Error 返回不包含上游敏感内容的错误文本。
func (e *Error) Error() string { return e.Code + "：" + e.Message }

// Unwrap 暴露可识别原因。
func (e *Error) Unwrap() error { return e.Cause }

// SanitizeError 在黄果播放日志与界面边界隐藏签名地址和凭据，保留原始可识别错误链。
func SanitizeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	var typed *Error
	if errors.As(err, &typed) {
		return typed
	}
	message := runtimeURL.ReplaceAllString(err.Error(), "[媒体地址已隐藏]")
	message = runtimeSecret.ReplaceAllString(message, "[临时凭据已隐藏]")
	return &Error{Code: "HG_PLAYBACK_RUNTIME", Message: cleanText(message), Cause: err}
}

// failure 创建固定错误码对应的安全错误。
func failure(code, message string) error { return &Error{Code: code, Message: message} }

// unsupported 明确报告不存在解析契约的能力。
func unsupported(feature string) error {
	return &Error{Code: "HG_UNSUPPORTED_" + feature, Message: "当前公开解析不支持该功能", Cause: ErrUnsupported}
}

// Route 保存用户可编辑的黄果内容线路或地址发布入口。
type Route struct {
	Name string `json:"name"`           // 页面显示名称。
	URL  string `json:"url"`            // HTTPS 站点根地址。
	Kind string `json:"kind,omitempty"` // content 为内容站，entry/publication 为地址发现入口。
}

// Config 描述单个黄果客户端的线路与运行目录。
type Config struct {
	RuntimeDir string       // 黄果下载临时文件所属的项目 runtime 目录。
	BaseURL    string       // 用户当前手动选择的内容线路。
	Routes     []Route      // 用户维护的完整线路列表。
	HTTPClient *http.Client // 可注入测试传输，默认使用系统 HTTPS 传输。
}

// Client 独立持有线路选择、短期目录缓存和播放凭据，不与红果账号共享状态。
type Client struct {
	mu          sync.RWMutex            // 保护所有可变客户端状态。
	routes      []Route                 // 已验证的线路配置。
	current     string                  // 用户选择，失败回退不改写该值。
	pages       map[string]cachedDetail // 只缓存无播放凭据的剧集元数据。
	credentials []mediaCredential       // 仅存内存且有界的 CDN 请求凭据。
	revision    uint64                  // 配置代次，防止旧线路的并发响应重新写入缓存。
	http        *http.Client            // 禁止自动重定向的匿名页面请求器。
	media       *http.Client            // 按资源与来源域注入凭据的媒体请求器。
	runtimeDir  string                  // 下载 .part 临时文件目录。
}

// DefaultRoutes 返回用户给出的四个入口，副本可直接供设置页编辑。
func DefaultRoutes() []Route {
	return []Route{
		{Name: "主线路", URL: "https://0e04.dvygahpw.cc", Kind: "content"},
		{Name: "备用线路", URL: "https://sdbc.dfyywnzli.cc", Kind: "content"},
		{Name: "备用入口", URL: "https://hgai49.com", Kind: "entry"},
		{Name: "地址发布页", URL: "https://huangguo88.pages.dev", Kind: "publication"},
	}
}

// New 创建匿名客户端，不执行线路探测或站点请求。
func New(cfg Config) (*Client, error) {
	routes := cfg.Routes
	if len(routes) == 0 {
		routes = DefaultRoutes()
	}
	base := cfg.BaseURL
	if base == "" {
		for _, r := range routes {
			if r.Kind == "" || r.Kind == "content" {
				base = r.URL
				break
			}
		}
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second, Transport: &publicTransport{base: http.DefaultTransport}}
	}
	copyClient := *hc
	copyClient.Jar = nil
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if copyClient.Timeout == 0 {
		copyClient.Timeout = 20 * time.Second
	}
	c := &Client{http: &copyClient, pages: make(map[string]cachedDetail), runtimeDir: strings.TrimSpace(cfg.RuntimeDir)}
	tr := hc.Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	c.media = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if err := c.SetRoutes(routes, base); err != nil {
		return nil, err
	}
	return c, nil
}

// CurrentURL 返回用户选择的线路，临时回退不会改变设置。
func (c *Client) CurrentURL() string { c.mu.RLock(); defer c.mu.RUnlock(); return c.current }

// Routes 返回线路配置副本，避免设置页修改共享切片。
func (c *Client) Routes() []Route { c.mu.RLock(); defer c.mu.RUnlock(); return slices.Clone(c.routes) }

// normalizeRoot 只接受无凭据、无路径、无查询参数的公网 HTTPS 根地址。
func normalizeRoot(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || !publicURL(u) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") || (u.Path != "" && u.Path != "/") {
		return "", failure("HG_ROUTE_URL", "链路必须是公网 HTTPS 根地址")
	}
	u.Path = ""
	u.RawPath = ""
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

// publicURL 与 UAV 一样拒绝私网、歧义 URL 和内网域名。
func publicURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	if strings.ContainsAny(u.String(), "\\ \t\r\n\x00\x7f") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return false
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified()
	}
	return strings.Contains(h, ".") && !strings.Contains(h, "..") && validHost.MatchString(h)
}

// SetRoutes 原子应用完整配置，校验失败时保留已有配置。
func (c *Client) SetRoutes(routes []Route, current string) error {
	if len(routes) == 0 || len(routes) > 32 {
		return failure("HG_ROUTE_COUNT", "请配置 1 至 32 条链路")
	}
	clean := make([]Route, 0, len(routes))
	seen := map[string]bool{}
	for _, r := range routes {
		u, err := normalizeRoot(r.URL)
		if err != nil {
			return err
		}
		r.URL = u
		if r.Kind == "" {
			r.Kind = "content"
		}
		if r.Kind != "content" && r.Kind != "entry" && r.Kind != "publication" {
			return failure("HG_ROUTE_KIND", "链路类型无效")
		}
		if seen[u] {
			continue
		}
		seen[u] = true
		r.Name = cleanText(r.Name)
		if r.Name == "" {
			r.Name = u
		}
		clean = append(clean, r)
	}
	u, err := normalizeRoot(current)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(clean, func(r Route) bool { return r.URL == u && r.Kind != "publication" }) {
		return failure("HG_ROUTE_CURRENT", "请选择已配置的内容线路或入口")
	}
	c.mu.Lock()
	c.routes = clean
	c.current = u
	c.pages = make(map[string]cachedDetail)
	c.credentials = nil
	c.revision++
	c.mu.Unlock()
	log.Printf("黄果：已应用链路配置，共 %d 条", len(clean))
	return nil
}

// SetRoute 立即应用用户选择，清理旧线路缓存但不执行网络探测。
func (c *Client) SetRoute(rawURL string) error {
	u, err := normalizeRoot(rawURL)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.ContainsFunc(c.routes, func(r Route) bool { return r.URL == u && r.Kind != "publication" }) {
		return failure("HG_ROUTE_UNKNOWN", "请先保存该链路")
	}
	c.current = u
	c.pages = make(map[string]cachedDetail)
	c.credentials = nil
	c.revision++
	log.Printf("黄果：用户已切换线路至 %s", u)
	return nil
}

// routeSnapshot 按用户选择优先返回可尝试的内容站与入口。
func (c *Client) routeSnapshot() []Route {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []Route
	for _, r := range c.routes {
		if r.URL == c.current && r.Kind != "publication" {
			out = append(out, r)
		}
	}
	for _, r := range c.routes {
		if r.URL != c.current && r.Kind == "content" {
			out = append(out, r)
		}
	}
	return out
}

// readResponse 按上限完整读取响应并关闭连接，防止截断数据被误解析。
func readResponse(resp *http.Response, maxBytes int64) ([]byte, error) {
	defer resp.Body.Close()
	if strings.Contains(strings.ToLower(resp.Header.Get("cf-mitigated")), "challenge") {
		return nil, failure("HG_CHALLENGE", "当前线路需要手动完成网站验证")
	}
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, failure("HG_ACCESS_REFUSED", "匿名访问被拒绝")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, failure("HG_HTTP_STATUS", fmt.Sprintf("上游返回 HTTP %d", resp.StatusCode))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, failure("HG_RESPONSE_READ", "读取上游响应失败")
	}
	if int64(len(b)) > maxBytes {
		return nil, failure("HG_RESPONSE_LIMIT", "上游响应超过大小限制")
	}
	return b, nil
}

// request 沿用户配置线路读取公开协议，成功与失败均不记录签名地址。
func (c *Client) request(ctx context.Context, method, path string, maxBytes int64, parse func([]byte, string) error) error {
	var last error
	for _, r := range c.routeSnapshot() {
		if err := ctx.Err(); err != nil {
			return err
		}
		body := io.Reader(nil)
		if method == http.MethodPost {
			body = bytes.NewBufferString("{}")
		}
		req, err := http.NewRequestWithContext(ctx, method, r.URL+path, body)
		if err != nil {
			return failure("HG_REQUEST_URL", "请求地址无效")
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		req.Header.Set("Referer", r.URL+"/")
		req.Header.Set("Origin", r.URL)
		if method == http.MethodPost {
			// 普通播放请求使用对应分集页 Referer，与 UAV 的匿名请求保持一致。
			parts := strings.Split(path, "/")
			if len(parts) == 7 && parts[1] == "api" && parts[2] == "videos" && parts[4] == "episodes" && parts[6] == "playback" {
				page := r.URL + "/video/" + parts[3] + "/"
				if parts[5] != "1" {
					page += "ep-" + parts[5] + "/"
				}
				req.Header.Set("Referer", page)
			}
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if ctx.Err() != nil {
			if resp != nil {
				resp.Body.Close()
			}
			return ctx.Err()
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			last = failure("HG_TRANSPORT", "黄果网络请求失败")
		} else {
			var b []byte
			b, err = readResponse(resp, maxBytes)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil {
				err = parse(b, r.URL)
			}
			if err == nil {
				return nil
			}
			last = err
			var ce *Error
			if errors.As(err, &ce) && (ce.Code == "HG_CHALLENGE" || ce.Code == "HG_ACCESS_REFUSED") {
				return err
			}
		}
		log.Printf("黄果：线路 %s 请求失败，尝试备用线路，错误=%v", r.URL, last)
	}
	if last == nil {
		last = failure("HG_NO_ROUTE", "尚未配置可访问的内容线路")
	}
	return last
}

// RefreshRoutes 只读取已配置入口的 HTTPS 根地址锚点，不执行脚本或猜测接口。
func (c *Client) RefreshRoutes(ctx context.Context) ([]Route, error) {
	c.mu.RLock()
	routes := slices.Clone(c.routes)
	current, revision := c.current, c.revision
	c.mu.RUnlock()
	seen := map[string]bool{}
	for _, r := range routes {
		seen[r.URL] = true
	}
	added := 0
	for _, r := range slices.Clone(routes) {
		if r.Kind != "publication" && r.Kind != "entry" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", r.URL+"/", nil)
		req.Header.Set("User-Agent", "Mozilla/5.0")
		resp, err := c.http.Do(req)
		if err != nil {
			continue
		}
		b, err := readResponse(resp, 4<<20)
		if err != nil {
			continue
		}
		roots, err := parseEntry(b)
		if err != nil {
			continue
		}
		for _, root := range roots {
			if len(routes) >= 32 {
				break
			}
			if !seen[root] {
				seen[root] = true
				routes = append(routes, Route{Name: "发现的备用网址", URL: root, Kind: "content"})
				added++
			}
		}
	}
	if added == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return c.Routes(), failure("HG_ROUTE_DISCOVERY_EMPTY", "发布入口未提供可解析的 HTTPS 地址，已保留现有配置")
	}
	// 发现结果只能应用到启动时的配置代次，避免覆盖用户刚保存的新线路。
	c.mu.Lock()
	if revision != c.revision {
		c.mu.Unlock()
		return nil, failure("HG_ROUTE_CHANGED", "链路配置已变化，请重新操作")
	}
	c.routes, c.current = routes, current
	c.pages = make(map[string]cachedDetail)
	c.credentials = nil
	c.revision++
	c.mu.Unlock()
	log.Printf("黄果：已从配置的发布入口发现 %d 条链路", added)
	return c.Routes(), nil
}

// MediaClient 在打开播放器时固定凭据快照，后续预热不会覆盖当前会话。
func (c *Client) MediaClient() *http.Client { return c.PlaybackClient("") }

// PlaybackClient 按分集身份返回不可变凭据快照，供原生播放器和预热会话独立使用。
func (c *Client) PlaybackClient(episodeID string) *http.Client {
	c.mu.RLock()
	credentials := make([]mediaCredential, 0, len(c.credentials))
	for _, credential := range c.credentials {
		if episodeID == "" || credential.episodeID == episodeID {
			credentials = append(credentials, credential)
		}
	}
	c.mu.RUnlock()
	client := *c.media
	client.Transport = &mediaTransport{credentials: credentials, base: c.media.Transport}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 {
			return failure("HG_MEDIA_REDIRECT_LIMIT", "媒体重定向超过安全上限")
		}
		if !publicURL(req.URL) {
			return failure("HG_MEDIA_REDIRECT_URL", "媒体重定向目标不是公网 HTTPS 地址")
		}
		for _, header := range []string{"Cookie", "Authorization", "x-cdn-auth", "x-cdn-app", "Referer", "Origin"} {
			req.Header.Del(header)
		}
		return nil
	}
	return &client
}

// Image 通过当前黄果线路请求普通公开封面，并保留 UAV 的公网与大小限制。
func (c *Client) Image(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !publicURL(u) {
		return nil, failure("HG_IMAGE_URL", "封面地址不是公网 HTTPS 地址")
	}
	c.mu.RLock()
	base := c.current
	c.mu.RUnlock()
	for redirects := 0; redirects < 6; redirects++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, failure("HG_IMAGE_REQUEST", "封面请求地址无效")
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		req.Header.Set("Referer", strings.TrimRight(base, "/")+"/")
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, failure("HG_IMAGE_TRANSPORT", "黄果封面请求失败")
		}
		if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
			location := resp.Header.Get("Location")
			resp.Body.Close()
			if location == "" || redirects == 5 {
				return nil, failure("HG_IMAGE_REDIRECT", "黄果封面重定向无效")
			}
			next, err := u.Parse(location)
			if err != nil || !publicURL(next) {
				return nil, failure("HG_IMAGE_REDIRECT_URL", "黄果封面重定向目标无效")
			}
			u = next
			continue
		}
		data, err := readResponse(resp, 12<<20)
		if err != nil {
			return nil, err
		}
		contentType := strings.ToLower(resp.Header.Get("Content-Type"))
		detected := strings.ToLower(http.DetectContentType(data))
		if !strings.HasPrefix(contentType, "image/") && !strings.HasPrefix(detected, "image/") {
			return nil, failure("HG_IMAGE_TYPE", "黄果封面不是公开图片")
		}
		log.Printf("黄果 HG_IMAGE_FETCH：已获取列表封面，大小=%d", len(data))
		return data, nil
	}
	return nil, failure("HG_IMAGE_REDIRECT", "黄果封面重定向超过安全上限")
}

// Reconfigure 保留 hg.Service 兼容入口，黄果线路由 SetRoutes 独立维护。
func (c *Client) Reconfigure(hg.Config) error { return nil }

// ResetDevice 明确说明黄果匿名解析不使用红果设备身份。
func (c *Client) ResetDevice(context.Context) error { return unsupported("DEVICE") }

var _ hg.Service = (*Client)(nil)

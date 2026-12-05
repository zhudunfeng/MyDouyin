// Package jptt 按 jpttToIDM v2 的公开 HTML 契约提供独立视频服务。
package jptt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"douyin/internal/netproxy"
	"douyin/internal/tvbox"
)

const (
	pageSize     = 60      // v2 明确配置的每页视频数量。
	maxPageBytes = 8 << 20 // 页面响应的最大字节数。
)

// Error 为不同边界失败提供稳定错误码与安全中文文本。
type Error struct {
	Code    string // 调用方用于区分失败的独立错误码。
	Message string // 不包含地址签名、Cookie 或上游正文的中文说明。
	Cause   error  // 保留取消与超时等可识别原因。
}

// Error 返回可直接显示的错误文本。
func (e *Error) Error() string { return e.Code + "：" + e.Message }

// Unwrap 保留 errors.Is 可识别的原始原因。
func (e *Error) Unwrap() error { return e.Cause }

// failure 创建不泄露上游数据的分类错误。
func failure(code, message string) error { return &Error{Code: code, Message: message} }

// Config 描述独立线路、页面身份与可替换 HTTP 传输。
type Config struct {
	BaseURL    string       // 当前手动选择的 HTTPS 根地址或 /cn 语言地址。
	Routes     []Route      // 候选线路，空值使用三条默认线路。
	ProxyURL   string       // 显式代理地址，空值复用系统与环境代理。
	HTTPClient *http.Client // 离线测试或调用方注入的传输，CookieJar 不会继承。
	UserAgent  string       // 页面及媒体请求使用的浏览器标识。
	Cookie     string       // 仅限构造时选定页面域的用户会话，不转发至其他域。
}

// Client 独立管理已验证线路和仅属于当前配置代次的卡片元数据。
type Client struct {
	mu         sync.RWMutex    // 保护线路、配置代次和卡片缓存。
	routes     []Route         // 已完整验证的用户候选线路。
	current    string          // 用户选定的规范化线路，失败不会自动切换。
	generation uint64          // 拒绝旧线路异步响应写回的配置代次。
	cards      map[string]card // 当前配置已发现的真实详情链接与卡片信息。
	http       *http.Client    // 有整体超时的 HTML 与图片请求器。
	media      *http.Client    // 无整体超时且限制目标的媒体请求器。
	ua         string          // 构造时固定的 User-Agent。
}

// requestSnapshot 把在途请求绑定到同一条线路与配置代次。
type requestSnapshot struct {
	base       *url.URL // 本次操作使用的规范化线路。
	generation uint64   // 开始操作时的配置代次。
}

var _ tvbox.Service = (*Client)(nil)

// New 创建客户端但不进行任何站点探测或请求。
func New(cfg Config) (*Client, error) {
	routes := cfg.Routes
	if len(routes) == 0 {
		routes = DefaultRoutes()
	}
	base := strings.TrimSpace(cfg.BaseURL)
	if base == "" {
		base = routes[0].URL
	}
	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = tvbox.DefaultUserAgent
	}
	if strings.ContainsAny(ua+cfg.Cookie, "\r\n\x00") {
		return nil, failure("JPTT_HEADER_CONFIG", "页面请求头包含非法字符")
	}
	c := &Client{ua: ua}
	if err := c.SetRoutes(routes, base); err != nil {
		return nil, err
	}
	var transport http.RoundTripper
	if cfg.HTTPClient != nil {
		transport = cfg.HTTPClient.Transport
	}
	if transport == nil {
		resolver := &netproxy.Resolver{}
		if err := resolver.Set(cfg.ProxyURL); err != nil {
			return nil, failure("JPTT_PROXY_CONFIG", "代理地址无效")
		}
		transport = netproxy.NewTransport(resolver.Proxy)
	}
	selected, _ := url.Parse(c.CurrentURL())
	guard := &guardTransport{base: transport, ua: ua, cookie: strings.TrimSpace(cfg.Cookie), cookieOrigin: origin(selected)}
	pageClient := http.Client{Transport: guard, Timeout: 20 * time.Second, CheckRedirect: checkRedirect}
	if cfg.HTTPClient != nil && cfg.HTTPClient.Timeout > 0 {
		pageClient.Timeout = cfg.HTTPClient.Timeout
	}
	c.http = &pageClient
	c.media = &http.Client{Transport: guard, CheckRedirect: checkRedirect}
	return c, nil
}

// snapshot 为单次完整操作读取不可变的线路快照。
func (c *Client) snapshot() requestSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	u, _ := url.Parse(c.current)
	return requestSnapshot{base: u, generation: c.generation}
}

// MediaClient 返回共用代理和地址校验且不限制整段播放时间的请求器。
func (c *Client) MediaClient() *http.Client { return c.media }

// guardTransport 每次传输均验证目标，且只向原始页面域添加页面 Cookie。
type guardTransport struct {
	base         http.RoundTripper // 调用方或代理提供的实际传输。
	ua           string            // 页面与媒体保持一致的浏览器身份。
	cookie       string            // 仅内存保存的页面会话。
	cookieOrigin string            // 会话唯一允许使用的 HTTPS 来源。
}

// RoundTrip 禁止非公开 HTTPS 目标并阻止跨域携带站点会话。
func (g *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !publicURL(req.URL) {
		return nil, failure("JPTT_REQUEST_URL", "请求目标不是公开 HTTPS 地址")
	}
	clone := req.Clone(req.Context())
	if clone.Header.Get("User-Agent") == "" {
		clone.Header.Set("User-Agent", g.ua)
	}
	clone.Header.Del("Cookie")
	if origin(clone.URL) == g.cookieOrigin && g.cookie != "" {
		clone.Header.Set("Cookie", g.cookie)
	}
	return g.base.RoundTrip(clone)
}

// checkRedirect 对每一跳重新限制 HTTPS 目标和重定向次数。
func checkRedirect(req *http.Request, via []*http.Request) error {
	var previous *url.URL
	crossOrigin := false
	if len(via) > 0 {
		previous = via[len(via)-1].URL
		crossOrigin = req.URL != nil && origin(via[0].URL) != origin(req.URL)
	}
	status := 0
	if req.Response != nil {
		status = req.Response.StatusCode
	}
	// 每跳仅记录地址结构，禁止把 Location、请求头或完整错误写入日志。
	record := func(code, message string) {
		log.Printf("[%s] %s：跳数=%d 状态=%d 来源={%s} 目标={%s} 跨初始来源=%t", code, message, len(via), status, redirectURLSummary(previous), redirectURLSummary(req.URL), crossOrigin)
	}
	if len(via) >= 5 {
		record("JPTT_HTTP_REDIRECT_LIMIT", "已拒绝超过次数限制的重定向")
		return failure("JPTT_HTTP_REDIRECT_LIMIT", "页面重定向次数过多")
	}
	if !publicURL(req.URL) {
		record("JPTT_HTTP_REDIRECT_URL", "已拒绝未通过公开 HTTPS 校验的重定向")
		return failure("JPTT_HTTP_REDIRECT_URL", "页面重定向地址无效")
	}
	if crossOrigin {
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
	}
	record("JPTT_HTTP_REDIRECT_FOLLOW", "已允许页面或媒体重定向")
	return nil
}

// redirectURLSummary 仅描述地址结构，敏感组成部分只记录存在性并转义文本字段。
func redirectURLSummary(u *url.URL) string {
	if u == nil {
		return "空地址=true"
	}
	return fmt.Sprintf("协议=%q 主机=%q 端口=%q 含凭据=%t 含片段=%t 含查询=%t 非层次地址=%t 含不安全字符=%t", u.Scheme, u.Hostname(), u.Port(), u.User != nil, u.Fragment != "" || u.RawFragment != "", u.RawQuery != "" || u.ForceQuery, u.Opaque != "", strings.ContainsAny(u.String(), "\\ \t\r\n\x00\x7f"))
}

// origin 返回用于会话比较的规范化 HTTPS 来源。
func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

var validHost = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`) // 拒绝含转义或歧义字符的主机。

// publicURL 在网络边界拒绝私网、凭据和歧义 HTTPS 地址。
func publicURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || strings.ContainsAny(u.String(), "\\ \t\r\n\x00\x7f") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	for _, suffix := range []string{"localhost", ".localhost", ".local", ".lan", ".internal", ".home.arpa"} {
		if host == suffix || strings.HasSuffix(host, suffix) {
			return false
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
	}
	return strings.Contains(host, ".") && !strings.Contains(host, "..") && validHost.MatchString(host) && net.ParseIP(host) == nil
}

// fetch 读取有限大小的响应并保留错误分类，短暂服务器错误最多重试一次。
func (c *Client) fetch(ctx context.Context, s requestSnapshot, target *url.URL, headers map[string]string, limit int64, htmlOnly bool) ([]byte, *url.URL, error) {
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, nil, failure("JPTT_REQUEST_BUILD", "无法创建页面请求")
		}
		req.Header.Set("User-Agent", c.ua)
		req.Header.Set("Referer", strings.TrimRight(s.base.String(), "/")+"/")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, &Error{Code: "JPTT_REQUEST_CONTEXT", Message: "请求已取消或超时", Cause: ctx.Err()}
			}
			var classified *Error
			if errors.As(err, &classified) {
				return nil, nil, classified
			}
			return nil, nil, &Error{Code: "JPTT_HTTP_TRANSPORT", Message: "页面网络请求失败", Cause: err}
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if readErr != nil {
			return nil, nil, &Error{Code: "JPTT_HTTP_READ", Message: "读取页面响应失败", Cause: readErr}
		}
		if int64(len(data)) > limit {
			return nil, nil, failure("JPTT_HTTP_SIZE", "页面响应超过大小限制")
		}
		if resp.StatusCode == 403 {
			log.Print("[JPTT_HTTP_FORBIDDEN] 页面拒绝访问")
			return nil, nil, failure("JPTT_HTTP_FORBIDDEN", "页面拒绝访问，请检查当前线路或页面会话")
		}
		if resp.StatusCode == 429 {
			log.Print("[JPTT_HTTP_RATE_LIMIT] 页面请求受到限流")
			return nil, nil, failure("JPTT_HTTP_RATE_LIMIT", "页面请求过于频繁，请稍后重试")
		}
		if (resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504) && attempt == 0 {
			timer := time.NewTimer(150 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, nil, &Error{Code: "JPTT_REQUEST_CONTEXT", Message: "请求已取消或超时", Cause: ctx.Err()}
			case <-timer.C:
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, nil, failure("JPTT_HTTP_STATUS", "页面返回非成功状态")
		}
		if htmlOnly {
			if challenge(data) {
				log.Print("[JPTT_CHALLENGE] 页面需要浏览器验证")
				return nil, nil, failure("JPTT_CHALLENGE", "页面需要浏览器验证，请更新当前线路的页面会话")
			}
			contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
			if contentType != "" && contentType != "text/html" && contentType != "application/xhtml+xml" {
				return nil, nil, failure("JPTT_HTTP_CONTENT_TYPE", "页面返回的内容不是 HTML")
			}
		}
		final := target
		if resp.Request != nil && resp.Request.URL != nil {
			final = resp.Request.URL
		}
		return data, final, nil
	}
	return nil, nil, failure("JPTT_HTTP_RETRIES", "页面重试次数已用尽")
}

// challenge 识别常见浏览器验证标记，避免将验证页当作空列表。
func challenge(data []byte) bool {
	text := strings.ToLower(string(data))
	for _, marker := range []string{"cf-chl-", "challenge-platform", "just a moment", "verify you are human", "checking your browser", "人机验证", "验证您是人类"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

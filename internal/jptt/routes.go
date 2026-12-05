package jptt

import (
	"log"
	"net/url"
	"strings"
)

// Route 保存用户可编辑的访问线路。
type Route struct {
	Name string `json:"name"` // 页面显示的线路名称。
	URL  string `json:"url"`  // 公开 HTTPS 根地址或 /cn 语言地址。
}

// DefaultRoutes 返回三条默认线路的独立副本。
func DefaultRoutes() []Route {
	return []Route{{Name: "主线路", URL: "https://jptt.tv"}, {Name: "备用线路", URL: "https://jpttavq.com"}, {Name: "中文线路", URL: "https://jptt.tv/cn"}}
}

// NormalizeRoute 复用客户端线路校验，为桌面会话查找提供一致的规范地址。
func NormalizeRoute(raw string) (string, error) { return normalizeRoute(raw) }

// normalizeRoute 校验完整线路后统一尾斜线和主机格式。
func normalizeRoute(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !publicURL(u) || u.RawQuery != "" || u.ForceQuery {
		return "", failure("JPTT_ROUTE_URL", "线路必须是无凭据、查询或片段的公开 HTTPS 地址")
	}
	if u.Path != "" && u.Path != "/" && u.Path != "/cn" && u.Path != "/cn/" {
		return "", failure("JPTT_ROUTE_PATH", "线路仅支持站点根路径或 /cn 语言路径")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	u.Host = strings.ToLower(u.Host)
	if u.Port() == "443" {
		u.Host = u.Hostname()
	}
	return u.String(), nil
}

// SetRoutes 先完整校验候选集，再一次性替换线路并使旧卡片失效。
func (c *Client) SetRoutes(routes []Route, current string) error {
	if len(routes) == 0 || len(routes) > 32 {
		return failure("JPTT_ROUTE_COUNT", "请配置 1 至 32 条访问线路")
	}
	clean := make([]Route, 0, len(routes))
	seen := make(map[string]bool, len(routes))
	for _, r := range routes {
		normalized, err := normalizeRoute(r.URL)
		if err != nil {
			return err
		}
		if seen[normalized] {
			return failure("JPTT_ROUTE_DUPLICATE", "访问线路地址重复")
		}
		seen[normalized] = true
		r.Name = strings.Join(strings.Fields(r.Name), " ")
		if r.Name == "" {
			return failure("JPTT_ROUTE_NAME", "请填写线路名称")
		}
		r.URL = normalized
		clean = append(clean, r)
	}
	selected, err := normalizeRoute(current)
	if err != nil {
		return err
	}
	if !seen[selected] {
		return failure("JPTT_ROUTE_CURRENT", "当前线路必须包含在候选地址中")
	}
	c.mu.Lock()
	c.routes, c.current = clean, selected
	c.generation++
	c.cards = make(map[string]card)
	c.mu.Unlock()
	log.Print("[JPTT_ROUTE_UPDATED] 已更新访问线路，旧请求结果不再写回")
	return nil
}

// SetRoute 只选择已配置线路，绝不自动选择其他地址。
func (c *Client) SetRoute(raw string) error {
	selected, err := normalizeRoute(raw)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.routes {
		if r.URL != selected {
			continue
		}
		if c.current != selected {
			c.current = selected
			c.generation++
			c.cards = make(map[string]card)
			log.Print("[JPTT_ROUTE_SELECTED] 已切换访问线路并清除旧线路卡片")
		}
		return nil
	}
	return failure("JPTT_ROUTE_UNKNOWN", "所选访问线路尚未配置")
}

// CurrentURL 返回当前选中的规范化地址。
func (c *Client) CurrentURL() string { c.mu.RLock(); defer c.mu.RUnlock(); return c.current }

// Routes 返回不会改写活动配置的候选线路副本。
func (c *Client) Routes() []Route {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append([]Route(nil), c.routes...)
}

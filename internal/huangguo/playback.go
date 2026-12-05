package huangguo

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"douyin/internal/hg"
)

// mediaCredential 按播放源目录隔离只存内存的 CDN 凭据。
type mediaCredential struct {
	episodeID  string    // 获取该凭据时已经验证的站内分集身份。
	origin     string    // 被允许接收凭据的准确协议与域名。
	prefix     string    // 播放源目录，避免不同分集同域凭据互相覆盖。
	referer    string    // 对应分集页面地址。
	pageOrigin string    // 分集页面域名。
	auth       string    // 不写日志或磁盘的临时 CDN 认证值。
	app        string    // 与认证值配套的应用标识。
	manifest   bool      // 是否在 m3u8 请求中附加凭据。
	other      bool      // 是否在 ts/m4s/key 请求中附加凭据。
	at         time.Time // 获取凭据时间。
}

// mediaTransport 在每个资源请求前重新判断来源和后缀，拒绝继承外部认证头。
type mediaTransport struct {
	credentials []mediaCredential // 打开播放器时固定的凭据副本。
	base        http.RoundTripper // 不持有调用方请求对象的底层传输。
}

// RoundTrip 为匹配的同源媒体请求附加必要头，其余来源不接收 CDN 密钥。
func (t *mediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !publicURL(req.URL) {
		return nil, failure("HG_MEDIA_URL", "媒体请求必须使用公网 HTTPS 地址")
	}
	r := req.Clone(req.Context())
	r.Header = req.Header.Clone()
	for _, h := range []string{"Cookie", "Authorization", "x-cdn-auth", "x-cdn-app", "Referer", "Origin"} {
		r.Header.Del(h)
	}
	credential, ok := t.mediaCredential(req.URL)
	if ok {
		r.Header.Set("Referer", credential.referer)
		r.Header.Set("Origin", credential.pageOrigin)
		ext := strings.ToLower(path.Ext(req.URL.Path))
		keyRequest, _ := req.Context().Value(hlsKeyRequest{}).(bool)
		// HLS 声明的密钥可能没有扩展名；仅对明确标记且同源的请求复用 otherEnabled。
		if ext == ".m3u8" && credential.manifest || (ext == ".ts" || ext == ".m4s" || ext == ".key" || keyRequest) && credential.other {
			r.Header.Set("x-cdn-auth", credential.auth)
			r.Header.Set("x-cdn-app", credential.app)
		}
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, failure("HG_MEDIA_TRANSPORT", "黄果媒体请求失败")
	}
	return resp, nil
}

// mediaCredential 优先匹配源目录，跨目录分段仍按 UAV 的同源规则使用会话凭据。
func (t *mediaTransport) mediaCredential(u *url.URL) (mediaCredential, bool) {
	var found mediaCredential
	ok := false
	for _, cred := range t.credentials {
		if time.Since(cred.at) > 30*time.Minute || u.Scheme+"://"+u.Host != cred.origin {
			continue
		}
		matches := strings.HasPrefix(u.Path, cred.prefix)
		foundMatches := strings.HasPrefix(u.Path, found.prefix)
		if !ok || matches && (!foundMatches || len(cred.prefix) > len(found.prefix)) || !foundMatches && !matches && cred.at.After(found.at) {
			found = cred
			ok = true
		}
	}
	return found, ok
}

// registerMedia 将新播放源的凭据登记到有界内存表，绝不持久化签名 URL。
func (c *Client) registerMedia(source string, cred mediaCredential, revision uint64) bool {
	u, _ := url.Parse(source)
	cred.origin = u.Scheme + "://" + u.Host
	cred.prefix = path.Dir(u.Path) + "/"
	if cred.prefix == "//" {
		cred.prefix = "/"
	}
	cred.at = time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revision != revision {
		return false
	}
	for i := range c.credentials {
		if c.credentials[i].episodeID == cred.episodeID && c.credentials[i].origin == cred.origin && c.credentials[i].prefix == cred.prefix {
			c.credentials[i] = cred
			return true
		}
	}
	if len(c.credentials) >= 128 {
		copy(c.credentials, c.credentials[1:])
		c.credentials = c.credentials[:127]
	}
	c.credentials = append(c.credentials, cred)
	return true
}

// validHeaderValue 拒绝长度超限、空值和可注入的认证头字段。
func validHeaderValue(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// credentialFromData 按 UAV 的白名单校验 m3u8 和分段认证开关。
func credentialFromData(data map[string]any, base, page string) (mediaCredential, error) {
	cred := mediaCredential{referer: base + page, pageOrigin: base}
	for key, dest := range map[string]*bool{"m3u8Enabled": &cred.manifest, "otherEnabled": &cred.other} {
		if raw, exists := data[key]; exists {
			v, ok := raw.(bool)
			if !ok {
				return cred, failure("HG_CDN_FLAG", "CDN 认证开关格式无效")
			}
			*dest = v
		}
	}
	key := stringValue(data["authKey"])
	value := stringValue(data["authValue"])
	app := stringValue(data["app"])
	if strings.EqualFold(key, "x-cdn-auth") && validHeaderValue(value, 2048) && validHeaderValue(app, 64) {
		cred.auth = value
		cred.app = app
		return cred, nil
	}
	if cred.manifest || cred.other {
		return cred, failure("HG_CDN_AUTH", "CDN 认证头元数据无效")
	}
	return cred, nil
}

// validateSource 只允许 UAV 支持的公网 HTTPS HLS 播放源。
func validateSource(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && publicURL(u) && strings.EqualFold(path.Ext(u.Path), ".m3u8")
}

// privateSource 判断页面是否要求未支持的私有播放器解密协议。
func privateSource(data map[string]any) bool {
	return stringValue(data["videoApi"]) != "" || stringValue(data["videoKey"]) != "" || stringValue(data["videoIv"]) != ""
}

// ResolvePlayback 每次读取新鲜分集页面与普通匿名播放接口，不缓存播放 URL。
func (c *Client) ResolvePlayback(ctx context.Context, episodeID string) (hg.Playback, error) {
	c.mu.RLock()
	revision := c.revision
	c.mu.RUnlock()
	id, ep, err := episodeIdentity(episodeID)
	if err != nil {
		return hg.Playback{}, err
	}
	page := "/video/" + id + "/"
	if ep > 1 {
		page += "ep-" + strconv.Itoa(ep) + "/"
	}
	var initial map[string]any
	var pageBase string
	err = c.request(ctx, "GET", page, 4<<20, func(b []byte, base string) error {
		doc, err := parseDocument(b)
		if err != nil {
			return err
		}
		initial, err = initialData(doc, id, ep)
		if err != nil {
			return err
		}
		if privateSource(initial) {
			return failure("HG_PRIVATE_PLAYER", "公开解析不支持该私有播放器来源")
		}
		if cleanText(stringValue(initial["title"])) == "" {
			return failure("HG_PLAY_TITLE", "公开分集标题缺失")
		}
		pageBase = base
		return nil
	})
	if err != nil {
		return hg.Playback{}, err
	}
	main := stringValue(initial["videoSrc"])
	streams := map[string]any{"main": main}
	cdn := map[string]any{
		"m3u8Enabled": initial["cdnM3u8Enabled"], "otherEnabled": initial["cdnOtherEnabled"], "authKey": initial["cdnAuthKey"], "authValue": initial["cdnAuthValue"], "app": initial["cdnApp"],
	}
	for _, key := range []string{"m3u8Enabled", "otherEnabled"} {
		if cdn[key] == nil {
			delete(cdn, key)
		}
	}
	if main == "" {
		err = c.request(ctx, "POST", fmt.Sprintf("/api/videos/%s/episodes/%d/playback", id, ep), 256<<10, func(b []byte, base string) error {
			wrapper, err := decodeObject(b)
			if err != nil {
				return err
			}
			if stringValue(wrapper["status"]) != "1" && stringValue(wrapper["code"]) != "200" {
				return failure("HG_PLAY_REFUSED", "匿名播放元数据请求被拒绝")
			}
			data, ok := wrapper["data"].(map[string]any)
			if !ok || stringValue(data["id"]) != id || stringValue(data["ep"]) != strconv.Itoa(ep) || stringValue(data["manifest_method"]) != "GET" {
				return failure("HG_PLAY_IDENTITY", "播放元数据身份或方法不匹配")
			}
			streams, ok = data["streams"].(map[string]any)
			if !ok {
				return failure("HG_PLAY_STREAMS", "播放流元数据无效")
			}
			cdn, ok = data["cdn"].(map[string]any)
			if !ok {
				return failure("HG_PLAY_CDN", "播放 CDN 元数据无效")
			}
			if !validateSource(stringValue(streams["main"])) {
				return failure("HG_PLAY_SOURCE", "没有可用的公网 HTTPS HLS 播放源")
			}
			if _, err := credentialFromData(cdn, base, page); err != nil {
				return err
			}
			pageBase = base
			return nil
		})
		if err != nil {
			return hg.Playback{}, err
		}
	}
	main = stringValue(streams["main"])
	if !validateSource(main) {
		return hg.Playback{}, failure("HG_PLAY_SOURCE", "没有可用的公网 HTTPS HLS 播放源")
	}
	credential, err := credentialFromData(cdn, pageBase, page)
	if err != nil {
		return hg.Playback{}, err
	}
	credential.episodeID = episodeID
	if !c.registerMedia(main, credential, revision) {
		return hg.Playback{}, failure("HG_ROUTE_CHANGED", "链路配置已变化，请重新解析播放")
	}
	pb := hg.Playback{EpisodeID: episodeID, VideoID: id, Streams: []hg.Stream{{Definition: "标准", Quality: "main", URL: main, HLS: true}}}
	// 上游只选择 main；保留同一响应中符合相同 HLS 契约的 HEVC 备用质量。
	if hevc := stringValue(streams["hevc"]); hevc != "" && hevc != main && validateSource(hevc) {
		if !c.registerMedia(hevc, credential, revision) {
			return hg.Playback{}, failure("HG_ROUTE_CHANGED", "链路配置已变化，请重新解析播放")
		}
		pb.Streams = append(pb.Streams, hg.Stream{Definition: "HEVC", Quality: "hevc", Codec: "hevc", URL: hevc, HLS: true})
	}
	return pb, nil
}

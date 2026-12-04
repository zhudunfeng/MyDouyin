package huangguo

import (
	"net"
	"net/http"
)

// publicTransport 在生产传输前核对 DNS 结果，沿用 UAV 的公网目标校验。
type publicTransport struct {
	base http.RoundTripper // 已配置 TLS 验证的基础传输。
}

// RoundTrip 拒绝被 DNS 解析到本机、私网或链路地址的目标。
func (t *publicTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !publicURL(r.URL) {
		return nil, failure("HG_DESTINATION_URL", "目标地址不是公网 HTTPS 地址")
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(r.Context(), r.URL.Hostname())
	if err != nil || len(addresses) == 0 {
		if r.Context().Err() != nil {
			return nil, r.Context().Err()
		}
		return nil, failure("HG_DESTINATION_DNS", "无法验证目标公网地址")
	}
	for _, addr := range addresses {
		ip := addr.IP
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return nil, failure("HG_DESTINATION_PRIVATE", "目标域名解析到非公网地址")
		}
	}
	return t.base.RoundTrip(r)
}

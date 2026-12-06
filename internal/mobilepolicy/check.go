package mobilepolicy

import "fmt"

// checkLoopback 要求系统允许播放器访问应用内 HTTP 代理。
func checkLoopback(policy Policy) error {
	allowed, err := policy.CleartextPermitted("127.0.0.1")
	if err != nil {
		return fmt.Errorf("[MOBILE_NETWORK_003] 无法读取 Android 回环网络策略：%w", err)
	}
	if !allowed {
		return fmt.Errorf("[MOBILE_NETWORK_002] Android 禁止本机媒体代理的 HTTP 连接，请重新安装完整构建包")
	}
	return nil
}

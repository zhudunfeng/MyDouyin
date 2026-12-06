//go:build !android

package mobilepolicy

// CheckLoopback 仅由 Android 执行应用清单的网络策略检查。
func CheckLoopback() error { return nil }

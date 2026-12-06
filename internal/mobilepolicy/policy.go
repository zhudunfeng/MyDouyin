// Package mobilepolicy 为手机媒体的回环代理验证系统网络策略。
package mobilepolicy

// Policy 读取 Android 应用最终合并后的明文连接策略。
//
//mygo:native
type Policy interface {
	// CleartextPermitted 判断指定主机是否允许系统播放器读取 HTTP。
	CleartextPermitted(host string) (bool, error)
}

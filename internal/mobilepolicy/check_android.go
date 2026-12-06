package mobilepolicy

import (
	"fmt"
	"log"

	"github.com/egoist/mygo/native"
)

// CheckLoopback 在宿主就绪后检查最终网络策略，明确报告清单合并失效。
func CheckLoopback() error {
	policy, err := NewPolicy()
	if err != nil {
		return fmt.Errorf("[MOBILE_NETWORK_001] 无法创建 Android 网络策略检查器：%w", err)
	}
	if object, ok := policy.(interface{ NativeObject() *native.Object }); ok {
		defer object.NativeObject().Close()
	}
	if err := checkLoopback(policy); err != nil {
		return err
	}
	log.Print("移动网络：已允许本机媒体代理的 HTTP 连接")
	return nil
}

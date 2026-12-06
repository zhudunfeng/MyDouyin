package mobilepolicy

import (
	"errors"
	"strings"
	"testing"
)

// testPolicy 模拟系统返回的网络策略结果。
type testPolicy struct {
	allowed bool  // 系统是否允许回环 HTTP。
	err     error // 系统读取错误。
}

// CleartextPermitted 返回回环地址的系统策略。
func (p testPolicy) CleartextPermitted(host string) (bool, error) {
	if host != "127.0.0.1" {
		return false, errors.New("unexpected host")
	}
	return p.allowed, p.err
}

// TestLoopbackPolicyErrors 验证禁止回环或策略读取失败时返回不同错误码。
func TestLoopbackPolicyErrors(t *testing.T) {
	if err := checkLoopback(testPolicy{allowed: true}); err != nil {
		t.Fatal(err)
	}
	if err := checkLoopback(testPolicy{}); err == nil || !strings.Contains(err.Error(), "MOBILE_NETWORK_002") {
		t.Fatalf("blocked policy = %v", err)
	}
	if err := checkLoopback(testPolicy{err: errors.New("system failure")}); err == nil || !strings.Contains(err.Error(), "MOBILE_NETWORK_003") {
		t.Fatalf("failed policy = %v", err)
	}
}

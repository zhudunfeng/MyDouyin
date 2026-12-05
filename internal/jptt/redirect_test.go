package jptt_test

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"testing"

	"douyin/internal/jptt"
)

// captureRedirectLog 在单个串行用例内收集日志，并恢复应用日志输出。
func captureRedirectLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &output
}

// TestSearchRedirectDiagnostics 验证公开搜索记录每跳诊断且不改变重定向校验行为。
func TestSearchRedirectDiagnostics(t *testing.T) {
	cases := []struct {
		name     string   // 用例说明。
		location string   // 离线服务器返回的重定向地址。
		code     string   // 预期保留的错误分类，空值表示成功。
		fields   []string // 诊断日志必须包含的安全字段。
	}{
		{"公开HTTPS", "https://canonical.example/private-path?token=secret-query", "", []string{"[JPTT_HTTP_REDIRECT_FOLLOW]", `协议="https" 主机="canonical.example"`, "跨初始来源=true"}},
		{"HTTP降级", "http://video.example/private-path?token=secret-query", "JPTT_HTTP_REDIRECT_URL", []string{"[JPTT_HTTP_REDIRECT_URL]", `协议="http" 主机="video.example"`}},
		{"片段", "https://video.example/private-path?token=secret-query#secret-fragment", "JPTT_HTTP_REDIRECT_URL", []string{"含片段=true"}},
		{"端口", "https://video.example:8443/private-path", "JPTT_HTTP_REDIRECT_URL", []string{`端口="8443"`}},
		{"凭据", "https://secret-user:secret-password@video.example/private-path", "JPTT_HTTP_REDIRECT_URL", []string{"含凭据=true"}},
		{"私网", "https://127.0.0.1/private-path", "JPTT_HTTP_REDIRECT_URL", []string{`主机="127.0.0.1"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			output := captureRedirectLog(t)
			requests := 0
			c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					response := htmlResponse(r, http.StatusFound, "")
					response.Header.Set("Location", tc.location)
					return response, nil
				}
				return htmlResponse(r, http.StatusOK, `<div class="oneVideo"><a href="/cn/watch/ABC-123"><img class="card-img-top" alt="影片"></a></div>`), nil
			})
			page, err := c.Search(context.Background(), c.Site(), "secret-search", 1)
			if tc.code != "" {
				assertCode(t, err, tc.code)
				if requests != 1 {
					t.Fatal("被拒绝的目标仍被请求")
				}
			} else if err != nil || len(page.Items) != 1 || requests != 2 {
				t.Fatalf("合法重定向行为改变：%v", err)
			}
			for _, field := range append(tc.fields, "跳数=1", "状态=302", `来源={协议="https" 主机="video.example"`) {
				if !strings.Contains(output.String(), field) {
					t.Errorf("重定向日志缺少字段 %q", field)
				}
			}
			assertRedirectLogRedacted(t, output.String())
		})
	}
}

// assertRedirectLogRedacted 确认日志不含路径、查询值、片段值、会话或认证内容。
func assertRedirectLogRedacted(t *testing.T, output string) {
	t.Helper()
	for _, secret := range []string{"private-path", "secret-query", "secret-fragment", "secret-user", "secret-password", "secret-search", "secret-cookie", "secret-auth"} {
		if strings.Contains(output, secret) {
			t.Errorf("重定向日志泄露敏感内容：%s", secret)
		}
	}
}

// TestMediaRedirectDiagnosticsKeepCredentialsIsolated 验证媒体重定向也记录诊断且不向新域携带凭据。
func TestMediaRedirectDiagnosticsKeepCredentialsIsolated(t *testing.T) {
	output := captureRedirectLog(t)
	requests := 0
	c, err := jptt.New(jptt.Config{BaseURL: "https://jptt.tv", Cookie: "session=secret-cookie", HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			if r.Header.Get("Cookie") != "session=secret-cookie" || r.Header.Get("Authorization") != "Bearer secret-auth" {
				t.Error("原始来源缺少测试请求头")
			}
			response := htmlResponse(r, http.StatusTemporaryRedirect, "")
			response.Header.Set("Location", "https://cdn.example/private-path?token=secret-query")
			return response, nil
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("跨域重定向泄露认证头")
		}
		return htmlResponse(r, http.StatusOK, "media"), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodGet, "https://jptt.tv/private-path?token=secret-query", nil)
	request.Header.Set("Authorization", "Bearer secret-auth")
	response, err := c.MediaClient().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	for _, field := range []string{"[JPTT_HTTP_REDIRECT_FOLLOW]", "状态=307", `主机="cdn.example"`, "跨初始来源=true", "含查询=true"} {
		if !strings.Contains(output.String(), field) {
			t.Errorf("媒体重定向日志缺少字段 %q", field)
		}
	}
	if requests != 2 {
		t.Fatalf("错误请求次数：%d", requests)
	}
	assertRedirectLogRedacted(t, output.String())
}

// TestRedirectLimitDiagnostics 验证循环重定向保留次数限制并记录最后一跳。
func TestRedirectLimitDiagnostics(t *testing.T) {
	output := captureRedirectLog(t)
	requests := 0
	c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
		requests++
		response := htmlResponse(r, http.StatusMovedPermanently, "")
		response.Header.Set("Location", "/private-path?token=secret-query")
		return response, nil
	})
	_, err := c.Search(context.Background(), c.Site(), "secret-search", 1)
	assertCode(t, err, "JPTT_HTTP_REDIRECT_LIMIT")
	for _, field := range []string{"[JPTT_HTTP_REDIRECT_LIMIT]", "跳数=5", "状态=301", "跨初始来源=false"} {
		if !strings.Contains(output.String(), field) {
			t.Errorf("次数限制日志缺少字段 %q", field)
		}
	}
	if requests != 5 {
		t.Fatalf("重定向次数限制改变：%d", requests)
	}
	assertRedirectLogRedacted(t, output.String())
}

// TestSearchRedirectChainReportsPreviousHop 验证多跳诊断的来源是上一跳，跨域判断仍针对初始来源。
func TestSearchRedirectChainReportsPreviousHop(t *testing.T) {
	output := captureRedirectLog(t)
	requests := 0
	c := newClient(t, "https://video.example", func(r *http.Request) (*http.Response, error) {
		requests++
		response := htmlResponse(r, http.StatusFound, "")
		if requests == 1 {
			response.Header.Set("Location", "https://bridge.example/private-path?token=secret-query")
		} else {
			response.Header.Set("Location", "http://video.example/private-path#secret-fragment")
		}
		return response, nil
	})
	_, err := c.Search(context.Background(), c.Site(), "secret-search", 1)
	assertCode(t, err, "JPTT_HTTP_REDIRECT_URL")
	var rejected string
	for _, line := range strings.Split(output.String(), "\n") {
		if strings.Contains(line, "[JPTT_HTTP_REDIRECT_URL]") {
			rejected = line
		}
	}
	for _, field := range []string{"跳数=2", `来源={协议="https" 主机="bridge.example"`, `目标={协议="http" 主机="video.example"`, "跨初始来源=true"} {
		if !strings.Contains(rejected, field) {
			t.Errorf("多跳拒绝日志缺少字段 %q", field)
		}
	}
	if requests != 2 {
		t.Fatalf("不安全的第三跳仍被请求：%d", requests)
	}
	assertRedirectLogRedacted(t, output.String())
}

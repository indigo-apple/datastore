package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 预检要放行自定义请求头（否则前端配了 X-Api-Key 之类会被浏览器拦下）。
func TestCORSPreflightEchoesRequestHeaders(t *testing.T) {
	c := newCORSRule([]string{"*"})
	r := httptest.NewRequest(http.MethodOptions, "/healthz", nil)
	r.Header.Set("Origin", "http://127.0.0.1:5199")
	r.Header.Set("Access-Control-Request-Headers", "x-api-key, authorization")
	w := httptest.NewRecorder()
	if handled := c.apply(w, r); !handled {
		t.Fatal("预检请求应被 CORS 处理掉")
	}
	if got := w.Header().Get("Access-Control-Allow-Headers"); got != "x-api-key, authorization" {
		t.Fatalf("Allow-Headers = %q, 应回显请求头", got)
	}
	if w.Code != http.StatusNoContent {
		t.Fatalf("状态码 %d, want 204", w.Code)
	}

	// 无预检头时回落默认集合
	w2 := httptest.NewRecorder()
	r2 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	r2.Header.Set("Origin", "http://127.0.0.1:5199")
	c.apply(w2, r2)
	if got := w2.Header().Get("Access-Control-Allow-Headers"); got != "Authorization, Content-Type" {
		t.Fatalf("默认 Allow-Headers = %q", got)
	}
}

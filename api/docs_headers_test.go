package api

import (
	"encoding/base64"
	"strings"
	"testing"
)

// /docs 的 ?hdrs= 会把自定义请求头注入页面（封装服务自己的鉴权体系用）。
func TestDocsPageInjectsHeaders(t *testing.T) {
	if got := decodeHeadersParam(""); len(got) != 0 {
		t.Fatalf("空参数应返回空 map: %v", got)
	}
	if got := decodeHeadersParam("!!not-base64!!"); len(got) != 0 {
		t.Fatalf("非法 base64 应返回空 map: %v", got)
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(`{"X-Api-Key":"k1","X-Tenant-Id":"t1"}`))
	got := decodeHeadersParam(encoded)
	if got["X-Api-Key"] != "k1" || got["X-Tenant-Id"] != "t1" {
		t.Fatalf("解码结果不对: %v", got)
	}
	page := renderDocsHTML("", got)
	if !strings.Contains(page, `"X-Api-Key":"k1"`) {
		t.Fatalf("页面未注入自定义请求头: %s", page)
	}
	if !strings.Contains(page, "dsWithHeaders") {
		t.Fatal("页面应通过 dsWithHeaders 给 fetch 与 Try it out 统一加头")
	}
}

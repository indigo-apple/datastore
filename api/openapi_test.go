package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// rawGetDoc 请求文档类接口并返回原始字节与响应头（文档是原始 OpenAPI JSON，不套信封）。
func rawGetDoc(t *testing.T, url, token string, hdr map[string]string) (int, []byte, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body, resp.Header
}

func TestOpenAPIDoc(t *testing.T) {
	eng, err := ds.New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	srv := httptest.NewServer(api.New(eng, api.WithToken("s3cret")))
	defer srv.Close()
	c := &client{t: t, base: srv.URL, token: "s3cret"}

	// SQL 数据源（不真正连接，仅用于文档生成）+ HTTP 数据源
	if code, out := c.do("PUT", "/sources", `{"name":"db","type":"mysql","host":"127.0.0.1","database":"demo"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources db = %d %v", code, out)
	}
	if code, out := c.do("PUT", "/sources", `{"name":"web","type":"http","base_url":"http://127.0.0.1:1"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources web = %d %v", code, out)
	}

	// SQL 数据集：声明的参数 + 自动发现的占位符 + 排序白名单 + 分页
	if code, out := c.do("PUT", "/datasets", `{
		"name":"orders",
		"source":"db",
		"description":"订单列表",
		"sql":"SELECT id, amount, created_at FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}} {{if .tenant}} AND tenant = :tenant {{end}} {{if .sort}} ORDER BY {{order .sort}} {{end}}",
		"sort_whitelist":{"newest":"id DESC","amount":"amount DESC"},
		"columns":[{"name":"id","kind":"int64"},{"name":"amount","kind":"decimal"},{"name":"created_at","kind":"time"}],
		"params":[
			{"name":"status","kind":"string","enum":["paid","open"]},
			{"name":"tenant","kind":"string","required":true},
			{"name":"minAmount","kind":"float64","min":0,"max":10000}
		],
		"paging":{"mode":"auto","count":"auto","page_param":"page","limit_param":"pageSize","default_limit":20,"max_limit":500}
	}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets orders = %d %v", code, out)
	}

	// HTTP 数据集：透传，不展开字段
	if code, out := c.do("PUT", "/datasets", `{
		"name":"items","source":"web","method":"GET","path":"/items",
		"description":"上游条目（透传）","raw_response":true
	}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets items = %d %v", code, out)
	}

	code, body, hdr := rawGetDoc(t, srv.URL+"/openapi.json", "s3cret", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /openapi.json = %d %s", code, body)
	}
	if ct := hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if hdr.Get("X-Doc-Cache") != "miss" {
		t.Fatalf("首次生成应 miss，得到 %q", hdr.Get("X-Doc-Cache"))
	}
	etag := hdr.Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}

	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("文档不是合法 JSON: %v", err)
	}
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.0") {
		t.Fatalf("openapi 版本不对: %v", doc["openapi"])
	}
	paths, _ := doc["paths"].(map[string]any)
	orders := paths["/datasets/orders/query"].(map[string]any)["get"].(map[string]any)
	items := paths["/datasets/items/query"].(map[string]any)["get"].(map[string]any)

	// SQL 数据集参数齐全
	params := map[string]map[string]any{}
	for _, raw := range orders["parameters"].([]any) {
		p := raw.(map[string]any)
		params[p["name"].(string)] = p
	}
	for _, want := range []string{"status", "tenant", "minAmount", "pageSize", "offset", "page", "sort", "_limit"} {
		if _, ok := params[want]; !ok {
			t.Fatalf("缺少参数 %s，已有: %v", want, keysOf(params))
		}
	}
	if params["tenant"]["required"] != true {
		t.Fatalf("tenant 应为 required: %v", params["tenant"])
	}
	statusSchema := params["status"]["schema"].(map[string]any)
	if len(statusSchema["enum"].([]any)) != 2 {
		t.Fatalf("status enum 丢失: %v", statusSchema)
	}
	minSchema := params["minAmount"]["schema"].(map[string]any)
	if minSchema["type"] != "number" || minSchema["maximum"].(float64) != 10000 {
		t.Fatalf("minAmount schema 不对: %v", minSchema)
	}
	sortEnum := params["sort"]["schema"].(map[string]any)["enum"].([]any)
	if len(sortEnum) != 2 {
		t.Fatalf("sort 白名单未生成 enum: %v", sortEnum)
	}

	// SQL 响应结构：rows 列 + 分页字段
	dataSchema := orders["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["properties"].(map[string]any)["data"].(map[string]any)
	dataProps := dataSchema["properties"].(map[string]any)
	for _, want := range []string{"rows", "truncated", "page", "page_size", "total", "total_pages", "has_more"} {
		if _, ok := dataProps[want]; !ok {
			t.Fatalf("响应 data 缺 %s: %v", want, keysOfAny(dataProps))
		}
	}
	rowProps := dataProps["rows"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	if rowProps["id"].(map[string]any)["type"] != "integer" ||
		rowProps["amount"].(map[string]any)["type"] != "string" ||
		rowProps["created_at"].(map[string]any)["format"] != "date-time" {
		t.Fatalf("列类型映射不对: %v", rowProps)
	}

	// HTTP 数据集：透传，不展开参数/字段
	if ps, ok := items["parameters"].([]any); !ok || len(ps) != 0 {
		t.Fatalf("HTTP 数据集不应展开参数: %v", items["parameters"])
	}
	itemData := items["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["properties"].(map[string]any)["data"].(map[string]any)
	if itemData["description"] == nil {
		t.Fatalf("HTTP 数据集响应应有透传说明: %v", itemData)
	}
	if _, hasProps := itemData["properties"]; hasProps {
		t.Fatalf("HTTP 数据集响应不应展开字段: %v", itemData)
	}

	// 第二次请求命中缓存，字节一致
	code, body2, hdr2 := rawGetDoc(t, srv.URL+"/openapi.json", "s3cret", nil)
	if code != http.StatusOK || hdr2.Get("X-Doc-Cache") != "hit" {
		t.Fatalf("第二次请求应命中缓存: code=%d cache=%q", code, hdr2.Get("X-Doc-Cache"))
	}
	if string(body2) != string(body) {
		t.Fatal("缓存命中的字节与首次不一致")
	}

	// If-None-Match 走 304
	code, _, _ = rawGetDoc(t, srv.URL+"/openapi.json", "s3cret", map[string]string{"If-None-Match": etag})
	if code != http.StatusNotModified {
		t.Fatalf("If-None-Match 应返回 304，得到 %d", code)
	}

	// 改配置后自动失效：新列出现在文档里，缓存重新生成
	if code, out := c.do("PUT", "/datasets", `{
		"name":"orders","source":"db",
		"sql":"SELECT id, amount, created_at, note FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}}",
		"columns":[{"name":"id","kind":"int64"},{"name":"amount","kind":"decimal"},{"name":"created_at","kind":"time"},{"name":"note","kind":"string"}]
	}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets orders(更新) = %d %v", code, out)
	}
	code, body3, hdr3 := rawGetDoc(t, srv.URL+"/openapi.json", "s3cret", nil)
	if code != http.StatusOK || hdr3.Get("X-Doc-Cache") != "miss" {
		t.Fatalf("配置变更后应重新生成: code=%d cache=%q", code, hdr3.Get("X-Doc-Cache"))
	}
	var doc3 map[string]any
	if err := json.Unmarshal(body3, &doc3); err != nil {
		t.Fatal(err)
	}
	o3 := doc3["paths"].(map[string]any)["/datasets/orders/query"].(map[string]any)["get"].(map[string]any)
	d3 := o3["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["properties"].(map[string]any)["data"].(map[string]any)
	rp3 := d3["properties"].(map[string]any)["rows"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	if _, ok := rp3["note"]; !ok {
		t.Fatalf("更新后的列 note 未出现在文档: %v", rp3)
	}
	if doc3["info"].(map[string]any)["version"] == doc["info"].(map[string]any)["version"] {
		t.Fatal("配置变更后文档 version 应变")
	}

	// 未带 token 仍被鉴权拦下
	code, _, _ = rawGetDoc(t, srv.URL+"/openapi.json", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未鉴权应 401，得到 %d", code)
	}

	// /docs 返回 HTML 页面（带 Authorization 头）
	code, page, hdrPage := rawGetDoc(t, srv.URL+"/docs", "s3cret", nil)
	if code != http.StatusOK || !strings.HasPrefix(hdrPage.Get("Content-Type"), "text/html") {
		t.Fatalf("/docs = %d ct=%q", code, hdrPage.Get("Content-Type"))
	}
	if !strings.Contains(string(page), "openapi.json") {
		t.Fatal("/docs 页面未引用 openapi.json")
	}
	// Swagger UI 的 Try it out 必须跟着挂载前缀走：页面要把从 location 反推的 <base> 写进 spec.servers
	if !strings.Contains(string(page), "spec.servers") || !strings.Contains(string(page), "DS_BASE") {
		t.Fatal("/docs 页面应把 DS_BASE（挂载前缀）注入 spec.servers，否则 Try it out 会丢掉前缀")
	}

	// 浏览器新标签直接打开：/docs?token=... 与 /openapi.json?token=... 免 Authorization 头
	code, page2, _ := rawGetDoc(t, srv.URL+"/docs?token=s3cret", "", nil)
	if code != http.StatusOK || !strings.Contains(string(page2), `"s3cret"`) {
		t.Fatalf("/docs?token= 应 200 且内嵌 token: code=%d", code)
	}
	if !strings.Contains(string(page2), "requestInterceptor") {
		t.Fatal("/docs 页面应注入 requestInterceptor 以带上 token")
	}
	code, _, _ = rawGetDoc(t, srv.URL+"/openapi.json?token=s3cret", "", nil)
	if code != http.StatusOK {
		t.Fatalf("/openapi.json?token= 应 200，得到 %d", code)
	}
	// 错误 token / 非文档路径 query token 不放行
	code, _, _ = rawGetDoc(t, srv.URL+"/openapi.json?token=wrong", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("错误 query token 应 401，得到 %d", code)
	}
	code, _, _ = rawGetDoc(t, srv.URL+"/datasets?token=s3cret", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("非文档路径不接受 query token，应 401，得到 %d", code)
	}
}

func keysOf(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func keysOfAny(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

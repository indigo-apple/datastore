package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// rawGet 返回原始响应体（不做信封解包），用于断言统一响应体本身。
func rawGet(t *testing.T, url, token string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	return resp.StatusCode, out
}

// 所有接口统一响应体：{code, message, data}；查询 data 里不含调试字段。
func TestResponseEnvelope(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[{"id":"a","name":"A"}]}}`))
	}))
	defer stub.Close()

	eng, err := ds.New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	srv := httptest.NewServer(api.New(eng, api.WithToken("s3cret")))
	defer srv.Close()
	c := &client{t: t, base: srv.URL, token: "s3cret"}

	if code, out := c.do("PUT", "/sources", `{"name":"web","type":"http","base_url":"`+stub.URL+`"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	if code, out := c.do("PUT", "/datasets", `{
		"name":"items","source":"web","method":"GET","path":"/items",
		"records_path":"data.items","columns":[{"name":"id"},{"name":"name"}]}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets = %d %v", code, out)
	}

	// 成功：code=0 / message=ok / data 只含业务字段
	code, env := rawGet(t, srv.URL+"/datasets/items/query", "s3cret")
	if code != http.StatusOK {
		t.Fatalf("query = %d %v", code, env)
	}
	if env["code"].(float64) != 0 || env["message"] != "ok" {
		t.Fatalf("信封不对: %v", env)
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 不是对象: %v", env)
	}
	if _, ok := data["rows"]; !ok {
		t.Fatalf("data 缺 rows: %v", data)
	}
	for _, k := range []string{"name", "rev", "columns", "count", "elapsed_ms", "limit", "offset"} {
		if _, ok := data[k]; ok {
			t.Fatalf("data 不应暴露调试字段 %s: %v", k, data)
		}
	}

	// 失败：code=HTTP 状态码 / message 有内容 / data=null
	code, env = rawGet(t, srv.URL+"/datasets/nope/query", "s3cret")
	if code != http.StatusNotFound {
		t.Fatalf("未知 dataset 状态码 = %d, want 404", code)
	}
	if env["code"].(float64) != float64(http.StatusNotFound) {
		t.Fatalf("失败信封 code = %v, want 404", env["code"])
	}
	if env["message"] == "" || env["data"] != nil {
		t.Fatalf("失败信封不对: %v", env)
	}

	// 其它接口也走同一信封
	code, env = rawGet(t, srv.URL+"/healthz", "s3cret")
	if code != http.StatusOK || env["code"].(float64) != 0 {
		t.Fatalf("healthz 信封不对: %d %v", code, env)
	}
}

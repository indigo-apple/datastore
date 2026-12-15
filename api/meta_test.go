package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// HTTP 数据集用 meta_paths 从响应根提取 total/page 等元信息，并进查询响应的 data。
func TestHTTPMetaPaths(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/t_server_logs:list" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"data":[{"id":1}],"meta":{"count":23,"page":1,"pageSize":2,"totalPage":12}}}`))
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

	if code, out := c.do("PUT", "/sources", `{"name":"web","type":"http","base_url":"`+stub.URL+`/api"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	if code, out := c.do("PUT", "/datasets", `{
		"name":"logs","source":"web","kind":"http","method":"GET","path":"t_server_logs:list",
		"records_path":"data.data",
		"response_fields":{"total":"data.meta.count","page":"data.meta.page","page_size":"data.meta.pageSize","total_pages":"data.meta.totalPage","meta_obj":"data.meta"},
		"columns":[{"name":"id","kind":"int64"}]}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets = %d %v", code, out)
	}

	code, out := c.do("GET", "/datasets/logs/query", "")
	if code != http.StatusOK {
		t.Fatalf("query = %d %v", code, out)
	}
	for k, want := range map[string]float64{"total": 23, "page": 1, "page_size": 2, "total_pages": 12} {
		got, ok := out[k].(float64)
		if !ok || got != want {
			t.Fatalf("data[%s] = %v, want %v (data=%v)", k, out[k], want, out)
		}
	}
	if rows, _ := out["rows"].([]any); len(rows) != 1 {
		t.Fatalf("rows = %v", out["rows"])
	}
	// 自定义键：整块对象原样返回
	mo, ok := out["meta_obj"].(map[string]any)
	if !ok || mo["totalPage"] != float64(12) {
		t.Fatalf("meta_obj = %v", out["meta_obj"])
	}

	// 旧名 meta_paths 仍兼容；且 total + page_size 有、total_pages 没配 → 自动算
	if code, out := c.do("PUT", "/datasets", `{
		"name":"logs2","source":"web","kind":"http","method":"GET","path":"t_server_logs:list",
		"records_path":"data.data",
		"meta_paths":{"total":"data.meta.count","page_size":"data.meta.pageSize"},
		"columns":[{"name":"id","kind":"int64"}]}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets logs2 = %d %v", code, out)
	}
	code, out = c.do("GET", "/datasets/logs2/query", "")
	if code != http.StatusOK {
		t.Fatalf("query logs2 = %d %v", code, out)
	}
	if got := out["total_pages"]; got != float64(12) {
		t.Fatalf("auto total_pages = %v, want 12", got)
	}
}

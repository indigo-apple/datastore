package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// HTTP raw_response：透传模式，不解析记录，直接把上游 JSON 作为 data 返回。
func TestHTTPRawPassthrough(t *testing.T) {
	var gotQuery string
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/t_server_logs:list" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"data":[{"id":1,"name":"log-a"}],"meta":{"count":23,"page":2,"pageSize":3,"totalPage":8}}}`))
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

	if code, out := c.do("PUT", "/sources",
		`{"name":"moer","type":"http","base_url":"`+stub.URL+`/api","pass_through_query":true}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	// 不声明 columns 也能通过（raw_response 模式）
	if code, out := c.do("PUT", "/datasets", `{
		"name":"logs","source":"moer","kind":"http","method":"GET",
		"path":"t_server_logs:list","raw_response":true}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets = %d %v", code, out)
	}

	// 参数（标量 / 数组 / 对象）原样透传给上游
	code, out := c.do("GET", "/datasets/logs/query?page=2&pageSize=3&sort[]=-createdAt&appends[]=f_server&appends[]=createdBy&filter=%7B%7D", "")
	if code != http.StatusOK {
		t.Fatalf("query = %d %v", code, out)
	}
	// data 就是上游响应体，原样嵌套
	inner, ok := out["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 不是上游对象: %v", out)
	}
	meta := inner["meta"].(map[string]any)
	if meta["count"] != float64(23) || meta["page"] != float64(2) {
		t.Fatalf("meta = %v", meta)
	}
	if _, ok := out["rows"]; ok {
		t.Fatalf("透传模式不应出现 rows: %v", out)
	}

	want := "appends%5B%5D=f_server&appends%5B%5D=createdBy&filter=%7B%7D&page=2&pageSize=3&sort%5B%5D=-createdAt"
	if gotQuery != want {
		t.Fatalf("上游收到的 query = %q, want %q", gotQuery, want)
	}

	// 非法组合：raw_response 只能用于 http 数据集
	if code, _ := c.do("PUT", "/datasets", `{
		"name":"bad","source":"moer","kind":"http","method":"GET",
		"path":"/x","raw_response":true,"nest":{"key":["id"],"fields":[{"name":"id"}]}}`); code != http.StatusBadRequest {
		t.Fatalf("raw_response + nest 应被拒，实际 %d", code)
	}
}

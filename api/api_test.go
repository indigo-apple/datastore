package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

func newStubAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/items" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[
			{"id":"a","name":"A"},
			{"id":"b","name":"B"}
		]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

type client struct {
	t     *testing.T
	base  string
	token string
}

func (c *client) do(method, path, body string) (int, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	// 统一响应体 {"code":0,"message":"ok","data":...}：测试直接对 data 断言，
	// 失败时 data 为 null，返回整个信封（含 code/message）。
	var env map[string]any
	dec := json.NewDecoder(resp.Body)
	_ = dec.Decode(&env)
	if d, ok := env["data"].(map[string]any); ok {
		return resp.StatusCode, d
	}
	return resp.StatusCode, env
}

func specFor(stubURL string) string {
	return `{
	  "sources": [{"name": "web", "type": "http", "base_url": "` + stubURL + `", "bearer": "tok_abc"}],
	  "datasets": [{
	    "name": "items",
	    "source": "web",
	    "method": "GET",
	    "path": "/items",
	    "records_path": "data.items",
	    "columns": [{"name": "id", "kind": "string"}, {"name": "name", "kind": "string"}]
	  }]
	}`
}

func TestConfigAPIEndToEnd(t *testing.T) {
	stub := newStubAPI(t)
	eng, err := ds.New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	srv := httptest.NewServer(api.New(eng, api.WithToken("s3cret")))
	defer srv.Close()
	c := &client{t: t, base: srv.URL, token: "s3cret"}

	// 无 token → 401
	if code, _ := (&client{t: t, base: srv.URL}).do("GET", "/config", ""); code != http.StatusUnauthorized {
		t.Fatalf("无 token 状态码 = %d, want 401", code)
	}

	// 应用整份配置
	code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL))
	if code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}
	if out["rev"].(float64) != 2 {
		t.Fatalf("rev = %v, want 2", out["rev"])
	}

	// 查看配置
	code, out = c.do("GET", "/config", "")
	if code != http.StatusOK {
		t.Fatalf("GET /config = %d", code)
	}
	spec := out["spec"].(map[string]any)
	srcs := spec["sources"].([]any)
	if len(srcs) != 1 {
		t.Fatalf("sources = %v", srcs)
	}
	src := srcs[0].(map[string]any)
	if src["bearer"] != "***" {
		t.Fatalf("bearer 未脱敏: %v", src["bearer"])
	}
	if src["base_url"] != stub.URL {
		t.Fatalf("base_url = %v, want %v", src["base_url"], stub.URL)
	}

	// 明文导出
	code, out = c.do("GET", "/config?secrets=1", "")
	if code != http.StatusOK {
		t.Fatalf("GET /config?secrets=1 = %d", code)
	}
	spec = out["spec"].(map[string]any)
	if b := spec["sources"].([]any)[0].(map[string]any)["bearer"]; b != "tok_abc" {
		t.Fatalf("secrets 导出 bearer = %v", b)
	}

	// 查询
	code, out = c.do("POST", "/datasets/items/query", `{"params":{},"limit":10}`)
	if code != http.StatusOK {
		t.Fatalf("query = %d %v", code, out)
	}
	rows := out["rows"].([]any)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	first := rows[0].(map[string]any)
	if first["id"] != "a" || first["name"] != "A" {
		t.Fatalf("row = %v", first)
	}

	// limit 截断
	code, out = c.do("POST", "/datasets/items/query", `{"limit":1}`)
	if code != http.StatusOK {
		t.Fatalf("query limit = %d", code)
	}
	if len(out["rows"].([]any)) != 1 || out["truncated"] != true {
		t.Fatalf("limit 未生效: %v", out)
	}

	// 不存在的 dataset → 404
	if code, _ := c.do("POST", "/datasets/nope/query", "{}"); code != http.StatusNotFound {
		t.Fatalf("未知 dataset 状态码 = %d, want 404", code)
	}
}

func TestConfigAPIMutations(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	srv := httptest.NewServer(api.New(eng))
	defer srv.Close()
	c := &client{t: t, base: srv.URL}

	// 单个 source + 单个 dataset 分别 PUT
	if code, out := c.do("PUT", "/sources",
		`{"name":"web","type":"http","base_url":"`+stub.URL+`"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	if code, out := c.do("PUT", "/datasets", `{
		"name":"items","source":"web","method":"GET","path":"/items",
		"records_path":"data.items","columns":[{"name":"id"},{"name":"name"}]}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets = %d %v", code, out)
	}

	code, out := c.do("GET", "/datasets", "")
	if code != http.StatusOK {
		t.Fatalf("GET /datasets = %d", code)
	}
	if n := len(out["datasets"].([]any)); n != 1 {
		t.Fatalf("datasets = %d, want 1", n)
	}
	if code, out := c.do("GET", "/datasets/items", ""); code != http.StatusOK {
		t.Fatalf("GET /datasets/items = %d %v", code, out)
	}
	if code, out := c.do("GET", "/sources/web", ""); code != http.StatusOK {
		t.Fatalf("GET /sources/web = %d %v", code, out)
	}

	// 被引用的 source 不能删
	if code, _ := c.do("DELETE", "/sources/web", ""); code == http.StatusOK {
		t.Fatal("被引用的 source 被删掉了")
	}
	// 先删 dataset 再删 source
	if code, out := c.do("DELETE", "/datasets/items", ""); code != http.StatusOK {
		t.Fatalf("DELETE dataset = %d %v", code, out)
	}
	if code, out := c.do("DELETE", "/sources/web", ""); code != http.StatusOK {
		t.Fatalf("DELETE source = %d %v", code, out)
	}

	// 掩码配置不允许回写
	if code, _ := c.do("PUT", "/sources",
		`{"name":"x","type":"mysql","dsn":"u:***@tcp(h:3306)/d","secrets_masked":true}`); code != http.StatusBadRequest {
		t.Fatalf("掩码配置回写状态码应 400，实际 %d", code)
	}

	// 坏配置 → 400，且不生效
	if code, _ := c.do("PUT", "/datasets", `{"name":"bad","source":"ghost","sql":"SELECT 1","columns":[{"name":"id"}]}`); code != http.StatusBadRequest {
		t.Fatalf("坏配置状态码 = %d, want 400", code)
	}
	if n := len(eng.Snapshot().DataSets); n != 0 {
		t.Fatalf("坏配置生效了: %d", n)
	}
}

func TestConfigAPIReadOnly(t *testing.T) {
	eng, _ := ds.New()
	defer eng.Close()
	srv := httptest.NewServer(api.New(eng, api.ReadOnly()))
	defer srv.Close()
	c := &client{t: t, base: srv.URL}

	if code, _ := c.do("GET", "/config", ""); code != http.StatusOK {
		t.Fatalf("只读模式 GET = %d", code)
	}
	if code, _ := c.do("PUT", "/config", `{"sources":[]}`); code != http.StatusForbidden {
		t.Fatalf("只读模式 PUT = %d, want 403", code)
	}
	if code, _ := c.do("GET", "/healthz", ""); code != http.StatusOK {
		t.Fatalf("healthz = %d", code)
	}
}

func TestCORS(t *testing.T) {
	eng, _ := ds.New()
	defer eng.Close()
	srv := httptest.NewServer(api.New(eng, api.WithCORS("*")))
	defer srv.Close()

	// 预检
	req, _ := http.NewRequest(http.MethodOptions, srv.URL+"/config", nil)
	req.Header.Set("Origin", "http://localhost:5199")
	req.Header.Set("Access-Control-Request-Method", "PUT")
	req.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("预检状态码 = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Allow-Origin = %q", got)
	}
	if !strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "PUT") {
		t.Fatalf("Allow-Methods = %q", resp.Header.Get("Access-Control-Allow-Methods"))
	}

	// 实际请求也带 CORS 头
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req2.Header.Set("Origin", "http://localhost:5199")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("实际请求缺 CORS 头")
	}

	// 指定来源白名单
	srv2 := httptest.NewServer(api.New(eng, api.WithCORS("http://a.com")))
	defer srv2.Close()
	req3, _ := http.NewRequest(http.MethodOptions, srv2.URL+"/config", nil)
	req3.Header.Set("Origin", "http://b.com")
	resp3, _ := http.DefaultClient.Do(req3)
	resp3.Body.Close()
	if resp3.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("非白名单来源不应放行")
	}
}

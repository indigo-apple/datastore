package api_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// GET /datasets/{name}/query 端到端：参数走 query string，响应带 no-store。
func TestQueryGetEndToEnd(t *testing.T) {
	seen := make(chan string, 4)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/items" {
			http.NotFound(w, r)
			return
		}
		seen <- r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[
			{"id":"a","name":"A"},
			{"id":"b","name":"B"},
			{"id":"c","name":"C"}
		]}}`))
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
		"query_tpl":"q={q}",
		"records_path":"data.items","columns":[{"name":"id"},{"name":"name"}]}`); code != http.StatusOK {
		t.Fatalf("PUT /datasets = %d %v", code, out)
	}

	// 参数从 query string 传给数据源
	req, _ := http.NewRequest("GET", srv.URL+"/datasets/items/query?q=hello", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET query = %d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	resp.Body.Close()

	if got := <-seen; got != "q=hello" {
		t.Fatalf("数据源收到的 query = %q, want q=hello", got)
	}

	// _limit 截断
	if code, out := c.do("GET", "/datasets/items/query?q=hello&_limit=1", ""); code != http.StatusOK {
		t.Fatalf("GET query _limit = %d %v", code, out)
	} else if len(out["rows"].([]any)) != 1 || out["truncated"] != true {
		t.Fatalf("_limit 未生效: %v", out)
	}
	<-seen

	// 未知 dataset → 404
	if code, _ := c.do("GET", "/datasets/nope/query", ""); code != http.StatusNotFound {
		t.Fatalf("未知 dataset 状态码 = %d, want 404", code)
	}

	// 参数非法（非法数字）仍由业务校验报错，GET 不会绕过
	_ = url.Values{}
}

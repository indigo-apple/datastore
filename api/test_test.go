package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

func newAPIServer(t *testing.T, eng *ds.Engine) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(api.New(eng))
	t.Cleanup(srv.Close)
	return srv
}

// TestSourceTestEndpoint 覆盖「测试连接」：未保存的配置也能测，失败不写进引擎。
func TestSourceTestEndpoint(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	srv := newAPIServer(t, eng)
	c := &client{t: t, base: srv.URL}

	// 可达的 HTTP 源 → ok
	code, out := c.do("POST", "/sources/test",
		`{"name":"web","type":"http","base_url":"`+stub.URL+`","bearer":"tok"}`)
	if code != http.StatusOK {
		t.Fatalf("POST /sources/test = %d %v", code, out)
	}
	if out["ok"] != true {
		t.Fatalf("可达的 base_url 应测通: %v", out)
	}
	if out["addr"] == "" {
		t.Fatalf("缺少脱敏地址: %v", out)
	}

	// 不可达的 HTTP 源 → ok=false + error，但 HTTP 仍是 200
	code, out = c.do("POST", "/sources/test",
		`{"name":"dead","type":"http","base_url":"http://127.0.0.1:1","client_timeout":"2s"}`)
	if code != http.StatusOK {
		t.Fatalf("不可达源应返回 200 + ok=false，实际 %d", code)
	}
	if out["ok"] != false || out["error"] == nil {
		t.Fatalf("不可达源应报错: %v", out)
	}

	// 配置非法（缺字段）也是 ok=false，不 panic
	if _, out := c.do("POST", "/sources/test", `{"name":"bad","type":"mysql","host":"h"}`); out["ok"] != false {
		t.Fatalf("缺 database 应失败: %v", out)
	}

	// 掩码配置不能用来测（会被当成真实密码）
	if _, out := c.do("POST", "/sources/test",
		`{"name":"m","type":"mysql","host":"h","database":"d","password":"***","secrets_masked":true}`); out["ok"] != false {
		t.Fatalf("掩码配置应被拒: %v", out)
	}

	// 测试不该把任何配置写进引擎
	if n := len(eng.Snapshot().Sources); n != 0 {
		t.Fatalf("测试污染了引擎配置: %d 个 source", n)
	}
}

// TestSavedSourceTestEndpoint 覆盖「测试已保存的数据源」。
func TestSavedSourceTestEndpoint(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	srv := newAPIServer(t, eng)
	c := &client{t: t, base: srv.URL}

	if code, out := c.do("PUT", "/sources",
		`{"name":"web","type":"http","base_url":"`+stub.URL+`"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	code, out := c.do("POST", "/sources/web/test", "")
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("POST /sources/web/test = %d %v", code, out)
	}
	if code, _ := c.do("POST", "/sources/ghost/test", ""); code != http.StatusNotFound {
		t.Fatalf("未知 source 应 404，实际 %d", code)
	}
}

// TestDataSetTestEndpoint 覆盖「数据集试跑」：不保存即可看结果。
func TestDataSetTestEndpoint(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	srv := newAPIServer(t, eng)
	c := &client{t: t, base: srv.URL}

	if code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL)); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}

	// 未保存的新数据集（同一个已注册 source）直接试跑
	body := `{"dataset":{"name":"items2","source":"web","method":"GET","path":"/items",
		"records_path":"data.items","columns":[{"name":"id"},{"name":"name"}]},"limit":1}`
	code, out := c.do("POST", "/datasets/test", body)
	if code != http.StatusOK {
		t.Fatalf("POST /datasets/test = %d %v", code, out)
	}
	if out["ok"] != true {
		t.Fatalf("试跑应成功: %v", out)
	}
	if out["count"].(float64) != 1 || out["truncated"] != true {
		t.Fatalf("limit 未生效: %v", out)
	}
	cols := out["columns"].([]any)
	if len(cols) != 2 {
		t.Fatalf("columns = %v", cols)
	}

	// 列名在响应里不存在 → 取值为 nil（不报错，方便先跑通再改列名）
	miss := `{"dataset":{"name":"miss","source":"web","method":"GET","path":"/items",
		"records_path":"data.items","columns":[{"name":"nope","kind":"int64"}]}}`
	_, out = c.do("POST", "/datasets/test", miss)
	if out["ok"] != true || out["count"].(float64) != 2 {
		t.Fatalf("缺列应取 nil 而不是失败: %v", out)
	}
	rows := out["rows"].([]any)
	if rows[0].(map[string]any)["nope"] != nil {
		t.Fatalf("缺失列应为 null: %v", rows[0])
	}

	// 路径不存在 → 上游 404，ok=false 并给出原因
	badPath := `{"dataset":{"name":"bad","source":"web","method":"GET","path":"/nope",
		"columns":[{"name":"id"}]}}`
	if _, out := c.do("POST", "/datasets/test", badPath); out["ok"] != false {
		t.Fatalf("404 路径应报错: %v", out)
	}

	// 引用了不存在的 source
	if _, out := c.do("POST", "/datasets/test",
		`{"dataset":{"name":"x","source":"ghost","sql":"SELECT 1","columns":[{"name":"id"}]}}`); out["ok"] != false {
		t.Fatalf("未知 source 应失败: %v", out)
	}

	// 试跑不注册数据集
	if n := len(eng.Snapshot().DataSets); n != 1 {
		t.Fatalf("试跑污染了引擎: %d 个 dataset", n)
	}
}

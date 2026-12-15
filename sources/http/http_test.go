package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/indigo-apple/datastore/core"
	httpsrc "github.com/indigo-apple/datastore/sources/http"
)

func stubServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v2/items" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"items":[
			{"id":"a","price":"1.50"},
			{"id":"b","price":"2.50"}
		]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func dataSet() *core.DataSet {
	d := core.NewDataSet("items")
	d.Source = "web"
	d.Kind = core.HTTPQuery
	d.Method = "GET"
	d.Path = "/v2/items"
	d.RecordsPath = "data.items"
	d.Cols = []core.Column{
		core.Col("id", core.String),
		core.Col("price", core.Decimal),
	}
	return d
}

func TestDriverQuery(t *testing.T) {
	srv := stubServer(t)
	src := httpsrc.New(srv.URL, httpsrc.Bearer("tok"), httpsrc.QPS(1000))
	defer src.Close()

	d := dataSet()
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}
	cur, err := src.Query(context.Background(), d, nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()

	var rows []core.Row
	for cur.Next() {
		rows = append(rows, cur.Row())
	}
	if err := cur.Err(); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0]["id"] != "a" || rows[0]["price"] != "1.50" {
		t.Fatalf("row = %v", rows[0])
	}
	if cols := cur.Columns(); len(cols) != 2 || cols[0] != "id" {
		t.Fatalf("columns = %v", cols)
	}
}

func TestDriverAuthFailureAndNotFound(t *testing.T) {
	srv := stubServer(t)
	d := dataSet()

	bad := httpsrc.New(srv.URL, httpsrc.Bearer("wrong"), httpsrc.MaxRetries(0))
	defer bad.Close()
	_ = d.Compile()
	if _, err := bad.Query(context.Background(), d, nil); err == nil ||
		!strings.Contains(err.Error(), "401") {
		t.Fatalf("鉴权失败应报错: %v", err)
	}

	ok := httpsrc.New(srv.URL, httpsrc.Bearer("tok"))
	defer ok.Close()
	missing := dataSet()
	missing.Path = "/v2/nope"
	_ = missing.Compile()
	_, err := ok.Query(context.Background(), missing, nil)
	if err == nil {
		t.Fatal("404 应报错")
	}
}

func TestDriverMeta(t *testing.T) {
	src := httpsrc.New("https://api.example.com/v2",
		httpsrc.Bearer("tok"), httpsrc.Header("X-Key", "k"), httpsrc.QPS(5), httpsrc.PassThroughQuery(true))
	if src.Type() != "http" {
		t.Fatalf("type = %s", src.Type())
	}
	if got := src.Describe(); got != "https://api.example.com" {
		t.Fatalf("describe = %s", got)
	}
	sp := src.SpecMasked()
	if sp.BaseURL != "https://api.example.com/v2" || sp.Bearer != "***" || sp.Headers["X-Key"] != "***" {
		t.Fatalf("spec = %+v", sp)
	}
	if sp.QPS != 5 || !sp.PassThroughQuery {
		t.Fatalf("spec 丢了选项: %+v", sp)
	}
}

// NocoBase 风格的 :list 接口：路径带 :list 后缀，参数用 k[] 多值 + JSON filter。
func TestQueryNocoBaseStyle(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/t_server_logs:list" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"data":[{"id":1}]}}`))
	}))
	defer srv.Close()

	src := httpsrc.New(srv.URL+"/api", httpsrc.PassThroughQuery(true), httpsrc.QPS(1000))
	defer src.Close()

	d := core.NewDataSet("moer-server-logs")
	d.Source = "http"
	d.Kind = core.HTTPQuery
	d.Method = "GET"
	d.Path = "t_server_logs:list"
	d.RecordsPath = "data.data"
	d.Cols = []core.Column{core.Col("id", core.Int64)}
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}
	_, err := src.Query(context.Background(), d, core.Params{
		"page": 1, "pageSize": 20,
		"sort[]":    "-createdAt",
		"appends[]": []string{"f_server", "createdBy"},
		"filter":    map[string]any{},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	vals, err := url.ParseQuery(gotQuery)
	if err != nil {
		t.Fatal(err)
	}
	if got := vals["appends[]"]; len(got) != 2 || got[0] != "f_server" || got[1] != "createdBy" {
		t.Fatalf("appends[] = %v (raw=%s)", got, gotQuery)
	}
	if vals.Get("sort[]") != "-createdAt" {
		t.Fatalf("sort[] = %q (raw=%s)", vals.Get("sort[]"), gotQuery)
	}
	if vals.Get("filter") != "{}" {
		t.Fatalf("filter = %q (raw=%s)", vals.Get("filter"), gotQuery)
	}
	if vals.Get("page") != "1" || vals.Get("pageSize") != "20" {
		t.Fatalf("page/pageSize 丢失: %s", gotQuery)
	}
}

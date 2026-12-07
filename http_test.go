package datastore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

func TestHTTPCursorPaginationAndPassThrough(t *testing.T) {
	var (
		mu   sync.Mutex
		reqs []url.Values
		auth []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqs = append(reqs, r.URL.Query())
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"data":{"items":[
				{"id":"a","title":"A","price":"1.50"},
				{"id":"b","title":"B","price":"2.50"}],"next":"p2"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"items":[{"id":"c","title":"C","price":"3.50"}],"next":""}}`))
	}))
	defer srv.Close()

	eng, err := New(
		WithSource("api", HTTP(srv.URL, Bearer("tok"), PassThroughQuery(true))),
		WithDataSet("items",
			Endpoint("api", "GET", "/v1/items", QueryTpl("status={status}"), RecordsPath("data.items")),
			Pagination(CursorPagination("data.next", "cursor").MaxPages(3)),
			Columns(Col("id", String), Col("title", String), Col("price", Decimal)),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	cur, err := eng.Query(context.Background(), "items", Params{"status": "on", "extra": "xyz"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for cur.Next() {
		var row struct {
			ID    string
			Title string
			Price string
		}
		if err := cur.Scan(&row); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.ID)
	}
	if err := cur.Err(); err != nil {
		t.Fatal(err)
	}
	cur.Close()

	if len(ids) != 3 {
		t.Fatalf("rows=%v", ids)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("requests=%d", len(reqs))
	}
	if reqs[0].Get("status") != "on" || reqs[0].Get("extra") != "xyz" || reqs[0].Get("cursor") != "" {
		t.Fatalf("req1=%v", reqs[0])
	}
	if reqs[1].Get("cursor") != "p2" {
		t.Fatalf("req2=%v", reqs[1])
	}
	if auth[0] != "Bearer tok" {
		t.Fatalf("auth=%q", auth[0])
	}
}

func TestHTTPOffsetPagination(t *testing.T) {
	var offsets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		offsets = append(offsets, r.URL.Query().Get("offset"))
		switch r.URL.Query().Get("offset") {
		case "0":
			_, _ = w.Write([]byte(`[{"id":1},{"id":2}]`))
		default:
			_, _ = w.Write([]byte(`[{"id":3}]`))
		}
	}))
	defer srv.Close()

	eng, err := New(
		WithSource("api", HTTP(srv.URL)),
		WithDataSet("nums",
			Endpoint("api", "GET", "/nums"),
			Pagination(OffsetPagination("offset", "limit").MaxPages(5)),
			Columns(Col("id", Int64)),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	cur, err := eng.Query(context.Background(), "nums", Params{"limit": 2})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for cur.Next() {
		n++
	}
	cur.Close()
	if n != 3 {
		t.Fatalf("rows=%d offsets=%v", n, offsets)
	}
	if len(offsets) != 2 || offsets[0] != "0" || offsets[1] != "2" {
		t.Fatalf("offsets=%v", offsets)
	}
}

func TestHTTPRateLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"slow down"}`))
	}))
	defer srv.Close()

	eng, err := New(
		WithSource("api", HTTP(srv.URL, MaxRetries(0))),
		WithDataSet("x", Endpoint("api", "GET", "/x"), Columns(Col("id", Int64))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if _, err := eng.Query(context.Background(), "x", nil); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}
}

func TestHTTPPathPlaceholder(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	eng, err := New(
		WithSource("api", HTTP(srv.URL)),
		WithDataSet("user", Endpoint("api", "GET", "/users/{id}"), Columns(Col("id", Int64))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	cur, err := eng.Query(context.Background(), "user", Params{"id": 42})
	if err != nil {
		t.Fatal(err)
	}
	cur.Close()
	if gotPath != "/users/42" {
		t.Fatalf("path=%q", gotPath)
	}
}

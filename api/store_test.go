package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// fakeStore 记录每次回写的配置，用来断言"存下去的必须是整份配置"。
type fakeStore struct {
	mu    sync.Mutex
	saved []ds.Spec
}

func (f *fakeStore) Save(_ context.Context, sp ds.Spec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, sp)
	return nil
}

func (f *fakeStore) last() ds.Spec {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.saved) == 0 {
		return ds.Spec{}
	}
	return f.saved[len(f.saved)-1]
}

// TestPersistWritesWholeSpec 保证回写的是整份配置，而不是刚刚提交的那一条。
// 曾经踩过：Export(WithSecrets) 直接返回"最近一次 ApplySpec 的片段"，
// 结果 PUT /sources 之后库里只剩那一个 source，重启丢掉了其它所有配置。
func TestPersistWritesWholeSpec(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	store := &fakeStore{}
	c := &client{t: t, base: newAPIServerWith(eng, store).URL}

	// 先落一份含 1 source + 1 dataset 的完整配置
	if code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL)); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}
	if got := store.last(); len(got.Sources) != 1 || len(got.DataSets) != 1 {
		t.Fatalf("首次保存 = %d sources / %d datasets", len(got.Sources), len(got.DataSets))
	}
	// 明文凭据必须落库（否则重启后密码变 ***）
	if store.last().Sources[0].Bearer != "tok_abc" {
		t.Fatalf("凭据未以明文回写: %+v", store.last().Sources[0])
	}

	// 再单独加一个 source：库里必须是 2 个，而不是只剩新的那个
	if code, out := c.do("PUT", "/sources",
		`{"name":"web2","type":"http","base_url":"`+stub.URL+`"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	last := store.last()
	if len(last.Sources) != 2 {
		t.Fatalf("回写丢了其它 source: %d 个", len(last.Sources))
	}
	if len(last.DataSets) != 1 {
		t.Fatalf("回写丢了 dataset: %d 个", len(last.DataSets))
	}

	// 删 source 后整份配置同步
	if code, out := c.do("DELETE", "/sources/web2", ""); code != http.StatusOK {
		t.Fatalf("DELETE = %d %v", code, out)
	}
	if last := store.last(); len(last.Sources) != 1 {
		t.Fatalf("删除后回写 = %d sources", len(last.Sources))
	}
}

func newAPIServerWith(eng *ds.Engine, store *fakeStore) *httptest.Server {
	srv := httptest.NewServer(api.New(eng, api.WithStore(store)))
	return srv
}

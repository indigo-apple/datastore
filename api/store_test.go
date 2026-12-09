package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// fakeEntry 是内存里的一条历史版本。applied 表示它正在生效。
type fakeEntry struct {
	version int
	spec    []byte
	source  string
	applied bool
	at      time.Time
}

// fakeStore 同时实现 api.ConfigStore 与 api.HistoryStore，行为与 mysqlstore 对齐：
// 内容相同不产生新版本；回滚只切 applied 标记不新增记录；删实体保留历史。
type fakeStore struct {
	mu  sync.Mutex
	src map[string][]fakeEntry
	set map[string][]fakeEntry
}

func newFakeStore() *fakeStore {
	return &fakeStore{src: map[string][]fakeEntry{}, set: map[string][]fakeEntry{}}
}

func (f *fakeStore) bucket(kind string) map[string][]fakeEntry {
	if kind == ds.KindSource {
		return f.src
	}
	return f.set
}

func (f *fakeStore) save(kind, name, source string, spec any) (int, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bucket(kind)
	list := b[name]
	latest := 0
	if len(list) > 0 {
		last := list[len(list)-1]
		latest = last.version
		if last.applied && string(last.spec) == string(raw) {
			return latest, nil
		}
	}
	for i := range list {
		list[i].applied = false
	}
	e := fakeEntry{version: latest + 1, spec: raw, source: source, applied: true, at: time.Now()}
	b[name] = append(list, e)
	return e.version, nil
}

func (f *fakeStore) SaveSource(_ context.Context, spec ds.SourceSpec) (int, error) {
	return f.save(ds.KindSource, spec.Name, "", spec)
}

func (f *fakeStore) SaveDataSet(_ context.Context, spec ds.DataSetSpec) (int, error) {
	return f.save(ds.KindDataSet, spec.Name, spec.Source, spec)
}

func (f *fakeStore) disable(kind, name string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bucket(kind)
	list := b[name]
	for i := range list {
		list[i].applied = false
	}
	if len(list) == 0 {
		return 0, nil
	}
	return list[len(list)-1].version, nil
}

func (f *fakeStore) RemoveSource(_ context.Context, name string) (int, error) {
	return f.disable(ds.KindSource, name)
}

func (f *fakeStore) RemoveDataSet(_ context.Context, name string) (int, error) {
	return f.disable(ds.KindDataSet, name)
}

func (f *fakeStore) ApplyVersion(_ context.Context, kind, name string, version int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.bucket(kind)[name]
	found := false
	for i := range list {
		list[i].applied = list[i].version == version
		if list[i].applied {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("%s %q v%d 不存在", kind, name, version)
	}
	return nil
}

func (f *fakeStore) DeleteVersion(_ context.Context, kind, name string, version int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bucket(kind)
	list := b[name]
	for i, e := range list {
		if e.version != version {
			continue
		}
		if e.applied {
			return fmt.Errorf("%s %q v%d 正在生效，不能删除", kind, name, version)
		}
		b[name] = append(append([]fakeEntry{}, list[:i]...), list[i+1:]...)
		return nil
	}
	return fmt.Errorf("%s %q v%d 不存在", kind, name, version)
}

func (f *fakeStore) ListFiltered(_ context.Context, kind string, flt ds.ListFilter) ([]ds.VersionMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ds.VersionMeta
	for name, list := range f.bucket(kind) {
		var cur *fakeEntry
		for i := range list {
			if list[i].applied {
				cur = &list[i]
			}
		}
		if cur == nil {
			continue
		}
		if flt.Q != "" && !strings.Contains(name, flt.Q) {
			continue
		}
		if flt.Since != nil && cur.at.Before(*flt.Since) {
			continue
		}
		if flt.Until != nil && cur.at.After(*flt.Until) {
			continue
		}
		if flt.Version != nil && cur.version != *flt.Version {
			continue
		}
		if flt.Source != "" && kind == ds.KindDataSet && cur.source != flt.Source {
			continue
		}
		out = append(out, ds.VersionMeta{Name: name, Version: cur.version, CreatedAt: cur.at, Applied: true})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeStore) ListVersions(_ context.Context, kind, name string) ([]ds.VersionMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ds.VersionMeta
	list := f.bucket(kind)[name]
	for i := len(list) - 1; i >= 0; i-- {
		out = append(out, ds.VersionMeta{Name: name, Version: list[i].version, CreatedAt: list[i].at, Applied: list[i].applied})
	}
	return out, nil
}

func (f *fakeStore) GetVersion(_ context.Context, kind, name string, version int) (ds.VersionEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.bucket(kind)[name] {
		if e.version == version {
			return ds.VersionEntry{
				VersionMeta: ds.VersionMeta{Name: name, Version: e.version, CreatedAt: e.at, Applied: e.applied},
				Spec:        e.spec,
			}, nil
		}
	}
	return ds.VersionEntry{}, fmt.Errorf("%s %q v%d 不存在", kind, name, version)
}

func (f *fakeStore) LatestNames(_ context.Context, kind string) ([]string, error) {
	metas, _ := f.ListFiltered(context.Background(), kind, ds.ListFilter{})
	out := make([]string, 0, len(metas))
	for _, m := range metas {
		out = append(out, m.Name)
	}
	return out, nil
}

// latest 返回最新版本的 (版本号, 是否存在, 是否生效)。
func (f *fakeStore) latest(kind, name string) (int, bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.bucket(kind)[name]
	if len(list) == 0 {
		return 0, false, false
	}
	last := list[len(list)-1]
	return last.version, true, last.applied
}

func (f *fakeStore) appliedVersion(kind, name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.bucket(kind)[name] {
		if e.applied {
			return e.version
		}
	}
	return 0
}

func (f *fakeStore) versionCount(kind, name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bucket(kind)[name])
}

func newAPIServerWith(eng *ds.Engine, store *fakeStore) *httptest.Server {
	return httptest.NewServer(api.New(eng, api.WithStore(store), api.WithHistory(store)))
}

// TestPersistPerEntity：按实体落库、内容不变不刷版本、删除只是取消生效标记且保留历史。
func TestPersistPerEntity(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	store := newFakeStore()
	c := &client{t: t, base: newAPIServerWith(eng, store).URL}

	if code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL)); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}
	if v, ok, applied := store.latest(ds.KindSource, "web"); !ok || v != 1 || !applied {
		t.Fatalf("source web = v%d ok=%v applied=%v，期望 v1 生效", v, ok, applied)
	}
	// 明文凭据必须落库
	entry, err := store.GetVersion(context.Background(), ds.KindSource, "web", 1)
	if err != nil {
		t.Fatal(err)
	}
	var stored ds.SourceSpec
	if err := json.Unmarshal(entry.Spec, &stored); err != nil || stored.Bearer != "tok_abc" {
		t.Fatalf("凭据未以明文落库: %+v err=%v", stored, err)
	}

	// 新增另一个 source：互不影响
	if code, out := c.do("PUT", "/sources",
		`{"name":"web2","type":"http","base_url":"`+stub.URL+`"}`); code != http.StatusOK {
		t.Fatalf("PUT /sources = %d %v", code, out)
	}
	if v := store.appliedVersion(ds.KindSource, "web"); v != 1 {
		t.Fatalf("新增别的 source 不该改 web 的生效版本: %d", v)
	}
	if _, ok, _ := store.latest(ds.KindDataSet, "items"); !ok {
		t.Fatal("dataset 丢了")
	}

	// 描述是纯展示元数据，但必须能原样回到列表里（否则存库再读就丢了）
	if code, out := c.do("PUT", "/datasets",
		`{"name":"items","description":"订单明细","source":"web","method":"GET","path":"/items","records_path":"data.items","columns":[{"name":"id","kind":"string"}]}`); code != http.StatusOK {
		t.Fatalf("PUT dataset 带描述 = %d %v", code, out)
	}
	code, out := c.do("GET", "/datasets?q=items", "")
	if code != http.StatusOK {
		t.Fatalf("GET datasets = %d", code)
	}
	first := out["datasets"].([]any)[0].(map[string]any)
	if first["description"] != "订单明细" {
		t.Fatalf("描述丢了: %v", first["description"])
	}

	// 原样再保存：不产生新版本
	if code, out := c.do("PUT", "/sources",
		`{"name":"web2","type":"http","base_url":"`+stub.URL+`"}`); code != http.StatusOK {
		t.Fatalf("二次 PUT = %d %v", code, out)
	}
	if n := store.versionCount(ds.KindSource, "web2"); n != 1 {
		t.Fatalf("内容没变却产生了 %d 个版本", n)
	}

	// 改字段：v2 生效，v1 自动变历史
	if code, out := c.do("PUT", "/sources",
		`{"name":"web2","type":"http","base_url":"`+stub.URL+`","qps":5}`); code != http.StatusOK {
		t.Fatalf("PUT 修改 = %d %v", code, out)
	}
	if v := store.appliedVersion(ds.KindSource, "web2"); v != 2 {
		t.Fatalf("修改后生效版本 = %d, want 2", v)
	}
	code, out = c.do("GET", "/sources/web2/versions", "")
	if code != http.StatusOK {
		t.Fatalf("versions = %d", code)
	}
	vs := out["versions"].([]any)
	if len(vs) != 2 {
		t.Fatalf("版本数 = %d, want 2", len(vs))
	}
	if top := vs[0].(map[string]any); top["applied"] != true {
		t.Fatalf("v2 应为 applied: %v", top)
	}
	if old := vs[1].(map[string]any); old["applied"] != false {
		t.Fatalf("v1 不应再 applied: %v", old)
	}

	// 删除实体：所有版本都取消 applied，历史仍是 2 条，列表里消失
	if code, out := c.do("DELETE", "/sources/web2", ""); code != http.StatusOK {
		t.Fatalf("DELETE = %d %v", code, out)
	}
	if v, ok, applied := store.latest(ds.KindSource, "web2"); !ok || v != 2 || applied {
		t.Fatalf("删除后 = v%d ok=%v applied=%v，期望 v2 但不再生效", v, ok, applied)
	}
	if n := store.versionCount(ds.KindSource, "web2"); n != 2 {
		t.Fatalf("删除后历史行数 = %d, want 2（历史保留）", n)
	}
	code, out = c.do("GET", "/sources", "")
	if code != http.StatusOK {
		t.Fatalf("GET /sources = %d", code)
	}
	for _, raw := range out["sources"].([]any) {
		if m := raw.(map[string]any); m["name"] == "web2" {
			t.Fatal("已删除的 source 仍出现在列表里")
		}
	}
}

// TestApplyVersionIsInPlace：回滚必须在原记录上换 applied 标记，不新增版本。
func TestApplyVersionIsInPlace(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	store := newFakeStore()
	c := &client{t: t, base: newAPIServerWith(eng, store).URL}

	if code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL)); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}
	// 造 v2、v3
	for _, mr := range []int{50, 100} {
		body := fmt.Sprintf(`{"name":"items","source":"web","method":"GET","path":"/items",`+
			`"records_path":"data.items","max_rows":%d,"columns":[{"name":"id","kind":"string"}]}`, mr)
		if code, out := c.do("PUT", "/datasets", body); code != http.StatusOK {
			t.Fatalf("PUT max_rows=%d = %d %v", mr, code, out)
		}
	}
	if n := store.versionCount(ds.KindDataSet, "items"); n != 3 {
		t.Fatalf("版本数 = %d, want 3", n)
	}
	before := store.versionCount(ds.KindDataSet, "items")

	// 回滚到 v1
	code, out := c.do("POST", "/datasets/items/versions/1/restore", "")
	if code != http.StatusOK {
		t.Fatalf("restore = %d %v", code, out)
	}
	if got := int(out["applied_version"].(float64)); got != 1 {
		t.Fatalf("applied_version = %d, want 1", got)
	}
	if after := store.versionCount(ds.KindDataSet, "items"); after != before {
		t.Fatalf("回滚新增了记录：%d → %d", before, after)
	}
	if v := store.appliedVersion(ds.KindDataSet, "items"); v != 1 {
		t.Fatalf("回滚后生效版本 = %d, want 1", v)
	}
	// 列表展示的是 v1
	code, out = c.do("GET", "/datasets", "")
	if code != http.StatusOK {
		t.Fatalf("GET /datasets = %d", code)
	}
	it := out["datasets"].([]any)[0].(map[string]any)
	if int(it["version"].(float64)) != 1 {
		t.Fatalf("列表版本 = %v, want 1", it["version"])
	}
	// 历史里只有一条 applied
	code, out = c.do("GET", "/datasets/items/versions", "")
	if code != http.StatusOK {
		t.Fatalf("versions = %d", code)
	}
	applied := 0
	for _, raw := range out["versions"].([]any) {
		if raw.(map[string]any)["applied"] == true {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("applied 记录数 = %d, want 1", applied)
	}
}

// TestDeleteHistoryVersion：可以删历史，但不能删正在生效的那条。
func TestDeleteHistoryVersion(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	store := newFakeStore()
	c := &client{t: t, base: newAPIServerWith(eng, store).URL}

	if code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL)); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}
	body := `{"name":"items","source":"web","method":"GET","path":"/items","records_path":"data.items",` +
		`"max_rows":50,"columns":[{"name":"id","kind":"string"}]}`
	if code, out := c.do("PUT", "/datasets", body); code != http.StatusOK {
		t.Fatalf("PUT = %d %v", code, out)
	}
	// 删历史 v1 → 200
	if code, out := c.do("DELETE", "/datasets/items/versions/1", ""); code != http.StatusOK {
		t.Fatalf("delete v1 = %d %v", code, out)
	}
	if n := store.versionCount(ds.KindDataSet, "items"); n != 1 {
		t.Fatalf("删除后版本数 = %d, want 1", n)
	}
	// 删正在生效的 v2 → 400
	if code, _ := c.do("DELETE", "/datasets/items/versions/2", ""); code != http.StatusBadRequest {
		t.Fatalf("delete applied 版本 = %d, want 400", code)
	}
	// 不存在的版本 → 400
	if code, _ := c.do("DELETE", "/datasets/items/versions/99", ""); code != http.StatusBadRequest {
		t.Fatalf("delete 不存在版本 = %d, want 400", code)
	}
}

// TestListFilters：名称 / 时间 / 版本号 / 数据源筛选。
func TestListFilters(t *testing.T) {
	stub := newStubAPI(t)
	eng, _ := ds.New()
	defer eng.Close()
	store := newFakeStore()
	c := &client{t: t, base: newAPIServerWith(eng, store).URL}

	if code, out := c.do("PUT", "/config?mode=replace", specFor(stub.URL)); code != http.StatusOK {
		t.Fatalf("PUT /config = %d %v", code, out)
	}
	for _, name := range []string{"orders", "order_items", "users"} {
		body := `{"name":"` + name + `","source":"web","method":"GET","path":"/items",` +
			`"records_path":"data.items","columns":[{"name":"id","kind":"string"}]}`
		if code, out := c.do("PUT", "/datasets", body); code != http.StatusOK {
			t.Fatalf("PUT %s = %d %v", name, code, out)
		}
	}

	_, out := c.do("GET", "/datasets?q=order", "")
	if got := len(out["datasets"].([]any)); got != 2 {
		t.Fatalf("q=order 命中 %d 条, want 2", got)
	}
	_, out = c.do("GET", "/datasets?version=1", "")
	if got := len(out["datasets"].([]any)); got != 4 {
		t.Fatalf("version=1 命中 %d 条, want 4", got)
	}
	_, out = c.do("GET", "/datasets?source=web", "")
	if got := len(out["datasets"].([]any)); got != 4 {
		t.Fatalf("source=web 命中 %d 条, want 4", got)
	}
	_, out = c.do("GET", "/datasets?source=nope", "")
	if got := len(out["datasets"].([]any)); got != 0 {
		t.Fatalf("source=nope 命中 %d 条, want 0", got)
	}
	if _, out = c.do("GET", "/datasets?since=2999-01-01", ""); len(out["datasets"].([]any)) != 0 {
		t.Fatalf("since=2999 命中 %d 条, want 0", len(out["datasets"].([]any)))
	}
	if _, out = c.do("GET", "/datasets?since=2000-01-01", ""); len(out["datasets"].([]any)) != 4 {
		t.Fatalf("since=2000 命中 %d 条, want 4", len(out["datasets"].([]any)))
	}
	if code, _ := c.do("GET", "/datasets?since=not-a-time", ""); code != http.StatusBadRequest {
		t.Fatalf("非法 since 返回 %d, want 400", code)
	}
}

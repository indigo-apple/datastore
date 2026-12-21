package api

import (
	"encoding/json"
	"testing"
)

// fakePagedCursor 只实现 pagingFields 需要的四个方法。
type fakePagedCursor struct {
	total   int64
	hasTot  bool
	limit   int
	offset  int
	hasMore bool
}

func (f fakePagedCursor) Columns() []string    { return nil }
func (f fakePagedCursor) Total() (int64, bool) { return f.total, f.hasTot }
func (f fakePagedCursor) Paging() (int, int)   { return f.limit, f.offset }
func (f fakePagedCursor) HasMore() bool        { return f.hasMore }

// 列表响应要给出「当前页 / 页大小 / 总数」，与常见接口一致。
func TestPagingFieldsStandardEnvelope(t *testing.T) {
	out := map[string]any{}
	pagingFields(out, fakePagedCursor{total: 23, hasTot: true, limit: 10, offset: 20, hasMore: false})

	if out["page"] != 3 {
		t.Fatalf("page = %v, want 3", out["page"])
	}
	if out["page_size"] != 10 {
		t.Fatalf("page_size = %v", out["page_size"])
	}
	if out["total"] != int64(23) {
		t.Fatalf("total = %v", out["total"])
	}
	if out["total_pages"] != int64(3) {
		t.Fatalf("total_pages = %v, want 3", out["total_pages"])
	}
	if out["has_more"] != false {
		t.Fatalf("has_more = %v", out["has_more"])
	}
	// 原始入参 limit / offset 属于内部细节，不出现在响应里
	if _, ok := out["limit"]; ok {
		t.Fatalf("响应不应暴露 limit: %#v", out)
	}
	if _, ok := out["offset"]; ok {
		t.Fatalf("响应不应暴露 offset: %#v", out)
	}
}

// count=none 时 total 为 null（而不是 0），且不编造 total_pages。
func TestPagingFieldsNoCount(t *testing.T) {
	out := map[string]any{}
	pagingFields(out, fakePagedCursor{hasTot: false, limit: 10, offset: 0, hasMore: true})
	if v, ok := out["total"]; !ok || v != nil {
		t.Fatalf("total 应为 null, 实际 %#v", out["total"])
	}
	if _, ok := out["total_pages"]; ok {
		t.Fatalf("不知道总数时不该有 total_pages: %#v", out)
	}
	if out["page"] != 1 {
		t.Fatalf("第一页 page = %v", out["page"])
	}
}

// 端到端：查询接口的 JSON 里能直接读到这三个值。
func TestQueryResponseIncludesPageFields(t *testing.T) {
	// 用分页信息直接序列化一次，确认 JSON 字段名与前端约定一致。
	out := map[string]any{"rows": []any{}}
	pagingFields(out, fakePagedCursor{total: 5, hasTot: true, limit: 2, offset: 2, hasMore: true})
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"page", "page_size", "total", "total_pages"} {
		if _, ok := back[k]; !ok {
			t.Fatalf("响应缺少 %s: %s", k, string(b))
		}
	}
}

// output_names 可以把分页字段改成自定义名字（驼峰等）。
func TestRenameOutputFields(t *testing.T) {
	out := map[string]any{"rows": []any{}, "truncated": false}
	pagingFields(out, fakePagedCursor{total: 23, hasTot: true, limit: 10, offset: 20, hasMore: true})
	renameOutputFields(out, map[string]string{
		"page":        "pageNum",
		"page_size":   "pageSize",
		"total":       "totalCount",
		"total_pages": "totalPages",
	})

	for _, old := range []string{"page", "page_size", "total", "total_pages"} {
		if _, ok := out[old]; ok {
			t.Fatalf("规范字段 %s 改名后不应保留: %#v", old, out)
		}
	}
	if out["pageNum"] != 3 {
		t.Fatalf("pageNum = %v, want 3", out["pageNum"])
	}
	if out["pageSize"] != 10 {
		t.Fatalf("pageSize = %v", out["pageSize"])
	}
	if out["totalCount"] != int64(23) {
		t.Fatalf("totalCount = %v", out["totalCount"])
	}
	if out["totalPages"] != int64(3) {
		t.Fatalf("totalPages = %v", out["totalPages"])
	}
	// 没列出的字段保持默认名；rows / truncated 不受影响
	if _, ok := out["has_more"]; !ok {
		t.Fatalf("未改名的 has_more 应保留: %#v", out)
	}
	if _, ok := out["rows"]; !ok {
		t.Fatalf("rows 不应被改名: %#v", out)
	}
}

// 空映射 / 同名映射都是 no-op。
func TestRenameOutputFieldsNoop(t *testing.T) {
	out := map[string]any{"rows": []any{}}
	pagingFields(out, fakePagedCursor{total: 5, hasTot: true, limit: 2, offset: 0})
	renameOutputFields(out, nil)
	renameOutputFields(out, map[string]string{"page": "page", "page_size": ""})
	if out["page"] != 1 || out["page_size"] != 2 {
		t.Fatalf("no-op 改名改动了字段: %#v", out)
	}
}

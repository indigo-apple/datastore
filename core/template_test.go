package core

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ============================ 占位符扫描 ============================

func TestSplitPlaceholders(t *testing.T) {
	q := `SELECT * FROM t WHERE a = :a AND b = ':not_param' AND c = ":" -- :comment
	  /* :block */ AND d = :d AND e::text = :e`
	segs := SplitPlaceholders(q)
	var names []string
	for _, s := range segs {
		if s.Name != "" {
			names = append(names, s.Name)
		}
	}
	want := []string{"a", "d", "e"}
	if len(names) != len(want) {
		t.Fatalf("names=%v want=%v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("names=%v want=%v", names, want)
		}
	}
}

func TestBindSQL(t *testing.T) {
	segs := SplitPlaceholders(`SELECT * FROM t WHERE a=:a AND b IN (:ids) AND c=:c`)

	got, args, err := BindSQL(segs, Params{"a": 1, "ids": []int64{2, 3}, "c": "x"}, "ds")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "a=? AND b IN (?,?) AND c=?") {
		t.Fatalf("sql=%q", got)
	}
	if len(args) != 4 || args[0] != 1 {
		t.Fatalf("args=%v", args)
	}

	// 空列表 → NULL，不报错
	got, args, err = BindSQL(segs, Params{"a": 1, "ids": []int{}, "c": "x"}, "ds")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "IN (NULL)") || len(args) != 2 {
		t.Fatalf("sql=%q args=%v", got, args)
	}

	// 缺失 → ErrParamMissing
	_, _, err = BindSQL(segs, Params{"a": 1}, "ds")
	if !errors.Is(err, ErrParamMissing) {
		t.Fatalf("want ErrParamMissing, got %v", err)
	}
	if !strings.Contains(err.Error(), "{{if .ids}}") {
		t.Fatalf("错误信息应提示用 {{if}} 包裹: %v", err)
	}
}

// ============================ 模板裁剪 ============================

func TestCursorPaginationLimitOf(t *testing.T) {
	p := OffsetPagination("offset", "limit")
	if got := p.limitOf(Params{"limit": 25}); got != 25 {
		t.Fatalf("got %d", got)
	}
	if got := p.limitOf(nil); got != 100 {
		t.Fatalf("默认应为 100, got %d", got)
	}
}

func TestQueryTplRender(t *testing.T) {
	vals, consumed := RenderQueryTpl("status={status}&cursor={cursor}&limit={limit}", Params{"status": "on sale", "cursor": "x", "limit": 50})
	if !consumed["status"] || !consumed["cursor"] || !consumed["limit"] {
		t.Fatalf("consumed=%v", consumed)
	}
	if got := vals.Get("status"); got != "on sale" {
		t.Fatalf("status=%q", got)
	}
	if got := vals.Get("limit"); got != "50" {
		t.Fatalf("limit=%q", got)
	}
	// 缺值整对省略
	vals, _ = RenderQueryTpl("a={a}&b={b}", Params{"a": 1})
	if _, ok := vals["b"]; ok {
		t.Fatalf("缺值的 b 不应出现: %v", vals)
	}
	_ = context.Background()
}

// NocoBase / qs 风格：数组展开成同名重复 key，对象转 JSON，占位符允许 [] 后缀。
func TestQueryTplRenderNocoBaseStyle(t *testing.T) {
	vals, _ := RenderQueryTpl(
		"page={page}&pageSize={pageSize}&sort[]=-createdAt&appends[]={appends[]}&filter={filter}&ids={ids}",
		Params{
			"page": 1, "pageSize": 20,
			"appends": []string{"f_server", "createdBy"},
			"filter":  map[string]any{},
			"ids":     []int64{7, 8},
		},
	)
	if got := vals["appends[]"]; len(got) != 2 || got[0] != "f_server" || got[1] != "createdBy" {
		t.Fatalf("appends[] = %v", got)
	}
	if got := vals.Get("filter"); got != "{}" {
		t.Fatalf("filter = %q, want {}", got)
	}
	if got := vals["ids"]; len(got) != 2 || got[0] != "7" || got[1] != "8" {
		t.Fatalf("ids = %v", got)
	}
	if got := vals.Get("sort[]"); got != "-createdAt" {
		t.Fatalf("sort[] = %q", got)
	}
	if vals.Get("page") != "1" || vals.Get("pageSize") != "20" {
		t.Fatalf("page/pageSize 未渲染: %v", vals)
	}
}

// 缺数组值（空数组）视为没传，整对省略。
func TestQueryTplRenderEmptyListOmitted(t *testing.T) {
	vals, _ := RenderQueryTpl("appends[]={appends[]}&page={page}", Params{"appends": []string{}, "page": 1})
	if _, ok := vals["appends[]"]; ok {
		t.Fatalf("空数组应省略: %v", vals)
	}
}

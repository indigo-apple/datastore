package datastore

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
	segs := splitPlaceholders(q)
	var names []string
	for _, s := range segs {
		if s.name != "" {
			names = append(names, s.name)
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
	segs := splitPlaceholders(`SELECT * FROM t WHERE a=:a AND b IN (:ids) AND c=:c`)

	got, args, err := bindSQL(segs, Params{"a": 1, "ids": []int64{2, 3}, "c": "x"}, "ds")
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
	got, args, err = bindSQL(segs, Params{"a": 1, "ids": []int{}, "c": "x"}, "ds")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "IN (NULL)") || len(args) != 2 {
		t.Fatalf("sql=%q args=%v", got, args)
	}

	// 缺失 → ErrParamMissing
	_, _, err = bindSQL(segs, Params{"a": 1}, "ds")
	if !errors.Is(err, ErrParamMissing) {
		t.Fatalf("want ErrParamMissing, got %v", err)
	}
	if !strings.Contains(err.Error(), "{{if .ids}}") {
		t.Fatalf("错误信息应提示用 {{if}} 包裹: %v", err)
	}
}

// ============================ 模板裁剪 ============================

func TestBuildSQLConditional(t *testing.T) {
	d, err := buildDef("orders", []DataSetOption{
		SQL("crm", `SELECT id FROM orders WHERE 1=1
            {{if .from}} AND created_at >= :from {{end}}
            {{if .status}} AND status = :status {{end}}
            {{if .ids}} AND id IN (:ids) {{end}}
            {{if .sort}} ORDER BY {{order .sort}} {{end}}`),
		Columns(Col("id", Int64)),
		SortWhitelist(map[string]string{"newest": "created_at DESC"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.compile(); err != nil {
		t.Fatal(err)
	}

	// 什么都不传：条件全消失，SQL 照跑
	q, args, names, err := d.buildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(q, "status") || strings.Contains(q, "created_at >=") {
		t.Fatalf("条件应全部消失: %q", q)
	}
	if len(args) != 0 || len(names) != 0 {
		t.Fatalf("args=%v names=%v", args, names)
	}

	// 只传 status
	q, args, _, err = d.buildSQL(Params{"status": "paid"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "status = ?") || len(args) != 1 || args[0] != "paid" {
		t.Fatalf("q=%q args=%v", q, args)
	}

	// 排序白名单命中 / 未命中
	q, _, _, err = d.buildSQL(Params{"sort": "newest"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "ORDER BY created_at DESC") {
		t.Fatalf("q=%q", q)
	}
	_, _, _, err = d.buildSQL(Params{"sort": "id; DROP TABLE x"})
	if !errors.Is(err, ErrParamInvalid) {
		t.Fatalf("非白名单排序应报错，got %v", err)
	}
}

func TestOptParamValidation(t *testing.T) {
	d, _ := buildDef("p", []DataSetOption{
		SQL("s", `SELECT 1 AS id WHERE 1=1 {{if .limit}} LIMIT :limit {{end}}`),
		Columns(Col("id", Int64)),
		OptParam("limit", Int64, Default(10), Min(1), Max(100)),
	})
	if err := d.compile(); err != nil {
		t.Fatal(err)
	}

	// 默认值生效
	q, args, names, err := d.buildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "LIMIT ?") || len(args) != 1 || args[0] != 10 {
		t.Fatalf("q=%q args=%v", q, args)
	}
	_ = names

	// 超上限
	if _, _, _, err = d.buildSQL(Params{"limit": 500}); !errors.Is(err, ErrParamInvalid) {
		t.Fatalf("want ErrParamInvalid, got %v", err)
	}
}

func TestStrictParams(t *testing.T) {
	d, _ := buildDef("p", []DataSetOption{
		SQL("s", `SELECT 1 AS id WHERE 1=1 {{if .a}} AND a=:a {{end}}`),
		Columns(Col("id", Int64)),
		StrictParams(),
	})
	_ = d.compile()
	if _, _, _, err := d.buildSQL(Params{"a": 1, "zzz": 2}); !errors.Is(err, ErrParamUnknown) {
		t.Fatalf("want ErrParamUnknown, got %v", err)
	}
	if _, _, _, err := d.buildSQL(Params{"a": 1}); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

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
	vals, consumed := renderQueryTpl("status={status}&cursor={cursor}&limit={limit}", Params{"status": "on sale", "cursor": "x", "limit": 50})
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
	vals, _ = renderQueryTpl("a={a}&b={b}", Params{"a": 1})
	if _, ok := vals["b"]; ok {
		t.Fatalf("缺值的 b 不应出现: %v", vals)
	}
	_ = context.Background()
}

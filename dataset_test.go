package datastore

import (
	"errors"
	"strings"
	"testing"
)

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
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}

	// 什么都不传：条件全消失，SQL 照跑
	q, args, names, err := d.BuildSQL(nil)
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
	q, args, _, err = d.BuildSQL(Params{"status": "paid"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "status = ?") || len(args) != 1 || args[0] != "paid" {
		t.Fatalf("q=%q args=%v", q, args)
	}

	// 排序白名单命中 / 未命中
	q, _, _, err = d.BuildSQL(Params{"sort": "newest"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "ORDER BY created_at DESC") {
		t.Fatalf("q=%q", q)
	}
	_, _, _, err = d.BuildSQL(Params{"sort": "id; DROP TABLE x"})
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
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}

	// 默认值生效
	q, args, names, err := d.BuildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "LIMIT ?") || len(args) != 1 || args[0] != int64(10) {
		t.Fatalf("q=%q args=%v", q, args)
	}
	_ = names

	// 超上限
	if _, _, _, err = d.BuildSQL(Params{"limit": 500}); !errors.Is(err, ErrParamInvalid) {
		t.Fatalf("want ErrParamInvalid, got %v", err)
	}
}

func TestStrictParams(t *testing.T) {
	d, _ := buildDef("p", []DataSetOption{
		SQL("s", `SELECT 1 AS id WHERE 1=1 {{if .a}} AND a=:a {{end}}`),
		Columns(Col("id", Int64)),
		StrictParams(),
	})
	_ = d.Compile()
	if _, _, _, err := d.BuildSQL(Params{"a": 1, "zzz": 2}); !errors.Is(err, ErrParamUnknown) {
		t.Fatalf("want ErrParamUnknown, got %v", err)
	}
	if _, _, _, err := d.BuildSQL(Params{"a": 1}); err != nil {
		t.Fatalf("unexpected: %v", err)
	}
}

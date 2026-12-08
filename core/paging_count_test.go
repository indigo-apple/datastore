package core

import (
	"strings"
	"testing"
)

// ============================ 总数 = 「这条 SQL 命中多少行」 ============================

// count=auto 数的是「去掉分页参数后，这条 SQL 返回的行数」。
// 用真 SQL 文本断言语义，避免以后包装逻辑改动把语义改掉。
func TestCountEqualsSQLRowCount(t *testing.T) {
	d := compile(t, newPagingSet(
		"SELECT id FROM t WHERE 1=1 {{if .status}} AND status = :status {{end}} ORDER BY id LIMIT :limit OFFSET :offset",
		SQLPaging{Mode: PagingSQL, Count: CountAuto}))

	// 传了 limit=10：数据查询带 LIMIT，count 必须不带
	data, _, _, err := d.BuildSQL(Params{"status": "paid", "limit": 10})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(norm(data), "LIMIT ? OFFSET ?") {
		t.Fatalf("数据查询应带 LIMIT: %q", norm(data))
	}

	count, args, err := d.BuildCountSQLStyle(Params{"status": "paid", "limit": 10}, QuestionStyle)
	if err != nil {
		t.Fatal(err)
	}
	nc := norm(count)
	// SQL 结构保持原样（LIMIT 还在），但绑定的 limit 是 BIGINT 上限、offset 是 0，
	// 所以执行效果等价于「不分页」——数出来的就是这条 SQL 命中多少行。
	if !strings.Contains(nc, "SELECT count(*) AS total FROM (") {
		t.Fatalf("count = %q", nc)
	}
	if !strings.Contains(nc, "LIMIT ? OFFSET ?") {
		t.Fatalf("count 保留原 SQL 结构: %q", nc)
	}
	if len(args) != 3 || args[0] != "paid" {
		t.Fatalf("args = %#v", args)
	}
	if args[1] != int64(MaxLimitCount) || args[2] != int64(0) {
		t.Fatalf("count 的 limit/offset 应为极大值/0，实际 %#v/%#v", args[1], args[2])
	}
}

// 没有 GROUP BY / DISTINCT 时就是纯行数：JOIN 出来的行也算。
func TestCountCountsJoinedRows(t *testing.T) {
	d := compile(t, newPagingSet(
		"SELECT o.id, i.sku FROM o JOIN i ON i.oid = o.id WHERE 1=1",
		SQLPaging{Mode: PagingAuto, Count: CountAuto}))
	q, _, err := d.BuildCountSQLStyle(nil, QuestionStyle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(norm(q), "SELECT count(*) AS total FROM (") {
		t.Fatalf("q = %q", norm(q))
	}
	if strings.Contains(norm(q), "GROUP BY") {
		t.Fatalf("按行计数不该有 GROUP BY: %q", norm(q))
	}
}

// ============================ 硬编码 LIMIT 会污染 count ============================

func TestLiteralLimitWithCountRejected(t *testing.T) {
	cases := []string{
		"SELECT id FROM t LIMIT 10",
		"SELECT id FROM t ORDER BY id LIMIT 10 OFFSET 20",
		"SELECT id FROM t LIMIT 0, 10",
		"SELECT id FROM t {{if .x}} LIMIT 10 {{end}}",
	}
	for _, sqlText := range cases {
		d := newPagingSet(sqlText, SQLPaging{Mode: PagingSQL, Count: CountAuto})
		if err := d.Compile(); err == nil {
			t.Fatalf("写死 LIMIT 又声明 count 应该报错: %q", sqlText)
		}
	}
}

func TestLiteralLimitWithoutCountAllowed(t *testing.T) {
	// 只要分页不要总数：写死 LIMIT 没问题
	d := newPagingSet("SELECT id FROM t LIMIT 10", SQLPaging{Mode: PagingSQL, Count: CountOff})
	if err := d.Compile(); err != nil {
		t.Fatalf("不统计总数时应允许写死 LIMIT: %v", err)
	}
}

func TestParamLimitWithCountAllowed(t *testing.T) {
	d := newPagingSet(
		"SELECT id FROM t {{if hasKey . \"limit\"}} LIMIT :limit OFFSET :offset {{end}}",
		SQLPaging{Mode: PagingSQL, Count: CountAuto})
	if err := d.Compile(); err != nil {
		t.Fatalf("参数化 LIMIT 应允许: %v", err)
	}
}

func TestHasTrailingLiteralLimit(t *testing.T) {
	yes := []string{"SELECT 1 LIMIT 10", "SELECT 1 LIMIT 0, 10", "SELECT 1 LIMIT 10 OFFSET 5;", "SELECT 1 {{if .a}} LIMIT 10 {{end}}"}
	no := []string{"SELECT 1", "SELECT 1 LIMIT :limit", "SELECT 1 LIMIT ?", "SELECT limit_no FROM t", "SELECT 1 WHERE s = 'limit 10'"}
	for _, s := range yes {
		if !hasTrailingLiteralLimit(s) {
			t.Fatalf("应识别为写死 LIMIT: %q", s)
		}
	}
	for _, s := range no {
		if hasTrailingLiteralLimit(s) {
			t.Fatalf("不该识别为写死 LIMIT: %q", s)
		}
	}
}

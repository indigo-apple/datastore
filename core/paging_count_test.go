package core

import (
	"strings"
	"testing"
)

// ============================ 总数 = 「这条 SQL 命中多少行」 ============================

// count=auto 数的是「去掉分页子句后，这条 SQL 返回的行数」。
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
	if !strings.Contains(nc, "SELECT count(*) AS total FROM (") {
		t.Fatalf("count = %q", nc)
	}
	// 关键：分页子句必须被切掉，否则数的是「本页 10 行」。
	if strings.Contains(nc, "LIMIT") || strings.Contains(nc, "OFFSET") {
		t.Fatalf("count 里不该再有 LIMIT/OFFSET: %q", nc)
	}
	if len(args) != 1 || args[0] != "paid" {
		t.Fatalf("args = %#v", args)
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

// ============================ 写死 LIMIT 也要数对 ============================

// 用户最自然的写法：分页就用 LIMIT 10，总数仍然要「命中多少行」。
// 引擎切掉顶层 LIMIT 再数——不再要求用户改成参数化写法。
func TestLiteralLimitWithCountAllowed(t *testing.T) {
	cases := []string{
		"SELECT id FROM t LIMIT 10",
		"SELECT id FROM t ORDER BY id LIMIT 10 OFFSET 20",
		"SELECT id FROM t LIMIT 0, 10",
		"SELECT id FROM t {{if .x}} LIMIT 10 {{end}}",
	}
	for _, sqlText := range cases {
		d := newPagingSet(sqlText, SQLPaging{Mode: PagingSQL, Count: CountAuto})
		if err := d.Compile(); err != nil {
			t.Fatalf("写死 LIMIT 又声明 count 不该报错: %q: %v", sqlText, err)
		}
		q, args, err := d.BuildCountSQLStyle(Params{"x": 1}, QuestionStyle)
		if err != nil {
			t.Fatalf("count 构建失败 %q: %v", sqlText, err)
		}
		if strings.Contains(norm(q), "LIMIT") {
			t.Fatalf("count 应切掉 LIMIT: %q → %q", sqlText, norm(q))
		}
		if len(args) != 0 {
			t.Fatalf("切掉 LIMIT 后不该再有参数: %#v", args)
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

// mode=auto 与用户自己写 LIMIT 冲突：双重分页 + 内层 LIMIT 会让 count 截断。
func TestAutoModeWithOwnLimitRejected(t *testing.T) {
	d := newPagingSet("SELECT id FROM t LIMIT 10", SQLPaging{Mode: PagingAuto, Count: CountAuto})
	if err := d.Compile(); err == nil {
		t.Fatal("mode=auto 且 SQL 自带 LIMIT 应该报错")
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

// ============================ StripLimitClause ============================
func TestStripLimitClause(t *testing.T) {
	cases := []struct{ in, want string }{
		// 顶层分页子句：切掉
		{"SELECT id FROM t LIMIT 10", "SELECT id FROM t"},
		{"SELECT id FROM t ORDER BY id LIMIT 10 OFFSET 20", "SELECT id FROM t ORDER BY id"},
		{"SELECT id FROM t LIMIT 0, 10", "SELECT id FROM t"},
		{"SELECT id FROM t LIMIT :limit OFFSET :offset", "SELECT id FROM t"},
		{"SELECT id FROM t LIMIT ?", "SELECT id FROM t"},
		{"SELECT id FROM t FETCH FIRST 5 ROWS ONLY", "SELECT id FROM t"},
		{"SELECT id FROM t OFFSET 40", "SELECT id FROM t"},
		{"SELECT id FROM t ORDER BY id LIMIT 10;", "SELECT id FROM t ORDER BY id"},

		// 子查询 / 窗口函数 / IN 里的 LIMIT 是业务语义：保留
		{"SELECT * FROM (SELECT id FROM t LIMIT 3) x", "SELECT * FROM (SELECT id FROM t LIMIT 3) x"},
		{"SELECT id FROM t WHERE id IN (SELECT id FROM u ORDER BY v DESC LIMIT 3)", "SELECT id FROM t WHERE id IN (SELECT id FROM u ORDER BY v DESC LIMIT 3)"},
		{"SELECT row_number() OVER (PARTITION BY g ORDER BY n DESC) rn FROM t", "SELECT row_number() OVER (PARTITION BY g ORDER BY n DESC) rn FROM t"},

		// 字符串 / 注释里的 limit 不是关键字
		{"SELECT 'limit 10' AS s FROM t LIMIT 5", "SELECT 'limit 10' AS s FROM t"},
		{"SELECT id FROM t -- limit 10", "SELECT id FROM t -- limit 10"},
		{"SELECT id FROM t /* LIMIT 10 */", "SELECT id FROM t /* LIMIT 10 */"},
		{"SELECT id FROM t WHERE s = 'a''b LIMIT 1'", "SELECT id FROM t WHERE s = 'a''b LIMIT 1'"},
		{"SELECT \"limit\" FROM t", "SELECT \"limit\" FROM t"},
		{"SELECT `limit` FROM t", "SELECT `limit` FROM t"},
		{"SELECT $$ LIMIT 3 $$ AS body", "SELECT $$ LIMIT 3 $$ AS body"},
		{"SELECT $tag$ LIMIT 3 $tag$ AS body", "SELECT $tag$ LIMIT 3 $tag$ AS body"},

		// 限定名（ClickHouse 里 t.limit 可解析）不当作子句
		{"SELECT t.limit FROM t", "SELECT t.limit FROM t"},

		// 压根没有分页子句
		{"SELECT id FROM t", "SELECT id FROM t"},
		{"SELECT id FROM t WHERE limit_no > 1", "SELECT id FROM t WHERE limit_no > 1"},
	}
	for _, c := range cases {
		if got := StripLimitClause(c.in); got != c.want {
			t.Fatalf("StripLimitClause(%q)\n  got  %q\n  want %q", c.in, got, c.want)
		}
	}
}

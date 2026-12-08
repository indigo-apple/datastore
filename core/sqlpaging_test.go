package core

import (
	"regexp"
	"strings"
	"testing"
)

func compile(t *testing.T, d *DataSet) *DataSet {
	t.Helper()
	if err := d.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return d
}

func newPagingSet(sqlText string, p SQLPaging) *DataSet {
	d := NewDataSet("t")
	d.Source = "s"
	d.Kind = SQLQuery
	d.SQLText = sqlText
	d.Cols = []Column{Col("id", Int64)}
	d.Paging = p
	return d
}

var ws = regexp.MustCompile(`\s+`)

func norm(s string) string { return strings.TrimSpace(ws.ReplaceAllString(s, " ")) }

// ============================ mode=auto ============================

func TestPagingAutoWrapsSQL(t *testing.T) {
	d := compile(t, newPagingSet("SELECT id FROM t WHERE 1=1", SQLPaging{Mode: PagingAuto}))
	q, args, _, err := d.BuildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT * FROM ( SELECT id FROM t WHERE 1=1 ) AS _ds_page LIMIT ? OFFSET ?"
	if norm(q) != want {
		t.Fatalf("q = %q\nwant %q", norm(q), want)
	}
	// 默认 limit=20, offset=0，且必须是整型（MySQL 的 LIMIT ? 不收 float64）
	if len(args) != 2 || args[0] != int64(20) || args[1] != int64(0) {
		t.Fatalf("args = %#v", args)
	}
}

func TestPagingAutoDollarNumbering(t *testing.T) {
	// PG 下：用户占位符在前、包装的 limit/offset 在后，编号必须连续
	d := compile(t, newPagingSet("SELECT id FROM t WHERE a = :a AND id IN (:ids)", SQLPaging{Mode: PagingAuto}))
	q, args, _, err := d.BuildSQLStyle(Params{"a": 1, "ids": []any{7, 8}}, DollarStyle)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT * FROM ( SELECT id FROM t WHERE a = $1 AND id IN ($2,$3) ) AS _ds_page LIMIT $4 OFFSET $5"
	if norm(q) != want {
		t.Fatalf("q = %q\nwant %q", norm(q), want)
	}
	if len(args) != 5 {
		t.Fatalf("args = %#v", args)
	}
	if args[3] != int64(20) || args[4] != int64(0) {
		t.Fatalf("limit/offset 参数位置不对: %#v", args)
	}
}

func TestPagingClampLimit(t *testing.T) {
	d := compile(t, newPagingSet("SELECT id FROM t", SQLPaging{Mode: PagingAuto, MaxLimit: 50, DefaultLimit: 10}))
	cases := []struct {
		in           Params
		limit, offst int64
	}{
		{nil, 10, 0},                                // 默认
		{Params{"limit": 5}, 5, 0},                  // 正常
		{Params{"limit": 99999}, 50, 0},             // 超上限 → clamp
		{Params{"limit": 0}, 10, 0},                 // 0 → 回落到声明的默认页大小
		{Params{"limit": -3}, 10, 0},                // 负数 → 默认
		{Params{"limit": "abc"}, 10, 0},             // 非数字 → 默认
		{Params{"offset": 40, "limit": 20}, 20, 40}, // 正常翻页
		{Params{"offset": -10}, 10, 0},              // 负偏移 → 0
	}
	for i, c := range cases {
		_, args, _, err := d.BuildSQL(c.in)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if args[0] != c.limit || args[1] != c.offst {
			t.Fatalf("case %d: limit/offset = %v/%v, want %v/%v", i, args[0], args[1], c.limit, c.offst)
		}
	}
}

func TestPagingAutoRejectsOwnLimit(t *testing.T) {
	d := newPagingSet("SELECT id FROM t LIMIT 10", SQLPaging{Mode: PagingAuto})
	if err := d.Compile(); err == nil {
		t.Fatal("auto 模式下 SQL 自带 LIMIT 应该在 Compile 时报错")
	}
	// 字符串里的 limit 不该误判
	d2 := newPagingSet("SELECT id FROM t WHERE name = 'limit 10'", SQLPaging{Mode: PagingAuto})
	if err := d2.Compile(); err != nil {
		t.Fatalf("不应误判: %v", err)
	}
}

// ============================ mode=sql ============================

func TestPagingSQLModeInjectsParams(t *testing.T) {
	d := compile(t, newPagingSet(
		"SELECT id FROM t WHERE 1=1 {{if hasKey . \"limit\"}} LIMIT :limit OFFSET :offset {{end}}",
		SQLPaging{Mode: PagingSQL, DefaultLimit: 15}))
	q, args, _, err := d.BuildSQL(Params{"limit": 5})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(norm(q), "LIMIT ? OFFSET ?") {
		t.Fatalf("q = %q", norm(q))
	}
	if len(args) != 2 || args[0] != int64(5) || args[1] != int64(0) {
		t.Fatalf("args = %#v", args)
	}
	// 不传 limit 时用 DefaultLimit，条件仍然成立（参数被注入）
	_, args2, _, err := d.BuildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if args2[0] != int64(15) {
		t.Fatalf("默认 limit = %#v", args2[0])
	}
}

func TestPagingCustomParamNames(t *testing.T) {
	d := compile(t, newPagingSet(
		"SELECT id FROM t {{if hasKey . \"size\"}} LIMIT :size OFFSET :skip {{end}}",
		SQLPaging{Mode: PagingSQL, LimitParam: "size", OffsetParam: "skip"}))
	_, args, _, err := d.BuildSQL(Params{"size": 3, "skip": 6})
	if err != nil {
		t.Fatal(err)
	}
	if args[0] != int64(3) || args[1] != int64(6) {
		t.Fatalf("args = %#v", args)
	}
}

// ============================ count ============================

func TestCountAutoNeutralizesLimit(t *testing.T) {
	// 用户自己写分页时，count 必须切掉分页子句，否则数出来的是当页行数。
	d := compile(t, newPagingSet(
		"SELECT id FROM t WHERE 1=1 {{if .status}} AND status = :status {{end}} {{if hasKey . \"limit\"}} LIMIT :limit OFFSET :offset {{end}}",
		SQLPaging{Mode: PagingSQL, Count: CountAuto}))
	q, args, err := d.BuildCountSQLStyle(Params{"status": "paid", "limit": 10}, QuestionStyle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(norm(q), "SELECT count(*) AS total FROM (") {
		t.Fatalf("q = %q", norm(q))
	}
	// 分页子句被切掉后，limit/offset 不再出现在 count 的 SQL 与参数里
	if strings.Contains(norm(q), "LIMIT") || strings.Contains(norm(q), "OFFSET") {
		t.Fatalf("count 不该保留分页子句: %q", norm(q))
	}
	if len(args) != 1 || args[0] != "paid" {
		t.Fatalf("args = %#v", args)
	}
}

func TestCountAutoIgnoresAutoWrapping(t *testing.T) {
	// mode=auto 时数据查询会包一层，count 不应该把那一层包进去
	d := compile(t, newPagingSet("SELECT id FROM t WHERE 1=1", SQLPaging{Mode: PagingAuto, Count: CountAuto}))
	q, _, err := d.BuildCountSQLStyle(nil, QuestionStyle)
	if err != nil {
		t.Fatal(err)
	}
	nq := norm(q)
	if strings.Contains(nq, "_ds_page") || strings.Contains(strings.ToUpper(nq), "LIMIT") {
		t.Fatalf("count = %q", nq)
	}
	if !strings.Contains(nq, "count(*) AS total") {
		t.Fatalf("count = %q", nq)
	}
}

func TestCountSQLCustom(t *testing.T) {
	d := compile(t, newPagingSet("SELECT id FROM t WHERE 1=1 {{if .a}} AND a = :a {{end}}", SQLPaging{
		Mode:     PagingAuto,
		Count:    CountSQL,
		CountSQL: "SELECT count(DISTINCT user_id) FROM t WHERE 1=1 {{if .a}} AND a = :a {{end}}",
	}))
	q, args, err := d.BuildCountSQLStyle(Params{"a": "x", "limit": 10}, DollarStyle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "count(DISTINCT user_id)") || !strings.Contains(q, "$1") {
		t.Fatalf("q = %q", q)
	}
	if len(args) != 1 || args[0] != "x" {
		t.Fatalf("args = %#v", args)
	}
}

func TestCountOffReturnsEmpty(t *testing.T) {
	d := compile(t, newPagingSet("SELECT id FROM t", SQLPaging{Mode: PagingAuto}))
	q, args, err := d.BuildCountSQLStyle(nil, QuestionStyle)
	if err != nil || q != "" || args != nil {
		t.Fatalf("q=%q args=%v err=%v", q, args, err)
	}
}

// ============================ 校验 ============================

func TestPagingSpecValidate(t *testing.T) {
	bad := []*PagingSpec{
		{Mode: "paged"},                                     // 未知 mode
		{Mode: "auto", Count: "sometimes"},                  // 未知 count
		{Mode: "auto", Count: "sql"},                        // count=sql 没给 count_sql
		{Mode: "auto", Count: "auto", CountSQL: "SELECT 1"}, // 没开 sql 却给了 count_sql
		{Mode: "auto", DefaultLimit: 100, MaxLimit: 10},     // default > max
		{Mode: "auto", LimitParam: "p", OffsetParam: "p"},   // 同名
		{Mode: "auto", MaxLimit: -1},
	}
	for i, ps := range bad {
		if err := ps.Validate("d", "s", SQLQuery, nil); err == nil {
			t.Fatalf("case %d 应该报错: %+v", i, ps)
		}
	}
	good := []*PagingSpec{
		nil,
		{Mode: "none", Count: "none"},
		{Mode: "auto", Count: "auto"},
		{Mode: "sql", Count: "sql", CountSQL: "SELECT count(*) FROM t"},
	}
	for i, ps := range good {
		if err := ps.Validate("d", "s", SQLQuery, nil); err != nil {
			t.Fatalf("case %d 不该报错: %v", i, err)
		}
	}
	// HTTP 类 dataset 不允许 paging
	if err := (&PagingSpec{Mode: "auto"}).Validate("d", "s", HTTPQuery, nil); err == nil {
		t.Fatal("HTTP 类 dataset 声明 paging 应报错")
	}
}

func TestPagingSpecRoundTrip(t *testing.T) {
	ps := &PagingSpec{Mode: "auto", Count: "auto", LimitParam: "size", DefaultLimit: 5, MaxLimit: 50}
	p, err := PagingFromSpec(ps)
	if err != nil {
		t.Fatal(err)
	}
	back := p.Spec()
	if back == nil || back.Mode != "auto" || back.Count != "auto" || back.LimitParam != "size" ||
		back.DefaultLimit != 5 || back.MaxLimit != 50 {
		t.Fatalf("back = %+v", back)
	}
	if (SQLPaging{}).Spec() != nil {
		t.Fatal("零值应导出 nil")
	}
}

func TestHasTrailingLimit(t *testing.T) {
	yes := []string{
		"SELECT * FROM t LIMIT 10",
		"SELECT * FROM t LIMIT 10 OFFSET 20;",
		"SELECT * FROM t limit :limit",
		"SELECT * FROM t\n  LIMIT 10 OFFSET 5  ",
	}
	no := []string{
		"SELECT * FROM t",
		"SELECT * FROM t WHERE name = 'limit 10'",
		"SELECT limit_no FROM t",
		"SELECT * FROM t ORDER BY id",
	}
	for _, s := range yes {
		if !hasTrailingLimit(s) {
			t.Fatalf("应判定为带 LIMIT: %q", s)
		}
	}
	for _, s := range no {
		if hasTrailingLimit(s) {
			t.Fatalf("不该判定为带 LIMIT: %q", s)
		}
	}
}

// ============================ unit=group（按父对象分页） ============================

func newGroupSet(sqlText string, p SQLPaging) *DataSet {
	d := newPagingSet(sqlText, p)
	d.Paging.Unit = PagingGroup
	d.Nest = &NestSpec{Key: []string{"order_id"}, Fields: []NestField{
		{Name: "id", Ref: "order_id"},
		{Name: "items", Array: &NestArray{Key: []string{"sku"}, Fields: []NestField{
			{Name: "sku", Ref: "sku"},
		}}},
	}}
	return d
}

func TestGroupPagingWrapsKeys(t *testing.T) {
	d := compile(t, newGroupSet("SELECT order_id, sku FROM t WHERE 1=1", SQLPaging{Mode: PagingAuto}))
	q, args, _, err := d.BuildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	nq := norm(q)
	// 两段：外层取明细，内层只对父键分页
	if !strings.Contains(nq, "SELECT * FROM ( SELECT order_id, sku FROM t WHERE 1=1 ) AS _ds_page") {
		t.Fatalf("q = %q", nq)
	}
	// MySQL 不支持 IN (SELECT ... LIMIT n)，所以分页子查询外面又套了一层派生表
	if !strings.Contains(nq, "WHERE (order_id) IN (SELECT order_id FROM (SELECT order_id FROM ( SELECT order_id, sku FROM t WHERE 1=1 ) AS _ds_keys GROUP BY order_id LIMIT ? OFFSET ?) AS _ds_page_keys)") {
		t.Fatalf("q = %q", nq)
	}
	if len(args) != 2 || args[0] != int64(20) {
		t.Fatalf("args = %#v", args)
	}
}

func TestGroupPagingDollarBindsTwice(t *testing.T) {
	d := compile(t, newGroupSet("SELECT order_id, sku FROM t WHERE status = :st", SQLPaging{Mode: PagingAuto}))
	q, args, _, err := d.BuildSQLStyle(Params{"st": "paid"}, DollarStyle)
	if err != nil {
		t.Fatal(err)
	}
	// 原 SQL 出现两次 → :st 也出现两次（$1 与 $2），limit/offset 接 $3/$4
	nq := norm(q)
	if strings.Count(nq, "$1") != 1 || !strings.Contains(nq, "= $2") {
		t.Fatalf("编号不对: %q", nq)
	}
	if !strings.Contains(nq, "LIMIT $3 OFFSET $4") {
		t.Fatalf("q = %q", nq)
	}
	if len(args) != 4 || args[0] != "paid" || args[1] != "paid" || args[2] != int64(20) {
		t.Fatalf("args = %#v", args)
	}
}

func TestGroupCountCountsParents(t *testing.T) {
	d := compile(t, newGroupSet("SELECT order_id, sku FROM t", SQLPaging{Mode: PagingAuto, Count: CountAuto}))
	q, _, err := d.BuildCountSQLStyle(nil, QuestionStyle)
	if err != nil {
		t.Fatal(err)
	}
	nq := norm(q)
	if !strings.Contains(nq, "GROUP BY order_id") {
		t.Fatalf("count 应按父键分组: %q", nq)
	}
	if strings.Contains(strings.ToUpper(nq), "LIMIT") || strings.Contains(nq, "_ds_page") {
		t.Fatalf("count 不该带分页: %q", nq)
	}
}

func TestNestWithRowPagingRejected(t *testing.T) {
	d := newGroupSet("SELECT order_id, sku FROM t", SQLPaging{Mode: PagingAuto})
	d.Paging.Unit = PagingRow // 与 nest 冲突
	if err := d.Compile(); err == nil {
		t.Fatal("nest + unit=row 应该报错")
	}
	// 只说计数（mode=none）也一样要被拦住
	d2 := newGroupSet("SELECT order_id, sku FROM t", SQLPaging{Mode: PagingOff, Count: CountAuto})
	d2.Paging.Unit = PagingRow
	if err := d2.Compile(); err == nil {
		t.Fatal("nest + count（row 单位）也应该报错")
	}
}

func TestGroupUnitWithoutNestRejected(t *testing.T) {
	d := newPagingSet("SELECT id FROM t", SQLPaging{Mode: PagingAuto})
	d.Paging.Unit = PagingGroup
	if err := d.Compile(); err == nil {
		t.Fatal("unit=group 但没有 nest.key 应报错")
	}
}

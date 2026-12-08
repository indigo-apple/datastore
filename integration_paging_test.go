// 分页 + 总数统计的集成测试（真库）。与 integration_test.go 共用环境变量开关。
package datastore_test

import (
	"context"
	"database/sql"
	"testing"

	ds "github.com/indigo-apple/datastore"
)

// PG 下 auto 包装最危险：内层 $1..$n 之后还要接 $n+1/$n+2 给 LIMIT/OFFSET。
func TestIntegrationPostgresPaging(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_PG_DSN")
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开 PG: %v", err)
	}
	defer db.Close()
	for _, q := range []string{
		`DROP TABLE IF EXISTS ds_it_page`,
		`CREATE TABLE ds_it_page (id bigint PRIMARY KEY, grp text, v int)`,
		`INSERT INTO ds_it_page
		 SELECT g, CASE WHEN g % 2 = 0 THEN 'even' ELSE 'odd' END, g
		 FROM generate_series(1, 23) AS g`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, q)
		}
	}

	eng, err := ds.New(ds.WithSource("erp", ds.Postgres(dsn)))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if _, err := eng.ApplySpec(ds.Spec{
		Sources: []ds.SourceSpec{{Name: "erp", Type: "postgres", DSN: dsn}},
		DataSets: []ds.DataSetSpec{{
			Name: "page.auto", Source: "erp",
			// where 参数 + IN 列表 + 自动分页 + 自动总数
			SQL: `SELECT id, grp FROM ds_it_page
			      WHERE 1=1 {{if .grp}} AND grp = :grp {{end}}
			      {{if .ids}} AND id IN (:ids) {{end}}
			      ORDER BY id`,
			Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}, {Name: "grp", Kind: "string"}},
			Paging:  &ds.PagingSpec{Mode: "auto", Count: "auto", DefaultLimit: 5, MaxLimit: 50},
		}},
	}, ds.ApplyMerge); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	// 第 1 页：无过滤，总数应为 23
	cur, err := eng.Query(ctx, "page.auto", ds.Params{"limit": 10})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	pc, ok := cur.(ds.PagedCursor)
	if !ok {
		t.Fatal("应返回 PagedCursor")
	}
	if total, has := pc.Total(); !has || total != 23 {
		t.Fatalf("total = %d has=%v, want 23", total, has)
	}
	if limit, offset := pc.Paging(); limit != 10 || offset != 0 {
		t.Fatalf("paging = %d/%d", limit, offset)
	}
	ids := drainIDs(t, cur)
	if len(ids) != 10 || ids[0] != 1 || ids[9] != 10 {
		t.Fatalf("第 1 页 ids = %v", ids)
	}
	if !pc.HasMore() {
		t.Fatal("第 1 页应有下一页")
	}

	// 第 3 页：只剩 3 条，has_more=false
	cur2, err := eng.Query(ctx, "page.auto", ds.Params{"limit": 10, "offset": 20})
	if err != nil {
		t.Fatalf("Query page3: %v", err)
	}
	pc2 := cur2.(ds.PagedCursor)
	ids3 := drainIDs(t, cur2)
	if len(ids3) != 3 || ids3[2] != 23 {
		t.Fatalf("第 3 页 ids = %v", ids3)
	}
	if pc2.HasMore() {
		t.Fatal("第 3 页不该有下一页")
	}
	if total, _ := pc2.Total(); total != 23 {
		t.Fatalf("第 3 页 total = %d", total)
	}

	// 带过滤 + IN 列表：pid in (2,4,6,8,21,22) 且 grp=even → 5 条
	cur3, err := eng.Query(ctx, "page.auto", ds.Params{
		"grp": "even", "ids": []any{int64(2), int64(4), int64(6), int64(8), int64(21), int64(22)},
		"limit": 4,
	})
	if err != nil {
		t.Fatalf("Query filtered: %v", err)
	}
	pc3 := cur3.(ds.PagedCursor)
	if total, _ := pc3.Total(); total != 5 {
		t.Fatalf("过滤后 total = %d, want 5", total)
	}
	if got := drainIDs(t, cur3); len(got) != 4 {
		t.Fatalf("过滤后本页应为 4 行: %v", got)
	}

	// max_limit clamp：要 9999 条也只能拿 50
	cur4, err := eng.Query(ctx, "page.auto", ds.Params{"limit": 9999})
	if err != nil {
		t.Fatalf("Query clamp: %v", err)
	}
	if limit, _ := cur4.(ds.PagedCursor).Paging(); limit != 50 {
		t.Fatalf("limit 应被 clamp 到 50，实际 %d", limit)
	}
	if got := drainIDs(t, cur4); len(got) != 23 { // 总共 23 行
		t.Fatalf("clamp 后行数 = %d", len(got))
	}
}

// mode=sql：用户自己写 LIMIT，count=auto 必须把它裁掉再数。
func TestIntegrationPostgresPagingSQLMode(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_PG_DSN")
	ctx := context.Background()

	eng, err := ds.New(ds.WithSource("erp", ds.Postgres(dsn)))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if _, err := eng.ApplySpec(ds.Spec{
		Sources: []ds.SourceSpec{{Name: "erp", Type: "postgres", DSN: dsn}},
		DataSets: []ds.DataSetSpec{{
			Name: "page.manual", Source: "erp",
			SQL: `SELECT id, grp FROM ds_it_page
			      WHERE 1=1 {{if .grp}} AND grp = :grp {{end}}
			      ORDER BY id
			      {{if hasKey . "limit"}} LIMIT :limit OFFSET :offset {{end}}`,
			Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}, {Name: "grp", Kind: "string"}},
			Paging:  &ds.PagingSpec{Mode: "sql", Count: "auto", DefaultLimit: 6},
		}},
	}, ds.ApplyMerge); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	cur, err := eng.Query(ctx, "page.manual", ds.Params{"grp": "odd", "limit": 6})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	pc, _ := cur.(ds.PagedCursor)
	// odd 共 12 个；count 若没裁掉 LIMIT，这里会是 6
	if total, _ := pc.Total(); total != 12 {
		t.Fatalf("total = %d, want 12（count 没裁掉 LIMIT？）", total)
	}
	if got := drainIDs(t, cur); len(got) != 6 {
		t.Fatalf("本页应为 6 行: %v", got)
	}
}

// ClickHouse 也要能分页（? 占位符 + UInt64 的 count）。
func TestIntegrationClickHousePaging(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_CH_DSN")
	ctx := context.Background()

	db, err := sql.Open("clickhouse", dsn)
	if err != nil {
		t.Fatalf("打开 CH: %v", err)
	}
	defer db.Close()
	for _, q := range []string{
		`DROP TABLE IF EXISTS ds_it_page_ch`,
		`CREATE TABLE ds_it_page_ch (site String, n UInt64) ENGINE = MergeTree ORDER BY site`,
		`INSERT INTO ds_it_page_ch VALUES ('a.com', 40), ('a.com', 2), ('b.com', 7)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, q)
		}
	}

	eng, err := ds.New(ds.WithSource("olap", ds.ClickHouse(dsn)))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if _, err := eng.ApplySpec(ds.Spec{
		Sources: []ds.SourceSpec{{Name: "olap", Type: "clickhouse", DSN: dsn}},
		DataSets: []ds.DataSetSpec{{
			Name: "page.ch", Source: "olap",
			SQL:     `SELECT site, sum(n) AS n FROM ds_it_page_ch WHERE 1=1 {{if .site}} AND site = :site {{end}} GROUP BY site ORDER BY site`,
			Columns: []ds.ColumnSpec{{Name: "site", Kind: "string"}, {Name: "n", Kind: "int64"}},
			Paging:  &ds.PagingSpec{Mode: "auto", Count: "auto", DefaultLimit: 1},
		}},
	}, ds.ApplyMerge); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	cur, err := eng.Query(ctx, "page.ch", nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	pc, _ := cur.(ds.PagedCursor)
	// 两个站点，默认 limit=1 → 第一页 1 行，总数 2（CH 的 count 是 UInt64）
	if total, has := pc.Total(); !has || total != 2 {
		t.Fatalf("total = %d has=%v, want 2", total, has)
	}
	n := 0
	for cur.Next() {
		n++
	}
	if n != 1 {
		t.Fatalf("本页 %d 行, want 1（err=%v）", n, cur.Err())
	}
	if !pc.HasMore() {
		t.Fatal("应有下一页")
	}
	cur.Close()

	// 带参数：a.com 聚合后只有 1 行，总数 1、无下一页
	cur2, err := eng.Query(ctx, "page.ch", ds.Params{"site": "a.com"})
	if err != nil {
		t.Fatalf("Query filtered: %v", err)
	}
	defer cur2.Close()
	pc2, _ := cur2.(ds.PagedCursor)
	if total, _ := pc2.Total(); total != 1 {
		t.Fatalf("过滤后 total = %d, want 1", total)
	}
	if pc2.HasMore() {
		t.Fatal("1 行 1 页，不该有下一页")
	}
}

// 写死的 LIMIT 也要数对：SQL 里 LIMIT 10 只是「每页 10 条」，
// total 必须是这条 SQL 命中多少行（23），不是 10。
func TestIntegrationPostgresPagingLiteralLimit(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_PG_DSN")
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开 PG: %v", err)
	}
	defer db.Close()
	for _, q := range []string{
		`DROP TABLE IF EXISTS ds_it_page_lit`,
		`CREATE TABLE ds_it_page_lit (id bigint PRIMARY KEY, grp text)`,
		`INSERT INTO ds_it_page_lit SELECT g, CASE WHEN g % 2 = 0 THEN 'even' ELSE 'odd' END
		   FROM generate_series(1, 23) AS g`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, q)
		}
	}

	eng, err := ds.New(ds.WithSource("erp", ds.Postgres(dsn)))
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if _, err := eng.ApplySpec(ds.Spec{
		Sources: []ds.SourceSpec{{Name: "erp", Type: "postgres", DSN: dsn}},
		DataSets: []ds.DataSetSpec{{
			Name: "page.literal", Source: "erp",
			// 用户最自然的写法：要分页就直接写死 LIMIT 10。
			SQL:     `SELECT id, grp FROM ds_it_page_lit WHERE 1=1 {{if .grp}} AND grp = :grp {{end}} ORDER BY id LIMIT 10`,
			Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}, {Name: "grp", Kind: "string"}},
			Paging:  &ds.PagingSpec{Mode: "sql", Count: "auto", DefaultLimit: 10},
		}},
	}, ds.ApplyMerge); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	// 全量 23 行：本页 10 行，total 必须 23
	cur, err := eng.Query(ctx, "page.literal", nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	pc, _ := cur.(ds.PagedCursor)
	if total, has := pc.Total(); !has || total != 23 {
		t.Fatalf("total = %d has=%v, want 23（写死的 LIMIT 没被切掉？）", total, has)
	}
	if got := drainIDs(t, cur); len(got) != 10 {
		t.Fatalf("本页 %d 行, want 10", len(got))
	}

	// 过滤后 12 行：total 12，本页 10，还有下一页
	cur2, err := eng.Query(ctx, "page.literal", ds.Params{"grp": "odd"})
	if err != nil {
		t.Fatalf("Query filtered: %v", err)
	}
	pc2, _ := cur2.(ds.PagedCursor)
	if total, _ := pc2.Total(); total != 12 {
		t.Fatalf("过滤后 total = %d, want 12", total)
	}
	if got := drainIDs(t, cur2); len(got) != 10 {
		t.Fatalf("过滤后本页 %d 行, want 10", len(got))
	}
	if !pc2.HasMore() {
		t.Fatal("12 行 / 每页 10，应有下一页")
	}
}

// drainIDs 读完游标并取出 id 列。
func drainIDs(t *testing.T, cur ds.Cursor) []int64 {
	t.Helper()
	defer cur.Close()
	var out []int64
	for cur.Next() {
		if v, ok := cur.Row()["id"].(int64); ok {
			out = append(out, v)
		}
	}
	if err := cur.Err(); err != nil {
		t.Fatalf("遍历失败: %v", err)
	}
	return out
}

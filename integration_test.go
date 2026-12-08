// 集成测试：跑在真实的 PostgreSQL / ClickHouse 上，默认跳过。
//
//	DS_TEST_PG_DSN='postgres://postgres:dstest@127.0.0.1:55432/dsdemo?sslmode=disable' \
//	DS_TEST_CH_DSN='clickhouse://default:@127.0.0.1:9000/dsdemo' \
//	go test -run Integration -v .
//
// 这两个变量不存在时直接 Skip，所以在没有数据库的机器上 `go test ./...` 依然全绿。
package datastore_test

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	ds "github.com/indigo-apple/datastore"
	_ "github.com/jackc/pgx/v5/stdlib"

	_ "github.com/ClickHouse/clickhouse-go/v2"
)

func envDSN(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Skipf("%s 未设置，跳过集成测试", key)
	}
	return v
}

// ============================ PostgreSQL ============================

func TestIntegrationPostgres(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_PG_DSN")
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开 PG: %v", err)
	}
	defer db.Close()
	setup := []string{
		`DROP TABLE IF EXISTS ds_it_item`,
		`DROP TABLE IF EXISTS ds_it_order`,
		`CREATE TABLE ds_it_order (id bigint PRIMARY KEY, no text, amount numeric(12,2), created_at timestamptz)`,
		`CREATE TABLE ds_it_item (id bigint PRIMARY KEY, order_id bigint, sku text, qty int)`,
		`INSERT INTO ds_it_order VALUES (1,'SO-1',12.50,'2026-01-02 03:04:05+08'),(2,'SO-2',99.90,'2026-01-03 04:05:06+08')`,
		`INSERT INTO ds_it_item VALUES (11,1,'A',2),(12,1,'B',1),(13,2,'C',5)`,
	}
	for _, q := range setup {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, q)
		}
	}

	// 1) 用结构化字段构造 source（不开 DSN 快捷方式），走一遍 BuildDSN
	src, err := ds.BuildSource(ds.SourceSpec{
		Name: "erp", Type: "postgres",
		Host: "127.0.0.1", Port: 55432, User: "postgres", Password: "dstest",
		Database: "dsdemo", SSLMode: "disable",
	})
	if err != nil {
		t.Fatalf("BuildSource: %v", err)
	}
	pinger := src.(ds.Pinger)
	if err := pinger.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if v, err := src.(interface {
		ServerVersion(context.Context) (string, error)
	}).ServerVersion(ctx); err != nil || v == "" {
		t.Fatalf("ServerVersion: %q %v", v, err)
	}
	_ = src.Close()

	// 2) 引擎 + JOIN 折叠 + IN 列表（$1..$n 占位符），一次全覆盖
	eng, err := ds.New(ds.WithSource("erp", ds.Postgres(dsn)))
	if err != nil {
		t.Fatalf("New engine: %v", err)
	}
	defer eng.Close()

	_, err = eng.ApplySpec(ds.Spec{
		Sources: []ds.SourceSpec{{Name: "erp", Type: "postgres", DSN: dsn}},
		DataSets: []ds.DataSetSpec{{
			Name: "orders.detail", Source: "erp",
			SQL: `SELECT o.id AS order_id, o.no AS order_no, o.amount, o.created_at,
			             i.sku, i.qty
			      FROM ds_it_order o
			      LEFT JOIN ds_it_item i ON i.order_id = o.id
			      WHERE o.id IN (:ids)
			      ORDER BY o.id, i.id`,
			Columns: []ds.ColumnSpec{
				{Name: "order_id", Kind: "int64"},
				{Name: "order_no", Kind: "string"},
				{Name: "amount", Kind: "decimal"},
				{Name: "created_at", Kind: "time"},
				{Name: "sku", Kind: "string"},
				{Name: "qty", Kind: "int64"},
			},
			Nest: &ds.NestSpec{
				Key: []string{"order_id"},
				Fields: []ds.NestField{
					{Name: "id", Ref: "order_id"},
					{Name: "no", Ref: "order_no"},
					{Name: "amount", Ref: "amount"},
					{Name: "createdAt", Ref: "created_at"},
					{Name: "items", Array: &ds.NestArray{
						Key: []string{"sku"},
						Fields: []ds.NestField{
							{Name: "sku", Ref: "sku"},
							{Name: "qty", Ref: "qty"},
						},
					}},
				},
			},
		}},
	}, ds.ApplyMerge)
	if err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	cur, err := eng.Query(ctx, "orders.detail", ds.Params{"ids": []any{int64(1), int64(2)}})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()

	var rows []ds.Row
	for cur.Next() {
		rows = append(rows, cur.Row())
	}
	if err := cur.Err(); err != nil {
		t.Fatalf("遍历失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应折叠成 2 个订单，实际 %d", len(rows))
	}
	first := rows[0]
	if first["no"] != "SO-1" {
		t.Fatalf("no = %#v", first["no"])
	}
	// numeric 列必须保留精度（pgx 给 pgtype.Numeric，要经 driver.Valuer 转字符串）
	if first["amount"] != "12.50" {
		t.Fatalf("amount = %#v", first["amount"])
	}
	if _, ok := first["createdAt"].(time.Time); !ok {
		t.Fatalf("createdAt = %#v (%T)", first["createdAt"], first["createdAt"])
	}
	items, ok := first["items"].([]ds.Row)
	if !ok || len(items) != 2 {
		t.Fatalf("items = %#v (%T)", first["items"], first["items"])
	}
	if items[0]["sku"] != "A" || items[0]["qty"] != int64(2) {
		t.Fatalf("items[0] = %#v (%T)", items[0], items[0]["qty"])
	}
	// 订单 2 只有一条明细
	if second := rows[1]; second["no"] != "SO-2" {
		t.Fatalf("second = %#v", second)
	}
}

// ============================ ClickHouse ============================

func TestIntegrationClickHouse(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_CH_DSN")
	ctx := context.Background()

	db, err := sql.Open("clickhouse", dsn)
	if err != nil {
		t.Fatalf("打开 CH: %v", err)
	}
	defer db.Close()
	setup := []string{
		`DROP TABLE IF EXISTS ds_it_event`,
		`CREATE TABLE ds_it_event (event_date Date, site String, n UInt64, amount Decimal64(2), ok Bool)
		 ENGINE = MergeTree ORDER BY event_date`,
		`INSERT INTO ds_it_event VALUES
		 ('2026-01-02','a.com',42,12.34,true),
		 ('2026-01-02','b.com',7,1.50,false),
		 ('2026-01-03','a.com',9,0.99,true)`,
	}
	for _, q := range setup {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("准备数据失败: %v\nSQL: %s", err, q)
		}
	}

	eng, err := ds.New(ds.WithSource("olap", ds.ClickHouse(dsn)))
	if err != nil {
		t.Fatalf("New engine: %v", err)
	}
	defer eng.Close()

	if _, err := eng.ApplySpec(ds.Spec{
		Sources: []ds.SourceSpec{{Name: "olap", Type: "clickhouse", DSN: dsn}},
		DataSets: []ds.DataSetSpec{{
			Name: "events.daily", Source: "olap",
			SQL: `SELECT event_date, site, sum(n) AS total, sum(amount) AS amount, max(ok) AS ok
			      FROM ds_it_event
			      WHERE 1=1 {{if .site}} AND site = :site {{end}}
			      GROUP BY event_date, site ORDER BY event_date, site`,
			Columns: []ds.ColumnSpec{
				{Name: "event_date", Kind: "time"},
				{Name: "site", Kind: "string"},
				{Name: "total", Kind: "int64"},
				{Name: "amount", Kind: "decimal"},
				{Name: "ok", Kind: "bool"},
			},
		}},
	}, ds.ApplyMerge); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	// 带参数（? 占位符）只查一个站点
	cur, err := eng.Query(ctx, "events.daily", ds.Params{"site": "a.com"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	var rows []ds.Row
	for cur.Next() {
		rows = append(rows, cur.Row())
	}
	cur.Close()
	if err := cur.Err(); err != nil {
		t.Fatalf("遍历失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("应返回 2 行，实际 %d: %#v", len(rows), rows)
	}
	if rows[0]["site"] != "a.com" || rows[0]["total"] != int64(42) {
		t.Fatalf("row0 = %#v", rows[0])
	}
	if _, ok := rows[0]["event_date"].(time.Time); !ok {
		t.Fatalf("event_date = %#v (%T)", rows[0]["event_date"], rows[0]["event_date"])
	}
	if rows[0]["ok"] != true {
		t.Fatalf("ok = %#v (%T)", rows[0]["ok"], rows[0]["ok"])
	}
	if s, _ := rows[0]["amount"].(string); s == "" {
		t.Fatalf("amount = %#v (%T)", rows[0]["amount"], rows[0]["amount"])
	}

	// 不传参数走全量，确认 {{if}} 裁剪后没有多余占位符
	cur2, err := eng.Query(ctx, "events.daily", nil)
	if err != nil {
		t.Fatalf("Query all: %v", err)
	}
	defer cur2.Close()
	n := 0
	for cur2.Next() {
		n++
	}
	if n != 3 {
		t.Fatalf("全量应有 3 行，实际 %d: %v", n, cur2.Err())
	}
}

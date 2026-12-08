// unit=group（按父对象分页）的集成测试。
//
// 这是分页 + JOIN 折叠最容易错的地方：按行分页时 LIMIT 2 会把订单 1 的 3 条明细
// 拆到两页，折叠出来每页都是「半个订单」。group 模式下每页必须是完整订单。
package datastore_test

import (
	"context"
	"database/sql"
	"testing"

	ds "github.com/indigo-apple/datastore"
)

func TestIntegrationPostgresPagingGroup(t *testing.T) {
	dsn := envDSN(t, "DS_TEST_PG_DSN")
	ctx := context.Background()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("打开 PG: %v", err)
	}
	defer db.Close()
	for _, q := range []string{
		`DROP TABLE IF EXISTS ds_it_gitem`,
		`DROP TABLE IF EXISTS ds_it_gorder`,
		`CREATE TABLE ds_it_gorder (id bigint PRIMARY KEY, no text)`,
		`CREATE TABLE ds_it_gitem (id bigint PRIMARY KEY, order_id bigint, sku text)`,
		`INSERT INTO ds_it_gorder VALUES (1,'SO-1'),(2,'SO-2'),(3,'SO-3')`,
		// 订单 1 有 3 条明细，订单 2 有 2 条，订单 3 有 1 条
		`INSERT INTO ds_it_gitem VALUES (11,1,'A'),(12,1,'B'),(13,1,'C'),(21,2,'D'),(22,2,'E'),(31,3,'F')`,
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
			Name: "grp.orders", Source: "erp",
			SQL: `SELECT o.id AS order_id, o.no AS order_no, i.id AS item_id, i.sku
			      FROM ds_it_gorder o LEFT JOIN ds_it_gitem i ON i.order_id = o.id
			      ORDER BY o.id, i.id`,
			Columns: []ds.ColumnSpec{
				{Name: "order_id", Kind: "int64"}, {Name: "order_no", Kind: "string"},
				{Name: "item_id", Kind: "int64"}, {Name: "sku", Kind: "string"},
			},
			Nest: &ds.NestSpec{
				Key: []string{"order_id"},
				Fields: []ds.NestField{
					{Name: "id", Ref: "order_id"},
					{Name: "no", Ref: "order_no"},
					{Name: "items", Array: &ds.NestArray{Key: []string{"item_id"}, Fields: []ds.NestField{
						{Name: "id", Ref: "item_id"},
						{Name: "sku", Ref: "sku"},
					}}},
				},
			},
			Paging: &ds.PagingSpec{Mode: "auto", Unit: "group", Count: "auto", DefaultLimit: 2},
		}},
	}, ds.ApplyMerge); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}

	// 总数 = 3 个订单（不是 6 条明细行）
	cur, err := eng.Query(ctx, "grp.orders", nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	pc := cur.(ds.PagedCursor)
	if total, _ := pc.Total(); total != 3 {
		t.Fatalf("total = %d, want 3（父对象数，不是明细行数）", total)
	}
	page1 := drainOrders(t, cur)
	if len(page1) != 2 {
		t.Fatalf("第 1 页应有 2 个订单，实际 %d", len(page1))
	}
	// 关键：订单 1 的 3 条明细必须全在这一页
	items0, _ := page1[0]["items"].([]ds.Row)
	if len(items0) != 3 {
		t.Fatalf("订单 1 的明细不完整: %#v", page1[0]["items"])
	}
	items1, _ := page1[1]["items"].([]ds.Row)
	if len(items1) != 2 {
		t.Fatalf("订单 2 的明细不完整: %#v", page1[1]["items"])
	}
	if page1[0]["no"] != "SO-1" || page1[1]["no"] != "SO-2" {
		t.Fatalf("第 1 页订单 = %v/%v", page1[0]["no"], page1[1]["no"])
	}
	if !pc.HasMore() {
		t.Fatal("第 2 页还有订单 3，应有下一页")
	}

	// 第 2 页：只剩订单 3，且明细完整
	cur2, err := eng.Query(ctx, "grp.orders", ds.Params{"offset": 2})
	if err != nil {
		t.Fatalf("Query page2: %v", err)
	}
	page2 := drainOrders(t, cur2)
	if len(page2) != 1 || page2[0]["no"] != "SO-3" {
		t.Fatalf("第 2 页 = %#v", page2)
	}
	items2, _ := page2[0]["items"].([]ds.Row)
	if len(items2) != 1 {
		t.Fatalf("订单 3 的明细: %#v", page2[0]["items"])
	}
	if cur2.(ds.PagedCursor).HasMore() {
		t.Fatal("第 2 页不该有下一页")
	}
}

// drainOrders 读完游标（元素是已折叠的父对象）。
func drainOrders(t *testing.T, cur ds.Cursor) []ds.Row {
	t.Helper()
	defer cur.Close()
	var out []ds.Row
	for cur.Next() {
		out = append(out, cur.Row())
	}
	if err := cur.Err(); err != nil {
		t.Fatalf("遍历失败: %v", err)
	}
	return out
}

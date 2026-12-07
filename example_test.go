package datastore_test

import (
	"context"
	"time"

	ds "github.com/indigo-apple/datastore"
)

// Example 展示典型用法（不实际执行，仅作 godoc 示例）。
func Example() {
	eng, err := ds.New(
		ds.WithSource("crm", ds.MySQL("user:pass@tcp(10.0.0.5:3306)/erp", ds.Pool(20))),
		ds.WithSource("shop", ds.HTTP("https://api.shop.com",
			ds.Bearer("token"), ds.PassThroughQuery(true), ds.QPS(10))),

		ds.WithDataSet("crm.orders",
			ds.SQL("crm", `
                SELECT id, amount, status, created_at FROM orders WHERE 1=1
                {{if .from}}   AND created_at >= :from {{end}}
                {{if .status}} AND status = :status {{end}}
                {{if .ids}}    AND id IN (:ids) {{end}}
                {{if hasKey . "limit"}} LIMIT :limit {{end}}`),
			ds.Columns(
				ds.Col("id", ds.Int64),
				ds.Col("amount", ds.Decimal),
				ds.Col("status", ds.String),
				ds.Col("created_at", ds.Time),
			),
			ds.OptParam("limit", ds.Int64, ds.Default(100), ds.Max(5000)),
		),

		ds.WithDataSet("shop.products",
			ds.Endpoint("shop", "GET", "/v2/products", ds.RecordsPath("data.items")),
			ds.Pagination(ds.CursorPagination("data.next", "cursor")),
			ds.Columns(ds.Col("id", ds.String), ds.Col("title", ds.String)),
		),
	)
	if err != nil {
		panic(err)
	}
	defer eng.Close()

	// 参数全动态：不传就没有条件
	cur, err := eng.Query(context.Background(), "crm.orders", ds.Params{
		"from":   time.Now().Add(-24 * time.Hour),
		"status": "paid",
		"limit":  50,
	})
	if err != nil {
		panic(err)
	}
	defer cur.Close()

	for cur.Next() {
		var o struct {
			ID        int64
			Amount    string
			Status    string
			CreatedAt time.Time
		}
		if err := cur.Scan(&o); err != nil {
			panic(err)
		}
	}
	if err := cur.Err(); err != nil {
		panic(err)
	}

	// 运行时热替换配置
	if _, err := eng.Apply(
		ds.ReplaceDataSet("shop.products",
			ds.Endpoint("shop", "GET", "/v3/products", ds.RecordsPath("data.items")),
			ds.Pagination(ds.CursorPagination("data.next", "cursor")),
			ds.Columns(ds.Col("id", ds.String), ds.Col("title", ds.String)),
		),
	); err != nil {
		panic(err)
	}

	_ = eng.Snapshot()
	_ = eng.Rev()
}

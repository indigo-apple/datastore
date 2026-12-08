package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	ds "github.com/indigo-apple/datastore"
)

type order struct {
	ID        int64
	Amount    string
	Status    string
	CreatedAt time.Time
}

func dump(title string, cur ds.Cursor) {
	fmt.Printf("\n== %s ==\n", title)
	n := 0
	for cur.Next() {
		var o order
		if err := cur.Scan(&o); err != nil {
			fmt.Println("scan err:", err)
			return
		}
		fmt.Printf("  #%d %-8s %-10s %s\n", o.ID, o.Amount, o.Status, o.CreatedAt.Format("2006-01-02 15:04"))
		n++
	}
	if err := cur.Err(); err != nil {
		fmt.Println("  err:", err)
	}
	fmt.Printf("  rows=%d\n", n)
	cur.Close()
}

func main() {
	ctx := context.Background()
	eng, err := ds.New(
		ds.WithSource("db", ds.MySQL("root:root@tcp(127.0.0.1:3306)/testdb?charset=utf8mb4&loc=UTC", ds.CheckConn(true))),
		ds.WithDataSet("orders",
			ds.SQL("db", `SELECT id, amount, status, created_at FROM orders WHERE 1=1
				{{if .status}} AND status = :status {{end}}
				{{if .ids}} AND id IN (:ids) {{end}}
				{{if .sort}} ORDER BY {{order .sort}} {{end}}`),
			ds.Columns(
				ds.Col("id", ds.Int64),
				ds.Col("amount", ds.Decimal),
				ds.Col("status", ds.String),
				ds.Col("created_at", ds.Time),
			),
			ds.SortWhitelist(map[string]string{"id": "id", "amount_desc": "amount DESC"}),
		),
	)
	if err != nil {
		panic(err)
	}
	defer eng.Close()
	fmt.Println("== New(CheckConn=true) OK, rev =", eng.Rev())

	cur, err := eng.Query(ctx, "orders", nil)
	if err != nil {
		panic(err)
	}
	dump("无参数（条件全部消失，SQL 照跑）", cur)

	cur, err = eng.Query(ctx, "orders", ds.Params{"status": "paid"})
	if err != nil {
		panic(err)
	}
	dump(`status="paid"`, cur)

	cur, err = eng.Query(ctx, "orders", ds.Params{"ids": []int64{1, 3}})
	if err != nil {
		panic(err)
	}
	dump("ids=[1,3] → IN (?,?)", cur)

	cur, err = eng.Query(ctx, "orders", ds.Params{"sort": "amount_desc"})
	if err != nil {
		panic(err)
	}
	dump("sort=amount_desc（白名单）", cur)

	_, err = eng.Query(ctx, "orders", ds.Params{"sort": "id; DROP TABLE orders"})
	fmt.Printf("\n== 非法排序键 ==\n  errors.Is(ErrParamInvalid) = %v\n  %v\n", errors.Is(err, ds.ErrParamInvalid), err)

	rev, err := eng.Apply(ds.ReplaceDataSet("orders_v2",
		ds.SQL("db", `SELECT id, amount, status, created_at FROM orders WHERE status = 'pending'`),
		ds.Columns(ds.Col("id", ds.Int64), ds.Col("amount", ds.Decimal), ds.Col("status", ds.String), ds.Col("created_at", ds.Time)),
	))
	fmt.Printf("\n== Apply 新增 orders_v2 ==\n  new rev=%d err=%v\n", rev, err)
	cur, err = eng.Query(ctx, "orders_v2", nil)
	if err != nil {
		panic(err)
	}
	dump("orders_v2（热替换后立即可查）", cur)

	s := eng.Snapshot()
	fmt.Printf("\n== Snapshot ==\n  rev=%d sources=%d datasets=%d\n", s.Rev, len(s.Sources), len(s.DataSets))
	for _, src := range s.Sources {
		fmt.Printf("  source %s type=%s addr=%s\n", src.Name, src.Type, src.Addr)
	}
	for _, d := range s.DataSets {
		fmt.Printf("  dataset %-10s kind=%s params=%v cols=%v\n", d.Name, d.Kind, d.Params, d.Columns)
	}
}

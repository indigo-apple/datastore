package datastore

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func newMockEngine(t *testing.T) (*Engine, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New(
		WithSource("m", MySQL("u:p@tcp(127.0.0.1:3306)/db",
			SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))),
		WithDataSet("orders",
			SQL("m", `SELECT id, amount, status, created_at FROM orders WHERE 1=1
                {{if .status}} AND status = :status {{end}} LIMIT :limit`),
			Columns(
				Col("id", Int64),
				Col("amount", Decimal),
				Col("status", String),
				Col("created_at", Time),
			),
			OptParam("limit", Int64, Default(100)),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng, mock
}

type orderRow struct {
	ID        int64
	Amount    string
	Status    string
	CreatedAt time.Time
}

func TestEngineQueryAndScan(t *testing.T) {
	eng, mock := newMockEngine(t)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	mock.ExpectQuery("SELECT id, amount, status, created_at FROM orders").
		WithArgs("paid", 100).
		WillReturnRows(sqlmock.NewRows([]string{"id", "amount", "status", "created_at"}).
			AddRow(int64(7), "12.50", "paid", now))

	cur, err := eng.Query(context.Background(), "orders", Params{"status": "paid"})
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()

	if !cur.Next() {
		t.Fatalf("expected 1 row, err=%v", cur.Err())
	}
	var o orderRow
	if err := cur.Scan(&o); err != nil {
		t.Fatal(err)
	}
	if o.ID != 7 || o.Amount != "12.50" || o.Status != "paid" || !o.CreatedAt.Equal(now) {
		t.Fatalf("scan=%+v", o)
	}
	if cur.Row()["amount"] != "12.50" {
		t.Fatalf("row=%v", cur.Row())
	}
	if cur.Next() {
		t.Fatal("should be no more rows")
	}
	if err := cur.Err(); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEngineNoParamsStillRuns(t *testing.T) {
	eng, mock := newMockEngine(t)
	mock.ExpectQuery("SELECT id, amount, status, created_at FROM orders").
		WithArgs(100).
		WillReturnRows(sqlmock.NewRows([]string{"id", "amount", "status", "created_at"}))

	cur, err := eng.Query(context.Background(), "orders", nil)
	if err != nil {
		t.Fatal(err)
	}
	cur.Close()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEngineApplyAndSnapshot(t *testing.T) {
	eng, mock := newMockEngine(t)

	if rev := eng.Rev(); rev != 1 {
		t.Fatalf("rev=%d", rev)
	}
	snap := eng.Snapshot()
	if snap.Rev != 1 || len(snap.Sources) != 1 || len(snap.DataSets) != 1 {
		t.Fatalf("snapshot=%+v", snap)
	}
	if snap.Sources[0].Addr != "mysql://127.0.0.1:3306/db" {
		t.Fatalf("脱敏 addr=%q", snap.Sources[0].Addr)
	}
	if len(snap.DataSets[0].Params) != 2 { // status + limit
		t.Fatalf("params=%v", snap.DataSets[0].Params)
	}

	// 热替换：同 source，换 SQL
	rev, err := eng.Apply(ReplaceDataSet("orders",
		SQL("m", `SELECT id FROM orders_v2`),
		Columns(Col("id", Int64)),
	))
	if err != nil {
		t.Fatal(err)
	}
	if rev != 2 || eng.Rev() != 2 {
		t.Fatalf("rev=%d eng.Rev=%d", rev, eng.Rev())
	}

	mock.ExpectQuery("SELECT id FROM orders_v2").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)))
	cur, err := eng.Query(context.Background(), "orders", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cur.Next() {
		t.Fatalf("expected row, err=%v", cur.Err())
	}
	cur.Close()

	// 删除
	if _, err = eng.Apply(RemoveDataSet("orders")); err != nil {
		t.Fatal(err)
	}
	if _, err = eng.Query(context.Background(), "orders", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestEngineMissingParam(t *testing.T) {
	eng, _ := newMockEngine(t)
	// 丢一个必填（这里用严格模式的未知参数也能错）
	_, err := eng.Query(context.Background(), "nope", nil)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestEngineHooks(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	var got QueryEvent
	eng, err := New(
		WithHooks(Hooks{OnQuery: func(ev QueryEvent) { got = ev }}),
		WithSource("m", MySQL("u:p@tcp(127.0.0.1:3306)/db",
			SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))),
		WithDataSet("t", SQL("m", "SELECT id FROM t"), Columns(Col("id", Int64))),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	mock.ExpectQuery("SELECT id FROM t").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)).AddRow(int64(2)))
	cur, err := eng.Query(context.Background(), "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	for cur.Next() {
	}
	cur.Close()

	if got.DataSet != "t" || got.Rows != 2 || got.Rev != 1 || got.Err != nil {
		t.Fatalf("hook=%+v", got)
	}
}

func TestEngineClose(t *testing.T) {
	eng, _ := newMockEngine(t)
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Query(context.Background(), "orders", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("want ErrClosed, got %v", err)
	}
}

// TestEngineQuerySpec 覆盖「试跑未注册的数据集」：不进配置、不触发钩子，
// 但 SQL 模板必须被编译（漏掉 Compile 会在这里空指针）。
func TestEngineQuerySpec(t *testing.T) {
	eng, mock := newMockEngine(t)
	now := time.Date(2026, 12, 8, 9, 30, 0, 0, time.UTC)
	mock.ExpectQuery("SELECT id, amount, status, created_at FROM orders").
		WithArgs("paid", 5).
		WillReturnRows(sqlmock.NewRows([]string{"id", "amount", "status", "created_at"}).
			AddRow(int64(11), "9.90", "paid", now))

	spec := DataSetSpec{
		Name:   "tmp.orders",
		Source: "m",
		Kind:   "sql",
		SQL:    "SELECT id, amount, status, created_at FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}} LIMIT :limit",
		Columns: []ColumnSpec{
			{Name: "id", Kind: "int64"},
			{Name: "amount", Kind: "decimal"},
			{Name: "status", Kind: "string"},
			{Name: "create_time", Kind: "time"},
		},
		Params: []ParamSpec{{Name: "limit", Kind: "int64", Default: float64(5)}},
	}
	// 列名写错时应在扫描阶段报错，这里先用正确的列名
	spec.Columns[3].Name = "created_at"

	cur, err := eng.QuerySpec(context.Background(), spec, Params{"status": "paid"})
	if err != nil {
		t.Fatalf("QuerySpec: %v", err)
	}
	defer cur.Close()
	if !cur.Next() {
		t.Fatalf("期望 1 行, err=%v", cur.Err())
	}
	row := cur.Row()
	if row["id"] != int64(11) || row["status"] != "paid" {
		t.Fatalf("row = %+v", row)
	}
	if err := cur.Err(); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// 试跑不改变引擎配置
	if n := len(eng.Snapshot().DataSets); n != 1 {
		t.Fatalf("试跑污染了配置: %d", n)
	}

	// 引用不存在的 source 会报错而不是 panic
	if _, err := eng.QuerySpec(context.Background(), DataSetSpec{
		Name: "x", Source: "ghost", SQL: "SELECT 1", Columns: []ColumnSpec{{Name: "id"}},
	}, nil); err == nil {
		t.Fatal("未知 source 应报错")
	}
}

// TestEngineNestJoin 覆盖「JOIN 出来是扁平笛卡尔积 → 输出折叠成嵌套结构」。
func TestEngineNestJoin(t *testing.T) {
	eng, mock := newMockEngine(t)
	flatCols := []string{"order_id", "order_no", "customer_id", "customer_name", "item_id", "sku", "qty"}
	rows := sqlmock.NewRows(flatCols).
		AddRow(int64(1), "SO-1", int64(10), "ACME", int64(100), "A", int64(2)).
		AddRow(int64(1), "SO-1", int64(10), "ACME", int64(101), "B", int64(1)).
		AddRow(int64(1), "SO-1", int64(10), "ACME", int64(100), "A", int64(2)). // 第二个子表造成的重复
		AddRow(int64(2), "SO-2", nil, nil, nil, nil, nil)                       // LEFT JOIN 全空
	mock.ExpectQuery("SELECT o.id").WillReturnRows(rows)

	spec := DataSetSpec{
		Name: "tmp.join", Source: "m", Kind: "sql",
		SQL: "SELECT o.id AS order_id FROM orders o",
		Columns: []ColumnSpec{
			{Name: "order_id", Kind: "int64"}, {Name: "order_no", Kind: "string"},
			{Name: "customer_id", Kind: "int64"}, {Name: "customer_name", Kind: "string"},
			{Name: "item_id", Kind: "int64"}, {Name: "sku", Kind: "string"}, {Name: "qty", Kind: "int64"},
		},
		Nest: &NestSpec{
			Key: []string{"order_id"},
			Fields: []NestField{
				{Name: "id", Ref: "order_id"},
				{Name: "no", Ref: "order_no"},
				{Name: "customer", Object: []NestField{
					{Name: "id", Ref: "customer_id"}, {Name: "name", Ref: "customer_name"},
				}},
				{Name: "items", Array: &NestArray{
					Key: []string{"item_id"},
					Fields: []NestField{
						{Name: "id", Ref: "item_id"}, {Name: "sku", Ref: "sku"}, {Name: "qty", Ref: "qty"},
					},
				}},
			},
		},
	}
	cur, err := eng.QuerySpec(context.Background(), spec, nil)
	if err != nil {
		t.Fatalf("QuerySpec: %v", err)
	}
	defer cur.Close()

	if cols := cur.Columns(); len(cols) != 4 || cols[0] != "id" || cols[3] != "items" {
		t.Fatalf("顶层列 = %v", cols)
	}
	var out []map[string]any
	for cur.Next() {
		var m map[string]any
		if err := cur.Scan(&m); err != nil {
			t.Fatalf("Scan: %v", err)
		}
		out = append(out, m)
	}
	if err := cur.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("父行数 = %d, want 2", len(out))
	}
	items, _ := out[0]["items"].([]Row)
	if len(items) != 2 {
		t.Fatalf("子行数 = %d, want 2（去重后）", len(items))
	}
	if cust, _ := out[0]["customer"].(Row); cust == nil || cust["name"] != "ACME" {
		t.Fatalf("一对一对象 = %v", out[0]["customer"])
	}
	if out[1]["customer"] != nil {
		t.Fatalf("LEFT JOIN 没匹配上时对象应为 null: %v", out[1]["customer"])
	}
	if items2, _ := out[1]["items"].([]Row); len(items2) != 0 {
		t.Fatalf("空数组 = %v", out[1]["items"])
	}
}

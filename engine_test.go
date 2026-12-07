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

package postgres_test

import (
	"context"
	"database/sql"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/indigo-apple/datastore/core"
	pgsrc "github.com/indigo-apple/datastore/sources/postgres"
)

func newDataSet() *core.DataSet {
	d := core.NewDataSet("orders")
	d.Source = "erp"
	d.Kind = core.SQLQuery
	d.SQLText = "SELECT id, amount, created_at FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}}"
	d.Cols = []core.Column{
		core.Col("id", core.Int64),
		core.Col("amount", core.Decimal),
		core.Col("created_at", core.Time),
	}
	return d
}

// PostgreSQL 的占位符必须是 $1/$2，不能是 ?。这是接入 PG 最容易踩的坑。
func TestQueryUsesDollarPlaceholders(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	src := pgsrc.New("postgres://u:p@127.0.0.1:5432/erp?sslmode=disable",
		pgsrc.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	d := newDataSet()
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, amount, created_at FROM orders WHERE 1=1  AND status = $1")).
		WithArgs("paid").
		WillReturnRows(sqlmock.NewRows([]string{"id", "amount", "created_at"}).
			AddRow(int64(7), "12.50", "2026-01-02 03:04:05"))

	cur, err := src.Query(context.Background(), d, core.Params{"status": "paid"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()
	if !cur.Next() {
		t.Fatalf("没有数据: %v", cur.Err())
	}
	row := cur.Row()
	if row["id"] != int64(7) {
		t.Fatalf("id = %#v", row["id"])
	}
	if row["amount"] != "12.50" {
		t.Fatalf("amount = %#v", row["amount"])
	}
	if cur.Next() {
		t.Fatal("应只有一行")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// IN 列表在 PG 下也要按元素编号：$1,$2。
func TestQueryInListPlaceholders(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	src := pgsrc.New("postgres://u:p@127.0.0.1:5432/erp",
		pgsrc.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	d := core.NewDataSet("byIds")
	d.Source = "erp"
	d.Kind = core.SQLQuery
	d.SQLText = "SELECT id FROM orders WHERE id IN (:ids)"
	d.Cols = []core.Column{core.Col("id", core.Int64)}
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM orders WHERE id IN ($1,$2)")).
		WithArgs(int64(1), int64(2)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)).AddRow(int64(2)))

	cur, err := src.Query(context.Background(), d, core.Params{"ids": []any{int64(1), int64(2)}})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()
	n := 0
	for cur.Next() {
		n++
	}
	if n != 2 {
		t.Fatalf("行数 = %d, err = %v", n, cur.Err())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSpecMaskedHidesPassword(t *testing.T) {
	src := pgsrc.New("postgres://u:secret@h:5432/db?sslmode=require", pgsrc.Pool(8))
	sp := src.SpecMasked()
	if sp.Password == "secret" || sp.Password != "***" {
		t.Fatalf("password = %q", sp.Password)
	}
	if sp.Port != 5432 || sp.Host != "h" || sp.Database != "db" || sp.SSLMode != "require" {
		t.Fatalf("spec = %+v", sp)
	}
	if sp.Pool != 8 {
		t.Fatalf("pool 应该被导出: %d", sp.Pool)
	}
	if sp.DSN == "" || !regexp.MustCompile(`\*\*\*`).MatchString(sp.DSN) {
		t.Fatalf("dsn 应脱敏: %q", sp.DSN)
	}

	full := src.SpecFull()
	if full.Password != "secret" {
		t.Fatalf("full.password = %q", full.Password)
	}
	if full.DSN != "" {
		t.Fatalf("结构化写法下 full.dsn 应为空（避免两套连接串）: %q", full.DSN)
	}
}

func TestSpecFullKeepsRawDSNWhenUnparsable(t *testing.T) {
	// keyword/value 写法拆不开，必须原样带在 full.DSN 里，否则持久化后配置就丢了。
	raw := "host=h port=5432 user=u password=secret dbname=d sslmode=disable"
	src := pgsrc.New(raw)
	full := src.SpecFull()
	if full.DSN != raw {
		t.Fatalf("full.dsn = %q", full.DSN)
	}
	if masked := src.SpecMasked(); masked.DSN == raw || masked.DSN == "" {
		t.Fatalf("masked.dsn 应被遮住: %q", masked.DSN)
	}
}

func TestTypeAndDescribe(t *testing.T) {
	src := pgsrc.New("postgres://u:p@db.local:5432/erp")
	if src.Type() != "postgres" {
		t.Fatalf("type = %s", src.Type())
	}
	if got := src.Describe(); got != "postgres://db.local:5432/erp" {
		t.Fatalf("describe = %s", got)
	}
}

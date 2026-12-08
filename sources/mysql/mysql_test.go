package mysql_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/indigo-apple/datastore/core"
	mysqlds "github.com/indigo-apple/datastore/sources/mysql"
)

func newDataSet() *core.DataSet {
	d := core.NewDataSet("orders")
	d.Source = "crm"
	d.Kind = core.SQLQuery
	d.SQLText = "SELECT id, amount FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}}"
	d.Cols = []core.Column{core.Col("id", core.Int64), core.Col("amount", core.Decimal)}
	return d
}

func TestDriverQuery(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	src := mysqlds.New("u:p@tcp(127.0.0.1:3306)/db",
		mysqlds.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	d := newDataSet()
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery("SELECT id, amount FROM orders").WithArgs("paid").
		WillReturnRows(sqlmock.NewRows([]string{"id", "amount"}).AddRow(1, "12.50"))

	cur, err := src.Query(context.Background(), d, core.Params{"status": "paid"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()
	if !cur.Next() {
		t.Fatalf("没有数据: %v", cur.Err())
	}
	row := cur.Row()
	if row["id"] != int64(1) || row["amount"] != "12.50" {
		t.Fatalf("row = %v", row)
	}
	if cur.Next() {
		t.Fatal("应只有一行")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDriverMeta(t *testing.T) {
	src := mysqlds.New("user:s3cret@tcp(10.0.0.5:3306)/erp?charset=utf8mb4",
		mysqlds.Pool(20), mysqlds.ConnMaxLife(0))
	if src.Type() != "mysql" {
		t.Fatalf("type = %s", src.Type())
	}
	if got := src.Describe(); got != "mysql://10.0.0.5:3306/erp" {
		t.Fatalf("describe = %s", got)
	}
	sp := src.SpecMasked()
	if sp.Type != "mysql" || sp.Pool != 20 {
		t.Fatalf("spec = %+v", sp)
	}
	if strings.Contains(sp.DSN, "s3cret") || !strings.Contains(sp.DSN, "***") {
		t.Fatalf("DSN 未脱敏: %s", sp.DSN)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDriverBadSQL(t *testing.T) {
	db, mock, _ := sqlmock.New()
	src := mysqlds.New("u:p@tcp(127.0.0.1:3306)/db",
		mysqlds.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	d := newDataSet()
	_ = d.Compile()
	mock.ExpectQuery("SELECT").WillReturnError(sql.ErrConnDone)
	_, err := src.Query(context.Background(), d, nil)
	if err == nil {
		t.Fatal("期望失败")
	}
	if !strings.Contains(err.Error(), "sql 执行失败") {
		t.Fatalf("err = %v", err)
	}
}

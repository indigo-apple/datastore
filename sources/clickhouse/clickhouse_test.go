package clickhouse_test

import (
	"context"
	"database/sql"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/shopspring/decimal"

	"github.com/indigo-apple/datastore/core"
	chsrc "github.com/indigo-apple/datastore/sources/clickhouse"
)

func TestQueryUsesQuestionPlaceholders(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	src := chsrc.New("clickhouse://default:pw@127.0.0.1:9000/analytics",
		chsrc.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	d := core.NewDataSet("events")
	d.Source = "olap"
	d.Kind = core.SQLQuery
	d.SQLText = "SELECT event_date, count() AS n FROM events WHERE 1=1 {{if .site}} AND site = :site {{end}} GROUP BY event_date"
	d.Cols = []core.Column{core.Col("event_date", core.Time), core.Col("n", core.Int64)}
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT event_date, count() AS n FROM events WHERE 1=1  AND site = ? GROUP BY event_date")).
		WithArgs("a.com").
		WillReturnRows(sqlmock.NewRows([]string{"event_date", "n"}).
			AddRow("2026-01-02", uint64(42)))

	cur, err := src.Query(context.Background(), d, core.Params{"site": "a.com"})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()
	if !cur.Next() {
		t.Fatalf("没有数据: %v", cur.Err())
	}
	row := cur.Row()
	// ClickHouse 的 UInt64 驱动给 uint64，int64 列必须能接住
	if row["n"] != int64(42) {
		t.Fatalf("n = %#v", row["n"])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// Decimal 列：clickhouse-go 给 shopspring/decimal，Convert 要能变成字符串而不是结构体。
func TestDecimalFromDriverType(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	src := chsrc.New("clickhouse://default:pw@127.0.0.1:9000/analytics",
		chsrc.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	d := core.NewDataSet("money")
	d.Source = "olap"
	d.Kind = core.SQLQuery
	d.SQLText = "SELECT amount FROM money"
	d.Cols = []core.Column{core.Col("amount", core.Decimal)}
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT amount FROM money")).
		WillReturnRows(sqlmock.NewRows([]string{"amount"}).AddRow(decimal.RequireFromString("12.3400")))

	cur, err := src.Query(context.Background(), d, core.Params{})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer cur.Close()
	if !cur.Next() {
		t.Fatalf("没有数据: %v", cur.Err())
	}
	// shopspring/decimal 的 Value() 会去掉末尾的 0（12.3400 → 12.34），
	// 数值语义不变，这里按它给的字符串认。
	if got := cur.Row()["amount"]; got != "12.34" {
		t.Fatalf("amount = %#v", got)
	}
}

func TestPingUsesSelectOne(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	src := chsrc.New("clickhouse://default:pw@127.0.0.1:9000/analytics",
		chsrc.SQLOpener(func(driver, dsn string) (*sql.DB, error) { return db, nil }))
	defer src.Close()

	// ClickHouse 的 database/sql Ping 只验证「能建连接」，所以探活用 SELECT 1
	mock.ExpectQuery(regexp.QuoteMeta("SELECT 1")).
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(uint8(1)))
	if err := src.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSpecRoundTrip(t *testing.T) {
	src := chsrc.New("clickhouse://default:secret@h:9000/db")
	sp := src.SpecMasked()
	if sp.Password != "***" || sp.Host != "h" || sp.Database != "db" || sp.Protocol != "native" {
		t.Fatalf("spec = %+v", sp)
	}
	if full := src.SpecFull(); full.Password != "secret" {
		t.Fatalf("full.password = %q", full.Password)
	}
}

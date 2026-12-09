package mysqlstore

import (
	"context"
	"os"
	"testing"
	"time"

	ds "github.com/indigo-apple/datastore"
)

// 这是集成测试：需要一个可写的 MySQL。
//
//	DS_TEST_MYSQL_DSN='datastore:pw@tcp(127.0.0.1:3308)/datastore_test?charset=utf8mb4' go test ./store/...
func openTest(t *testing.T) (*Store, context.Context) {
	t.Helper()
	dsn := os.Getenv("DS_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("未设置 DS_TEST_MYSQL_DSN，跳过 MySQL 集成测试")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	s, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, ctx
}

func TestMigrateIsIdempotentAndVerified(t *testing.T) {
	s, ctx := openTest(t)
	// 第二次、第三次迁移都不该报错（已应用的会跳过）
	for i := 0; i < 2; i++ {
		if err := s.Migrate(ctx); err != nil {
			t.Fatalf("第 %d 次 Migrate: %v", i+2, err)
		}
	}
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	// 校验逻辑：把"应有表清单"跟真实表比，缺表必须报错
	if err := s.verify(ctx, migrations); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// 造一个不存在的表，verify 必须能发现
	bogus := append(migrations, migration{Version: 99, Name: "bogus",
		SQL: "CREATE TABLE IF NOT EXISTS ds_not_there (id INT);"})
	if err := s.verify(ctx, bogus); err == nil {
		t.Fatal("缺表时 verify 应报错")
	}

	// 迁移记录齐全
	applied, err := s.appliedVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if !applied[m.Version] {
			t.Fatalf("迁移 %04d 未记录", m.Version)
		}
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	s, ctx := openTest(t)
	// 先清掉，保证从"无配置"开始（版本化两表 + 旧的整份配置表）
	for _, tbl := range []string{"ds_source", "ds_dataset", configTable} {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := s.Load(ctx); err != nil || ok {
		t.Fatalf("空库应返回 ok=false: ok=%v err=%v", ok, err)
	}

	sp := ds.Spec{
		Sources: []ds.SourceSpec{{
			Name: "mes", Type: "mysql", Host: "127.0.0.1", Port: 3308,
			User: "mes", Password: "mes123456", Database: "mes_platform",
		}},
		DataSets: []ds.DataSetSpec{{
			Name: "mes.orders", Source: "mes", Kind: "sql",
			SQL:     "SELECT id FROM mes_pro_work_order",
			Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}},
		}},
	}
	if err := s.Save(ctx, sp); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := s.Save(ctx, sp); err != nil { // 第二次是 upsert，不能报重复键
		t.Fatalf("二次 Save: %v", err)
	}
	got, ok, err := s.Load(ctx)
	if err != nil || !ok {
		t.Fatalf("Load: ok=%v err=%v", ok, err)
	}
	if len(got.Sources) != 1 || got.Sources[0].Password != "mes123456" {
		t.Fatalf("凭据丢失: %+v", got.Sources)
	}
	if len(got.DataSets) != 1 || got.DataSets[0].SQL == "" {
		t.Fatalf("dataset 丢失: %+v", got.DataSets)
	}
	if n, err := s.Rev(ctx); err != nil || n != 2 {
		t.Fatalf("rev = %d err=%v, want 2", n, err)
	}
}

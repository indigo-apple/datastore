package sqlitestore

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ds "github.com/indigo-apple/datastore"
)

// openTmp 在临时目录里开一个库，测试结束自动关闭。
func openTmp(t *testing.T) *Store {
	t.Helper()
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "ds.db"))
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestOpenCreatesParentDir 覆盖「路径的父目录不存在也要能起来」。
func TestOpenCreatesParentDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "b", "ds.db")
	st, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	defer st.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("库文件没创建出来: %v", err)
	}
}

// TestMigrateIdempotent 覆盖重复 Migrate（等价于反复重启）：不报错、不重复记录。
func TestMigrateIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ds.db")

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("首次 Open 失败: %v", err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("重复 Migrate 失败: %v", err)
	}
	var n int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM " + migrationsTable).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(mustMigrations(t)) {
		t.Fatalf("迁移记录数 = %d，期望 %d", n, len(mustMigrations(t)))
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	// 重开：已应用的迁移应被跳过，配置也不能丢。
	st2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("重新 Open 失败: %v", err)
	}
	defer st2.Close()
	if _, err := st2.SaveSource(ctx, ds.SourceSpec{Name: "erp", Type: "mysql", DSN: "u:p@tcp(127.0.0.1:3306)/erp"}); err != nil {
		t.Fatalf("重开后写入失败: %v", err)
	}
}

func mustMigrations(t *testing.T) []migration {
	t.Helper()
	ms, err := loadMigrations()
	if err != nil {
		t.Fatalf("读取内嵌 DDL 失败: %v", err)
	}
	return ms
}

// TestMigrateRejectsMissingTable 覆盖「有人手工删了表」：启动必须失败，
// 而不是带着残缺结构跑起来。迁移记录还在，所以不会自动重建。
func TestMigrateRejectsMissingTable(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ds.db")

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	if _, err := st.db.Exec("DROP TABLE ds_dataset"); err != nil {
		t.Fatalf("DROP TABLE 失败: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	st2, err := Open(ctx, path)
	if err == nil {
		_ = st2.Close()
		t.Fatal("表被删了还启动成功，期望失败")
	}
	if !strings.Contains(err.Error(), "ds_dataset") {
		t.Fatalf("错误信息应提到缺失的表，实际: %v", err)
	}
}

// TestBuildDSN 覆盖 DSN 拼装：补 pragma、自动建目录、file: 前缀不重复加。
func TestBuildDSN(t *testing.T) {
	dir := t.TempDir()
	got, err := buildDSN(filepath.Join(dir, "x", "ds.db"))
	if err != nil {
		t.Fatalf("buildDSN 失败: %v", err)
	}
	for _, want := range []string{"file:", "_txlock=immediate", "journal_mode%28WAL%29", "busy_timeout%285000%29"} {
		if !strings.Contains(got, want) {
			t.Fatalf("DSN 缺少 %q: %s", want, got)
		}
	}

	mem, err := buildDSN(":memory:")
	if err != nil {
		t.Fatalf("buildDSN(:memory:) 失败: %v", err)
	}
	if !strings.Contains(mem, "cache=shared") {
		t.Fatalf("内存库必须 cache=shared: %s", mem)
	}

	// 已经带 _txlock 的 DSN 不被覆盖
	custom, err := buildDSN("file:/tmp/y.db?_txlock=exclusive")
	if err != nil {
		t.Fatalf("buildDSN 失败: %v", err)
	}
	if strings.Count(custom, "_txlock") != 1 || !strings.Contains(custom, "exclusive") {
		t.Fatalf("已有 _txlock 被改写了: %s", custom)
	}
}

// TestMemoryStoreWorks 覆盖 :memory: 在连接池下仍是同一个库。
func TestMemoryStoreWorks(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) 失败: %v", err)
	}
	defer st.Close()
	if _, err := st.SaveSource(ctx, ds.SourceSpec{Name: "a", Type: "mysql", DSN: "u:p@tcp(h:3306)/d"}); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	sp, ok, err := st.Load(ctx)
	if err != nil || !ok || len(sp.Sources) != 1 || sp.Sources[0].Name != "a" {
		t.Fatalf("读回不一致: ok=%v err=%v spec=%+v", ok, err, sp)
	}
}

// TestOpenKeepsFileMode 覆盖文件权限：配置里含明文凭据，不能让同机其它用户读到。
func TestOpenKeepsFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ds.db")
	st, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	defer st.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("库文件权限 = %v，期望 0600（配置含明文凭据）", fi.Mode().Perm())
	}
}

// TestLegacyNoConfigTable 确认新库不需要 ds_config 那张旧表也能跑。
func TestLegacyNoConfigTable(t *testing.T) {
	st := openTmp(t)
	var n int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='ds_config'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("新库不应该建 ds_config")
	}
	// 但存的是 sql.DB，确认接口可用
	var _ *sql.DB = st.db
}

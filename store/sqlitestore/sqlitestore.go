// Package sqlitestore 把 datastore 的配置持久化到 SQLite 文件。
//
// 定位与 store/mysqlstore 完全相同：UI/API 改一次配置 → 引擎热生效 →
// 按实体写一行新版本 → 进程重启时从库里读回来。区别只是后端是一个本地
// 单文件，适合「单机 / 桌面 / 小部署」，不需要再跑一个 MySQL 容器。
//
// 用法：
//
//	st, err := sqlitestore.Open(ctx, "/var/lib/datastore/ds.db")
//	defer st.Close()
//	handler := api.New(eng, api.WithStore(st), api.WithHistory(st))
//
// SQLite 的三条硬约束（实现里已经处理，改代码时别踩）：
//
//  1. 没有 SELECT ... FOR UPDATE。用 `_txlock=immediate` 让 BeginTx 直接
//     拿写锁（BEGIN IMMEDIATE）替代，读-改-写仍然是原子的。
//  2. 同时只允许一个写事务。开了 WAL + busy_timeout(5s)，少量并发写会
//     排队而不是立刻报 SQLITE_BUSY。
//  3. 不要把 db 文件放在 NFS / 共享卷上——SQLite 的锁在多机共享文件系统
//     上不可靠。多实例部署请继续用 MySQL。
//
// 表结构由 ddl/ 下的迁移脚本管理（序号递增），启动时补齐并校验，
// 结构不完整直接启动失败，而不是等第一个请求才 500。
package sqlitestore

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 纯 Go 驱动，免 CGO

	ds "github.com/indigo-apple/datastore"
)

//go:embed ddl/*.sql
var ddlFS embed.FS

const (
	migrationsTable = "ds_schema_migrations"
)

// Store 是 SQLite 文件里的配置存储。并发安全（底层 *sql.DB 自带连接池）。
type Store struct {
	db   *sql.DB
	path string
}

// Open 打开（必要时创建）SQLite 库并完成迁移与结构校验。
//
// path 可以是：
//   - 普通文件路径：/var/lib/datastore/ds.db（会按需创建父目录）
//   - ":memory:"：单连接的内存库，主要用于测试与试跑
//   - 已经是 "file:..." 形式的 DSN：原样使用（缺的 pragma 会补上）
func Open(ctx context.Context, path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("sqlite 路径不能为空")
	}
	dsn, err := buildDSN(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(path, "file:") && path != ":memory:" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("解析 sqlite 路径失败: %w", err)
		}
		if err := ensurePrivateFile(abs); err != nil {
			return nil, fmt.Errorf("准备 sqlite 库文件失败: %w", err)
		}
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 失败: %w", err)
	}
	// 配置库写入极少、查询很轻，连接数压小一点：既避免多个写事务互相等锁，
	// 也让 :memory: 这种「每个连接一个独立库」的路径不会分裂成多个库。
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)

	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("连接 SQLite 失败: %w", err)
	}
	s := &Store{db: db, path: path}
	if err := s.Migrate(pctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// ensurePrivateFile 预创建库文件并收紧到 0600。
//
// 配置里含明文凭据，不能让同机其它用户读到；SQLite 随后创建的 -wal / -shm
// 会继承主库文件的权限位。
func ensurePrivateFile(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// 文件已存在（上次运行留下的 0644）时也收紧。
	return os.Chmod(path, 0o600)
}

// buildDSN 把用户给的路径补成带 pragma 的 DSN。
//
// 关键 pragma：
//
//	journal_mode(WAL)  读写不互相阻塞，进程被 kill 也不易损坏
//	busy_timeout(5000) 撞锁时等待 5s 而不是立刻返回 SQLITE_BUSY
//	_txlock=immediate  BeginTx 直接拿写锁，替代 MySQL 的 SELECT ... FOR UPDATE
func buildDSN(path string) (string, error) {
	memory := path == ":memory:" || strings.HasPrefix(path, "file::memory:")

	if !strings.HasPrefix(path, "file:") {
		if !memory {
			abs, err := filepath.Abs(path)
			if err != nil {
				return "", fmt.Errorf("解析 sqlite 路径失败: %w", err)
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
				return "", fmt.Errorf("创建 sqlite 目录失败: %w", err)
			}
			path = abs
		}
		path = "file:" + path
	}

	u, err := url.Parse(path)
	if err != nil {
		return "", fmt.Errorf("解析 sqlite DSN 失败: %w", err)
	}
	q := u.Query()
	if memory {
		// 内存库必须共享 cache，否则连接池里每个连接看到的是各自独立的库。
		q.Set("cache", "shared")
	}
	have := map[string]bool{}
	for _, p := range q["_pragma"] {
		have[strings.ToLower(p)] = true
	}
	for _, p := range []string{"journal_mode(WAL)", "busy_timeout(5000)", "foreign_keys(1)"} {
		if !have[strings.ToLower(p)] {
			q.Add("_pragma", p)
		}
	}
	if q.Get("_txlock") == "" {
		q.Set("_txlock", "immediate")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Close 关闭连接池。
func (s *Store) Close() error { return s.db.Close() }

// Path 返回库文件路径（日志/诊断用）。
func (s *Store) Path() string { return s.path }

// ============================ 迁移 ============================

type migration struct {
	Version int
	Name    string
	SQL     string
}

// loadMigrations 读 ddl/ 下的 000N_name.sql，按序号排序。
func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(ddlFS, "ddl")
	if err != nil {
		return nil, fmt.Errorf("读取内嵌 DDL 失败: %w", err)
	}
	var out []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		ver, name, ok := parseMigrationName(e.Name())
		if !ok {
			return nil, fmt.Errorf("迁移文件名不合规（应为 0001_init.sql）: %s", e.Name())
		}
		b, err := ddlFS.ReadFile("ddl/" + e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{Version: ver, Name: name, SQL: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		if m.Version != i+1 {
			return nil, fmt.Errorf("迁移序号必须从 0001 连续递增，缺 %04d", i+1)
		}
	}
	return out, nil
}

func parseMigrationName(f string) (int, string, bool) {
	base := strings.TrimSuffix(f, ".sql")
	parts := strings.SplitN(base, "_", 2)
	if len(parts) != 2 {
		return 0, "", false
	}
	v, err := strconv.Atoi(parts[0])
	if err != nil || v <= 0 {
		return 0, "", false
	}
	return v, parts[1], true
}

// Migrate 补齐未执行的迁移，并校验表结构完整。幂等，重复启动安全。
func (s *Store) Migrate(ctx context.Context) error {
	const createVer = `CREATE TABLE IF NOT EXISTS ` + migrationsTable + ` (
  version    INTEGER NOT NULL PRIMARY KEY,
  name       TEXT    NOT NULL,
  applied_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
)`
	if _, err := s.db.ExecContext(ctx, createVer); err != nil {
		return fmt.Errorf("创建 %s 失败: %w", migrationsTable, err)
	}

	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	applied, err := s.appliedVersions(ctx)
	if err != nil {
		return err
	}
	for _, m := range migrations {
		if applied[m.Version] {
			continue
		}
		// 一步一个迁移：中途失败就停在这里，下次启动从这一步重来。
		// SQLite 的 DDL 在事务里也能回滚，所以每步各自一个事务。
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("开启迁移事务失败: %w", err)
		}
		for _, stmt := range splitStatements(m.SQL) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("执行迁移 %04d_%s 失败: %w\nSQL: %s", m.Version, m.Name, err, stmt)
			}
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO "+migrationsTable+" (version, name) VALUES (?, ?)", m.Version, m.Name); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("记录迁移 %04d 失败: %w", m.Version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("提交迁移 %04d 失败: %w", m.Version, err)
		}
		log.Printf("配置库迁移已应用: %04d_%s", m.Version, m.Name)
	}
	return s.verify(ctx, migrations)
}

func (s *Store) appliedVersions(ctx context.Context) (map[int]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT version FROM "+migrationsTable)
	if err != nil {
		return nil, fmt.Errorf("读取迁移记录失败: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}

var createTableRE = regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)["` + "`" + `]?([A-Za-z0-9_]+)`)

// verify 校验迁移里声明要建的表都真实存在。
// 少一张表就是启动失败 —— 免得带着残缺结构跑起来，第一个请求才 500。
func (s *Store) verify(ctx context.Context, migrations []migration) error {
	expect := map[string]bool{migrationsTable: true}
	for _, m := range migrations {
		for _, sub := range createTableRE.FindAllStringSubmatch(m.SQL, -1) {
			expect[sub[1]] = true
		}
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		return fmt.Errorf("读取表清单失败: %w", err)
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return err
		}
		have[strings.ToLower(t)] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var missing []string
	for t := range expect {
		if !have[strings.ToLower(t)] {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("配置库表结构不完整，缺少: %s（检查 DDL 是否有语句执行失败）", strings.Join(missing, ", "))
	}
	return nil
}

// splitStatements 按分号切 SQL，丢掉注释行与空语句。
// DDL 里没有触发器（SQLite 的触发器体含分号，真要加再改这里）。
func splitStatements(sqlText string) []string {
	var b strings.Builder
	for _, line := range strings.Split(sqlText, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "--") {
			continue
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	var out []string
	for _, stmt := range strings.Split(b.String(), ";") {
		if s := strings.TrimSpace(stmt); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ============================ 配置读写 ============================

// Load 读出当前生效配置。库里还没有配置时返回 ok=false（不是错误）。
func (s *Store) Load(ctx context.Context) (ds.Spec, bool, error) {
	return s.LoadVersioned(ctx)
}

// Save 把整份配置逐条写进版本化表（内容没变的条目不会产生新版本）。
//
// Deprecated: 新代码请按实体调用 SaveSource / SaveDataSet。
func (s *Store) Save(ctx context.Context, sp ds.Spec) error {
	for _, src := range sp.Sources {
		if _, err := s.SaveSource(ctx, src); err != nil {
			return err
		}
	}
	for _, d := range sp.DataSets {
		if _, err := s.SaveDataSet(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

// Rev 返回历史版本总行数（含墓碑，覆盖两类实体）。
// 语义上等于「配置被写过多少次」，0 表示库里还没有任何配置。
func (s *Store) Rev(ctx context.Context) (int64, error) {
	var total int64
	for _, kind := range []string{ds.KindSource, ds.KindDataSet} {
		n, err := s.CountVersions(ctx, kind)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// LoadVersioned 读出当前生效配置（每个实体取 applied=1 的那一行）。
// 两张表都为空时返回 ok=false。
func (s *Store) LoadVersioned(ctx context.Context) (ds.Spec, bool, error) {
	var sp ds.Spec
	empty := true

	srcRows, err := s.db.QueryContext(ctx, "SELECT spec_json FROM ds_source WHERE applied = 1 ORDER BY name")
	if err != nil {
		return sp, false, fmt.Errorf("读取数据源失败: %w", err)
	}
	for srcRows.Next() {
		var raw string
		if err := srcRows.Scan(&raw); err != nil {
			_ = srcRows.Close()
			return sp, false, err
		}
		var one ds.SourceSpec
		if err := json.Unmarshal([]byte(raw), &one); err != nil {
			_ = srcRows.Close()
			return sp, false, fmt.Errorf("数据源 JSON 损坏: %w", err)
		}
		sp.Sources = append(sp.Sources, one)
		empty = false
	}
	if err := srcRows.Err(); err != nil {
		_ = srcRows.Close()
		return sp, false, err
	}
	_ = srcRows.Close()

	dsRows, err := s.db.QueryContext(ctx, "SELECT spec_json FROM ds_dataset WHERE applied = 1 ORDER BY name")
	if err != nil {
		return sp, false, fmt.Errorf("读取数据集失败: %w", err)
	}
	defer dsRows.Close()
	for dsRows.Next() {
		var raw string
		if err := dsRows.Scan(&raw); err != nil {
			return sp, false, err
		}
		var one ds.DataSetSpec
		if err := json.Unmarshal([]byte(raw), &one); err != nil {
			return sp, false, fmt.Errorf("数据集 JSON 损坏: %w", err)
		}
		sp.DataSets = append(sp.DataSets, one)
		empty = false
	}
	if err := dsRows.Err(); err != nil {
		return sp, false, err
	}
	return sp, !empty, nil
}

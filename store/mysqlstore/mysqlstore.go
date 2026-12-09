// Package mysqlstore 把 datastore 的配置持久化到 MySQL。
//
// 定位：配置的中心存储。UI/API 改一次配置 → 引擎热生效 → 整份 Spec（含凭据）
// 原子写回一行；进程重启时从库里读回来，配置就不会丢。
//
// 表结构由 ddl/ 下的迁移脚本管理：
//
//	0001_init.sql      初始表结构
//	0002_xxx.sql       以后每一步演进都新增一个文件，序号递增
//
// 启动时 Migrate 会按序号补齐未执行的迁移，然后校验迁移里声明的表是否都真实存在
// ——结构不完整就直接启动失败，而不是等第一个请求返回 500。
package mysqlstore

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	ds "github.com/indigo-apple/datastore"
)

//go:embed ddl/*.sql
var ddlFS embed.FS

const (
	migrationsTable = "ds_schema_migrations"
	configTable     = "ds_config"
)

// Store 是 MySQL 里的配置存储。并发安全（底层 *sql.DB 自带连接池）。
type Store struct {
	db *sql.DB
}

// Open 连接 MySQL 并完成迁移与结构校验。
func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 MySQL 失败: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(time.Hour)

	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("连接 MySQL 失败: %w", err)
	}
	s := &Store{db: db}
	if err := s.Migrate(pctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	// 从「一行存整份配置」升级上来的库：新表还是空的，把 ds_config 拆成 v1 播种进去。
	// 已经播过（新表有数据）时这里是空操作，不会重复造版本。
	if n, err := s.SeedFromLegacy(pctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("把旧配置迁移到版本化表失败: %w", err)
	} else if n > 0 {
		log.Printf("已把旧的整份配置拆分为 %d 条 v1 记录（ds_source / ds_dataset）", n)
	}
	return s, nil
}

// Close 关闭连接池。
func (s *Store) Close() error { return s.db.Close() }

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

// Migrate 补齐未执行的迁移，并校验表结构完整。
// 幂等：已执行过的迁移会跳过，重复启动是安全的。
func (s *Store) Migrate(ctx context.Context) error {
	const createVer = `CREATE TABLE IF NOT EXISTS ` + migrationsTable + ` (
  version    INT          NOT NULL COMMENT '迁移序号，对应 ddl/000N_*.sql',
  name       VARCHAR(128) NOT NULL COMMENT '迁移名',
  applied_at DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='datastore 配置库的结构版本'`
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
		for _, stmt := range splitStatements(m.SQL) {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("执行迁移 %04d_%s 失败: %w\nSQL: %s", m.Version, m.Name, err, stmt)
			}
		}
		if _, err := s.db.ExecContext(ctx,
			"INSERT INTO "+migrationsTable+" (version, name) VALUES (?, ?)", m.Version, m.Name); err != nil {
			return fmt.Errorf("记录迁移 %04d 失败: %w", m.Version, err)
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

var createTableRE = regexp.MustCompile("(?i)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?`?([A-Za-z0-9_]+)`?")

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
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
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
// DDL 里没有存储过程/触发器，简单切分足够；以后真需要 DELIMITER 再改。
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
//
// 优先读版本化的 ds_source / ds_dataset 两张表（每个实体取最新未删除版本）；
// 两表都为空时回退到旧的整份配置 ds_config —— 这是 0002 迁移之前的库，
// 让老库不用手工搬数据就能直接启动。
func (s *Store) Load(ctx context.Context) (ds.Spec, bool, error) {
	sp, ok, err := s.LoadVersioned(ctx)
	if err != nil {
		return ds.Spec{}, false, err
	}
	if ok {
		return sp, true, nil
	}
	var raw []byte
	err = s.db.QueryRowContext(ctx, "SELECT spec_json FROM "+configTable+" WHERE id = 1").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ds.Spec{}, false, nil
	}
	if err != nil {
		return ds.Spec{}, false, fmt.Errorf("读取配置失败: %w", err)
	}
	if err := json.Unmarshal(raw, &sp); err != nil {
		return ds.Spec{}, false, fmt.Errorf("配置 JSON 损坏: %w", err)
	}
	return sp, true, nil
}

// Save 把整份配置逐条写进版本化表（内容没变的条目不会产生新版本）。
//
// Deprecated: 新代码请按实体调用 SaveSource / SaveDataSet —— 整份写入会把
// 「谁改了哪一条」糊在一起，也不方便只在某一条变更时记版本。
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
	if total > 0 {
		return total, nil
	}
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT rev FROM "+configTable+" WHERE id = 1").Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

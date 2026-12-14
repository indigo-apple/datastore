package sqlitestore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	ds "github.com/indigo-apple/datastore"
)

// 历史版本读写。
//
// 表结构见 ddl/0001_init.sql：每个实体一张表，(name, version) 为主键。
// 每个实体至多一行 applied=1，那一行才是当前生效配置：
//
//	保存    新增 v(n+1) 并 applied=1，其余置 0（一个事务）
//	回滚    把目标版本 applied=1、其余置 0（不新增重复记录）
//	删实体  该 name 全部 applied=0（历史保留，仍可查看/再回滚）
//	删版本  DELETE 一行（当前生效的版本不允许删）
//
// 与 MySQL 版的唯一差别：没有 SELECT ... FOR UPDATE。连接串里配了
// `_txlock=immediate`，BeginTx 直接以 BEGIN IMMEDIATE 开始 —— 事务一开就
// 拿到写锁，后面的读-改-写天然串行，效果与 FOR UPDATE 等价。
//
// 版本号只在**内容真的变了**的时候才 +1：拿最新一行的 JSON 与待写 JSON
// 都做紧凑化后逐字节比较，避免「点保存但没改东西」刷出一堆空版本。

// tableOf 把 kind 映射到表名。白名单，避免把用户输入拼进 SQL。
func tableOf(kind string) (string, error) {
	switch kind {
	case ds.KindSource:
		return "ds_source", nil
	case ds.KindDataSet:
		return "ds_dataset", nil
	}
	return "", fmt.Errorf("未知的配置类型 %q（只支持 source / dataset）", kind)
}

// sqliteTime 兼容三种扫描结果：驱动按 TEXT 原样返回的 string / []byte，
// 以及某些驱动配置下返回的 time.Time。统一按 UTC 解释。
type sqliteTime struct{ time.Time }

func (t *sqliteTime) Scan(v any) error {
	switch x := v.(type) {
	case nil:
		t.Time = time.Time{}
	case time.Time:
		t.Time = x.UTC()
	case []byte:
		return t.parse(string(x))
	case string:
		return t.parse(x)
	default:
		return fmt.Errorf("无法解析时间字段 %T", v)
	}
	return nil
}

// parse 一律按 UTC 解释：写入时我们显式存 UTC 墙钟时间（见 nowUTC），
// 读回来就一定是同一时刻，不受进程/机器时区影响。
func (t *sqliteTime) parse(s string) error {
	s = strings.TrimSpace(s)
	for _, layout := range []string{
		timeLayout, // 2026-01-02 15:04:05.000
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999Z07:00",
		time.RFC3339Nano,
	} {
		if tm, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			t.Time = tm
			return nil
		}
	}
	return fmt.Errorf("无法解析时间 %q", s)
}

// timeLayout 是落库用的 UTC 墙钟时间格式。
// 固定宽度 + 毫秒，TEXT 的字典序就是时间序，范围过滤直接比字符串。
const timeLayout = "2006-01-02 15:04:05.000"

func nowUTC() string { return time.Now().UTC().Format(timeLayout) }

// compactJSON 去掉 JSON 里的无意义空白，用于判断内容是否变化。
func compactJSON(raw []byte) []byte {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return raw
	}
	return b.Bytes()
}

// SaveSource 保存一个数据源：内容与最新版相同则不产生新版本。
// 返回该内容对应的版本号（新版本或内容相同的现有最新版）。
func (s *Store) SaveSource(ctx context.Context, spec ds.SourceSpec) (int, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return 0, fmt.Errorf("序列化数据源失败: %w", err)
	}
	return s.saveVersion(ctx, ds.KindSource, spec.Name, spec.Description, raw)
}

// SaveDataSet 保存一个数据集，语义同 SaveSource。
func (s *Store) SaveDataSet(ctx context.Context, spec ds.DataSetSpec) (int, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return 0, fmt.Errorf("序列化数据集失败: %w", err)
	}
	return s.saveVersion(ctx, ds.KindDataSet, spec.Name, spec.Source, raw)
}

func (s *Store) saveVersion(ctx context.Context, kind, name, ref string, raw []byte) (int, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, errors.New("name 不能为空")
	}
	tbl, err := tableOf(kind)
	if err != nil {
		return 0, err
	}
	// _txlock=immediate：BeginTx 即拿写锁，替代 MySQL 的 SELECT ... FOR UPDATE。
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		latest  int
		curRaw  string
		applied bool
	)
	err = tx.QueryRowContext(ctx,
		"SELECT version, spec_json, applied FROM "+tbl+" WHERE name = ? ORDER BY version DESC LIMIT 1",
		name).Scan(&latest, &curRaw, &applied)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		latest = 0
	case err != nil:
		return 0, fmt.Errorf("读取 %s %q 最新版本失败: %w", kind, name, err)
	default:
		if applied && bytes.Equal(compactJSON([]byte(curRaw)), compactJSON(raw)) {
			return latest, nil // 内容没变，不刷版本
		}
	}
	next := latest + 1
	var ins string
	var args []any
	if kind == ds.KindDataSet {
		ins = "INSERT INTO " + tbl + " (name, version, spec_json, source, applied, created_at) VALUES (?, ?, ?, ?, 1, ?)"
		args = []any{name, next, string(raw), ref, nowUTC()}
	} else {
		ins = "INSERT INTO " + tbl + " (name, version, spec_json, applied, created_at) VALUES (?, ?, ?, 1, ?)"
		args = []any{name, next, string(raw), nowUTC()}
	}
	if _, err := tx.ExecContext(ctx, ins, args...); err != nil {
		return 0, fmt.Errorf("写入 %s %q v%d 失败: %w", kind, name, next, err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE "+tbl+" SET applied = 0 WHERE name = ? AND version <> ?", name, next); err != nil {
		return 0, fmt.Errorf("切换 %s %q 生效版本失败: %w", kind, name, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交 %s %q v%d 失败: %w", kind, name, next, err)
	}
	return next, nil
}

// ApplyVersion 把某个历史版本设为当前生效版本（回滚）。
// 事务内把该实体所有版本 applied 置 0、目标版本置 1；不新增记录。
func (s *Store) ApplyVersion(ctx context.Context, kind, name string, version int) error {
	tbl, err := tableOf(kind)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var one int
	err = tx.QueryRowContext(ctx,
		"SELECT version FROM "+tbl+" WHERE name = ? AND version = ?", name, version).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s %q v%d 不存在", kind, name, version)
	}
	if err != nil {
		return fmt.Errorf("读取 %s %q v%d 失败: %w", kind, name, version, err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE "+tbl+" SET applied = 0 WHERE name = ?", name); err != nil {
		return fmt.Errorf("清除 %s %q 生效标记失败: %w", kind, name, err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE "+tbl+" SET applied = 1 WHERE name = ? AND version = ?", name, version); err != nil {
		return fmt.Errorf("设置 %s %q v%d 为生效版本失败: %w", kind, name, version, err)
	}
	return tx.Commit()
}

// RemoveSource 删除数据源：所有版本 applied=0，历史保留。
func (s *Store) RemoveSource(ctx context.Context, name string) (int, error) {
	return s.disable(ctx, ds.KindSource, name)
}

// RemoveDataSet 删除数据集：所有版本 applied=0，历史保留。
func (s *Store) RemoveDataSet(ctx context.Context, name string) (int, error) {
	return s.disable(ctx, ds.KindDataSet, name)
}

func (s *Store) disable(ctx context.Context, kind, name string) (int, error) {
	tbl, err := tableOf(kind)
	if err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE "+tbl+" SET applied = 0 WHERE name = ?", name); err != nil {
		return 0, fmt.Errorf("删除 %s %q 失败: %w", kind, name, err)
	}
	var latest int
	err = s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version),0) FROM "+tbl+" WHERE name = ?", name).Scan(&latest)
	if err != nil {
		return 0, err
	}
	return latest, nil
}

// DeleteVersion 物理删除一条历史版本。当前生效的版本不允许删除
// （要删就先回滚到别的版本，或直接删除整个实体）。
func (s *Store) DeleteVersion(ctx context.Context, kind, name string, version int) error {
	tbl, err := tableOf(kind)
	if err != nil {
		return err
	}
	var applied bool
	err = s.db.QueryRowContext(ctx,
		"SELECT applied FROM "+tbl+" WHERE name = ? AND version = ?", name, version).Scan(&applied)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s %q v%d 不存在", kind, name, version)
	}
	if err != nil {
		return err
	}
	if applied {
		return fmt.Errorf("%s %q v%d 正在生效，不能删除；请先回滚到其它版本", kind, name, version)
	}
	if _, err := s.db.ExecContext(ctx,
		"DELETE FROM "+tbl+" WHERE name = ? AND version = ?", name, version); err != nil {
		return fmt.Errorf("删除 %s %q v%d 失败: %w", kind, name, version, err)
	}
	return nil
}

// ListVersions 返回一个实体的全部历史版本（新的在前）。
func (s *Store) ListVersions(ctx context.Context, kind, name string) ([]ds.VersionMeta, error) {
	tbl, err := tableOf(kind)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT name, version, created_at, applied FROM "+tbl+" WHERE name = ? ORDER BY version DESC", name)
	if err != nil {
		return nil, fmt.Errorf("读取 %s %q 版本列表失败: %w", kind, name, err)
	}
	defer rows.Close()
	var out []ds.VersionMeta
	for rows.Next() {
		var (
			m  ds.VersionMeta
			at sqliteTime
		)
		if err := rows.Scan(&m.Name, &m.Version, &at, &m.Applied); err != nil {
			return nil, err
		}
		m.CreatedAt = at.Time
		out = append(out, m)
	}
	return out, rows.Err()
}

// GetVersion 读一个具体版本的正文。
func (s *Store) GetVersion(ctx context.Context, kind, name string, version int) (ds.VersionEntry, error) {
	tbl, err := tableOf(kind)
	if err != nil {
		return ds.VersionEntry{}, err
	}
	var (
		e   ds.VersionEntry
		at  sqliteTime
		raw []byte // TEXT 列经 driver 给的是 string，直接扫进 json.RawMessage 不支持
	)
	err = s.db.QueryRowContext(ctx,
		"SELECT name, version, created_at, applied, spec_json FROM "+tbl+" WHERE name = ? AND version = ?",
		name, version).Scan(&e.Name, &e.Version, &at, &e.Applied, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ds.VersionEntry{}, fmt.Errorf("%s %q v%d 不存在", kind, name, version)
	}
	if err != nil {
		return ds.VersionEntry{}, fmt.Errorf("读取 %s %q v%d 失败: %w", kind, name, version, err)
	}
	e.CreatedAt = at.Time
	e.Spec = json.RawMessage(raw)
	return e, nil
}

// ListFiltered 返回每个实体**当前生效版本**的元信息，按名称/时间/版本号/数据源过滤。
// 已被删除的实体（没有 applied 版本）不会出现。
func (s *Store) ListFiltered(ctx context.Context, kind string, f ds.ListFilter) ([]ds.VersionMeta, error) {
	tbl, err := tableOf(kind)
	if err != nil {
		return nil, err
	}
	q := "SELECT name, version, created_at, applied FROM " + tbl + " WHERE applied = 1"
	var args []any
	if qq := strings.TrimSpace(f.Q); qq != "" {
		// SQLite 的 LIKE 对 ASCII 大小写不敏感，中文无大小写，语义与 MySQL 基本一致。
		q += " AND name LIKE ?"
		args = append(args, "%"+qq+"%")
	}
	if f.Since != nil {
		q += " AND created_at >= ?"
		args = append(args, f.Since.UTC().Format(timeLayout))
	}
	if f.Until != nil {
		q += " AND created_at <= ?"
		args = append(args, f.Until.UTC().Format(timeLayout))
	}
	if f.Version != nil {
		q += " AND version = ?"
		args = append(args, *f.Version)
	}
	if kind == ds.KindDataSet && strings.TrimSpace(f.Source) != "" {
		q += " AND source = ?"
		args = append(args, strings.TrimSpace(f.Source))
	}
	q += " ORDER BY created_at DESC, name ASC"

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 %s 列表失败: %w", kind, err)
	}
	defer rows.Close()
	var out []ds.VersionMeta
	for rows.Next() {
		var (
			m  ds.VersionMeta
			at sqliteTime
		)
		if err := rows.Scan(&m.Name, &m.Version, &at, &m.Applied); err != nil {
			return nil, err
		}
		m.CreatedAt = at.Time
		out = append(out, m)
	}
	return out, rows.Err()
}

// LatestNames 返回当前存在（有生效版本）的实体名。
func (s *Store) LatestNames(ctx context.Context, kind string) ([]string, error) {
	metas, err := s.ListFiltered(ctx, kind, ds.ListFilter{})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(metas))
	for _, m := range metas {
		out = append(out, m.Name)
	}
	return out, nil
}

// CountVersions 返回某类实体的历史行数（含未生效版本），用来判断「库里有没有配置」。
func (s *Store) CountVersions(ctx context.Context, kind string) (int64, error) {
	tbl, err := tableOf(kind)
	if err != nil {
		return 0, err
	}
	var n int64
	err = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl).Scan(&n)
	return n, err
}

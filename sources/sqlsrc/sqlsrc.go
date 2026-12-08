// Package sqlsrc 是「基于 database/sql 的 SQL 数据源」的公共实现。
//
// MySQL / PostgreSQL / ClickHouse 三家的差别只有三处：连的是哪个 driver、
// DSN 长什么样、占位符是 ? 还是 $N。其余（惰性建池、Ping、版本号、按 DataSet
// 渲染 SQL、游标、关闭）完全一样，所以放在这里实现一次，各 sources 子包只写
// 自己那份「连接串语法」。
//
// 自带实现见 sources/mysql、sources/postgres、sources/clickhouse。
package sqlsrc

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/indigo-apple/datastore/core"
)

// Config 描述一个 SQL 数据源的静态属性（构造后不再变化）。
type Config struct {
	// Type 是展示用的类型名：mysql / postgres / clickhouse（错误信息里也用它）。
	Type string
	// DriverName 是 database/sql 注册的驱动名：mysql / pgx / clickhouse。
	DriverName string
	// DSN 是已经拼好的完整连接串。
	DSN string
	// Style 决定 SQL 占位符写法（? 或 $N）。
	Style core.PlaceholderStyle
	// Describe 是脱敏后的连接描述，如 postgres://host:5432/db。
	Describe string
	// Masked 是脱敏配置（GET /sources 用），Full 是含明文密码的配置（持久化用）。
	Masked core.SourceSpec
	Full   core.SourceSpec
	// VersionSQL 是取版本号的 SQL，留空则用 SELECT VERSION()。
	VersionSQL string
	// PingSQL 非空时，Ping 改为执行这条 SQL 而不是 db.PingContext。
	// ClickHouse 用得上：它的 database/sql 层 Ping 只验证「能建连接」，
	// 跑一条 SELECT 1 才能确认鉴权与查询通路都正常。
	PingSQL string
}

// Options 是运行期可调项（连接池、生命周期、探测）。
type Options struct {
	Pool      int
	Idle      int
	Life      time.Duration
	CheckConn bool
	Open      func(driver, dsn string) (*sql.DB, error)
}

// Option 修改 Options。
type Option func(*Options)

// Pool 设置连接池上限（空闲连接数取 n/2，最少 2）。
func Pool(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.Pool = n
			o.Idle = n / 2
			if o.Idle < 2 {
				o.Idle = 2
			}
		}
	}
}

// ConnMaxLife 设置连接最长存活时间。
func ConnMaxLife(d time.Duration) Option {
	return func(o *Options) {
		if d > 0 {
			o.Life = d
		}
	}
}

// CheckConn 让引擎注册时就 Ping 一次（默认惰性，不连接）。
func CheckConn(b bool) Option {
	return func(o *Options) { o.CheckConn = b }
}

// SQLOpener 注入自定义 *sql.DB 构造（测试用，例如 sqlmock）。
func SQLOpener(f func(driver, dsn string) (*sql.DB, error)) Option {
	return func(o *Options) { o.Open = f }
}

// Source 是一个惰性连接的 SQL 数据源。零值不可用，必须用 New 构造。
type Source struct {
	cfg  Config
	opts Options

	mu  sync.Mutex
	db  *sql.DB
	err error // 建连接失败时记住原因，避免每次请求都重试一遍
}

// New 构造数据源并应用选项。此时不连接，首次 Query / Ping 才建池。
func New(cfg Config, opts ...Option) *Source {
	s := &Source{cfg: cfg, opts: Options{Idle: 2}}
	for _, o := range opts {
		if o != nil {
			o(&s.opts)
		}
	}
	// 连接池 / 生命周期属于「配置的一部分」，导出时要带上，否则持久化后重启会丢。
	s.applyOptionsToSpec(&s.cfg.Masked)
	s.applyOptionsToSpec(&s.cfg.Full)
	return s
}

func (s *Source) applyOptionsToSpec(sp *core.SourceSpec) {
	sp.Pool = s.opts.Pool
	sp.CheckConn = s.opts.CheckConn
	if s.opts.Life > 0 {
		sp.ConnMaxLife = s.opts.Life.String()
	}
}

// Config 返回构造时的静态配置（DSN 含明文密码，勿写日志）。
func (s *Source) Config() Config { return s.cfg }

// Type 返回类型标识。
func (s *Source) Type() string { return s.cfg.Type }

// Style 返回该方言的占位符风格。
func (s *Source) Style() core.PlaceholderStyle { return s.cfg.Style }

// Describe 返回脱敏后的连接描述（不含账号密码）。
func (s *Source) Describe() string { return s.cfg.Describe }

// SpecMasked 导出脱敏配置（UI 回填表单用）。
func (s *Source) SpecMasked() core.SourceSpec { return s.cfg.Masked }

// SpecFull 导出含明文密码的配置（持久化 / 整份迁移用，勿写日志）。
func (s *Source) SpecFull() core.SourceSpec { return s.cfg.Full }

// Ping 建连接并做一次往返（「测试连接」按钮用）。
func (s *Source) Ping(ctx context.Context) error {
	db, err := s.ensureOpen()
	if err != nil {
		return err
	}
	if s.cfg.PingSQL != "" {
		if _, err := db.QueryContext(ctx, s.cfg.PingSQL); err != nil {
			return core.ErrfWrap(core.ErrSourceUnavailable, "open", "", s.cfg.Type, "连接失败: %v", err)
		}
		return nil
	}
	if err := db.PingContext(ctx); err != nil {
		return core.ErrfWrap(core.ErrSourceUnavailable, "open", "", s.cfg.Type, "连接失败: %v", err)
	}
	return nil
}

// ServerVersion 返回服务端版本号（测试连接的附加信息）。
func (s *Source) ServerVersion(ctx context.Context) (string, error) {
	db, err := s.ensureOpen()
	if err != nil {
		return "", err
	}
	q := s.cfg.VersionSQL
	if q == "" {
		q = "SELECT VERSION()"
	}
	var v string
	if err := db.QueryRowContext(ctx, q).Scan(&v); err != nil {
		return "", core.ClassifyErr(fmt.Errorf("读取版本失败: %w", err), "query", "", s.cfg.Type)
	}
	return v, nil
}

// Query 执行 SQL 类 DataSet 查询，按方言绑定占位符。
func (s *Source) Query(ctx context.Context, d *core.DataSet, p core.Params) (core.Cursor, error) {
	q, args, _, err := d.BuildSQLStyle(p, s.cfg.Style)
	if err != nil {
		return nil, err
	}
	db, err := s.ensureOpen()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, core.ClassifyErr(fmt.Errorf("sql 执行失败: %w", err), "query", d.Name, s.cfg.Type)
	}
	return core.NewSQLCursor(d.Cols, rows), nil
}

// QueryCount 执行 paging.count 声明的总数查询。
//
// 走数据库的 QueryRow 而不是 Driver.Query：计数结果只有一行一列，
// 没必要为它造一个游标。返回值统一成 int64（ClickHouse 的 count() 给的是 uint64）。
func (s *Source) QueryCount(ctx context.Context, d *core.DataSet, p core.Params) (int64, error) {
	q, args, err := d.BuildCountSQLStyle(p, s.cfg.Style)
	if err != nil {
		return 0, err
	}
	if q == "" {
		return 0, nil
	}
	db, err := s.ensureOpen()
	if err != nil {
		return 0, err
	}
	var raw any
	if err := db.QueryRowContext(ctx, q, args...).Scan(&raw); err != nil {
		return 0, core.ClassifyErr(fmt.Errorf("count 执行失败: %w", err), "query", d.Name, s.cfg.Type)
	}
	v, err := core.Convert(raw, core.Int64)
	if err != nil || v == nil {
		return 0, core.ErrfWrap(core.ErrSchemaMismatch, "query", d.Name, s.cfg.Type,
			"count 结果无法转成整数: %T(%v)", raw, raw)
	}
	n, ok := v.(int64)
	if !ok {
		return 0, core.ErrfWrap(core.ErrSchemaMismatch, "query", d.Name, s.cfg.Type,
			"count 结果类型异常: %T", v)
	}
	return n, nil
}

// Close 关闭连接池（幂等）。
func (s *Source) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// ensureOpen 惰性建池：并发首查只会建一次；建失败会记住错误并返回。
// 注意：失败后不缓存，下一次调用会重试（网络抖动后能自愈）。
func (s *Source) ensureOpen() (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		return s.db, nil
	}
	var (
		db  *sql.DB
		err error
	)
	if s.opts.Open != nil {
		db, err = s.opts.Open(s.cfg.DriverName, s.cfg.DSN)
	} else {
		db, err = sql.Open(s.cfg.DriverName, s.cfg.DSN)
	}
	if err != nil {
		s.err = core.ErrfWrap(core.ErrSourceUnavailable, "open", "", s.cfg.Type, "%v", err)
		return nil, s.err
	}
	if s.opts.Pool > 0 {
		db.SetMaxOpenConns(s.opts.Pool)
		db.SetMaxIdleConns(s.opts.Idle)
	}
	if s.opts.Life > 0 {
		db.SetConnMaxLifetime(s.opts.Life)
	}
	if s.opts.CheckConn {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			s.err = core.ErrfWrap(core.ErrSourceUnavailable, "open", "", s.cfg.Type, "ping 失败: %v", err)
			return nil, s.err
		}
	}
	s.db = db
	s.err = nil
	return s.db, nil
}

var (
	_ core.Driver = (*Source)(nil)
	_ core.Pinger = (*Source)(nil)
)

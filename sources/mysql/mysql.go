// Package mysql 提供 MySQL 数据源连接器。
//
//	src := mysql.New("user:pass@tcp(10.0.0.5:3306)/erp?charset=utf8mb4", mysql.Pool(20))
//	eng, _ := datastore.New(datastore.WithSource("crm", src), ...)
package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/indigo-apple/datastore/core"
)

// Option 是 MySQL Source 的构造选项。
type Option func(*Source)

// Source 是 MySQL 连接器。惰性连接：首次 Query 时才建连接池。
type Source struct {
	dsn     string
	conn    Conn // dsn 解析出来的结构化参数（导出配置 / UI 回填用）
	db      *sql.DB
	opener  func(driver, dsn string) (*sql.DB, error)
	pool    int
	idle    int
	life    time.Duration
	check   bool
	closers []func() error
}

// New 构造一个 MySQL 数据源（惰性连接：首次 Query 时才建连接）。
// dsn 形式：user:pass@tcp(host:3306)/db?charset=utf8mb4
func New(dsn string, opts ...Option) *Source {
	norm := ensureParseTime(dsn)
	s := &Source{dsn: norm, idle: 2}
	if c, err := SplitDSN(norm); err == nil {
		s.conn = c
	}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// NewWithConn 用结构化参数构造数据源（等价于 New(BuildDSN(c))）。
func NewWithConn(c Conn, opts ...Option) (*Source, error) {
	dsn, err := BuildDSN(c)
	if err != nil {
		return nil, err
	}
	return New(dsn, opts...), nil
}

// Conn 返回结构化连接参数（密码为明文副本，勿写日志）。
func (s *Source) Conn() Conn { return s.conn }

// Pool 设置连接池上限（同时设置空闲连接数 = n/2，最少 2）。
func Pool(n int) Option {
	return func(s *Source) {
		if n > 0 {
			s.pool = n
			s.idle = n / 2
			if s.idle < 2 {
				s.idle = 2
			}
		}
	}
}

// ConnMaxLife 设置连接最长存活时间。
func ConnMaxLife(d time.Duration) Option {
	return func(s *Source) {
		if d > 0 {
			s.life = d
		}
	}
}

// CheckConn 让引擎注册时就 Ping 一次（默认惰性，不连接）。
func CheckConn(b bool) Option {
	return func(s *Source) { s.check = b }
}

// SQLOpener 注入自定义 *sql.DB 构造（测试用，例如 sqlmock）。
func SQLOpener(f func(driver, dsn string) (*sql.DB, error)) Option {
	return func(s *Source) { s.opener = f }
}

// Type 返回类型标识。
func (s *Source) Type() string { return "mysql" }

// Describe 返回脱敏后的连接描述（不含账号密码）。
func (s *Source) Describe() string {
	cfg, err := mysqldrv.ParseDSN(s.dsn)
	if err != nil {
		return "mysql://<invalid-dsn>"
	}
	return fmt.Sprintf("mysql://%s/%s", cfg.Addr, cfg.DBName)
}

// SpecMasked 导出脱敏后的配置。
//
// 同时给出结构化字段（host/port/user/password/database/params）与脱敏 DSN：
// 前者方便 UI 直接回填表单，后者方便人肉读懂原始连接串。
func (s *Source) SpecMasked() core.SourceSpec {
	out := core.SourceSpec{
		Type:      "mysql",
		DSN:       maskDSN(s.dsn),
		Host:      s.conn.Host,
		Port:      s.conn.Port,
		User:      s.conn.User,
		Database:  s.conn.Database,
		Params:    s.conn.Params,
		Pool:      s.pool,
		CheckConn: s.check,
	}
	if s.conn.Password != "" {
		out.Password = "***"
	}
	if s.life > 0 {
		out.ConnMaxLife = s.life.String()
	}
	return out
}

// SpecFull 导出**含明文密码**的配置（持久化 / 整份迁移用，勿写日志）。
func (s *Source) SpecFull() core.SourceSpec {
	out := s.SpecMasked()
	out.DSN = "" // 以结构化字段为准，避免一份配置里出现两套连接串
	out.Password = s.conn.Password
	out.SecretsMasked = false
	return out
}

// Ping 建立连接并做一次握手（「测试连接」按钮用）。
func (s *Source) Ping(ctx context.Context) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if err := s.db.PingContext(ctx); err != nil {
		return core.ErrfWrap(core.ErrSourceUnavailable, "open", "", "mysql", "连接失败: %v", err)
	}
	return nil
}

// ServerVersion 返回 MySQL 版本号（测试连接时的附加信息）。
func (s *Source) ServerVersion(ctx context.Context) (string, error) {
	if err := s.ensureOpen(); err != nil {
		return "", err
	}
	var v string
	if err := s.db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&v); err != nil {
		return "", core.ClassifyErr(fmt.Errorf("读取版本失败: %w", err), "query", "", "mysql")
	}
	return v, nil
}

// Query 执行 SQL 类 DataSet 查询。
func (s *Source) Query(ctx context.Context, d *core.DataSet, p core.Params) (core.Cursor, error) {
	q, args, _, err := d.BuildSQL(p)
	if err != nil {
		return nil, err
	}
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, core.ClassifyErr(fmt.Errorf("sql 执行失败: %w", err), "query", d.Name, "mysql")
	}
	return core.NewSQLCursor(d.Cols, rows), nil
}

// Close 关闭连接池。
func (s *Source) Close() error {
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *Source) ensureOpen() error {
	if s.db != nil {
		return nil
	}
	var (
		db  *sql.DB
		err error
	)
	if s.opener != nil {
		db, err = s.opener("mysql", s.dsn)
	} else {
		db, err = sql.Open("mysql", s.dsn)
	}
	if err != nil {
		return core.ErrfWrap(core.ErrSourceUnavailable, "open", "", "mysql", "%v", err)
	}
	if s.pool > 0 {
		db.SetMaxOpenConns(s.pool)
		db.SetMaxIdleConns(s.idle)
	}
	if s.life > 0 {
		db.SetConnMaxLifetime(s.life)
	}
	s.db = db
	if s.check {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			return core.ErrfWrap(core.ErrSourceUnavailable, "open", "", "mysql", "ping 失败: %v", err)
		}
	}
	return nil
}

// maskDSN 把 DSN 中的密码替换成 ***。
func maskDSN(dsn string) string {
	cfg, err := mysqldrv.ParseDSN(dsn)
	if err != nil {
		return "<invalid-dsn>"
	}
	if cfg.Passwd != "" {
		cfg.Passwd = "***"
	}
	return cfg.FormatDSN()
}

// ensureParseTime 保证 DSN 打开 parseTime，让 DATETIME 直接解成 time.Time。
func ensureParseTime(dsn string) string {
	cfg, err := mysqldrv.ParseDSN(dsn)
	if err != nil {
		return dsn
	}
	cfg.ParseTime = true
	if cfg.Loc == nil {
		cfg.Loc = time.UTC
	}
	return cfg.FormatDSN()
}

var (
	_ core.Driver = (*Source)(nil)
	_ core.Pinger = (*Source)(nil)
)

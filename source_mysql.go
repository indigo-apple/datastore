package datastore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
)

// ============================ MySQL Source ============================

// MySQLOption 是 MySQL Source 的构造选项。
type MySQLOption func(*mysqlSource)

type mysqlSource struct {
	dsn     string
	db      *sql.DB
	opener  func(driver, dsn string) (*sql.DB, error)
	pool    int
	idle    int
	life    time.Duration
	check   bool
	closers []func() error
}

// MySQL 构造一个 MySQL 数据源（惰性连接：首次 Query 时才建连接）。
// dsn 形式：user:pass@tcp(host:3306)/db?charset=utf8mb4
func MySQL(dsn string, opts ...MySQLOption) Source {
	s := &mysqlSource{dsn: ensureParseTime(dsn), idle: 2}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// Pool 设置连接池上限（同时设置空闲连接数 = n/2，最少 2）。
func Pool(n int) MySQLOption {
	return func(s *mysqlSource) {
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
func ConnMaxLife(d time.Duration) MySQLOption {
	return func(s *mysqlSource) {
		if d > 0 {
			s.life = d
		}
	}
}

// CheckConn 让 New 在注册时就 Ping 一次（默认惰性，不连接）。
func CheckConn(b bool) MySQLOption {
	return func(s *mysqlSource) { s.check = b }
}

// SQLOpener 注入自定义 *sql.DB 构造（测试用，例如 sqlmock）。
func SQLOpener(f func(driver, dsn string) (*sql.DB, error)) MySQLOption {
	return func(s *mysqlSource) { s.opener = f }
}

func (s *mysqlSource) Type() string { return "mysql" }

// SpecMasked 导出脱敏后的配置（密码替换为 ***）。
func (s *mysqlSource) SpecMasked() SourceSpec {
	out := SourceSpec{Type: "mysql", DSN: maskDSN(s.dsn), Pool: s.pool, CheckConn: s.check}
	if s.life > 0 {
		out.ConnMaxLife = s.life.String()
	}
	return out
}

// maskDSN 把 DSN 中的密码替换成 ***。
func maskDSN(dsn string) string {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "<invalid-dsn>"
	}
	if cfg.Passwd != "" {
		cfg.Passwd = "***"
	}
	return cfg.FormatDSN()
}

// describe 返回脱敏后的连接描述（不含账号密码）。
func (s *mysqlSource) describe() string {
	cfg, err := mysql.ParseDSN(s.dsn)
	if err != nil {
		return "mysql://<invalid-dsn>"
	}
	return fmt.Sprintf("mysql://%s/%s", cfg.Addr, cfg.DBName)
}

func (s *mysqlSource) ensureOpen() error {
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
		return errfWrap(ErrSourceUnavailable, "open", "", "mysql", "%v", err)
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
			return errfWrap(ErrSourceUnavailable, "open", "", "mysql", "ping 失败: %v", err)
		}
	}
	return nil
}

func (s *mysqlSource) query(ctx context.Context, d *dsDef, p Params) (Cursor, error) {
	q, args, _, err := d.buildSQL(p)
	if err != nil {
		return nil, err
	}
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, classifyErr(fmt.Errorf("sql 执行失败: %w", err), "query", d.name, "mysql")
	}
	return newSQLCursor(d.cols, rows), nil
}

func (s *mysqlSource) Close() error {
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// ensureParseTime 保证 DSN 打开 parseTime，让 DATETIME 直接解成 time.Time。
func ensureParseTime(dsn string) string {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return dsn
	}
	cfg.ParseTime = true
	if cfg.Loc == nil {
		cfg.Loc = time.UTC
	}
	return cfg.FormatDSN()
}

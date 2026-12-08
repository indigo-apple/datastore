// Package postgres 提供 PostgreSQL 数据源连接器（基于 pgx v5 的 database/sql 驱动）。
//
//	src := postgres.New("postgres://app:pw@10.0.0.9:5432/erp?sslmode=disable", postgres.Pool(20))
//	eng, _ := datastore.New(datastore.WithSource("erp", src), ...)
//
// 与 MySQL 的差别只有三处，其余在 sources/sqlsrc：
//   - 驱动名是 pgx，DSN 是 postgres:// URL；
//   - 占位符是 $1/$2（见 core.DollarStyle），SQL 里照旧写 :name；
//   - 版本号用 SHOW server_version（SELECT version() 太长，UI 上不好看）。
package postgres

import (
	"strings"

	"github.com/indigo-apple/datastore/core"
	"github.com/indigo-apple/datastore/sources/sqlsrc"

	_ "github.com/jackc/pgx/v5/stdlib" // 注册 database/sql 驱动 "pgx"
)

// Option 是 PostgreSQL Source 的构造选项。
type Option = sqlsrc.Option

// Pool 设置连接池上限。
var Pool = sqlsrc.Pool

// ConnMaxLife 设置连接最长存活时间。
var ConnMaxLife = sqlsrc.ConnMaxLife

// CheckConn 让引擎注册时就 Ping 一次（默认惰性，不连接）。
var CheckConn = sqlsrc.CheckConn

// SQLOpener 注入自定义 *sql.DB 构造（测试用，例如 sqlmock）。
var SQLOpener = sqlsrc.SQLOpener

// Source 是 PostgreSQL 连接器。惰性连接：首次 Query 时才建连接池。
type Source struct {
	*sqlsrc.Source
	conn Conn
	dsn  string
}

// New 构造一个 PostgreSQL 数据源。
// dsn 推荐 URL 形式：postgres://user:pass@host:5432/db?sslmode=disable
// 也接受 pgx 原生的 keyword/value 形式（host=… user=… password=… dbname=…）。
func New(dsn string, opts ...Option) *Source {
	dsn = strings.TrimSpace(dsn)
	c, err := SplitDSN(dsn)
	if err != nil {
		// keyword/value 写法：没法结构化拆分，导出时原样保留 DSN。
		c = Conn{}
	}
	s := &Source{conn: c, dsn: dsn}
	s.Source = sqlsrc.New(buildConfig(dsn, c, err == nil), opts...)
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

// DSN 返回原始连接串（含明文密码，勿写日志）。
func (s *Source) DSN() string { return s.dsn }

func buildConfig(dsn string, c Conn, structured bool) sqlsrc.Config {
	masked := core.SourceSpec{
		Type:          "postgres",
		Host:          c.Host,
		Port:          c.Port,
		User:          c.User,
		Database:      c.Database,
		SSLMode:       c.SSLMode,
		Params:        c.Params,
		DSN:           MaskDSN(dsn),
		SecretsMasked: true,
	}
	full := core.SourceSpec{
		Type:     "postgres",
		Host:     c.Host,
		Port:     c.Port,
		User:     c.User,
		Password: c.Password,
		Database: c.Database,
		SSLMode:  c.SSLMode,
		Params:   c.Params,
	}
	if masked.Password == "" && c.Password != "" {
		masked.Password = "***"
	}
	if !structured {
		// 拆不开的 DSN 必须原样带上，否则持久化后配置就丢了。
		full.DSN = dsn
	}
	return sqlsrc.Config{
		Type:       "postgres",
		DriverName: "pgx",
		DSN:        dsn,
		Style:      core.DollarStyle,
		Describe:   Describe(c),
		Masked:     masked,
		Full:       full,
		VersionSQL: "SHOW server_version",
	}
}

var (
	_ core.Driver = (*Source)(nil)
	_ core.Pinger = (*Source)(nil)
)

// Package mysql 提供 MySQL 数据源连接器。
//
//	src := mysql.New("user:pass@tcp(10.0.0.5:3306)/erp?charset=utf8mb4", mysql.Pool(20))
//	eng, _ := datastore.New(datastore.WithSource("crm", src), ...)
//
// 连接池 / 惰性连接 / Ping / 游标这些通用部分在 sources/sqlsrc，本包只负责
// MySQL 的连接串语法与导出配置。
package mysql

import (
	"fmt"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/indigo-apple/datastore/core"
	"github.com/indigo-apple/datastore/sources/sqlsrc"
)

// Option 是 MySQL Source 的构造选项。
type Option = sqlsrc.Option

// Pool 设置连接池上限（同时设置空闲连接数 = n/2，最少 2）。
var Pool = sqlsrc.Pool

// ConnMaxLife 设置连接最长存活时间。
var ConnMaxLife = sqlsrc.ConnMaxLife

// CheckConn 让引擎注册时就 Ping 一次（默认惰性，不连接）。
var CheckConn = sqlsrc.CheckConn

// SQLOpener 注入自定义 *sql.DB 构造（测试用，例如 sqlmock）。
var SQLOpener = sqlsrc.SQLOpener

// Source 是 MySQL 连接器。惰性连接：首次 Query 时才建连接池。
type Source struct {
	*sqlsrc.Source
	conn Conn // dsn 解析出来的结构化参数（导出配置 / UI 回填用）
	dsn  string
}

// New 构造一个 MySQL 数据源（惰性连接：首次 Query 时才建连接）。
// dsn 形式：user:pass@tcp(host:3306)/db?charset=utf8mb4
func New(dsn string, opts ...Option) *Source {
	norm := ensureParseTime(dsn)
	c := Conn{}
	if parsed, err := SplitDSN(norm); err == nil {
		c = parsed
	}
	s := &Source{conn: c, dsn: norm}
	s.Source = sqlsrc.New(buildConfig(norm, c), opts...)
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

// buildConfig 把 DSN 与结构化参数装配成 sqlsrc 的静态配置。
func buildConfig(dsn string, c Conn) sqlsrc.Config {
	addr := fmt.Sprintf("%s:%d", c.Host, c.Port)
	return sqlsrc.Config{
		Type:       "mysql",
		DriverName: "mysql",
		DSN:        dsn,
		Style:      core.QuestionStyle,
		Describe:   fmt.Sprintf("mysql://%s/%s", addr, c.Database),
		Masked:     specOf(c, maskDSN(dsn), true),
		Full:       specOf(c, "", false),
	}
}

// specOf 生成导出用的 SourceSpec。
// masked 时密码写 ***，dsn 写脱敏串；full 时 dsn 留空（结构化字段已含明文密码，
// 避免一份配置里出现两套连接串）。
func specOf(c Conn, maskedDSN string, masked bool) core.SourceSpec {
	out := core.SourceSpec{
		Type:          "mysql",
		DSN:           maskedDSN,
		Host:          c.Host,
		Port:          c.Port,
		User:          c.User,
		Database:      c.Database,
		Params:        c.Params,
		SecretsMasked: masked,
	}
	if masked {
		if c.Password != "" {
			out.Password = "***"
		}
	} else {
		out.Password = c.Password
	}
	return out
}

// SpecMasked 导出脱敏后的配置。
//
// 同时给出结构化字段（host/port/user/password/database/params）与脱敏 DSN：
// 前者方便 UI 直接回填表单，后者方便人肉读懂原始连接串。
func (s *Source) SpecMasked() core.SourceSpec { return s.Source.SpecMasked() }

// SpecFull 导出**含明文密码**的配置（持久化 / 整份迁移用，勿写日志）。
func (s *Source) SpecFull() core.SourceSpec { return s.Source.SpecFull() }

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

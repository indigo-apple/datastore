// Package clickhouse 提供 ClickHouse 数据源连接器（clickhouse-go v2 的 database/sql 驱动）。
//
//	src := clickhouse.New("clickhouse://default:pw@10.0.0.9:9000/analytics")
//	eng, _ := datastore.New(datastore.WithSource("olap", src), ...)
//
// 与 MySQL / PostgreSQL 的差别（其余在 sources/sqlsrc）：
//   - 驱动名是 clickhouse，DSN 形如 clickhouse://user:pass@host:9000/db；
//   - 占位符也是 ?，但 ClickHouse 对 ? 的命名有要求，SQL 里仍统一写 :name；
//   - 它的 database/sql 层 Ping 只验证「能建连接」，所以这里用 SELECT 1 探活；
//   - 超时参数由 DSN 控制（dial_timeout / read_timeout），本包给一组保守默认值。
package clickhouse

import (
	"strings"

	"github.com/indigo-apple/datastore/core"
	"github.com/indigo-apple/datastore/sources/sqlsrc"

	_ "github.com/ClickHouse/clickhouse-go/v2" // 注册 database/sql 驱动 "clickhouse"
)

// Option 是 ClickHouse Source 的构造选项。
type Option = sqlsrc.Option

// Pool 设置连接池上限。
var Pool = sqlsrc.Pool

// ConnMaxLife 设置连接最长存活时间。
var ConnMaxLife = sqlsrc.ConnMaxLife

// CheckConn 让引擎注册时就探活一次（默认惰性，不连接）。
var CheckConn = sqlsrc.CheckConn

// SQLOpener 注入自定义 *sql.DB 构造（测试用，例如 sqlmock）。
var SQLOpener = sqlsrc.SQLOpener

// Source 是 ClickHouse 连接器。惰性连接：首次 Query 时才建连接池。
type Source struct {
	*sqlsrc.Source
	conn Conn
	dsn  string
}

// New 构造一个 ClickHouse 数据源。
// dsn 形如 clickhouse://user:pass@host:9000/db?dial_timeout=5s
// 走 HTTP 协议时用 http://host:8123/db。
func New(dsn string, opts ...Option) *Source {
	dsn = normalize(strings.TrimSpace(dsn))
	c, err := SplitDSN(dsn)
	if err != nil {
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

// DSN 返回规范化后的连接串（含明文密码，勿写日志）。
func (s *Source) DSN() string { return s.dsn }

// normalize 给没写超时的 DSN 补一组保守默认值。
//
// clickhouse-go 的 dial_timeout 默认 30s，配置错误时 UI 上的「测试连接」会卡很久；
// 这里收到 5s，让失败快、反馈明确。已经显式写了的参数一律不动。
func normalize(dsn string) string {
	const (
		dial = "dial_timeout=5s"
		read = "read_timeout=30s"
	)
	switch {
	case strings.Contains(dsn, "dial_timeout=") && strings.Contains(dsn, "read_timeout="):
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	var extra []string
	if !strings.Contains(dsn, "dial_timeout=") {
		extra = append(extra, dial)
	}
	if !strings.Contains(dsn, "read_timeout=") {
		extra = append(extra, read)
	}
	return dsn + sep + strings.Join(extra, "&")
}

func buildConfig(dsn string, c Conn, structured bool) sqlsrc.Config {
	masked := core.SourceSpec{
		Type:          "clickhouse",
		Host:          c.Host,
		Port:          c.Port,
		User:          c.User,
		Database:      c.Database,
		Protocol:      c.Protocol,
		Params:        c.Params,
		DSN:           MaskDSN(dsn),
		SecretsMasked: true,
	}
	full := core.SourceSpec{
		Type:     "clickhouse",
		Host:     c.Host,
		Port:     c.Port,
		User:     c.User,
		Password: c.Password,
		Database: c.Database,
		Protocol: c.Protocol,
		Params:   c.Params,
	}
	if masked.Password == "" && c.Password != "" {
		masked.Password = "***"
	}
	if !structured {
		full.DSN = dsn
	}
	return sqlsrc.Config{
		Type:       "clickhouse",
		DriverName: "clickhouse",
		DSN:        dsn,
		Style:      core.QuestionStyle,
		Describe:   Describe(c),
		Masked:     masked,
		Full:       full,
		VersionSQL: "SELECT version()",
		PingSQL:    "SELECT 1",
	}
}

var (
	_ core.Driver = (*Source)(nil)
	_ core.Pinger = (*Source)(nil)
)

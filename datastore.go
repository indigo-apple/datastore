// Package datastore 是一个「配置即代码」的运行期数据源适配 SDK。
//
// 设计要点：
//   - 两层抽象：Source（连接/连接池/限流）与 DataSet（一个可查询对象）。
//   - 参数不声明，SQL 里的 :name 占位符自动发现；可选条件用 {{if}} 裁剪。
//   - 不存储配置、不读文件：配置由调用方用 Go 代码或 JSON（Spec）构造，
//     运行期用 Apply / ApplySpec 热替换。
//   - 不存数据、不做跨源汇聚：Query 实时打到源上，流式返回。
//
// 目录结构：
//
//	datastore             引擎、配置 API（本包）
//	datastore/core        基础类型、DataSet 定义、游标、SQL 模板
//	datastore/sources/mysql   MySQL 连接器
//	datastore/sources/http    HTTP/JSON 连接器
//	datastore/api         HTTP 管理接口（查看/改配置、临时查询）
//
// 典型用法：
//
//	eng, err := datastore.New(
//	    datastore.WithSource("crm", datastore.MySQL(dsn)),
//	    datastore.WithDataSet("orders", datastore.SQL("crm", `
//	        SELECT id, amount, created_at FROM orders WHERE 1=1
//	        {{if .from}} AND created_at >= :from {{end}}
//	        {{if .ids}}  AND id IN (:ids) {{end}}`),
//	        datastore.Columns(datastore.Col("id", datastore.Int64), datastore.Col("amount", datastore.Decimal))),
//	)
package datastore

import (
	"github.com/indigo-apple/datastore/core"
	chsrc "github.com/indigo-apple/datastore/sources/clickhouse"
	httpsrc "github.com/indigo-apple/datastore/sources/http"
	mysqlds "github.com/indigo-apple/datastore/sources/mysql"
	pgsrc "github.com/indigo-apple/datastore/sources/postgres"
	"github.com/indigo-apple/datastore/sources/sqlsrc"
)

// ============================ 类型别名 ============================
// 这些别名让 v1 的公开 API（ds.Params / ds.Col / ds.Int64 ...）保持不变，
// 实际定义都在 core 包里。

// Params 是查询参数集合，键名与 SQL 的 :name / HTTP 的 {name} 对应。
type Params = core.Params

// Kind 是列/参数的类型标识。
type Kind = core.Kind

// 列/参数类型。
const (
	Any     = core.Any
	String  = core.String
	Int64   = core.Int64
	Float64 = core.Float64
	Bool    = core.Bool
	Time    = core.Time
	Decimal = core.Decimal
	JSON    = core.JSON
)

// Column 声明结果集的一列。
type Column = core.Column

// Col 声明一个结果列。
var Col = core.Col

// Row 是一行的通用表示。
type Row = core.Row

// Cursor 是查询结果的流式游标。
type Cursor = core.Cursor

// Pager 描述 HTTP 源的分页策略。
type Pager = core.Pager

// 分页构造函数。
var (
	CursorPagination = core.CursorPagination
	OffsetPagination = core.OffsetPagination
	PagePagination   = core.PagePagination
)

// DataSetInfo 是 Snapshot 中单个 DataSet 的可读描述。
type DataSetInfo = core.DataSetInfo

// Source 是数据源的生命周期接口。
type Source = core.Source

// Driver 是完整的数据源实现接口（新增数据源时实现它）。
type Driver = core.Driver

// Pinger 是可选接口：实现它就能在管理台上「测试连接」。
type Pinger = core.Pinger

// Error 是 SDK 的统一错误类型。
type Error = core.Error

// 错误分类，用 errors.Is 判定。
var (
	ErrParamMissing      = core.ErrParamMissing
	ErrParamInvalid      = core.ErrParamInvalid
	ErrParamUnknown      = core.ErrParamUnknown
	ErrSourceUnavailable = core.ErrSourceUnavailable
	ErrRateLimited       = core.ErrRateLimited
	ErrTimeout           = core.ErrTimeout
	ErrSchemaMismatch    = core.ErrSchemaMismatch
	ErrNotFound          = core.ErrNotFound
	ErrClosed            = core.ErrClosed
	ErrConfig            = core.ErrConfig
	ErrTooManyRows       = core.ErrTooManyRows
)

// 配置模型（JSON）。
type (
	Spec        = core.Spec
	SourceSpec  = core.SourceSpec
	DataSetSpec = core.DataSetSpec
	ColumnSpec  = core.ColumnSpec
	ParamSpec   = core.ParamSpec
	PagerSpec   = core.PagerSpec

	// 嵌套输出（JOIN 折叠）
	NestSpec  = core.NestSpec
	NestField = core.NestField
	NestArray = core.NestArray

	// SQL 分页与总数统计
	PagingSpec = core.PagingSpec
	SQLPaging  = core.SQLPaging
)

// 分页模式。
const (
	PagingOff  = core.PagingOff
	PagingAuto = core.PagingAuto
	PagingSQL  = core.PagingSQL

	CountOff  = core.CountOff
	CountAuto = core.CountAuto
	CountSQL  = core.CountSQL
)

// PagedCursor 是带分页信息（total / limit / offset / has_more）的游标。
type PagedCursor = core.PagedCursor

// ============================ SQL 连接器（MySQL / PostgreSQL / ClickHouse） ============================
//
// 三者共享同一套选项（连接池 / 生命周期 / 启动探测），只是构造时的 DSN 语法不同。

// SQLOption 是 SQL 类数据源的通用构造选项（三种类型通用）。
type SQLOption = sqlsrc.Option

// MySQLOption 是 MySQL Source 的构造选项（等价于 SQLOption）。
type MySQLOption = mysqlds.Option

// MySQL 构造一个 MySQL 数据源（惰性连接：首次 Query 时才建连接）。
// dsn 形式：user:pass@tcp(host:3306)/db?charset=utf8mb4
func MySQL(dsn string, opts ...MySQLOption) Source { return mysqlds.New(dsn, opts...) }

// Postgres 构造一个 PostgreSQL 数据源（惰性连接，驱动为 pgx v5）。
// dsn 形式：postgres://user:pass@host:5432/db?sslmode=disable
// 占位符在 SQL 里照旧写 :name，引擎会按方言渲染成 $1/$2。
func Postgres(dsn string, opts ...PostgresOption) Source { return pgsrc.New(dsn, opts...) }

// PostgresWithConn 用结构化参数构造 PostgreSQL 数据源。
func PostgresWithConn(c pgsrc.Conn, opts ...PostgresOption) (Source, error) {
	return pgsrc.NewWithConn(c, opts...)
}

// ClickHouse 构造一个 ClickHouse 数据源（惰性连接，驱动为 clickhouse-go v2）。
// dsn 形式：clickhouse://user:pass@host:9000/db（HTTP 协议用 http://host:8123/db）
func ClickHouse(dsn string, opts ...ClickHouseOption) Source { return chsrc.New(dsn, opts...) }

// ClickHouseWithConn 用结构化参数构造 ClickHouse 数据源。
func ClickHouseWithConn(c chsrc.Conn, opts ...ClickHouseOption) (Source, error) {
	return chsrc.NewWithConn(c, opts...)
}

// PostgresOption / PostgresConn / ClickHouseOption / ClickHouseConn 是类型别名，
// 方便调用方不必再 import sources 子包。
type (
	PostgresOption   = pgsrc.Option
	PostgresConn     = pgsrc.Conn
	ClickHouseOption = chsrc.Option
	ClickHouseConn   = chsrc.Conn
)

// SQL 数据源选项（三种类型通用）。
var (
	Pool        = sqlsrc.Pool
	ConnMaxLife = sqlsrc.ConnMaxLife
	CheckConn   = sqlsrc.CheckConn
	SQLOpener   = sqlsrc.SQLOpener
)

// ============================ HTTP 连接器 ============================

// HTTPOption 是 HTTP Source 的构造选项。
type HTTPOption = httpsrc.Option

// HTTP 构造一个 HTTP 数据源。base 如 https://api.example.com
func HTTP(base string, opts ...HTTPOption) Source { return httpsrc.New(base, opts...) }

// HTTP 选项。
var (
	Bearer           = httpsrc.Bearer
	Header           = httpsrc.Header
	PassThroughQuery = httpsrc.PassThroughQuery
	QPS              = httpsrc.QPS
	MaxRetries       = httpsrc.MaxRetries
	RetryBase        = httpsrc.RetryBase
	HTTPClient       = httpsrc.HTTPClient
)

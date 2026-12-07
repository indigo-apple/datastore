// Package datastore 是一个「配置即代码」的运行期数据源适配 SDK。
//
// 设计要点：
//   - 两层抽象：Source（连接/连接池/限流）与 DataSet（一个可查询对象）。
//   - 参数不声明，SQL 里的 :name 占位符自动发现；可选条件用 {{if}} 裁剪。
//   - 不存储配置、不读文件：所有配置由调用方用 Go 代码构造，运行期用 Apply 热替换。
//   - 不存数据、不做跨源汇聚：Query 实时打到源上，流式返回。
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
	"errors"
	"fmt"
	"strings"
	"time"
)

// Params 是查询参数集合。键名与 SQL 中的 :name 占位符 / HTTP 模板中的 {name} 对应。
// 未传的键 = 条件不存在（SQL 语名照常执行），不会报错。
type Params map[string]any

// Kind 是列/参数的类型标识。
type Kind int

const (
	Any Kind = iota // 原样透传（[]byte 转 string）
	String
	Int64
	Float64
	Bool
	Time
	Decimal // 精确保留为字符串，避免浮点误差
	JSON    // 原样返回原始 JSON 片段
)

func (k Kind) String() string {
	switch k {
	case Any:
		return "any"
	case String:
		return "string"
	case Int64:
		return "int64"
	case Float64:
		return "float64"
	case Bool:
		return "bool"
	case Time:
		return "time"
	case Decimal:
		return "decimal"
	case JSON:
		return "json"
	}
	return "unknown"
}

// Column 声明结果集的一列。列声明是必须的（用于类型转换与 Scan）。
type Column struct {
	Name string
	Kind Kind
	// Path 仅用于 HTTP JSON：从记录里提取该字段的路径（a.b.c / items.0.id），空则等同 Name。
	Path string
}

// Col 声明一个结果列。
func Col(name string, k Kind) Column { return Column{Name: name, Kind: k} }

// At 指定 HTTP JSON 中的取值路径（支持 a.b.c 与数组下标 a.0.b）。
func (c Column) At(path string) Column {
	c.Path = path
	return c
}

// Row 是一行的通用表示（列名 → 已按 Kind 转换后的值）。
type Row map[string]any

// ============================ 错误 ============================

// 错误分类。用 errors.Is 判定：
//
//	if errors.Is(err, datastore.ErrParamMissing) { ... }
var (
	ErrParamMissing      = errors.New("参数缺失")
	ErrParamInvalid      = errors.New("参数非法")
	ErrParamUnknown      = errors.New("未知参数") // 仅 StrictParams 模式
	ErrSourceUnavailable = errors.New("数据源不可用")
	ErrRateLimited       = errors.New("被限流")
	ErrTimeout           = errors.New("查询超时")
	ErrSchemaMismatch    = errors.New("列与结果不匹配")
	ErrNotFound          = errors.New("查询对象不存在")
	ErrClosed            = errors.New("引擎已关闭")
	ErrConfig            = errors.New("配置非法")
	ErrTooManyRows       = errors.New("结果超过 MaxRows")
)

// Error 是 SDK 的统一错误类型。
type Error struct {
	Kind    error  // 分类，见上方哨兵
	Op      string // new / query / apply / snapshot
	DataSet string
	Source  string
	Err     error // 底层错误（驱动/网络/解码）
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("datastore: ")
	if e.Kind != nil {
		b.WriteString(e.Kind.Error())
	} else {
		b.WriteString("error")
	}
	if e.Op != "" {
		b.WriteString(" [op=")
		b.WriteString(e.Op)
		if e.DataSet != "" {
			b.WriteString(" dataset=")
			b.WriteString(e.DataSet)
		}
		if e.Source != "" {
			b.WriteString(" source=")
			b.WriteString(e.Source)
		}
		b.WriteString("]")
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

// Is 让 errors.Is 能匹配分类与底层错误。
func (e *Error) Is(target error) bool {
	return e.Kind == target || (e.Err != nil && errors.Is(e.Err, target))
}

// Unwrap 让 errors.As 能拿到驱动层错误。
func (e *Error) Unwrap() error { return e.Err }

func errf(kind error, op, dataset, source string, cause error) *Error {
	return &Error{Kind: kind, Op: op, DataSet: dataset, Source: source, Err: cause}
}

func errfWrap(kind error, op, dataset, source string, format string, a ...any) *Error {
	return errf(kind, op, dataset, source, fmt.Errorf(format, a...))
}

// ============================ Hooks ============================

// QueryEvent 是每次查询结束时的观测事件。
type QueryEvent struct {
	DataSet string
	Source  string
	Params  []string // 实际生效的参数名（已应用默认值）
	Rows    int
	Dur     time.Duration
	Rev     int64
	Err     error
}

// ErrorEvent 是内部错误的观测事件（除了返回给调用方，也可打点）。
type ErrorEvent struct {
	Op      string
	DataSet string
	Source  string
	Err     error
	Rev     int64
}

// ReloadEvent 是 Apply 成功后的事件。
type ReloadEvent struct {
	Rev     int64
	Added   []string
	Changed []string
	Removed []string
}

// Hooks 是可选回调，SDK 本身不绑定任何监控栈。
type Hooks struct {
	OnQuery  func(QueryEvent)
	OnError  func(ErrorEvent)
	OnReload func(ReloadEvent)
}

func (h Hooks) query(ev QueryEvent) {
	if h.OnQuery != nil {
		h.OnQuery(ev)
	}
}

func (h Hooks) fail(ev ErrorEvent) {
	if h.OnError != nil {
		h.OnError(ev)
	}
}

func (h Hooks) reload(ev ReloadEvent) {
	if h.OnReload != nil {
		h.OnReload(ev)
	}
}

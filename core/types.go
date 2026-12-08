// Package core 是 datastore 的基础层：参数/列类型、错误、游标、值解码、
// SQL 模板、HTTP 分页与 DataSet 定义。
//
// 它只依赖标准库，不认识「引擎」，也不认识具体的数据源实现：
//
//	datastore        （引擎 + 配置 API）
//	├── core         （本包：类型、DataSet 定义、游标、模板）
//	└── sources/*    （mysql / http 等连接器，只依赖 core）
//
// 新增一种数据源时，只需在 sources/ 下实现 core.Driver，无需改动引擎。
package core

import (
	"strings"
)

// Params 是查询参数集合。键名与 SQL 中的 :name 占位符 / HTTP 模板中的 {name} 对应。
// 未传的键 = 条件不存在（SQL 语句照常执行），不会报错。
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

// ParseKind 解析列/参数类型名（any|string|int64|float64|bool|time|decimal|json）。
func ParseKind(s string) (Kind, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "any":
		return Any, nil
	case "string":
		return String, nil
	case "int64":
		return Int64, nil
	case "float64":
		return Float64, nil
	case "bool":
		return Bool, nil
	case "time", "datetime":
		return Time, nil
	case "decimal":
		return Decimal, nil
	case "json":
		return JSON, nil
	}
	return Any, ErrfWrap(ErrConfig, "spec", "", "",
		"未知类型 %q（any|string|int64|float64|bool|time|decimal|json）", s)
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

// QueryKind 区分 DataSet 的取数方式。
type QueryKind int

const (
	SQLQuery QueryKind = iota
	HTTPQuery
)

func (k QueryKind) String() string {
	if k == HTTPQuery {
		return "http"
	}
	return "sql"
}

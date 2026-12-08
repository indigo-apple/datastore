package core

import (
	"bytes"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"text/template"
)

// SQLTemplate 是编译好的 SQL 模板。每个 DataSet 一份，持有自己的排序白名单。
type SQLTemplate struct {
	tmpl      *template.Template
	whitelist map[string]string
}

// CompileSQLTemplate 解析 SQL 模板。
// 模板只允许两种函数：
//   - hasKey . "name" —— 判断参数键是否存在（用于 limit=0 这类 falsy 值）
//   - order "key"     —— 排序白名单查表，未命中直接报 ErrParamInvalid
func CompileSQLTemplate(name, text string, whitelist map[string]string) (*SQLTemplate, error) {
	funcs := template.FuncMap{
		"hasKey": func(p Params, k string) bool {
			v, ok := p[k]
			return ok && v != nil
		},
		"order": func(v any) (string, error) {
			key := fmt.Sprint(v)
			sql, ok := whitelist[key]
			if !ok {
				return "", fmt.Errorf("%w: 排序键 %q 不在白名单（可用: %s）",
					ErrParamInvalid, key, strings.Join(SortedKeys(whitelist), ", "))
			}
			return sql, nil
		},
	}
	t, err := template.New(name).Funcs(funcs).Option("missingkey=zero").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("%w: SQL 模板语法错误: %v", ErrConfig, err)
	}
	return &SQLTemplate{tmpl: t, whitelist: whitelist}, nil
}

// Render 渲染模板。
func (t *SQLTemplate) Render(p Params) (string, error) {
	if p == nil {
		p = Params{}
	}
	var buf bytes.Buffer
	if err := t.tmpl.Execute(&buf, p); err != nil {
		return "", fmt.Errorf("%w: %v", ErrParamInvalid, err)
	}
	return buf.String(), nil
}

// ============================ 占位符扫描 ============================

// Seg 是 SQL 文本的一段：Text 为原文，Name 非空表示这里是一个 :name 占位符。
type Seg struct {
	Text string
	Name string
}

// SplitPlaceholders 扫描 SQL，找出 :name 占位符。
// 会跳过字符串字面量（'...' "..." `...`）、行注释（-- #）、块注释（/* */）与 ::cast。
func SplitPlaceholders(q string) []Seg {
	var segs []Seg
	var sb strings.Builder
	flush := func() {
		if sb.Len() > 0 {
			segs = append(segs, Seg{Text: sb.String()})
			sb.Reset()
		}
	}
	n := len(q)
	for i := 0; i < n; {
		c := q[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			qc := c
			start := i
			i++
			for i < n {
				if q[i] == '\\' && qc != '`' {
					i += 2
					continue
				}
				if q[i] == qc {
					if qc != '`' && i+1 < n && q[i+1] == qc { // '' 转义
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			sb.WriteString(q[start:minInt(i, n)])
		case c == '-' && i+1 < n && q[i+1] == '-':
			j := strings.IndexByte(q[i:], '\n')
			if j < 0 {
				j = n - i
			}
			sb.WriteString(q[i : i+j])
			i += j
		case c == '#':
			j := strings.IndexByte(q[i:], '\n')
			if j < 0 {
				j = n - i
			}
			sb.WriteString(q[i : i+j])
			i += j
		case c == '/' && i+1 < n && q[i+1] == '*':
			j := strings.Index(q[i+2:], "*/")
			if j < 0 {
				sb.WriteString(q[i:])
				i = n
			} else {
				j += i + 4
				sb.WriteString(q[i:j])
				i = j
			}
		case c == ':' && i+1 < n && q[i+1] == ':':
			sb.WriteString("::")
			i += 2
		case c == ':' && i+1 < n && isIdentStart(q[i+1]):
			j := i + 2
			for j < n && isIdentPart(q[j]) {
				j++
			}
			flush()
			segs = append(segs, Seg{Name: q[i+1 : j]})
			i = j
		default:
			sb.WriteByte(c)
			i++
		}
	}
	flush()
	return segs
}

func isIdentStart(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

// BindSQL 把 :name 占位符替换成 ?，并把参数按出现顺序展开。
//   - 普通值     → 1 个 ?
//   - slice/数组 → n 个 ?（IN 列表）
//   - 空列表     → NULL（IN (NULL)，不报错，返回空结果）
//   - 缺失 / nil → ErrParamMissing，并提示用 {{if .name}} 包裹
func BindSQL(segs []Seg, p Params, dataset string) (string, []any, error) {
	return BindSQLStyle(segs, p, dataset, QuestionStyle)
}

// BindSQLStyle 同 BindSQL，但按方言决定占位符写法。
//
// PostgreSQL 的 $1/$2 是**编号**而不是位置占位：同一个参数值在 SQL 里出现两次
// 就要占两个编号，不能复用同一个 $1（复用会导致参数错位）。所以这里按出现
// 顺序逐个编号，args 的顺序与编号严格一一对应。
func BindSQLStyle(segs []Seg, p Params, dataset string, style PlaceholderStyle) (string, []any, error) {
	var sb strings.Builder
	args := make([]any, 0, 8)
	for _, s := range segs {
		if s.Name == "" {
			sb.WriteString(s.Text)
			continue
		}
		v, ok := p[s.Name]
		if !ok || v == nil {
			return "", nil, ErrfWrap(ErrParamMissing, "query", dataset, "",
				"占位符 :%s 没有对应参数；若该条件可选，请用 {{if .%s}} 包裹", s.Name, s.Name)
		}
		if vals, isList := asList(v); isList {
			if len(vals) == 0 {
				sb.WriteString("NULL")
				continue
			}
			for i, item := range vals {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString(style.placeholder(len(args) + 1))
				args = append(args, item)
			}
			continue
		}
		sb.WriteString(style.placeholder(len(args) + 1))
		args = append(args, v)
	}
	return sb.String(), args, nil
}

// asList 判断是否为可展开列表（排除 string/[]byte）。
func asList(v any) ([]any, bool) {
	switch x := v.(type) {
	case []byte:
		return nil, false
	case string:
		return nil, false
	case []any:
		return x, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out, true
}

// SortedKeys 返回 map 的有序键。
func SortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

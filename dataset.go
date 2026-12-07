package datastore

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type dsKind int

const (
	kindSQL dsKind = iota
	kindHTTP
)

func (k dsKind) String() string {
	if k == kindHTTP {
		return "http"
	}
	return "sql"
}

// paramDecl 是「可选声明」的参数约束。参数本身不需要声明。
type paramDecl struct {
	kind     Kind
	required bool
	def      any
	hasDef   bool
	enum     []string
	min, max *float64
}

type overflowMode int

const (
	overflowTruncate overflowMode = iota
	overflowError
)

// dsDef 是一个 DataSet 的完整定义（编译前）。
type dsDef struct {
	name   string
	source string
	kind   dsKind

	// SQL
	sqlText   string
	tmpl      *sqlTemplate
	whitelist map[string]string

	// HTTP
	method      string
	path        string
	queryTpl    string
	recordsPath string

	cols     []Column
	colNames []string
	maxRows  int
	timeout  time.Duration
	strict   bool
	overflow overflowMode
	decls    map[string]*paramDecl
	pager    Pager
}

func newDSDef(name string) *dsDef {
	return &dsDef{
		name:      name,
		method:    "GET",
		maxRows:   10000,
		timeout:   10 * time.Second,
		decls:     map[string]*paramDecl{},
		overflow:  overflowTruncate,
		whitelist: map[string]string{},
	}
}

// ============================ DataSet 选项 ============================

// DataSetOption 是 DataSet 的构造选项。
type DataSetOption interface {
	apply(*dsDef) error
}

type dsOptFunc func(*dsDef) error

func (f dsOptFunc) apply(d *dsDef) error { return f(d) }

// SQL 声明一个基于 SQL 的查询对象。text 支持 {{if .name}}...{{end}} 裁剪子句与 :name 占位符。
func SQL(source, text string) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		d.kind = kindSQL
		d.source = source
		d.sqlText = text
		return nil
	})
}

// EndpointOption 是 HTTP Endpoint 的附加选项。
type EndpointOption func(*dsDef) error

// QueryTpl 设置 query string 模板，如 "status={status}&cursor={cursor}&limit={limit}"。
// 模板中出现的 {name} 若参数缺失，该键值对整对省略（不会拼出空值）。
func QueryTpl(tpl string) EndpointOption {
	return func(d *dsDef) error { d.queryTpl = tpl; return nil }
}

// RecordsPath 指定响应 JSON 中记录数组的路径，如 "data.items"。空则取根。
func RecordsPath(path string) EndpointOption {
	return func(d *dsDef) error { d.recordsPath = path; return nil }
}

// Endpoint 声明一个基于 HTTP 的查询对象。
func Endpoint(source, method, path string, opts ...EndpointOption) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		d.kind = kindHTTP
		d.source = source
		d.method = strings.ToUpper(method)
		d.path = path
		for _, o := range opts {
			if o == nil {
				continue
			}
			if err := o(d); err != nil {
				return err
			}
		}
		return nil
	})
}

// Columns 声明结果列（必须）。列名会被 Scan 用于字段匹配。
func Columns(cols ...Column) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		d.cols = append(d.cols, cols...)
		return nil
	})
}

// SortWhitelist 声明可排序键 → SQL 片段。模板中用 {{order .sort}} 取。
func SortWhitelist(m map[string]string) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		for k, v := range m {
			d.whitelist[k] = v
		}
		return nil
	})
}

// MaxRows 是本 DataSet 单次查询返回的最大行数。
func MaxRows(n int) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		if n <= 0 {
			return fmt.Errorf("%w: MaxRows 必须 > 0", ErrConfig)
		}
		d.maxRows = n
		return nil
	})
}

// Timeout 是该 DataSet 单次查询的默认超时（ctx 的 deadline 优先）。
func Timeout(dur time.Duration) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		if dur <= 0 {
			return fmt.Errorf("%w: Timeout 必须 > 0", ErrConfig)
		}
		d.timeout = dur
		return nil
	})
}

// Overrun 超过 MaxRows 时的行为：truncate（默认）或 error。
func Overrun(mode string) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		switch strings.ToLower(mode) {
		case "truncate", "":
			d.overflow = overflowTruncate
		case "error":
			d.overflow = overflowError
		default:
			return fmt.Errorf("%w: Overrun 只支持 truncate|error", ErrConfig)
		}
		return nil
	})
}

// StrictParams 开启严格参数模式（仅 SQL）：传入未在「占位符 ∪ 声明」中的参数会报 ErrParamUnknown。
func StrictParams() DataSetOption {
	return dsOptFunc(func(d *dsDef) error { d.strict = true; return nil })
}

// Pagination 设置 HTTP 分页策略。
func Pagination(p Pager) DataSetOption {
	return dsOptFunc(func(d *dsDef) error { d.pager = p; return nil })
}

// ============================ 参数（可选声明） ============================

// ParamOption 是参数约束的附加选项。
type ParamOption func(*paramDecl) error

// Required 标记参数必填。
func Required() ParamOption {
	return func(p *paramDecl) error { p.required = true; return nil }
}

// Default 设置默认值（未传时自动填充）。
func Default(v any) ParamOption {
	return func(p *paramDecl) error { p.def, p.hasDef = v, true; return nil }
}

// Enum 限制字符串取值。
func Enum(vals ...string) ParamOption {
	return func(p *paramDecl) error { p.enum = vals; return nil }
}

// Min 数值下限。
func Min(f float64) ParamOption {
	return func(p *paramDecl) error { p.min = &f; return nil }
}

// Max 数值上限。
func Max(f float64) ParamOption {
	return func(p *paramDecl) error { p.max = &f; return nil }
}

// OptParam 可选地声明一个参数，用于校验 / 默认值 / 类型转换。
// 不声明参数也能用——SQL 中的 :name 会被自动发现。
func OptParam(name string, k Kind, opts ...ParamOption) DataSetOption {
	return dsOptFunc(func(d *dsDef) error {
		decl := &paramDecl{kind: k}
		for _, o := range opts {
			if o == nil {
				continue
			}
			if err := o(decl); err != nil {
				return err
			}
		}
		d.decls[name] = decl
		return nil
	})
}

// ============================ 编译 ============================

func (d *dsDef) compile() error {
	if d.name == "" {
		return fmt.Errorf("%w: DataSet 名字为空", ErrConfig)
	}
	if d.source == "" {
		return fmt.Errorf("%w: DataSet %q 未指定 source", ErrConfig, d.name)
	}
	if len(d.cols) == 0 {
		return fmt.Errorf("%w: DataSet %q 必须声明 Columns", ErrConfig, d.name)
	}
	seen := make(map[string]bool, len(d.cols))
	d.colNames = d.colNames[:0]
	for i := range d.cols {
		c := &d.cols[i]
		if c.Name == "" {
			return fmt.Errorf("%w: DataSet %q 第 %d 列没有名字", ErrConfig, d.name, i+1)
		}
		if seen[c.Name] {
			return fmt.Errorf("%w: DataSet %q 列名重复: %s", ErrConfig, d.name, c.Name)
		}
		seen[c.Name] = true
		if c.Path == "" {
			c.Path = c.Name
		}
		d.colNames = append(d.colNames, c.Name)
	}

	switch d.kind {
	case kindSQL:
		if strings.TrimSpace(d.sqlText) == "" {
			return fmt.Errorf("%w: DataSet %q SQL 为空", ErrConfig, d.name)
		}
		t, err := compileSQLTemplate(d.name, d.sqlText, d.whitelist)
		if err != nil {
			return fmt.Errorf("dataset %s: %w", d.name, err)
		}
		d.tmpl = t
	case kindHTTP:
		if d.path == "" {
			return fmt.Errorf("%w: DataSet %q HTTP path 为空", ErrConfig, d.name)
		}
		if d.queryTpl != "" {
			if err := validateQueryTpl(d.queryTpl); err != nil {
				return fmt.Errorf("dataset %s: %w", d.name, err)
			}
		}
	default:
		return fmt.Errorf("%w: DataSet %q 没有取数定义（SQL 或 Endpoint）", ErrConfig, d.name)
	}

	for name, decl := range d.decls {
		if name == "" {
			return fmt.Errorf("%w: DataSet %q 参数名为空", ErrConfig, d.name)
		}
		if decl.required && decl.hasDef {
			return fmt.Errorf("%w: DataSet %q 参数 %s 既是必填又有默认值", ErrConfig, d.name, name)
		}
	}
	return nil
}

// ============================ 参数准备与校验 ============================

// prepare 应用默认值并做声明级校验，返回副本与生效参数名（已排序，供 hook 用）。
func (d *dsDef) prepare(p Params) (Params, []string, error) {
	if p == nil {
		p = Params{}
	}
	eff := make(Params, len(p)+len(d.decls))
	for k, v := range p {
		eff[k] = v
	}
	for name, decl := range d.decls {
		v, ok := eff[name]
		if !ok || v == nil {
			if decl.hasDef {
				eff[name] = decl.def
				v = decl.def
				ok = true
			} else if decl.required {
				return nil, nil, errfWrap(ErrParamMissing, "query", d.name, "",
					"必填参数 %s 未提供", name)
			}
		}
		if !ok || v == nil {
			continue
		}
		if err := validateValue(d.name, name, v, decl); err != nil {
			return nil, nil, err
		}
	}
	names := make([]string, 0, len(eff))
	for k, v := range eff {
		if v != nil {
			names = append(names, k)
		}
	}
	return eff, names, nil
}

func validateValue(dataset, name string, v any, decl *paramDecl) error {
	if len(decl.enum) > 0 {
		s, _ := toString(v)
		ss, _ := s.(string)
		found := false
		for _, e := range decl.enum {
			if e == ss {
				found = true
				break
			}
		}
		if !found {
			return errfWrap(ErrParamInvalid, "query", dataset, "",
				"参数 %s=%q 不在允许值 %v 中", name, ss, decl.enum)
		}
	}
	if decl.min != nil || decl.max != nil {
		f, err := toFloat64(v)
		if err != nil {
			return errfWrap(ErrParamInvalid, "query", dataset, "", "参数 %s 需要数值: %v", name, err)
		}
		fv := f.(float64)
		if decl.min != nil && fv < *decl.min {
			return errfWrap(ErrParamInvalid, "query", dataset, "", "参数 %s=%v 小于下限 %v", name, fv, *decl.min)
		}
		if decl.max != nil && fv > *decl.max {
			return errfWrap(ErrParamInvalid, "query", dataset, "", "参数 %s=%v 超过上限 %v", name, fv, *decl.max)
		}
	}
	return nil
}

// ============================ SQL 构建 ============================

// buildSQL 渲染模板 → 扫描占位符 → 绑定参数。
func (d *dsDef) buildSQL(p Params) (query string, args []any, effective []string, err error) {
	eff, effective, err := d.prepare(p)
	if err != nil {
		return "", nil, nil, err
	}
	text, err := d.tmpl.render(eff)
	if err != nil {
		return "", nil, nil, errf(ErrParamInvalid, "query", d.name, d.source, err)
	}
	text = strings.TrimSpace(text)
	segs := splitPlaceholders(text)

	if d.strict {
		allowed := make(map[string]bool, len(d.decls))
		for k := range d.decls {
			allowed[k] = true
		}
		for _, s := range segs {
			if s.name != "" {
				allowed[s.name] = true
			}
		}
		for k := range eff {
			if !allowed[k] {
				return "", nil, nil, errfWrap(ErrParamUnknown, "query", d.name, d.source,
					"严格模式下不允许未知参数 %q", k)
			}
		}
	}

	query, args, err = bindSQL(segs, eff, d.name)
	if err != nil {
		return "", nil, nil, err
	}
	return query, args, effective, nil
}

// ============================ Snapshot DTO ============================

// DataSetInfo 是 Snapshot 中单个 DataSet 的可读描述（脱敏）。
type DataSetInfo struct {
	Name     string   `json:"name"`
	Source   string   `json:"source"`
	Kind     string   `json:"kind"`
	Params   []string `json:"params"`   // 自动发现的占位符 + 声明的参数
	Declared []string `json:"declared"` // 显式 OptParam 的
	Columns  []string `json:"columns"`
	MaxRows  int      `json:"max_rows"`
	Timeout  string   `json:"timeout"`
	Strict   bool     `json:"strict"`
	Pager    string   `json:"pager,omitempty"`
	SQL      string   `json:"sql,omitempty"`
	Path     string   `json:"path,omitempty"`
	QueryTpl string   `json:"query_tpl,omitempty"`
	Records  string   `json:"records_path,omitempty"`
	Rev      int64    `json:"rev"`
}

func (d *dsDef) info(rev int64) DataSetInfo {
	params := map[string]bool{}
	for k := range d.decls {
		params[k] = true
	}
	if d.kind == kindSQL && d.sqlText != "" {
		// 用一份「全键模板」渲染出所有占位符：这里直接扫原文，{{if}} 里的也算
		for _, s := range splitPlaceholders(d.sqlText) {
			if s.name != "" {
				params[s.name] = true
			}
		}
	}
	if d.kind == kindHTTP {
		for _, n := range queryTplNames(d.queryTpl) {
			params[n] = true
		}
	}
	declared := make([]string, 0, len(d.decls))
	for k := range d.decls {
		declared = append(declared, k)
	}
	sortStrings(declared)
	ps := make([]string, 0, len(params))
	for k := range params {
		ps = append(ps, k)
	}
	sortStrings(ps)
	return DataSetInfo{
		Name:     d.name,
		Source:   d.source,
		Kind:     d.kind.String(),
		Params:   ps,
		Declared: declared,
		Columns:  append([]string(nil), d.colNames...),
		MaxRows:  d.maxRows,
		Timeout:  d.timeout.String(),
		Strict:   d.strict,
		Pager:    d.pager.String(),
		SQL:      d.sqlText,
		Path:     d.path,
		QueryTpl: d.queryTpl,
		Records:  d.recordsPath,
		Rev:      rev,
	}
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

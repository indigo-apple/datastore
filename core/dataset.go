package core

import (
	"fmt"
	"strings"
	"time"
)

// ParamDecl 是「可选声明」的参数约束。参数本身不需要声明。
type ParamDecl struct {
	Kind     Kind
	Required bool
	Default  any
	HasDef   bool
	Enum     []string
	Min      *float64
	Max      *float64
}

// OverflowMode 超过 MaxRows 时的行为。
type OverflowMode int

const (
	OverflowTruncate OverflowMode = iota
	OverflowError
)

// DataSet 是一个查询对象的完整定义（编译前后都用这个结构）。
//
// 字段导出是为了让 sources/* 里的驱动能读到取数所需的一切；
// 业务侧通常用 datastore 包的 SQL / Endpoint / Columns 等选项来构造，不直接改字段。
type DataSet struct {
	Name   string
	Source string
	Kind   QueryKind

	// SQL
	SQLText   string
	Whitelist map[string]string
	tmpl      *SQLTemplate

	// HTTP
	Method      string
	Path        string
	QueryTpl    string
	RecordsPath string
	// ResponseFields 从响应根（记录数组之外）提取任意字段，合并进查询响应 data。
	ResponseFields map[string]string
	// RawResponse 为 true 时查询返回整份上游 JSON（透传模式），不按 records_path 打散成行。
	RawResponse bool

	Cols     []Column
	colNames []string
	MaxRows  int
	Timeout  time.Duration
	Strict   bool
	Overflow OverflowMode
	Decls    map[string]*ParamDecl
	Pager    Pager
	// Nest 非空时，游标吐的是折叠后的嵌套行（见 nest.go）。
	Nest *NestSpec
	// Paging 非零时，SQL 查询带分页与总数统计（见 sqlpaging.go）。
	Paging SQLPaging
	// OutputNames 重命名查询响应里的分页字段（规范名 → 自定义输出名）；为空用默认名。
	OutputNames map[string]string
}

// NewDataSet 构造一个带默认值的 DataSet。
func NewDataSet(name string) *DataSet {
	return &DataSet{
		Name:      name,
		Method:    "GET",
		MaxRows:   10000,
		Timeout:   10 * time.Second,
		Decls:     map[string]*ParamDecl{},
		Overflow:  OverflowTruncate,
		Whitelist: map[string]string{},
	}
}

// ColNames 返回列名（按声明顺序）。
func (d *DataSet) ColNames() []string { return d.colNames }

// Compile 校验定义并编译模板。Apply 时对每个 DataSet 调用一次。
func (d *DataSet) Compile() error {
	if d.Name == "" {
		return fmt.Errorf("%w: DataSet 名字为空", ErrConfig)
	}
	if d.Source == "" {
		return fmt.Errorf("%w: DataSet %q 未指定 source", ErrConfig, d.Name)
	}
	// 透传响应模式不需要列（结果就是整份上游 JSON）
	if len(d.Cols) == 0 && !(d.Kind == HTTPQuery && d.RawResponse) {
		return fmt.Errorf("%w: DataSet %q 必须声明 Columns", ErrConfig, d.Name)
	}
	seen := make(map[string]bool, len(d.Cols))
	d.colNames = d.colNames[:0]
	for i := range d.Cols {
		c := &d.Cols[i]
		if c.Name == "" {
			return fmt.Errorf("%w: DataSet %q 第 %d 列没有名字", ErrConfig, d.Name, i+1)
		}
		if seen[c.Name] {
			return fmt.Errorf("%w: DataSet %q 列名重复: %s", ErrConfig, d.Name, c.Name)
		}
		seen[c.Name] = true
		if c.Path == "" {
			c.Path = c.Name
		}
		d.colNames = append(d.colNames, c.Name)
	}

	switch d.Kind {
	case SQLQuery:
		if strings.TrimSpace(d.SQLText) == "" {
			return fmt.Errorf("%w: DataSet %q SQL 为空", ErrConfig, d.Name)
		}
		t, err := CompileSQLTemplate(d.Name, d.SQLText, d.Whitelist)
		if err != nil {
			return fmt.Errorf("dataset %s: %w", d.Name, err)
		}
		d.tmpl = t
		// mode=auto 时引擎自己会加 LIMIT，用户再写一个就是双重分页，
		// 而且计数只会切掉外层、内层的 LIMIT 仍会把总数截断——属于配置冲突，报错。
		if d.Paging.Mode == PagingAuto && hasTrailingLimit(d.SQLText) {
			return fmt.Errorf("%w: dataset %q 声明了 paging.mode=auto，但 SQL 自己已经带了 LIMIT；"+
				"要么删掉 SQL 里的 LIMIT，要么把 mode 改成 sql 自己写", ErrConfig, d.Name)
		}
		if d.Paging.Count == CountSQL {
			ct, err := CompileSQLTemplate(d.Name+"#count", d.Paging.CountSQL, d.Whitelist)
			if err != nil {
				return fmt.Errorf("dataset %s 的 count_sql: %w", d.Name, err)
			}
			d.Paging.countTmpl = ct
		}
	case HTTPQuery:
		if d.Path == "" {
			return fmt.Errorf("%w: DataSet %q HTTP path 为空", ErrConfig, d.Name)
		}
		for k := range d.ResponseFields {
			if k == "rows" || k == "truncated" {
				return fmt.Errorf("%w: DataSet %q response_fields 不能使用保留字段 %q", ErrConfig, d.Name, k)
			}
		}
		if d.RawResponse && d.Nest != nil {
			return fmt.Errorf("%w: DataSet %q raw_response 透传模式不能同时声明 nest", ErrConfig, d.Name)
		}
		if d.QueryTpl != "" {
			if err := ValidateQueryTpl(d.QueryTpl); err != nil {
				return fmt.Errorf("dataset %s: %w", d.Name, err)
			}
		}
	default:
		return fmt.Errorf("%w: DataSet %q 没有取数定义（SQL 或 Endpoint）", ErrConfig, d.Name)
	}

	if err := d.Paging.Spec().Validate(d.Name, d.Source, d.Kind, d.Nest); err != nil {
		return err
	}
	for name, decl := range d.Decls {
		if name == "" {
			return fmt.Errorf("%w: DataSet %q 参数名为空", ErrConfig, d.Name)
		}
		if decl.Required && decl.HasDef {
			return fmt.Errorf("%w: DataSet %q 参数 %s 既是必填又有默认值", ErrConfig, d.Name, name)
		}
	}
	return nil
}

// ============================ 参数准备与校验 ============================

// Prepare 应用默认值并做声明级校验，返回副本与生效参数名（已排序，供 hook 用）。
func (d *DataSet) Prepare(p Params) (Params, []string, error) {
	if p == nil {
		p = Params{}
	}
	eff := make(Params, len(p)+len(d.Decls))
	for k, v := range p {
		eff[k] = v
	}
	for name, decl := range d.Decls {
		v, ok := eff[name]
		if !ok || v == nil {
			if decl.HasDef {
				eff[name] = decl.Default
				v = decl.Default
				ok = true
			} else if decl.Required {
				return nil, nil, ErrfWrap(ErrParamMissing, "query", d.Name, "",
					"必填参数 %s 未提供", name)
			}
		}
		if !ok || v == nil {
			continue
		}
		if err := validateValue(d.Name, name, v, decl); err != nil {
			return nil, nil, err
		}
		// 按声明类型归一化数值 / 布尔参数：JSON 里 5 会解成 float64，
		// 直接塞给 MySQL 的 LIMIT ? 会被驱动拒绝（Incorrect arguments）。
		if cv, ok := coerceParamValue(v, decl.Kind); ok {
			eff[name] = cv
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

func validateValue(dataset, name string, v any, decl *ParamDecl) error {
	if len(decl.Enum) > 0 {
		s, _ := toString(v)
		ss, _ := s.(string)
		found := false
		for _, e := range decl.Enum {
			if e == ss {
				found = true
				break
			}
		}
		if !found {
			return ErrfWrap(ErrParamInvalid, "query", dataset, "",
				"参数 %s=%q 不在允许值 %v 中", name, ss, decl.Enum)
		}
	}
	if decl.Min != nil || decl.Max != nil {
		f, err := toFloat64(v)
		if err != nil {
			return ErrfWrap(ErrParamInvalid, "query", dataset, "", "参数 %s 需要数值: %v", name, err)
		}
		fv := f.(float64)
		if decl.Min != nil && fv < *decl.Min {
			return ErrfWrap(ErrParamInvalid, "query", dataset, "", "参数 %s=%v 小于下限 %v", name, fv, *decl.Min)
		}
		if decl.Max != nil && fv > *decl.Max {
			return ErrfWrap(ErrParamInvalid, "query", dataset, "", "参数 %s=%v 超过上限 %v", name, fv, *decl.Max)
		}
	}
	return nil
}

// ============================ SQL 构建 ============================

// BuildSQL 渲染模板 → 扫描占位符 → 绑定参数（? 风格，MySQL / ClickHouse）。
func (d *DataSet) BuildSQL(p Params) (query string, args []any, effective []string, err error) {
	return d.BuildSQLStyle(p, QuestionStyle)
}

// BuildSQLStyle 同 BuildSQL，但按数据源方言决定占位符写法（PostgreSQL 用 $N）。
// 由 sources/* 的驱动按自己的方言调用，业务侧通常不用关心。
func (d *DataSet) BuildSQLStyle(p Params, style PlaceholderStyle) (query string, args []any, effective []string, err error) {
	eff, effective, err := d.Prepare(p)
	if err != nil {
		return "", nil, nil, err
	}
	// 分页参数注入：必须在渲染前写进 eff，否则 {{if hasKey . "limit"}} 判断不到。
	// 注意 count 查询走的是 BuildCountSQLStyle，那里会把顶层 LIMIT 子句整段切掉。
	if d.Paging.Mode != PagingOff {
		d.Paging.Inject(eff)
		effective = nonNilKeys(eff)
	}
	text, err := d.tmpl.Render(eff)
	if err != nil {
		return "", nil, nil, Errf(ErrParamInvalid, "query", d.Name, d.Source, err)
	}
	text = strings.TrimSpace(text)
	if d.Paging.Mode == PagingAuto {
		if d.Paging.Unit == PagingGroup {
			text = groupPagedSQL(text, d.Nest.Key, d.Paging)
		} else {
			text = autoPagedSQL(text, d.Paging)
		}
	}
	segs := SplitPlaceholders(text)

	if d.Strict {
		allowed := make(map[string]bool, len(d.Decls))
		for k := range d.Decls {
			allowed[k] = true
		}
		for _, s := range segs {
			if s.Name != "" {
				allowed[s.Name] = true
			}
		}
		// 分页参数是引擎自己注入的，不该被严格模式当成「未知参数」拦下。
		if d.Paging.Mode != PagingOff {
			allowed[d.Paging.LimitParamName()] = true
			allowed[d.Paging.OffsetParamName()] = true
			if d.Paging.PageParam != "" {
				allowed[d.Paging.PageParam] = true
			}
		}
		for k := range eff {
			if !allowed[k] {
				return "", nil, nil, ErrfWrap(ErrParamUnknown, "query", d.Name, d.Source,
					"严格模式下不允许未知参数 %q", k)
			}
		}
	}

	query, args, err = BindSQLStyle(segs, eff, d.Name, style)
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
	Paging   string   `json:"paging,omitempty"`
	SQL      string   `json:"sql,omitempty"`
	Path     string   `json:"path,omitempty"`
	QueryTpl string   `json:"query_tpl,omitempty"`
	Records  string   `json:"records_path,omitempty"`
	Rev      int64    `json:"rev"`
}

// Info 生成 Snapshot 用的只读描述。
func (d *DataSet) Info(rev int64) DataSetInfo {
	params := map[string]bool{}
	for k := range d.Decls {
		params[k] = true
	}
	if d.Kind == SQLQuery && d.SQLText != "" {
		// 这里直接扫原文，{{if}} 里的占位符也算进去
		for _, s := range SplitPlaceholders(d.SQLText) {
			if s.Name != "" {
				params[s.Name] = true
			}
		}
	}
	if d.Kind == HTTPQuery {
		for _, n := range QueryTplNames(d.QueryTpl) {
			params[n] = true
		}
	}
	declared := make([]string, 0, len(d.Decls))
	for k := range d.Decls {
		declared = append(declared, k)
	}
	SortStrings(declared)
	ps := make([]string, 0, len(params))
	for k := range params {
		ps = append(ps, k)
	}
	SortStrings(ps)
	return DataSetInfo{
		Name:     d.Name,
		Source:   d.Source,
		Kind:     d.Kind.String(),
		Params:   ps,
		Declared: declared,
		Columns:  append([]string(nil), d.colNames...),
		MaxRows:  d.MaxRows,
		Timeout:  d.Timeout.String(),
		Strict:   d.Strict,
		Pager:    d.Pager.String(),
		Paging:   pagingDesc(d.Paging),
		SQL:      d.SQLText,
		Path:     d.Path,
		QueryTpl: d.QueryTpl,
		Records:  d.RecordsPath,
		Rev:      rev,
	}
}

// Spec 把运行中的 DataSet 导出成 DataSetSpec。
func (d *DataSet) Spec() DataSetSpec {
	out := DataSetSpec{
		Name:    d.Name,
		Source:  d.Source,
		Kind:    d.Kind.String(),
		MaxRows: d.MaxRows,
		Timeout: d.Timeout.String(),
	}
	if d.Overflow == OverflowError {
		out.Overrun = "error"
	}
	switch d.Kind {
	case SQLQuery:
		out.SQL = d.SQLText
		out.StrictParams = d.Strict
		if len(d.Whitelist) > 0 {
			out.SortWhitelist = make(map[string]string, len(d.Whitelist))
			for k, v := range d.Whitelist {
				out.SortWhitelist[k] = v
			}
		}
	case HTTPQuery:
		out.Method = d.Method
		out.Path = d.Path
		out.QueryTpl = d.QueryTpl
		out.RecordsPath = d.RecordsPath
		out.RawResponse = d.RawResponse
		if len(d.ResponseFields) > 0 {
			out.ResponseFields = make(map[string]string, len(d.ResponseFields))
			for k, v := range d.ResponseFields {
				out.ResponseFields[k] = v
			}
		}
		out.Pager = d.Pager.Spec()
	}
	for _, c := range d.Cols {
		cs := ColumnSpec{Name: c.Name, Kind: c.Kind.String()}
		if c.Path != "" && c.Path != c.Name {
			cs.Path = c.Path
		}
		out.Columns = append(out.Columns, cs)
	}
	out.Nest = d.Nest
	out.Paging = d.Paging.Spec()
	if len(d.OutputNames) > 0 {
		out.OutputNames = make(map[string]string, len(d.OutputNames))
		for k, v := range d.OutputNames {
			out.OutputNames[k] = v
		}
	}
	names := make([]string, 0, len(d.Decls))
	for n := range d.Decls {
		names = append(names, n)
	}
	SortStrings(names)
	for _, n := range names {
		decl := d.Decls[n]
		ps := ParamSpec{Name: n}
		if decl.Kind != Any {
			ps.Kind = decl.Kind.String()
		}
		ps.Required = decl.Required
		if decl.HasDef {
			ps.Default = decl.Default
		}
		if len(decl.Enum) > 0 {
			ps.Enum = append([]string(nil), decl.Enum...)
		}
		if decl.Min != nil {
			v := *decl.Min
			ps.Min = &v
		}
		if decl.Max != nil {
			v := *decl.Max
			ps.Max = &v
		}
		out.Params = append(out.Params, ps)
	}
	return out
}

// pagingDesc 生成分页的可读描述，如 "auto/count=auto limit<=500"。
func pagingDesc(p SQLPaging) string {
	if p.IsZero() {
		return ""
	}
	parts := []string{p.Mode.String()}
	if p.Count != CountOff {
		parts = append(parts, "count="+p.Count.String())
	}
	max := p.MaxLimit
	if max <= 0 {
		max = DefaultMaxLimit
	}
	parts = append(parts, fmt.Sprintf("limit<=%d", max))
	return strings.Join(parts, " ")
}

// SortStrings 插入排序（小切片，避免再引 sort）。
func SortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// coerceParamValue 按声明的参数类型归一化取值。
//
// 只处理数值与布尔：JSON 请求体里的数字都会解成 float64，而 MySQL 驱动
// 要求 LIMIT ? 这类位置的参数是整型，否则报 Incorrect arguments。
// 字符串 / 时间 / decimal 保持原样，避免改变已有的日期字符串比较语义。
func coerceParamValue(v any, k Kind) (any, bool) {
	switch k {
	case Int64:
		cv, err := toInt64(v)
		if err != nil {
			return nil, false
		}
		return cv, true
	case Float64:
		cv, err := toFloat64(v)
		if err != nil {
			return nil, false
		}
		return cv, true
	case Bool:
		cv, err := toBool(v)
		if err != nil {
			return nil, false
		}
		return cv, true
	}
	return nil, false
}

// ============================ 分页与计数 SQL ============================

// BuildCountSQLStyle 构建总数查询（未声明 count 时返回空串）。
//
// 语义：**total = 这条 SQL 在去掉分页子句后命中的行数**，与「当前页有几行」无关。
//
// 做法：先按正常参数渲染 SQL（这样 {{if hasKey . "limit"}} 之类的模板照常展开），
// 再用 StripLimitClause 把顶层的 LIMIT/OFFSET/FETCH 整段切掉，最后包一层 count(*)。
// 这样三种写法都能数对：
//
//	LIMIT :limit OFFSET :offset                     （参数化，最自然）
//	{{if hasKey . "limit"}} LIMIT .. {{end}}        （可选分页）
//	LIMIT 10                                        （写死数字）
//
// 参数仍走 CountParams（limit=BIGINT 上限、offset=0）：切掉子句后若 SQL 别处
// （如 WHERE 条件）还引用了同名参数，仍能绑上值，不会出现「占位符缺失」。
func (d *DataSet) BuildCountSQLStyle(p Params, style PlaceholderStyle) (string, []any, error) {
	if d.Paging.Count == CountOff {
		return "", nil, nil
	}
	eff, _, err := d.Prepare(p)
	if err != nil {
		return "", nil, err
	}
	eff = d.Paging.CountParams(eff)

	var text string
	switch d.Paging.Count {
	case CountSQL:
		if d.Paging.countTmpl == nil {
			return "", nil, Errf(ErrConfig, "query", d.Name, d.Source, fmt.Errorf("count_sql 未编译"))
		}
		text, err = d.Paging.countTmpl.Render(eff)
	default: // CountAuto
		text, err = d.tmpl.Render(eff)
		if err == nil {
			// 关键一步：切掉顶层分页子句，count 才是「命中行数」而不是「本页行数」。
			text = StripLimitClause(strings.TrimSpace(text))
			if d.Paging.Unit == PagingGroup {
				text = groupCountSQL(text, d.Nest.Key)
			} else {
				text = countAutoSQL(text)
			}
		}
	}
	if err != nil {
		return "", nil, Errf(ErrParamInvalid, "query", d.Name, d.Source, err)
	}
	segs := SplitPlaceholders(strings.TrimSpace(text))
	return BindSQLStyle(segs, eff, d.Name+"#count", style)
}

// ResolvePaging 返回本次入参实际生效的 limit / offset。
func (d *DataSet) ResolvePaging(p Params) (limit, offset int) {
	return d.Paging.Resolve(p)
}

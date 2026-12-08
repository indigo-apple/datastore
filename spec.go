package datastore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
)

// ============================ 配置模型（JSON） ============================
//
// 这一层把「配置即代码」里的 Source / DataSet 描述成可 JSON 序列化的结构，
// 让配置可以从 HTTP 请求体、数据库、配置中心等任意来源加载：
//
//	var sp datastore.Spec
//	json.Unmarshal(body, &sp)
//	rev, err := eng.ApplySpec(sp, datastore.ApplyMerge)
//
// 反向：eng.Export() 把当前生效配置导出成同一结构（密钥默认脱敏）。

// Spec 是一整套配置：若干数据源 + 若干查询对象。
type Spec struct {
	Sources  []SourceSpec  `json:"sources,omitempty"`
	DataSets []DataSetSpec `json:"datasets,omitempty"`
}

// SourceSpec 描述一个数据源连接。
//
//	mysql: name/type/dsn [+ pool/conn_max_life/check_conn]
//	http : name/type/base_url [+ bearer/headers/pass_through_query/qps/max_retries/retry_base/client_timeout]
type SourceSpec struct {
	Name string `json:"name"`
	Type string `json:"type"` // mysql | http

	// mysql
	DSN         string `json:"dsn,omitempty"` // user:pass@tcp(host:3306)/db?charset=utf8mb4
	Pool        int    `json:"pool,omitempty"`
	ConnMaxLife string `json:"conn_max_life,omitempty"` // 如 "30m"
	CheckConn   bool   `json:"check_conn,omitempty"`

	// http
	BaseURL          string            `json:"base_url,omitempty"`
	Bearer           string            `json:"bearer,omitempty"`
	Headers          map[string]string `json:"headers,omitempty"`
	PassThroughQuery bool              `json:"pass_through_query,omitempty"`
	QPS              float64           `json:"qps,omitempty"`
	MaxRetries       *int              `json:"max_retries,omitempty"`
	RetryBase        string            `json:"retry_base,omitempty"`
	ClientTimeout    string            `json:"client_timeout,omitempty"`

	// SecretsMasked 为 true 表示本结构来自 Export()，敏感字段已被替换成 "***"，
	// 不能直接再次用于 ApplySpec。
	SecretsMasked bool `json:"secrets_masked,omitempty"`
}

// ColumnSpec 声明一列结果字段。
type ColumnSpec struct {
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"` // any|string|int64|float64|bool|time|decimal|json
	Path string `json:"path,omitempty"` // 仅 HTTP：JSON 取值路径 a.b.0.c
}

// ParamSpec 可选地声明一个查询参数（不声明也能用，SQL 中 :name 会自动发现）。
type ParamSpec struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind,omitempty"`
	Required bool     `json:"required,omitempty"`
	Default  any      `json:"default,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
}

// PagerSpec 描述 HTTP 分页策略。
type PagerSpec struct {
	Mode        string `json:"mode"` // cursor|offset|page
	CursorField string `json:"cursor_field,omitempty"`
	CursorParam string `json:"cursor_param,omitempty"`
	OffsetParam string `json:"offset_param,omitempty"`
	PageParam   string `json:"page_param,omitempty"`
	LimitParam  string `json:"limit_param,omitempty"`
	MaxPages    int    `json:"max_pages,omitempty"`
}

// DataSetSpec 描述一个查询对象。
type DataSetSpec struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Kind   string `json:"kind,omitempty"` // sql|http，留空则按 sql/path 推断

	// SQL
	SQL           string            `json:"sql,omitempty"`
	SortWhitelist map[string]string `json:"sort_whitelist,omitempty"`
	StrictParams  bool              `json:"strict_params,omitempty"`

	// HTTP
	Method      string     `json:"method,omitempty"`
	Path        string     `json:"path,omitempty"`
	QueryTpl    string     `json:"query_tpl,omitempty"`
	RecordsPath string     `json:"records_path,omitempty"`
	Pager       *PagerSpec `json:"pager,omitempty"`

	// 通用
	Columns []ColumnSpec `json:"columns"`
	Params  []ParamSpec  `json:"params,omitempty"`
	MaxRows int          `json:"max_rows,omitempty"`
	Timeout string       `json:"timeout,omitempty"` // 如 "10s"
	Overrun string       `json:"overrun,omitempty"` // truncate|error
}

// ApplyMode 决定 ApplySpec 是「增改」还是「整份替换」。
type ApplyMode int

const (
	// ApplyMerge 只增改 Spec 中列出的 Source / DataSet，未列出的保持不动（默认）。
	ApplyMerge ApplyMode = iota
	// ApplyReplace 以 Spec 为准做整份替换：未列出的会被删除。
	ApplyReplace
)

func (m ApplyMode) String() string {
	if m == ApplyReplace {
		return "replace"
	}
	return "merge"
}

// ParseApplyMode 解析 ?mode=merge|replace，空值默认为 merge。
func ParseApplyMode(s string) (ApplyMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "merge":
		return ApplyMerge, nil
	case "replace":
		return ApplyReplace, nil
	}
	return ApplyMerge, errfWrap(ErrConfig, "spec", "", "", "未知的 mode %q（merge|replace）", s)
}

// ParseSpec 解析并校验一份 JSON 配置。拒绝未知字段，避免拼错字段被静默忽略。
func ParseSpec(data []byte) (Spec, error) {
	var sp Spec
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		return Spec{}, errfWrap(ErrConfig, "spec", "", "", "解析配置 JSON 失败: %v", err)
	}
	if err := sp.Validate(); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

// Validate 做静态校验（不看引擎现状）：名称非空且唯一、必填字段存在、类型合法。
func (s Spec) Validate() error {
	seen := map[string]bool{}
	for i, src := range s.Sources {
		if strings.TrimSpace(src.Name) == "" {
			return errfWrap(ErrConfig, "spec", "", "", "第 %d 个 source 没有 name", i+1)
		}
		if seen[src.Name] {
			return errfWrap(ErrConfig, "spec", "", src.Name, "source 名字重复")
		}
		seen[src.Name] = true
		if err := src.validate(); err != nil {
			return err
		}
	}
	dseen := map[string]bool{}
	for i, d := range s.DataSets {
		if strings.TrimSpace(d.Name) == "" {
			return errfWrap(ErrConfig, "spec", "", "", "第 %d 个 dataset 没有 name", i+1)
		}
		if dseen[d.Name] {
			return errfWrap(ErrConfig, "spec", d.Name, "", "dataset 名字重复")
		}
		dseen[d.Name] = true
		if err := d.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (s SourceSpec) validate() error {
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "":
		return errfWrap(ErrConfig, "spec", "", s.Name, "source 缺少 type（mysql|http）")
	case "mysql":
		if strings.TrimSpace(s.DSN) == "" {
			return errfWrap(ErrConfig, "spec", "", s.Name, "mysql source 缺少 dsn")
		}
		if s.Pool < 0 {
			return errfWrap(ErrConfig, "spec", "", s.Name, "pool 不能为负")
		}
		if _, err := optDuration(s.ConnMaxLife, "conn_max_life"); err != nil {
			return errfWrap(ErrConfig, "spec", "", s.Name, "%v", err)
		}
	case "http":
		if strings.TrimSpace(s.BaseURL) == "" {
			return errfWrap(ErrConfig, "spec", "", s.Name, "http source 缺少 base_url")
		}
		if s.QPS < 0 {
			return errfWrap(ErrConfig, "spec", "", s.Name, "qps 不能为负")
		}
		if _, err := optDuration(s.RetryBase, "retry_base"); err != nil {
			return errfWrap(ErrConfig, "spec", "", s.Name, "%v", err)
		}
		if _, err := optDuration(s.ClientTimeout, "client_timeout"); err != nil {
			return errfWrap(ErrConfig, "spec", "", s.Name, "%v", err)
		}
	default:
		return errfWrap(ErrConfig, "spec", "", s.Name, "不支持的 source type %q（mysql|http）", s.Type)
	}
	return nil
}

func (d DataSetSpec) validate() error {
	if strings.TrimSpace(d.Source) == "" {
		return errfWrap(ErrConfig, "spec", d.Name, "", "dataset 缺少 source")
	}
	if len(d.Columns) == 0 {
		return errfWrap(ErrConfig, "spec", d.Name, d.Source, "dataset 必须声明 columns")
	}
	colSeen := map[string]bool{}
	for i, c := range d.Columns {
		if strings.TrimSpace(c.Name) == "" {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "第 %d 列没有 name", i+1)
		}
		if colSeen[c.Name] {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "列名重复: %s", c.Name)
		}
		colSeen[c.Name] = true
		if _, err := parseKind(c.Kind); err != nil {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "列 %s: %v", c.Name, err)
		}
	}
	pSeen := map[string]bool{}
	for _, p := range d.Params {
		if strings.TrimSpace(p.Name) == "" {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "参数没有 name")
		}
		if pSeen[p.Name] {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "参数重复: %s", p.Name)
		}
		pSeen[p.Name] = true
		if _, err := parseKind(p.Kind); err != nil {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s: %v", p.Name, err)
		}
		if p.Required && p.Default != nil {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s 既是必填又有默认值", p.Name)
		}
		if p.Min != nil && p.Max != nil && *p.Min > *p.Max {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s 的 min > max", p.Name)
		}
	}
	if _, err := optDuration(d.Timeout, "timeout"); err != nil {
		return errfWrap(ErrConfig, "spec", d.Name, d.Source, "%v", err)
	}
	switch strings.ToLower(strings.TrimSpace(d.Overrun)) {
	case "", "truncate", "error":
	default:
		return errfWrap(ErrConfig, "spec", d.Name, d.Source, "overrun 只支持 truncate|error")
	}
	kind, err := d.dataSetKind()
	if err != nil {
		return errfWrap(ErrConfig, "spec", d.Name, d.Source, "%v", err)
	}
	switch kind {
	case kindSQL:
		if strings.TrimSpace(d.SQL) == "" {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "sql 类 dataset 缺少 sql")
		}
	case kindHTTP:
		if strings.TrimSpace(d.Path) == "" {
			return errfWrap(ErrConfig, "spec", d.Name, d.Source, "http 类 dataset 缺少 path")
		}
		if d.Pager != nil {
			if err := d.Pager.validate(); err != nil {
				return errfWrap(ErrConfig, "spec", d.Name, d.Source, "%v", err)
			}
		}
	}
	if d.MaxRows < 0 {
		return errfWrap(ErrConfig, "spec", d.Name, d.Source, "max_rows 不能为负")
	}
	return nil
}

func (p PagerSpec) validate() error {
	switch strings.ToLower(strings.TrimSpace(p.Mode)) {
	case "cursor":
		if p.CursorField == "" || p.CursorParam == "" {
			return errfWrap(ErrConfig, "spec", "", "", "cursor 分页需要 cursor_field 与 cursor_param")
		}
	case "offset":
		if p.OffsetParam == "" || p.LimitParam == "" {
			return errfWrap(ErrConfig, "spec", "", "", "offset 分页需要 offset_param 与 limit_param")
		}
	case "page":
		if p.PageParam == "" || p.LimitParam == "" {
			return errfWrap(ErrConfig, "spec", "", "", "page 分页需要 page_param 与 limit_param")
		}
	case "", "none":
	default:
		return errfWrap(ErrConfig, "spec", "", "", "pager.mode 只支持 cursor|offset|page")
	}
	if p.MaxPages < 0 {
		return errfWrap(ErrConfig, "spec", "", "", "pager.max_pages 不能为负")
	}
	return nil
}

// dataSetKind 决定 sql 还是 http。
func (d DataSetSpec) dataSetKind() (dsKind, error) {
	switch strings.ToLower(strings.TrimSpace(d.Kind)) {
	case "", "auto":
		if strings.TrimSpace(d.SQL) != "" {
			return kindSQL, nil
		}
		if strings.TrimSpace(d.Path) != "" {
			return kindHTTP, nil
		}
		return kindSQL, errfWrap(ErrConfig, "spec", "", "", "无法推断 kind，请显式给 sql 或 path")
	case "sql":
		return kindSQL, nil
	case "http", "rest", "endpoint":
		return kindHTTP, nil
	}
	return kindSQL, errfWrap(ErrConfig, "spec", "", "", "未知的 dataset kind %q（sql|http）", d.Kind)
}

// ============================ Spec → 运行时对象 ============================

// source 按 SourceSpec 构造数据源。
func (s SourceSpec) source() (Source, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "mysql":
		var opts []MySQLOption
		if s.Pool > 0 {
			opts = append(opts, Pool(s.Pool))
		}
		if d, _ := optDuration(s.ConnMaxLife, "conn_max_life"); d > 0 {
			opts = append(opts, ConnMaxLife(d))
		}
		if s.CheckConn {
			opts = append(opts, CheckConn(true))
		}
		return MySQL(s.DSN, opts...), nil
	default: // http
		var opts []HTTPOption
		if s.Bearer != "" {
			opts = append(opts, Bearer(s.Bearer))
		}
		for _, k := range sortedStringKeys(s.Headers) {
			opts = append(opts, Header(k, s.Headers[k]))
		}
		if s.PassThroughQuery {
			opts = append(opts, PassThroughQuery(true))
		}
		if s.QPS > 0 {
			opts = append(opts, QPS(s.QPS))
		}
		if s.MaxRetries != nil {
			opts = append(opts, MaxRetries(*s.MaxRetries))
		}
		if d, _ := optDuration(s.RetryBase, "retry_base"); d > 0 {
			opts = append(opts, RetryBase(d))
		}
		if d, _ := optDuration(s.ClientTimeout, "client_timeout"); d > 0 {
			opts = append(opts, HTTPClient(&http.Client{Timeout: d}))
		}
		src := HTTP(s.BaseURL, opts...)
		if hs, ok := src.(*httpSource); ok && hs.baseErr != nil {
			return nil, errfWrap(ErrConfig, "spec", "", s.Name, "%v", hs.baseErr)
		}
		return src, nil
	}
}

// options 把 DataSetSpec 展开成等价的 DataSetOption 列表。
func (d DataSetSpec) options() ([]DataSetOption, error) {
	if err := d.validate(); err != nil {
		return nil, err
	}
	kind, _ := d.dataSetKind()
	var opts []DataSetOption
	switch kind {
	case kindSQL:
		opts = append(opts, SQL(d.Source, d.SQL))
		if len(d.SortWhitelist) > 0 {
			opts = append(opts, SortWhitelist(d.SortWhitelist))
		}
		if d.StrictParams {
			opts = append(opts, StrictParams())
		}
	case kindHTTP:
		method := strings.TrimSpace(d.Method)
		if method == "" {
			method = "GET"
		}
		var eopts []EndpointOption
		if d.QueryTpl != "" {
			eopts = append(eopts, QueryTpl(d.QueryTpl))
		}
		if d.RecordsPath != "" {
			eopts = append(eopts, RecordsPath(d.RecordsPath))
		}
		opts = append(opts, Endpoint(d.Source, method, d.Path, eopts...))
		if d.Pager != nil {
			opts = append(opts, Pagination(d.Pager.pager()))
		}
	}

	cols := make([]Column, 0, len(d.Columns))
	for _, c := range d.Columns {
		k, err := parseKind(c.Kind)
		if err != nil {
			return nil, errfWrap(ErrConfig, "spec", d.Name, d.Source, "列 %s: %v", c.Name, err)
		}
		col := Col(c.Name, k)
		if c.Path != "" {
			col = col.At(c.Path)
		}
		cols = append(cols, col)
	}
	opts = append(opts, Columns(cols...))

	for _, p := range d.Params {
		k, err := parseKind(p.Kind)
		if err != nil {
			return nil, errfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s: %v", p.Name, err)
		}
		var popts []ParamOption
		if p.Required {
			popts = append(popts, Required())
		}
		if p.Default != nil {
			popts = append(popts, Default(p.Default))
		}
		if len(p.Enum) > 0 {
			popts = append(popts, Enum(p.Enum...))
		}
		if p.Min != nil {
			popts = append(popts, Min(*p.Min))
		}
		if p.Max != nil {
			popts = append(popts, Max(*p.Max))
		}
		opts = append(opts, OptParam(p.Name, k, popts...))
	}
	if d.MaxRows > 0 {
		opts = append(opts, MaxRows(d.MaxRows))
	}
	if t, _ := optDuration(d.Timeout, "timeout"); t > 0 {
		opts = append(opts, Timeout(t))
	}
	if strings.EqualFold(strings.TrimSpace(d.Overrun), "error") {
		opts = append(opts, Overrun("error"))
	}
	return opts, nil
}

// pager 构造 Pager。
func (p PagerSpec) pager() Pager {
	var pg Pager
	switch strings.ToLower(strings.TrimSpace(p.Mode)) {
	case "cursor":
		pg = CursorPagination(p.CursorField, p.CursorParam)
		pg.limitParam = p.LimitParam
	case "offset":
		pg = OffsetPagination(p.OffsetParam, p.LimitParam)
	case "page":
		pg = PagePagination(p.PageParam, p.LimitParam)
	default:
		return Pager{}
	}
	if p.MaxPages > 0 {
		pg = pg.MaxPages(p.MaxPages)
	}
	return pg
}

// ============================ Apply / Export ============================

// ApplySpec 用一份 JSON 配置原子地更新引擎。
//
//	mode=ApplyMerge   只增改列出的项，其余保留
//	mode=ApplyReplace 以 Spec 为准整份替换，未列出的删除
//
// 任何一项校验/编译失败都会整体回滚，旧配置继续服务；错误时返回当前生效的 rev。
func (e *Engine) ApplySpec(sp Spec, mode ApplyMode) (int64, error) {
	if err := sp.Validate(); err != nil {
		return e.Rev(), err
	}
	opts := make([]EngineOption, 0, len(sp.Sources)+len(sp.DataSets)+8)
	if mode == ApplyReplace {
		snap := e.Snapshot()
		keepSet := make(map[string]bool, len(sp.DataSets))
		for _, d := range sp.DataSets {
			keepSet[d.Name] = true
		}
		for _, di := range snap.DataSets {
			if !keepSet[di.Name] {
				opts = append(opts, RemoveDataSet(di.Name))
			}
		}
		keepSrc := make(map[string]bool, len(sp.Sources))
		for _, s := range sp.Sources {
			keepSrc[s.Name] = true
		}
		for _, si := range snap.Sources {
			if !keepSrc[si.Name] {
				opts = append(opts, RemoveSource(si.Name))
			}
		}
	}
	for _, s := range sp.Sources {
		src, err := s.source()
		if err != nil {
			return e.Rev(), err
		}
		opts = append(opts, WithSource(s.Name, src))
	}
	for _, d := range sp.DataSets {
		o, err := d.options()
		if err != nil {
			return e.Rev(), err
		}
		opts = append(opts, WithDataSet(d.Name, o...))
	}
	rev, err := e.Apply(opts...)
	if err != nil {
		return rev, err
	}
	stored := sp.clone()
	e.lastSpec.Store(&stored)
	return rev, nil
}

// ExportOption 控制 Export 的行为。
type ExportOption func(*exportCfg)

type exportCfg struct{ secrets bool }

// WithSecrets 让 Export 返回含明文密钥的原始配置。
// 仅当最近一次配置是通过 ApplySpec 应用时可用；否则自动退回脱敏版本。
// 请勿把该结果写日志或暴露给无权限的调用方。
func WithSecrets() ExportOption {
	return func(c *exportCfg) { c.secrets = true }
}

// Export 把当前生效配置导出为可 JSON 序列化的 Spec（默认脱敏）。
// 它只读、不修改引擎，可安全用于 GET /config 之类的查看接口。
func (e *Engine) Export(opts ...ExportOption) Spec {
	var cfg exportCfg
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if cfg.secrets {
		if sp := e.lastSpec.Load(); sp != nil {
			return sp.clone()
		}
	}
	rt := e.cur.Load()
	if rt == nil {
		return Spec{}
	}
	out := Spec{
		Sources:  make([]SourceSpec, 0, len(rt.sources)),
		DataSets: make([]DataSetSpec, 0, len(rt.sets)),
	}
	for name, ref := range rt.sources {
		ss := SourceSpec{Name: name, Type: ref.impl.Type(), SecretsMasked: true}
		if p, ok := ref.impl.(interface{ SpecMasked() SourceSpec }); ok {
			ss = p.SpecMasked()
			ss.Name = name
			ss.SecretsMasked = true
		}
		out.Sources = append(out.Sources, ss)
	}
	sort.Slice(out.Sources, func(i, j int) bool { return out.Sources[i].Name < out.Sources[j].Name })
	for _, d := range rt.sets {
		out.DataSets = append(out.DataSets, d.spec())
	}
	sort.Slice(out.DataSets, func(i, j int) bool { return out.DataSets[i].Name < out.DataSets[j].Name })
	return out
}

// SpecJSON 返回 Export 的 JSON 文本（缩进形式，便于人读与比对）。
func (e *Engine) SpecJSON(opts ...ExportOption) ([]byte, error) {
	return json.MarshalIndent(e.Export(opts...), "", "  ")
}

// clone 深拷贝 Spec（走 JSON，零手写）。
func (s Spec) clone() Spec {
	b, err := json.Marshal(s)
	if err != nil {
		return s
	}
	var out Spec
	if err := json.Unmarshal(b, &out); err != nil {
		return s
	}
	return out
}

// spec 把运行中的 dsDef 导出成 DataSetSpec。
func (d *dsDef) spec() DataSetSpec {
	out := DataSetSpec{
		Name:    d.name,
		Source:  d.source,
		Kind:    d.kind.String(),
		MaxRows: d.maxRows,
		Timeout: d.timeout.String(),
	}
	if d.overflow == overflowError {
		out.Overrun = "error"
	}
	switch d.kind {
	case kindSQL:
		out.SQL = d.sqlText
		out.StrictParams = d.strict
		if len(d.whitelist) > 0 {
			out.SortWhitelist = make(map[string]string, len(d.whitelist))
			for k, v := range d.whitelist {
				out.SortWhitelist[k] = v
			}
		}
	case kindHTTP:
		out.Method = d.method
		out.Path = d.path
		out.QueryTpl = d.queryTpl
		out.RecordsPath = d.recordsPath
		out.Pager = d.pager.spec()
	}
	for _, c := range d.cols {
		cs := ColumnSpec{Name: c.Name, Kind: c.Kind.String()}
		if c.Path != "" && c.Path != c.Name {
			cs.Path = c.Path
		}
		out.Columns = append(out.Columns, cs)
	}
	names := make([]string, 0, len(d.decls))
	for n := range d.decls {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		decl := d.decls[n]
		ps := ParamSpec{Name: n}
		if decl.kind != Any {
			ps.Kind = decl.kind.String()
		}
		ps.Required = decl.required
		if decl.hasDef {
			ps.Default = decl.def
		}
		if len(decl.enum) > 0 {
			ps.Enum = append([]string(nil), decl.enum...)
		}
		if decl.min != nil {
			v := *decl.min
			ps.Min = &v
		}
		if decl.max != nil {
			v := *decl.max
			ps.Max = &v
		}
		out.Params = append(out.Params, ps)
	}
	return out
}

// spec 把 Pager 导出成 PagerSpec（none 返回 nil）。
func (p Pager) spec() *PagerSpec {
	switch p.mode {
	case pageCursor:
		return &PagerSpec{Mode: "cursor", CursorField: p.cursorField, CursorParam: p.cursorParam,
			LimitParam: p.limitParam, MaxPages: p.maxPages}
	case pageOffset:
		return &PagerSpec{Mode: "offset", OffsetParam: p.offsetParam, LimitParam: p.limitParam, MaxPages: p.maxPages}
	case pagePage:
		return &PagerSpec{Mode: "page", PageParam: p.pageParam, LimitParam: p.limitParam, MaxPages: p.maxPages}
	}
	return nil
}

// ============================ 小工具 ============================

// parseKind 解析列/参数类型名。
func parseKind(s string) (Kind, error) {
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
	return Any, errfWrap(ErrConfig, "spec", "", "", "未知类型 %q（any|string|int64|float64|bool|time|decimal|json）", s)
}

// optDuration 解析可选时长字符串，空串返回 0。
func optDuration(s, field string) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 0, errfWrap(ErrConfig, "spec", "", "", "%s 时长非法: %v", field, err)
	}
	if d <= 0 {
		return 0, errfWrap(ErrConfig, "spec", "", "", "%s 必须 > 0", field)
	}
	return d, nil
}

func sortedStringKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

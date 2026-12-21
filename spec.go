package datastore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/indigo-apple/datastore/core"
	chsrc "github.com/indigo-apple/datastore/sources/clickhouse"
	mysqlds "github.com/indigo-apple/datastore/sources/mysql"
	pgsrc "github.com/indigo-apple/datastore/sources/postgres"
)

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
	return ApplyMerge, core.ErrfWrap(ErrConfig, "spec", "", "", "未知的 mode %q（merge|replace）", s)
}

// ParseSpec 解析并校验一份 JSON 配置。拒绝未知字段，避免拼错字段被静默忽略。
func ParseSpec(data []byte) (Spec, error) {
	var sp Spec
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		return Spec{}, core.ErrfWrap(ErrConfig, "spec", "", "", "解析配置 JSON 失败: %v", err)
	}
	if err := core.ValidateSpec(sp); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

// ============================ Spec → 运行时对象 ============================

// source 按 SourceSpec 构造数据源。
func sourceFromSpec(s SourceSpec) (Source, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "mysql":
		return MySQL(sourceDSN(s), sqlOptions(s)...), nil
	case "postgres", "postgresql", "pg":
		return Postgres(sourceDSN(s), sqlOptions(s)...), nil
	case "clickhouse", "ch":
		return ClickHouse(sourceDSN(s), sqlOptions(s)...), nil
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
		if d, _ := core.OptDuration(s.RetryBase, "retry_base"); d > 0 {
			opts = append(opts, RetryBase(d))
		}
		if d, _ := core.OptDuration(s.ClientTimeout, "client_timeout"); d > 0 {
			opts = append(opts, HTTPClient(&http.Client{Timeout: d}))
		}
		// base_url 非法时由 Query 返回 ErrConfig
		return HTTP(s.BaseURL, opts...), nil
	}
}

// sqlOptions 把三类 SQL 数据源共享的选项（连接池 / 生命周期 / 启动探测）展开。
func sqlOptions(s SourceSpec) []SQLOption {
	var opts []SQLOption
	if s.Pool > 0 {
		opts = append(opts, Pool(s.Pool))
	}
	if d, _ := core.OptDuration(s.ConnMaxLife, "conn_max_life"); d > 0 {
		opts = append(opts, ConnMaxLife(d))
	}
	if s.CheckConn {
		opts = append(opts, CheckConn(true))
	}
	return opts
}

// sourceDSN 返回最终连接串：显式 DSN 优先，否则按结构化字段拼。
// 拼不出来（缺 host/database）时返回空串，由对应构造函数带着 ErrConfig 报错。
func sourceDSN(s SourceSpec) string {
	if dsn := strings.TrimSpace(s.DSN); dsn != "" {
		return dsn
	}
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "mysql":
		dsn, _ := mysqlds.BuildDSN(mysqlds.Conn{
			Host:     s.Host,
			Port:     s.Port,
			User:     s.User,
			Password: s.Password,
			Database: s.Database,
			Params:   s.Params,
		})
		return dsn
	case "postgres", "postgresql", "pg":
		dsn, _ := pgsrc.BuildDSN(pgsrc.Conn{
			Host:     s.Host,
			Port:     s.Port,
			User:     s.User,
			Password: s.Password,
			Database: s.Database,
			SSLMode:  s.SSLMode,
			Params:   s.Params,
		})
		return dsn
	case "clickhouse", "ch":
		dsn, _ := chsrc.BuildDSN(chsrc.Conn{
			Host:     s.Host,
			Port:     s.Port,
			User:     s.User,
			Password: s.Password,
			Database: s.Database,
			Protocol: s.Protocol,
			Params:   s.Params,
		})
		return dsn
	}
	return ""
}

// options 把 DataSetSpec 展开成等价的 DataSetOption 列表。
func optionsFromSpec(d DataSetSpec) ([]DataSetOption, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	kind, _ := d.QueryKind()
	var opts []DataSetOption
	switch kind {
	case core.SQLQuery:
		opts = append(opts, SQL(d.Source, d.SQL))
		if len(d.SortWhitelist) > 0 {
			opts = append(opts, SortWhitelist(d.SortWhitelist))
		}
		if d.StrictParams {
			opts = append(opts, StrictParams())
		}
	case core.HTTPQuery:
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
		// response_fields 为正式名；meta_paths 是旧名，合并兼容（正式名优先）
		if d.RawResponse {
			eopts = append(eopts, RawResponse())
		}
		if len(d.ResponseFields) > 0 || len(d.MetaPaths) > 0 {
			rf := make(map[string]string, len(d.ResponseFields)+len(d.MetaPaths))
			for k, v := range d.MetaPaths {
				rf[k] = v
			}
			for k, v := range d.ResponseFields {
				rf[k] = v
			}
			eopts = append(eopts, ResponseFields(rf))
		}
		opts = append(opts, Endpoint(d.Source, method, d.Path, eopts...))
		if d.Pager != nil {
			opts = append(opts, Pagination(core.PagerFromSpec(*d.Pager)))
		}
	}

	cols := make([]Column, 0, len(d.Columns))
	for _, c := range d.Columns {
		k, err := core.ParseKind(c.Kind)
		if err != nil {
			return nil, core.ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "列 %s: %v", c.Name, err)
		}
		col := Col(c.Name, k)
		if c.Path != "" {
			col = col.At(c.Path)
		}
		cols = append(cols, col)
	}
	opts = append(opts, Columns(cols...))

	for _, p := range d.Params {
		k, err := core.ParseKind(p.Kind)
		if err != nil {
			return nil, core.ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s: %v", p.Name, err)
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
	if t, _ := core.OptDuration(d.Timeout, "timeout"); t > 0 {
		opts = append(opts, Timeout(t))
	}
	if strings.EqualFold(strings.TrimSpace(d.Overrun), "error") {
		opts = append(opts, Overrun("error"))
	}
	if !d.Nest.IsZero() {
		opts = append(opts, Nest(d.Nest))
	}
	if d.Paging != nil {
		pg, err := core.PagingFromSpec(d.Paging)
		if err != nil {
			return nil, core.ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "%v", err)
		}
		opts = append(opts, WithPaging(pg))
	}
	if len(d.OutputNames) > 0 {
		opts = append(opts, OutputNames(d.OutputNames))
	}
	return opts, nil
}

// ============================ Apply / Export ============================

// BuildSource 按 SourceSpec 构造一个**未注册**的数据源。
//
// 给「测试连接」用：先按表单里的参数建一个临时源、Ping 一次，确认可用再保存，
// 避免把连不通的配置写进运行中的引擎。用完必须 Close。
func BuildSource(s SourceSpec) (Source, error) {
	if s.SecretsMasked {
		return nil, core.ErrfWrap(ErrConfig, "spec", "", s.Name,
			"该配置来自导出（密钥为 ***），请重新填写完整凭据")
	}
	return sourceFromSpec(s)
}

// ApplySpec 用一份 JSON 配置原子地更新引擎。
//
//	mode=ApplyMerge   只增改列出的项，其余保留
//	mode=ApplyReplace 以 Spec 为准整份替换，未列出的删除
//
// 任何一项校验/编译失败都会整体回滚，旧配置继续服务；错误时返回当前生效的 rev。
func (e *Engine) ApplySpec(sp Spec, mode ApplyMode) (int64, error) {
	if err := core.ValidateSpec(sp); err != nil {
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
		src, err := sourceFromSpec(s)
		if err != nil {
			return e.Rev(), err
		}
		opts = append(opts, WithSource(s.Name, src))
	}
	for _, d := range sp.DataSets {
		o, err := optionsFromSpec(d)
		if err != nil {
			return e.Rev(), err
		}
		opts = append(opts, WithDataSet(d.Name, o...))
	}
	rev, err := e.Apply(opts...)
	if err != nil {
		return rev, err
	}
	// 记录描述等展示元数据，保证 Export 能原样导出、持久化后不丢。
	for _, s := range sp.Sources {
		e.setDescription(KindSource, s.Name, s.Description)
	}
	for _, d := range sp.DataSets {
		e.setDescription(KindDataSet, d.Name, d.Description)
	}
	return rev, nil
}

// SpecIssue 是逐条应用时跳过的一项。
type SpecIssue struct {
	Kind string // source | dataset
	Name string
	Err  error
}

func (i SpecIssue) Error() string {
	return fmt.Sprintf("%s %q: %v", i.Kind, i.Name, i.Err)
}

// ApplySpecLenient 逐条应用配置：某一条非法只跳过它，其余照常生效。
//
// 用途是**启动播种**：配置文件/库里的一条坏配置不应该让整个服务起不来
// （那会把所有能用的数据源一起拖死）。运行期改配置仍然走 ApplySpec——
// 那里要的是原子性：要么全生效，要么全不生效。
//
// 返回生效条数与跳过项列表（调用方应该把跳过项打进日志）。
func (e *Engine) ApplySpecLenient(sp Spec) (int, []SpecIssue) {
	var issues []SpecIssue
	applied := 0
	for _, src := range sp.Sources {
		if _, err := e.ApplySpec(Spec{Sources: []SourceSpec{src}}, ApplyMerge); err != nil {
			issues = append(issues, SpecIssue{Kind: "source", Name: src.Name, Err: err})
			continue
		}
		applied++
	}
	for _, d := range sp.DataSets {
		if _, err := e.ApplySpec(Spec{DataSets: []DataSetSpec{d}}, ApplyMerge); err != nil {
			issues = append(issues, SpecIssue{Kind: "dataset", Name: d.Name, Err: err})
			continue
		}
		applied++
	}
	return applied, issues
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
	// 注意：不要用 lastSpec 走捷径。ApplySpec 可能只提交了片段（PUT /sources、
	// PUT /datasets 都是单条 merge），lastSpec 会变成"最后那一条"而不是整份配置，
	// 持久化后就把别的 source/dataset 全丢了。整份配置一律从运行期重建。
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
		switch {
		case cfg.secrets:
			// 要明文时优先问数据源要完整配置（持久化 / 整份迁移靠它，
			// 否则把 *** 写进库里就等于把密码丢了）。
			if p, ok := ref.impl.(interface{ SpecFull() SourceSpec }); ok {
				ss = p.SpecFull()
				ss.Name = name
				ss.SecretsMasked = false
			}
		default:
			if p, ok := ref.impl.(interface{ SpecMasked() SourceSpec }); ok {
				ss = p.SpecMasked()
				ss.Name = name
				ss.SecretsMasked = true
			}
		}
		ss.Description = e.description(KindSource, name)
		out.Sources = append(out.Sources, ss)
	}
	sort.Slice(out.Sources, func(i, j int) bool { return out.Sources[i].Name < out.Sources[j].Name })
	for _, d := range rt.sets {
		one := d.Spec()
		one.Description = e.description(KindDataSet, d.Name)
		out.DataSets = append(out.DataSets, one)
	}
	sort.Slice(out.DataSets, func(i, j int) bool { return out.DataSets[i].Name < out.DataSets[j].Name })
	return out
}

// SpecJSON 返回 Export 的 JSON 文本（缩进形式，便于人读与比对）。
func (e *Engine) SpecJSON(opts ...ExportOption) ([]byte, error) {
	return json.MarshalIndent(e.Export(opts...), "", "  ")
}

// clone 深拷贝 Spec（走 JSON，零手写）。
func cloneSpec(s Spec) Spec {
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

func sortedStringKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

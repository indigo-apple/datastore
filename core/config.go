package core

import (
	"strings"
	"time"
)

// ============================ 配置模型（JSON） ============================
//
// 这一层把「配置即代码」里的 Source / DataSet 描述成可 JSON 序列化的结构，
// 让配置可以从 HTTP 请求体、数据库、配置中心等任意来源加载。
// 引擎侧提供 ParseSpec / ApplySpec / Export（见 datastore 包）。

// Spec 是一整套配置：若干数据源 + 若干查询对象。
type Spec struct {
	Sources  []SourceSpec  `json:"sources,omitempty"`
	DataSets []DataSetSpec `json:"datasets,omitempty"`
}

// SourceSpec 描述一个数据源。
//
// 三种 SQL 数据源共享同一套结构化字段（host/port/user/password/database/params），
// 差异只在少量类型专属字段上：
//
//	{"name":"mes","type":"mysql","host":"127.0.0.1","port":3308,
//	 "user":"mes","password":"***","database":"mes_platform"}
//	{"name":"erp","type":"postgres","host":"10.0.0.9","port":5432,
//	 "user":"app","password":"***","database":"erp","ssl_mode":"disable"}
//	{"name":"olap","type":"clickhouse","host":"10.0.0.9","port":9000,
//	 "user":"default","password":"***","database":"analytics"}
//
// 也可以用完整 DSN 代替结构化字段（两者都给时 dsn 优先）：
//
//	{"name":"erp","type":"postgres","dsn":"postgres://app:pw@10.0.0.9:5432/erp?sslmode=disable"}
//
// 推荐结构化写法：UI 表单能分别校验/测试。
type SourceSpec struct {
	Name string `json:"name"`
	Type string `json:"type"` // mysql | postgres | clickhouse | http
	// Description 是给人看的用途说明（可空）。只用于配置台展示与检索，不影响运行时。
	Description string `json:"description,omitempty"`

	// SQL 数据源结构化连接参数（推荐）
	Host     string            `json:"host,omitempty"`
	Port     int               `json:"port,omitempty"` // 0 = 各类型默认端口（3306 / 5432 / 9000·8123）
	User     string            `json:"user,omitempty"`
	Password string            `json:"password,omitempty"`
	Database string            `json:"database,omitempty"`
	Params   map[string]string `json:"params,omitempty"` // 附加连接参数：charset / timeout / tls ...

	// postgres：sslmode，留空 = prefer（先试 TLS，不行退回明文）
	SSLMode string `json:"ssl_mode,omitempty"`
	// clickhouse：native（默认，9000）| http（8123）
	Protocol string `json:"protocol,omitempty"`

	// SQL 数据源完整 DSN（兼容写法，优先于上面的结构化字段）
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
	// Description 是给人看的用途说明（可空）。只用于配置台展示与检索，不影响运行时。
	Description string `json:"description,omitempty"`
	Kind        string `json:"kind,omitempty"` // sql|http，留空则按 sql/path 推断

	// SQL
	SQL           string            `json:"sql,omitempty"`
	SortWhitelist map[string]string `json:"sort_whitelist,omitempty"`
	StrictParams  bool              `json:"strict_params,omitempty"`

	// HTTP
	Method      string `json:"method,omitempty"`
	Path        string `json:"path,omitempty"`
	QueryTpl    string `json:"query_tpl,omitempty"`
	RecordsPath string `json:"records_path,omitempty"`
	// ResponseFields 从响应根（不是记录数组里的每条记录）提取字段，合并进查询响应的 data。
	// 通用：任意 key → 从响应根起算的 JSON 路径。例：
	//   {"total":"data.meta.count","page":"data.meta.page","page_size":"data.meta.pageSize",
	//    "total_pages":"data.meta.totalPage","facets":"data.meta.facets"}
	// total/page/page_size/total_pages 会转成 int64，has_more 转成 bool，其余原样返回。
	ResponseFields map[string]string `json:"response_fields,omitempty"`
	// MetaPaths 是 ResponseFields 的旧名（兼容保留，两者同时出现时 ResponseFields 优先）。
	MetaPaths map[string]string `json:"meta_paths,omitempty"`
	// RawResponse 为 true 时「透传响应」：不打散记录，直接把上游 JSON 响应体作为查询结果的 data 返回。
	// 此时不需要 columns / records_path，参数仍按 query_tpl / pass_through 透传。
	RawResponse bool       `json:"raw_response,omitempty"`
	Pager       *PagerSpec `json:"pager,omitempty"`

	// 通用
	Columns []ColumnSpec `json:"columns"`
	Params  []ParamSpec  `json:"params,omitempty"`
	MaxRows int          `json:"max_rows,omitempty"`
	Timeout string       `json:"timeout,omitempty"` // 如 "10s"
	Overrun string       `json:"overrun,omitempty"` // truncate|error

	// Nest 把扁平结果（JOIN 出来的笛卡尔积）折叠成嵌套结构；
	// 声明方式见 NestSpec。留空则原样返回扁平行。
	Nest *NestSpec `json:"nest,omitempty"`

	// Paging 声明 SQL 分页与总数统计（仅 sql 类 dataset）。
	// 留空 = 不分页、不统计，行为与旧版一致。
	Paging *PagingSpec `json:"paging,omitempty"`

	// OutputNames 重命名查询响应 data 里的分页字段（默认 page / page_size / total /
	// total_pages / has_more），适配驼峰或别的命名习惯。
	//   {"page": "pageNum", "page_size": "pageSize", "total": "totalCount"}
	OutputNames map[string]string `json:"output_names,omitempty"`
}

// OutputFieldKeys 是可以用 output_names 重命名的响应字段（规范名）。
// 未在 map 里出现的字段保持默认名。
var OutputFieldKeys = []string{"page", "page_size", "total", "total_pages", "has_more"}

// 输出字段里不允许被改名占用的保留键（信封与行数组）。
var outputReservedKeys = map[string]bool{
	"rows": true, "truncated": true, "code": true, "message": true, "data": true,
}

// ValidateOutputNames 校验 output_names：键必须是支持的分页字段，值非空、不重复、不与保留键冲突。
func ValidateOutputNames(name string, m map[string]string) error {
	if len(m) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	for _, k := range OutputFieldKeys {
		allowed[k] = true
	}
	seen := map[string]string{}
	for k, v := range m {
		if !allowed[k] {
			return ErrfWrap(ErrConfig, "spec", name, "", "output_names 不支持的字段 %q（只支持 %s）",
				k, strings.Join(OutputFieldKeys, " / "))
		}
		v = strings.TrimSpace(v)
		if v == "" {
			return ErrfWrap(ErrConfig, "spec", name, "", "output_names[%s] 不能为空", k)
		}
		if outputReservedKeys[v] {
			return ErrfWrap(ErrConfig, "spec", name, "", "output_names[%s] 不能用保留字段名 %q", k, v)
		}
		if allowed[v] && v != k {
			return ErrfWrap(ErrConfig, "spec", name, "", "output_names[%s] 与默认字段 %q 冲突", k, v)
		}
		if prev, dup := seen[v]; dup {
			return ErrfWrap(ErrConfig, "spec", name, "", "output_names 里 %s 和 %s 都改名成了 %q", prev, k, v)
		}
		seen[v] = k
	}
	return nil
}

// PagingSpec 描述 SQL 分页与总数统计。
//
//	{"mode":"auto","count":"auto"}                       // 引擎自动包 LIMIT + count(*)
//	{"mode":"sql","count":"none"}                        // SQL 里自己写 LIMIT :limit OFFSET :offset
//	{"mode":"none","count":"sql","count_sql":"SELECT count(*) FROM ..."}  // 只要总数
//
// mode=auto 时 SQL 里不要再写 LIMIT（引擎会包一层，重复限制虽然不报错但语义混乱）。
type PagingSpec struct {
	Mode         string `json:"mode,omitempty"`          // none|auto|sql
	Unit         string `json:"unit,omitempty"`          // row|group（配合 nest 时用 group）
	LimitParam   string `json:"limit_param,omitempty"`   // 默认 limit
	OffsetParam  string `json:"offset_param,omitempty"`  // 默认 offset
	PageParam    string `json:"page_param,omitempty"`    // 可选：1 起的页码入参名（如 page），与 offset 二选一
	DefaultLimit int    `json:"default_limit,omitempty"` // 默认 20
	MaxLimit     int    `json:"max_limit,omitempty"`     // 默认 500
	Count        string `json:"count,omitempty"`         // none|auto|sql
	CountSQL     string `json:"count_sql,omitempty"`     // count=sql 时必填
}

// ============================ 校验 ============================

// ValidateSpec 做静态校验（不看引擎现状）：名称非空且唯一、必填字段存在、类型合法。
func ValidateSpec(s Spec) error {
	seen := map[string]bool{}
	for i, src := range s.Sources {
		if strings.TrimSpace(src.Name) == "" {
			return ErrfWrap(ErrConfig, "spec", "", "", "第 %d 个 source 没有 name", i+1)
		}
		if seen[src.Name] {
			return ErrfWrap(ErrConfig, "spec", "", src.Name, "source 名字重复")
		}
		seen[src.Name] = true
		if err := src.Validate(); err != nil {
			return err
		}
	}
	dseen := map[string]bool{}
	for i, d := range s.DataSets {
		if strings.TrimSpace(d.Name) == "" {
			return ErrfWrap(ErrConfig, "spec", "", "", "第 %d 个 dataset 没有 name", i+1)
		}
		if dseen[d.Name] {
			return ErrfWrap(ErrConfig, "spec", d.Name, "", "dataset 名字重复")
		}
		dseen[d.Name] = true
		if err := d.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// Validate 校验单个 SourceSpec。
func (s SourceSpec) Validate() error {
	switch strings.ToLower(strings.TrimSpace(s.Type)) {
	case "":
		return ErrfWrap(ErrConfig, "spec", "", s.Name, "source 缺少 type（mysql|postgres|clickhouse|http）")
	case "mysql":
		if strings.TrimSpace(s.DSN) == "" {
			// 结构化写法：host + database 必填（user/password 视实例而定）
			if strings.TrimSpace(s.Host) == "" || strings.TrimSpace(s.Database) == "" {
				return ErrfWrap(ErrConfig, "spec", "", s.Name,
					"mysql source 需要 dsn，或至少同时提供 host 与 database")
			}
		}
		if s.Port < 0 || s.Port > 65535 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "port 必须在 0-65535 之间（0 表示默认 3306）")
		}
		if s.Pool < 0 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "pool 不能为负")
		}
		if _, err := OptDuration(s.ConnMaxLife, "conn_max_life"); err != nil {
			return err
		}
	case "postgres", "postgresql", "pg":
		if strings.TrimSpace(s.DSN) == "" {
			if strings.TrimSpace(s.Host) == "" || strings.TrimSpace(s.Database) == "" {
				return ErrfWrap(ErrConfig, "spec", "", s.Name,
					"postgres source 需要 dsn，或至少同时提供 host 与 database")
			}
		}
		if s.Port < 0 || s.Port > 65535 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "port 必须在 0-65535 之间（0 表示默认 5432）")
		}
		if s.Pool < 0 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "pool 不能为负")
		}
		if mode := strings.ToLower(strings.TrimSpace(s.SSLMode)); mode != "" {
			switch mode {
			case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
			default:
				return ErrfWrap(ErrConfig, "spec", "", s.Name,
					"ssl_mode 非法: %q（可选 disable|allow|prefer|require|verify-ca|verify-full）", s.SSLMode)
			}
		}
		if _, err := OptDuration(s.ConnMaxLife, "conn_max_life"); err != nil {
			return err
		}
	case "clickhouse", "ch":
		if strings.TrimSpace(s.DSN) == "" {
			if strings.TrimSpace(s.Host) == "" || strings.TrimSpace(s.Database) == "" {
				return ErrfWrap(ErrConfig, "spec", "", s.Name,
					"clickhouse source 需要 dsn，或至少同时提供 host 与 database")
			}
		}
		if s.Port < 0 || s.Port > 65535 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "port 必须在 0-65535 之间（0 表示默认 9000 / http 8123）")
		}
		if s.Pool < 0 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "pool 不能为负")
		}
		if p := strings.ToLower(strings.TrimSpace(s.Protocol)); p != "" {
			switch p {
			case "native", "tcp", "http", "https":
			default:
				return ErrfWrap(ErrConfig, "spec", "", s.Name, "protocol 非法: %q（可选 native|http）", s.Protocol)
			}
		}
		if _, err := OptDuration(s.ConnMaxLife, "conn_max_life"); err != nil {
			return err
		}
	case "http":
		if strings.TrimSpace(s.BaseURL) == "" {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "http source 缺少 base_url")
		}
		if s.QPS < 0 {
			return ErrfWrap(ErrConfig, "spec", "", s.Name, "qps 不能为负")
		}
		if _, err := OptDuration(s.RetryBase, "retry_base"); err != nil {
			return err
		}
		if _, err := OptDuration(s.ClientTimeout, "client_timeout"); err != nil {
			return err
		}
	default:
		return ErrfWrap(ErrConfig, "spec", "", s.Name, "不支持的 source type %q（mysql|postgres|clickhouse|http）", s.Type)
	}
	return nil
}

// Validate 校验单个 DataSetSpec。
func (d DataSetSpec) Validate() error {
	if strings.TrimSpace(d.Source) == "" {
		return ErrfWrap(ErrConfig, "spec", d.Name, "", "dataset 缺少 source")
	}
	if len(d.Columns) == 0 {
		// raw_response 透传模式直接返回上游 JSON，不需要列定义
		kind, _ := d.QueryKind()
		if !(kind == HTTPQuery && d.RawResponse) {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "dataset 必须声明 columns")
		}
	}
	colSeen := map[string]bool{}
	for i, c := range d.Columns {
		if strings.TrimSpace(c.Name) == "" {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "第 %d 列没有 name", i+1)
		}
		if colSeen[c.Name] {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "列名重复: %s", c.Name)
		}
		colSeen[c.Name] = true
		if _, err := ParseKind(c.Kind); err != nil {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "列 %s: %v", c.Name, err)
		}
	}
	pSeen := map[string]bool{}
	for _, p := range d.Params {
		if strings.TrimSpace(p.Name) == "" {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "参数没有 name")
		}
		if pSeen[p.Name] {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "参数重复: %s", p.Name)
		}
		pSeen[p.Name] = true
		if _, err := ParseKind(p.Kind); err != nil {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s: %v", p.Name, err)
		}
		if p.Required && p.Default != nil {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s 既是必填又有默认值", p.Name)
		}
		if p.Min != nil && p.Max != nil && *p.Min > *p.Max {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "参数 %s 的 min > max", p.Name)
		}
	}
	if _, err := OptDuration(d.Timeout, "timeout"); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(d.Overrun)) {
	case "", "truncate", "error":
	default:
		return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "overrun 只支持 truncate|error")
	}
	kind, err := d.QueryKind()
	if err != nil {
		return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "%v", err)
	}
	switch kind {
	case SQLQuery:
		if strings.TrimSpace(d.SQL) == "" {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "sql 类 dataset 缺少 sql")
		}
	case HTTPQuery:
		if strings.TrimSpace(d.Path) == "" {
			return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "http 类 dataset 缺少 path")
		}
		if d.Pager != nil {
			if err := d.Pager.Validate(); err != nil {
				return err
			}
		}
	}
	if d.MaxRows < 0 {
		return ErrfWrap(ErrConfig, "spec", d.Name, d.Source, "max_rows 不能为负")
	}
	if err := d.Paging.Validate(d.Name, d.Source, kind, d.Nest); err != nil {
		return err
	}
	if err := d.Nest.Validate(d.Name, flatColumnNames(d)); err != nil {
		return err
	}
	if err := ValidateOutputNames(d.Name, d.OutputNames); err != nil {
		return err
	}
	return nil
}

// Validate 校验 PagingSpec（nil 表示不分页，直接通过）。
//
// nest 非 nil 时还检查「分页单位」：折叠后的父对象跨页会被切断，所以必须显式
// 声明 unit=group（按父键分页），或者干脆别同时用。
func (p *PagingSpec) Validate(dataset, source string, kind QueryKind, nest *NestSpec) error {
	if p == nil {
		return nil
	}
	mode, err := ParseSQLPagingMode(p.Mode)
	if err != nil {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "%v", err)
	}
	count, err := ParseCountMode(p.Count)
	if err != nil {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "%v", err)
	}
	if mode == PagingOff && count == CountOff {
		return nil
	}
	unit, err := ParsePagingUnit(p.Unit)
	if err != nil {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "%v", err)
	}
	if nest != nil && !nest.IsZero() {
		if unit != PagingGroup {
			return ErrfWrap(ErrConfig, "spec", dataset, source,
				"该 dataset 声明了 nest 折叠，分页必须指定 paging.unit=group（按父对象分页）；"+
					"否则 LIMIT 会作用在 JOIN 出来的明细行上，一页可能只装到半个父对象")
		}
		if len(nest.Key) == 0 {
			return ErrfWrap(ErrConfig, "spec", dataset, source,
				"paging.unit=group 需要 nest.key 指明父对象主键")
		}
	} else if unit == PagingGroup {
		return ErrfWrap(ErrConfig, "spec", dataset, source,
			"paging.unit=group 只在声明了 nest.key 时可用（否则按行分页即可）")
	}
	if kind != SQLQuery {
		return ErrfWrap(ErrConfig, "spec", dataset, source,
			"paging 只支持 sql 类 dataset（HTTP 源请用 pager 声明分页）")
	}
	if p.DefaultLimit < 0 || p.MaxLimit < 0 {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "paging 的 default_limit / max_limit 不能为负")
	}
	if p.DefaultLimit > 0 && p.MaxLimit > 0 && p.DefaultLimit > p.MaxLimit {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "paging.default_limit 不能大于 max_limit")
	}
	if p.LimitParam != "" && p.LimitParam == p.OffsetParam {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "paging 的 limit_param 与 offset_param 不能同名")
	}
	if count == CountSQL && strings.TrimSpace(p.CountSQL) == "" {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "paging.count=sql 时必须提供 count_sql")
	}
	if count != CountSQL && strings.TrimSpace(p.CountSQL) != "" {
		return ErrfWrap(ErrConfig, "spec", dataset, source, "只有 paging.count=sql 才能用 count_sql")
	}
	return nil
}

// flatColumnNames 返回声明的扁平列名（nest 的 ref 通常引用它们）。
func flatColumnNames(d DataSetSpec) []string {
	out := make([]string, 0, len(d.Columns))
	for _, c := range d.Columns {
		out = append(out, c.Name)
	}
	return out
}

// QueryKind 决定 sql 还是 http。
func (d DataSetSpec) QueryKind() (QueryKind, error) {
	switch strings.ToLower(strings.TrimSpace(d.Kind)) {
	case "", "auto":
		if strings.TrimSpace(d.SQL) != "" {
			return SQLQuery, nil
		}
		if strings.TrimSpace(d.Path) != "" {
			return HTTPQuery, nil
		}
		return SQLQuery, ErrfWrap(ErrConfig, "spec", "", "", "无法推断 kind，请显式给 sql 或 path")
	case "sql":
		return SQLQuery, nil
	case "http", "rest", "endpoint":
		return HTTPQuery, nil
	}
	return SQLQuery, ErrfWrap(ErrConfig, "spec", "", "", "未知的 dataset kind %q（sql|http）", d.Kind)
}

// Validate 校验 PagerSpec。
func (p PagerSpec) Validate() error {
	switch strings.ToLower(strings.TrimSpace(p.Mode)) {
	case "cursor":
		if p.CursorField == "" || p.CursorParam == "" {
			return ErrfWrap(ErrConfig, "spec", "", "", "cursor 分页需要 cursor_field 与 cursor_param")
		}
	case "offset":
		if p.OffsetParam == "" || p.LimitParam == "" {
			return ErrfWrap(ErrConfig, "spec", "", "", "offset 分页需要 offset_param 与 limit_param")
		}
	case "page":
		if p.PageParam == "" || p.LimitParam == "" {
			return ErrfWrap(ErrConfig, "spec", "", "", "page 分页需要 page_param 与 limit_param")
		}
	case "", "none":
	default:
		return ErrfWrap(ErrConfig, "spec", "", "", "pager.mode 只支持 cursor|offset|page")
	}
	if p.MaxPages < 0 {
		return ErrfWrap(ErrConfig, "spec", "", "", "pager.max_pages 不能为负")
	}
	return nil
}

// OptDuration 解析可选时长字符串，空串返回 0。
func OptDuration(s, field string) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil {
		return 0, ErrfWrap(ErrConfig, "spec", "", "", "%s 时长非法: %v", field, err)
	}
	if d <= 0 {
		return 0, ErrfWrap(ErrConfig, "spec", "", "", "%s 必须 > 0", field)
	}
	return d, nil
}

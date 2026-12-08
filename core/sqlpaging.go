package core

import (
	"regexp"
	"strings"
)

// trailingLimitRE 匹配「以 LIMIT 子句结尾」的 SQL。
var trailingLimitRE = regexp.MustCompile(`(?is)\blimit\s+(?:\d+|\?|[:@][A-Za-z_]\w*)(?:\s*(?:,|offset)\s*(?:\d+|\?|[:@][A-Za-z_]\w*))?\s*$`)

// ============================ SQL 分页 ============================
//
// SQL 源的分页与 HTTP 源的分页是两件不同的事（HTTP 的见上面 Pager）：
// 这里管的是「一条 SELECT 怎么带上 LIMIT/OFFSET，以及总数从哪来」。
//
// 三种模式：
//
//	off   不做分页（默认，行为与旧版一致）
//	auto  引擎自动包一层 SELECT * FROM (<你的 SQL>) AS _ds_page LIMIT :limit OFFSET :offset
//	sql   你自己在 SQL 里写 LIMIT :limit OFFSET :offset，引擎只负责注入参数与算总数
//
// 总数（count）与分页是独立的两个开关，可以只要总数不要分页（如导出前的行数预览）：
//
//	off   不算（默认）
//	auto  SELECT count(*) FROM (<你的 SQL>) AS _ds_count
//	sql   用你自己给的 count_sql（复杂聚合、去重计数时用）
//
// 为什么要两段查询而不是 SQL_CALC_FOUND_ROWS / count(*) OVER()：
//   - MySQL 的 SQL_CALC_FOUND_ROWS 在 8.0.17 已废弃，PG / ClickHouse 根本不支持；
//   - count(*) OVER() 把总数塞进每一行，等于给每行多传一个 int64，且大数据量下
//     仍要扫全量，还要改用户的 SELECT 列（会破坏 nest 的列映射）。
// 所以：**数据查询保持原样，总数单独一条查询**，语义最清晰，也便于单独加缓存。

// SQLPagingMode 是 SQL 分页方式。
type SQLPagingMode int

const (
	// PagingOff 不分页（默认）。
	PagingOff SQLPagingMode = iota
	// PagingAuto 引擎自动包装 LIMIT/OFFSET（SQL 里不要自己写 LIMIT）。
	PagingAuto
	// PagingSQL 用户自己写 LIMIT/OFFSET，引擎只注入参数。
	PagingSQL
)

func (m SQLPagingMode) String() string {
	switch m {
	case PagingAuto:
		return "auto"
	case PagingSQL:
		return "sql"
	}
	return "none"
}

// ParseSQLPagingMode 解析 mode 字符串（none|auto|sql）。
func ParseSQLPagingMode(s string) (SQLPagingMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "none", "off":
		return PagingOff, nil
	case "auto":
		return PagingAuto, nil
	case "sql":
		return PagingSQL, nil
	}
	return PagingOff, ErrfWrap(ErrConfig, "spec", "", "", "paging.mode 只支持 none|auto|sql，收到 %q", s)
}

// CountMode 是总数统计方式。
type CountMode int

const (
	// CountOff 不统计总数（默认）。
	CountOff CountMode = iota
	// CountAuto 自动包 count(*)。
	CountAuto
	// CountSQL 用用户提供的 count_sql。
	CountSQL
)

func (m CountMode) String() string {
	switch m {
	case CountAuto:
		return "auto"
	case CountSQL:
		return "sql"
	}
	return "none"
}

// ParseCountMode 解析 count 字符串（none|auto|sql）。
func ParseCountMode(s string) (CountMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "none", "off":
		return CountOff, nil
	case "auto", "true", "1":
		return CountAuto, nil
	case "sql":
		return CountSQL, nil
	}
	return CountOff, ErrfWrap(ErrConfig, "spec", "", "", "paging.count 只支持 none|auto|sql，收到 %q", s)
}

// PagingUnit 是分页单位：一条 SQL 的结果可能是扁平行（JOIN 后的笛卡尔积），
// 也可能折叠成父对象（nest），两者的「页」完全不是一回事。
type PagingUnit int

const (
	// PagingRow 按结果行分页（默认）。声明了 nest 时不能用它——否则一页可能
	// 装到「半个父对象」，items 数组被腰斩。
	PagingRow PagingUnit = iota
	// PagingGroup 按 nest.key 分组分页：先分页取出当页的父键，再取这些父对象的
	// 全部明细，折叠后每页都是完整的父对象。
	PagingGroup
)

func (u PagingUnit) String() string {
	if u == PagingGroup {
		return "group"
	}
	return "row"
}

// ParsePagingUnit 解析 unit（row|group）。
func ParsePagingUnit(s string) (PagingUnit, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "row":
		return PagingRow, nil
	case "group", "parent":
		return PagingGroup, nil
	}
	return PagingRow, ErrfWrap(ErrConfig, "spec", "", "", "paging.unit 只支持 row|group，收到 %q", s)
}

// SQLPaging 是一个 DataSet 的分页配置。
type SQLPaging struct {
	Mode         SQLPagingMode
	Unit         PagingUnit
	LimitParam   string // 入参名，默认 limit
	OffsetParam  string // 入参名，默认 offset
	DefaultLimit int    // 未传 limit 时的页大小，默认 20
	MaxLimit     int    // 页大小上限，默认 500（防止一次拉全表）
	Count        CountMode
	CountSQL     string // Count==CountSQL 时必填
	// countTmpl 是 CountSQL 编译后的模板（Compile 时填）。
	countTmpl *SQLTemplate
}

// 默认值。
const (
	DefaultPageLimit = 20
	DefaultMaxLimit  = 500
)

// IsZero 表示既不分页也不计数（旧行为）。
func (p SQLPaging) IsZero() bool { return p.Mode == PagingOff && p.Count == CountOff }

// Enabled 表示有任一分页/计数能力开启。
func (p SQLPaging) Enabled() bool { return !p.IsZero() }

// LimitParamName 返回生效的 limit 参数名。
func (p SQLPaging) LimitParamName() string {
	if p.LimitParam == "" {
		return "limit"
	}
	return p.LimitParam
}

// OffsetParamName 返回生效的 offset 参数名。
func (p SQLPaging) OffsetParamName() string {
	if p.OffsetParam == "" {
		return "offset"
	}
	return p.OffsetParam
}

// Resolve 从入参算出本次生效的 limit / offset（已 clamp 到合法范围）。
//
// 传了非法值（负数、非数字、超过 MaxLimit）不会报错，而是按边界处理——
// 分页参数是「翻页工具」，不值得为它让整个查询失败；真正需要严格校验的
// 场景可以在 params 里声明 limit 参数（声明了就会先被 Validate 拦住）。
func (p SQLPaging) Resolve(in Params) (limit, offset int) {
	limit = p.DefaultLimit
	if limit <= 0 {
		limit = DefaultPageLimit
	}
	maxLimit := p.MaxLimit
	if maxLimit <= 0 {
		maxLimit = DefaultMaxLimit
	}
	if v, ok := in[p.LimitParamName()]; ok && v != nil {
		if n, err := toInt64(v); err == nil {
			limit = int(n.(int64))
		}
	}
	if limit <= 0 {
		// 传了 0 / 负数 / 非数字：回落到声明的默认页大小（而不是全局 20）。
		limit = p.DefaultLimit
		if limit <= 0 {
			limit = DefaultPageLimit
		}
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if v, ok := in[p.OffsetParamName()]; ok && v != nil {
		if n, err := toInt64(v); err == nil {
			offset = int(n.(int64))
		}
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// Inject 把 limit / offset 写进参数表（覆盖调用方给的原始值，写入的是 clamp 后的 int64）。
func (p SQLPaging) Inject(eff Params) {
	if p.Mode == PagingOff {
		return
	}
	limit, offset := p.Resolve(eff)
	eff[p.LimitParamName()] = int64(limit)
	eff[p.OffsetParamName()] = int64(offset)
}

// StripParams 返回一份去掉 limit / offset 的参数副本。
//
// 仅用于「SQL 里用 {{if hasKey . "limit"}} 包裹了分页」的写法。真正的计数走
// CountParams——它能同时兼容「包了 if」和「直接写 LIMIT :limit」两种写法。
func (p SQLPaging) StripParams(in Params) Params {
	out := make(Params, len(in))
	lp, op := p.LimitParamName(), p.OffsetParamName()
	for k, v := range in {
		if k == lp || k == op {
			continue
		}
		out[k] = v
	}
	return out
}

// CountParams 返回计数查询用的参数：limit 设成「实际等于不限」的极大值，offset 归零。
//
// 为什么不直接摘掉这两个参数？
//
//	-- 写法 A（推荐，可选分页）：{{if hasKey . "limit"}} LIMIT :limit OFFSET :offset {{end}}
//	-- 写法 B（分页必传时最自然）：LIMIT :limit OFFSET :offset
//
// 摘参数对 A 有效（条件被裁掉），但对 B 会直接报「占位符 :limit 没有对应参数」。
// 而给 limit 一个极大值对两种写法都成立：A 的条件照常成立，B 的占位符也拿得到值，
// 两边都等价于「不分页」——数出来的就是这条 SQL 命中多少行。
//
// MaxLimitCount 取 BIGINT 上限：MySQL / PostgreSQL / ClickHouse 的 LIMIT 都接受它。
func (p SQLPaging) CountParams(in Params) Params {
	out := make(Params, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	out[p.LimitParamName()] = int64(MaxLimitCount)
	out[p.OffsetParamName()] = int64(0)
	return out
}

// MaxLimitCount 是计数查询给 limit 的取值（BIGINT 上限，等价于不限）。
const MaxLimitCount = int64(^uint64(0) >> 1)

// countAutoSQL 把用户 SQL 包成 count 查询。
//
// 不剥 ORDER BY：子查询里的 ORDER BY 在三家数据库里都合法，剥它要靠正则猜
// 语法（字符串里的 "order by"、窗口函数里的 ORDER BY 都会误伤），不值当。
func countAutoSQL(rendered string) string {
	return "SELECT count(*) AS total FROM (\n" + trimSemicolon(rendered) + "\n) AS _ds_count"
}

// groupPagedSQL 生成「按父键分页」的查询。
//
// 思路：不用一条 SQL 同时做「分页」和「取明细」——那样 LIMIT 会作用在笛卡尔积行上，
// 一页可能只装到半个父对象。改成两段：
//
//	SELECT * FROM (<原SQL>) AS _ds_page
//	 WHERE (<key>) IN (SELECT <key> FROM (<原SQL>) AS _ds_keys GROUP BY <key> LIMIT .. OFFSET ..)
//
// 第 1 段（子查询）只对父键分页，第 2 段取这些父对象的**全部**明细，
// 所以折叠出来的每个父对象都是完整的。原 SQL 出现两次，参数也随之绑定两次
// （BindSQLStyle 按出现顺序编号，$N 也不会错位）。
func groupPagedSQL(rendered string, keys []string, p SQLPaging) string {
	inner := trimSemicolon(rendered)
	keyList := strings.Join(keys, ", ")
	// 注意这里必须是「派生表套派生表」：
	//   MySQL 明确不支持 IN (SELECT ... LIMIT n)（错误 1235「LIMIT 与 IN 子查询」），
	//   把带 LIMIT 的子查询再包一层派生表，IN 引用派生表就合法了。
	//   PostgreSQL / ClickHouse 对这种写法同样接受。
	pageKeys := "SELECT " + keyList + " FROM (SELECT " + keyList + " FROM (\n" + inner +
		"\n) AS _ds_keys GROUP BY " + keyList +
		" LIMIT :" + p.LimitParamName() + " OFFSET :" + p.OffsetParamName() + ") AS _ds_page_keys"
	return "SELECT * FROM (\n" + inner + "\n) AS _ds_page WHERE (" + keyList + ") IN (" + pageKeys + ")"
}

// groupCountSQL 生成「父对象个数」的计数查询。
func groupCountSQL(rendered string, keys []string) string {
	inner := trimSemicolon(rendered)
	keyList := strings.Join(keys, ", ")
	return "SELECT count(*) AS total FROM (SELECT " + keyList + " FROM (\n" + inner +
		"\n) AS _ds_keys GROUP BY " + keyList + ") AS _ds_count"
}

// autoPagedSQL 把用户 SQL 包成带 LIMIT/OFFSET 的查询。
// 占位符在这里以 :name 形式拼进去，随后与用户 SQL 里的占位符一起按出现顺序
// 统一编号——所以 PostgreSQL 的 $N 也不会错位。
func autoPagedSQL(rendered string, p SQLPaging) string {
	return "SELECT * FROM (\n" + trimSemicolon(rendered) + "\n) AS _ds_page" +
		" LIMIT :" + p.LimitParamName() + " OFFSET :" + p.OffsetParamName()
}

// trimSemicolon 去掉 SQL 末尾的分号（包装成子查询时不能带）。
func trimSemicolon(s string) string {
	return strings.TrimSuffix(strings.TrimSpace(s), ";")
}

// Spec 导出为可 JSON 序列化的声明（未开启返回 nil）。
func (p SQLPaging) Spec() *PagingSpec {
	if p.IsZero() {
		return nil
	}
	return &PagingSpec{
		Mode:         p.Mode.String(),
		Unit:         p.Unit.String(),
		LimitParam:   p.LimitParam,
		OffsetParam:  p.OffsetParam,
		DefaultLimit: p.DefaultLimit,
		MaxLimit:     p.MaxLimit,
		Count:        p.Count.String(),
		CountSQL:     p.CountSQL,
	}
}

// PagingFromSpec 把 JSON 声明转成运行期配置（nil 返回零值）。
func PagingFromSpec(s *PagingSpec) (SQLPaging, error) {
	if s == nil {
		return SQLPaging{}, nil
	}
	mode, err := ParseSQLPagingMode(s.Mode)
	if err != nil {
		return SQLPaging{}, err
	}
	count, err := ParseCountMode(s.Count)
	if err != nil {
		return SQLPaging{}, err
	}
	unit, err := ParsePagingUnit(s.Unit)
	if err != nil {
		return SQLPaging{}, err
	}
	return SQLPaging{
		Mode:         mode,
		Unit:         unit,
		LimitParam:   s.LimitParam,
		OffsetParam:  s.OffsetParam,
		DefaultLimit: s.DefaultLimit,
		MaxLimit:     s.MaxLimit,
		Count:        count,
		CountSQL:     s.CountSQL,
	}, nil
}

// nonNilKeys 返回参数表里值非 nil 的键（排序后），用于 hook 记录生效参数。
func nonNilKeys(p Params) []string {
	out := make([]string, 0, len(p))
	for k, v := range p {
		if v != nil {
			out = append(out, k)
		}
	}
	SortStrings(out)
	return out
}

// hasTrailingLimit 粗略判断 SQL 末尾是否已经带了 LIMIT。
//
// 只看「最后一个 FROM/WHERE 之后的 LIMIT 关键字」是不完整的解析，这里用更保守的
// 办法：去掉尾部空白与分号后，用正则匹配字符串结尾处的 LIMIT 子句。宁可漏判
// （漏判只是多包一层，结果仍然正确），也不要误判导致合法 SQL 被拒。
func hasTrailingLimit(sqlText string) bool {
	s := strings.TrimSpace(trimSemicolon(sqlText))
	// 去掉结尾的 {{end}}（可选条件块里的 LIMIT 也会被包一层，但那是用户显式写的）
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "{{end}}"))
	return trailingLimitRE.MatchString(s)
}

// trailingLiteralLimitRE 匹配以「写死的数字 LIMIT」结尾的 SQL。
// 与 trailingLimitRE 的区别：只认字面量数字，不认 :limit / ? 占位符。
var trailingLiteralLimitRE = regexp.MustCompile(`(?is)\blimit\s+\d+(\s*,\s*\d+)?(\s+offset\s+\d+)?\s*$`)

// hasTrailingLiteralLimit 判断 SQL 末尾是否写死了 LIMIT 数字。
//
// 这种写法无法在计数时裁掉（我们能裁的是参数），所以 count 会失真——
// 声明了 count 又写死 LIMIT 属于配置矛盾，Compile 阶段直接拒绝。
func hasTrailingLiteralLimit(sqlText string) bool {
	s := strings.TrimSpace(trimSemicolon(sqlText))
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "{{end}}"))
	return trailingLiteralLimitRE.MatchString(s)
}

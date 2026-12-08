package core

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ============================ HTTP 分页 ============================

// PageMode 是分页方式。
type PageMode int

const (
	PageNone PageMode = iota
	PageCursor
	PageOffset
	PagePage
)

// Pager 描述 HTTP 源的分页策略。字段不导出，用构造函数与下面几个方法读写。
type Pager struct {
	mode        PageMode
	cursorField string // 响应中取下一页游标的字段（支持 a.b.c）
	cursorParam string // 请求中传游标的参数名
	offsetParam string
	pageParam   string
	limitParam  string
	maxPages    int
}

// CursorPagination 游标分页：响应里的 cursorField 作为下一页 cursorParam 的值，空值即结束。
func CursorPagination(cursorField, param string) Pager {
	return Pager{mode: PageCursor, cursorField: cursorField, cursorParam: param, maxPages: 100}
}

// OffsetPagination 偏移分页：从 0 开始，返回不足一页即结束。
func OffsetPagination(offsetParam, limitParam string) Pager {
	return Pager{mode: PageOffset, offsetParam: offsetParam, limitParam: limitParam, maxPages: 100}
}

// PagePagination 页码分页：从 1 开始，返回不足一页即结束。
func PagePagination(pageParam, limitParam string) Pager {
	return Pager{mode: PagePage, pageParam: pageParam, limitParam: limitParam, maxPages: 100}
}

// WithLimitParam 为游标分页补上每页条数参数名。
func (p Pager) WithLimitParam(name string) Pager {
	p.limitParam = name
	return p
}

// MaxPages 设置最多翻页数。
func (p Pager) MaxPages(n int) Pager {
	if n > 0 {
		p.maxPages = n
	}
	return p
}

// Mode 返回分页方式。
func (p Pager) Mode() PageMode { return p.mode }

// MaxPageCount 返回最多翻页数（<=0 表示 1 页）。
func (p Pager) MaxPageCount() int {
	if p.maxPages <= 0 {
		return 1
	}
	return p.maxPages
}

// Cursor 返回游标分页的（响应字段, 请求参数）。
func (p Pager) Cursor() (field, param string) { return p.cursorField, p.cursorParam }

// Offset 返回偏移分页的参数名。
func (p Pager) Offset() string { return p.offsetParam }

// Page 返回页码分页的参数名。
func (p Pager) Page() string { return p.pageParam }

// LimitParam 返回每页条数的参数名。
func (p Pager) LimitParam() string { return p.limitParam }

// IsKey 判断某参数名是否被分页机制占用（用于参数透传时跳过）。
func (p Pager) IsKey(k string) bool {
	switch p.mode {
	case PageCursor:
		return k == p.cursorParam || k == p.limitParam
	case PageOffset:
		return k == p.offsetParam || k == p.limitParam
	case PagePage:
		return k == p.pageParam || k == p.limitParam
	}
	return false
}

func (p Pager) String() string {
	switch p.mode {
	case PageCursor:
		return fmt.Sprintf("cursor(field=%s,param=%s,max=%d)", p.cursorField, p.cursorParam, p.maxPages)
	case PageOffset:
		return fmt.Sprintf("offset(param=%s,limit=%s,max=%d)", p.offsetParam, p.limitParam, p.maxPages)
	case PagePage:
		return fmt.Sprintf("page(param=%s,limit=%s,max=%d)", p.pageParam, p.limitParam, p.maxPages)
	}
	return ""
}

// LimitOf 取每页条数（缺省 100）。
func (p Pager) LimitOf(params Params) int {
	if p.limitParam == "" {
		return 100
	}
	v, ok := params[p.limitParam]
	if !ok {
		return 100
	}
	n, err := toInt64(v)
	if err != nil {
		return 100
	}
	if i := int(n.(int64)); i > 0 {
		return i
	}
	return 100
}

// limitOf 保留给同包内部使用。
func (p Pager) limitOf(params Params) int { return p.LimitOf(params) }

// Spec 导出成 PagerSpec（none 返回 nil）。
func (p Pager) Spec() *PagerSpec {
	switch p.mode {
	case PageCursor:
		return &PagerSpec{Mode: "cursor", CursorField: p.cursorField, CursorParam: p.cursorParam,
			LimitParam: p.limitParam, MaxPages: p.maxPages}
	case PageOffset:
		return &PagerSpec{Mode: "offset", OffsetParam: p.offsetParam, LimitParam: p.limitParam, MaxPages: p.maxPages}
	case PagePage:
		return &PagerSpec{Mode: "page", PageParam: p.pageParam, LimitParam: p.limitParam, MaxPages: p.maxPages}
	}
	return nil
}

// PagerFromSpec 按 PagerSpec 构造 Pager。
func PagerFromSpec(p PagerSpec) Pager {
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

// ============================ Query 模板 ============================

var tplNameRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// QueryTplNames 提取 QueryTpl 中用到的参数名。
func QueryTplNames(tpl string) []string {
	if tpl == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range tplNameRe.FindAllStringSubmatch(tpl, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// ValidateQueryTpl 校验 query string 模板的形态。
func ValidateQueryTpl(tpl string) error {
	for _, pair := range strings.Split(tpl, "&") {
		if pair == "" {
			continue
		}
		if !strings.Contains(pair, "=") {
			return fmt.Errorf("%w: QueryTpl 片段 %q 缺少 =", ErrConfig, pair)
		}
	}
	return nil
}

// RenderQueryTpl 渲染 query string 模板。
// 返回：url 值集合、被模板消费的参数名（无论是否缺值，都不再透传）。
func RenderQueryTpl(tpl string, p Params) (url.Values, map[string]bool) {
	vals := url.Values{}
	consumed := map[string]bool{}
	if tpl == "" {
		return vals, consumed
	}
	for _, pair := range strings.Split(tpl, "&") {
		if pair == "" {
			continue
		}
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key, val := kv[0], kv[1]
		names := tplNameRe.FindAllStringSubmatch(val, -1)
		present := true
		for _, m := range names {
			consumed[m[1]] = true
			if v, ok := p[m[1]]; !ok || v == nil || fmt.Sprint(v) == "" {
				present = false
			}
		}
		if !present {
			continue // 任一占位符缺值 → 整个键值对省略
		}
		val = tplNameRe.ReplaceAllStringFunc(val, func(s string) string {
			name := s[1 : len(s)-1]
			return ValueString(p[name]) // 不在这里编码：统一交给 url.Values.Encode()
		})
		vals.Add(key, val)
	}
	return vals, consumed
}

// RenderPathTpl 渲染 path 中的 {name}（缺失则报错）。
func RenderPathTpl(path string, p Params) (string, error) {
	var missing string
	out := tplNameRe.ReplaceAllStringFunc(path, func(s string) string {
		name := s[1 : len(s)-1]
		v, ok := p[name]
		if !ok || v == nil {
			missing = name
			return s
		}
		return url.PathEscape(ValueString(v))
	})
	if missing != "" {
		return "", ErrfWrap(ErrParamMissing, "query", "", "", "path 占位符 {%s} 没有对应参数", missing)
	}
	return out, nil
}

// ValueString 把参数值格式化为字符串（HTTP query 用）。
func ValueString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case fmt.Stringer:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

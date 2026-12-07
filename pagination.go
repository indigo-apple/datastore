package datastore

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ============================ HTTP 分页 ============================

type pageMode int

const (
	pageNone pageMode = iota
	pageCursor
	pageOffset
	pagePage
)

// Pager 描述 HTTP 源的分页策略。
type Pager struct {
	mode        pageMode
	cursorField string // 响应中取下一页游标的字段（支持 a.b.c）
	cursorParam string // 请求中传游标的参数名
	offsetParam string
	pageParam   string
	limitParam  string
	maxPages    int
}

// CursorPagination 游标分页：响应里的 cursorField 作为下一页 cursorParam 的值，空值即结束。
func CursorPagination(cursorField, param string) Pager {
	return Pager{mode: pageCursor, cursorField: cursorField, cursorParam: param, maxPages: 100}
}

// OffsetPagination 偏移分页：从 0 开始，返回不足一页即结束。
func OffsetPagination(offsetParam, limitParam string) Pager {
	return Pager{mode: pageOffset, offsetParam: offsetParam, limitParam: limitParam, maxPages: 100}
}

// PagePagination 页码分页：从 1 开始，返回不足一页即结束。
func PagePagination(pageParam, limitParam string) Pager {
	return Pager{mode: pagePage, pageParam: pageParam, limitParam: limitParam, maxPages: 100}
}

// MaxPages 设置最多翻页数。
func (p Pager) MaxPages(n int) Pager {
	if n > 0 {
		p.maxPages = n
	}
	return p
}

func (p Pager) String() string {
	switch p.mode {
	case pageCursor:
		return fmt.Sprintf("cursor(field=%s,param=%s,max=%d)", p.cursorField, p.cursorParam, p.maxPages)
	case pageOffset:
		return fmt.Sprintf("offset(param=%s,limit=%s,max=%d)", p.offsetParam, p.limitParam, p.maxPages)
	case pagePage:
		return fmt.Sprintf("page(param=%s,limit=%s,max=%d)", p.pageParam, p.limitParam, p.maxPages)
	}
	return ""
}

// limit 取每页条数（缺省 100）。
func (p Pager) limitOf(params Params) int {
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

// ============================ Query 模板 ============================

var tplNameRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// queryTplNames 提取 QueryTpl 中用到的参数名。
func queryTplNames(tpl string) []string {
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

func validateQueryTpl(tpl string) error {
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

// renderQueryTpl 渲染 query string 模板。
// 返回：url 值集合、被模板消费的参数名（无论是否缺值，都不再透传）。
func renderQueryTpl(tpl string, p Params) (url.Values, map[string]bool) {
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
			return valueString(p[name]) // 不在这里编码：统一交给 url.Values.Encode()
		})
		vals.Add(key, val)
	}
	return vals, consumed
}

// renderPathTpl 渲染 path 中的 {name}（缺失则报错）。
func renderPathTpl(path string, p Params) (string, error) {
	var missing string
	out := tplNameRe.ReplaceAllStringFunc(path, func(s string) string {
		name := s[1 : len(s)-1]
		v, ok := p[name]
		if !ok || v == nil {
			missing = name
			return s
		}
		return url.PathEscape(valueString(v))
	})
	if missing != "" {
		return "", errfWrap(ErrParamMissing, "query", "", "", "path 占位符 {%s} 没有对应参数", missing)
	}
	return out, nil
}

// valueString 把参数值格式化为字符串（HTTP query 用）。
func valueString(v any) string {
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

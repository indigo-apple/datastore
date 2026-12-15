package api

import (
	"net/url"
	"reflect"
	"testing"
)

// GET 查询把 query string 解析成业务参数：单值转字符串，同名重复 key 转数组，_limit 单独摘出来当行数上限。
func TestQueryParamsFromURL(t *testing.T) {
	q := url.Values{
		"page":     {"2"},
		"pageSize": {"3"},
		"ids":      {"1", "2", "3"},
		"_limit":   {"50"},
	}
	params, limit := queryParamsFromURL(q, 1000)

	want := map[string]any{
		"page":     "2",
		"pageSize": "3",
		"ids":      []any{"1", "2", "3"},
	}
	if !reflect.DeepEqual(params, want) {
		t.Fatalf("params = %#v, want %#v", params, want)
	}
	if limit != 50 {
		t.Fatalf("limit = %d, want 50", limit)
	}
}

// _limit 不能超过服务端上限；非法值忽略、回落到上限。
func TestQueryParamsFromURLLimitClamp(t *testing.T) {
	if _, l := queryParamsFromURL(url.Values{"_limit": {"99999"}}, 200); l != 200 {
		t.Fatalf("_limit 超过上限应 clamp 到 200, 实际 %d", l)
	}
	for _, bad := range []string{"", "0", "-5", "abc"} {
		if _, l := queryParamsFromURL(url.Values{"_limit": {bad}}, 200); l != 200 {
			t.Fatalf("_limit=%q 应回落到 200, 实际 %d", bad, l)
		}
	}
	// _limit 不进业务参数
	params, _ := queryParamsFromURL(url.Values{"_limit": {"10"}, "a": {"1"}}, 200)
	if _, ok := params["_limit"]; ok {
		t.Fatalf("_limit 不应进业务参数: %#v", params)
	}
}

package api

import (
	"net/http"
	"strings"
)

// corsRule 是允许的来源集合；"*" 表示任意来源。
// 允许带 Authorization 头但不允许携带 cookie（不使用 Allow-Credentials），
// 因此 "*" 是安全的。
type corsRule struct {
	origins []string
}

func newCORSRule(origins []string) *corsRule {
	return &corsRule{origins: origins}
}

func (c *corsRule) allow(origin string) bool {
	if len(c.origins) == 0 || origin == "" {
		return false
	}
	for _, o := range c.origins {
		if o == "*" || strings.EqualFold(o, origin) {
			return true
		}
	}
	return false
}

// apply 写入 CORS 响应头；若为预检请求则直接结束并返回 true。
func (c *corsRule) apply(w http.ResponseWriter, r *http.Request) (handled bool) {
	if c == nil {
		return false
	}
	origin := r.Header.Get("Origin")
	if !c.allow(origin) {
		return false
	}
	if len(c.origins) == 1 && c.origins[0] == "*" {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Add("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	// 允许自定义请求头（SDK 被封装后前端会用 X-Api-Key / X-Tenant-Id 之类做鉴权）：
	// 预检时浏览器会带 Access-Control-Request-Headers，原样回显即可；没有预检时给默认集合。
	if hdrs := strings.TrimSpace(r.Header.Get("Access-Control-Request-Headers")); hdrs != "" {
		w.Header().Set("Access-Control-Allow-Headers", hdrs)
	} else {
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
	}
	w.Header().Set("Access-Control-Max-Age", "600")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

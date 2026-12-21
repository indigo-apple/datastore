package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/core"
)

// ============================ 自动生成的 OpenAPI 文档 ============================
//
//	GET /openapi.json   根据当前生效的数据集配置生成的 OpenAPI 3.0 文档（原始 JSON，不套统一信封）
//	GET /docs           内嵌的 Swagger UI 页面（从 CDN 加载 swagger-ui-dist，直接读 openapi.json）
//
// 设计要点：
//   - 文档完全由引擎当前配置（Export/Snapshot）推导，数据集增删改后自动反映，不需要手写维护。
//   - 结果按引擎 rev 缓存：rev 不变就直接返回上次生成的字节，配置一改 rev 变化自动重建。
//   - 只详细介绍 sql 类数据集（参数 + 响应列）；http 数据源本身是透传，只给概要，不展开字段。
//   - 文档里不包含 SQL 原文、DSN、密钥等敏感/实现细节。

// docCache 缓存按 rev 生成的文档字节。
type docCache struct {
	mu   sync.Mutex
	rev  int64
	body []byte
	ok   bool
}

// openapi 返回 OpenAPI 文档。
func (h *handler) openapi(w http.ResponseWriter, r *http.Request) {
	rev := h.eng.Rev()
	etag := fmt.Sprintf(`"rev-%d"`, rev)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body, hit, err := h.openapiBytes()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "生成 OpenAPI 文档失败: "+err.Error())
		return
	}
	if hit {
		w.Header().Set("X-Doc-Cache", "hit")
	} else {
		w.Header().Set("X-Doc-Cache", "miss")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// openapiBytes 取缓存的文档字节；rev 变了就重新生成并写回缓存。
// hit=true 表示直接命中了缓存。
func (h *handler) openapiBytes() (body []byte, hit bool, err error) {
	h.docs.mu.Lock()
	defer h.docs.mu.Unlock()

	snap := h.eng.Snapshot()
	rev := snap.Rev
	if h.docs.ok && h.docs.rev == rev {
		return h.docs.body, true, nil
	}
	doc := buildOpenAPI(rev, h.eng.Export(), snap)
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, false, err
	}
	h.docs.rev = rev
	h.docs.body = b
	h.docs.ok = true
	return b, false, nil
}

// docsPage 返回 Swagger UI 页面。
//
// 鉴权：token 可以从 query string 传入（?token=xxx），页面会把它注入到
// 加载 openapi.json 的请求头与 Swagger UI 的 requestInterceptor 里，
// 这样浏览器新标签直接打开 /docs 也不会 401，不用手动点 Authorize。
func (h *handler) docsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	token := q.Get("token")
	if token == "" {
		token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	// 自定义请求头：SDK 被业务服务封装后常有自己的鉴权体系，UI 连接里配的头由 hdrs
	// （base64url(JSON)）带进来，页面再注入到 fetch openapi.json 与 Swagger 的 Try it out。
	headers := decodeHeadersParam(q.Get("hdrs"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(renderDocsHTML(token, headers)))
}

// decodeHeadersParam 解开 docs 页面的 ?hdrs=（base64url 的 JSON 对象）。
// 解不开就当没配，不让页面挂掉；名字为空或数量离谱的直接丢掉。
func decodeHeadersParam(raw string) map[string]string {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw, "="))
	if err != nil {
		return out
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return out
	}
	for k, v := range m {
		k = strings.TrimSpace(k)
		if k == "" || strings.ContainsAny(k, "\r\n") {
			continue
		}
		if len(out) >= 20 {
			break
		}
		out[k] = v
	}
	return out
}

// renderDocsHTML 把 token / 自定义请求头安全地嵌进页面脚本（JSON 字面量，防注入）。
func renderDocsHTML(token string, headers map[string]string) string {
	tokLit, _ := json.Marshal(token)
	specURL := "openapi.json"
	if token != "" {
		specURL += "?token=" + url.QueryEscape(token)
	}
	specLit, _ := json.Marshal(specURL)
	if headers == nil {
		headers = map[string]string{}
	}
	hdrLit, _ := json.Marshal(headers)
	return fmt.Sprintf(docsHTML, tokLit, specLit, hdrLit)
}

const docsHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>datastore API 文档</title>
<link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
</head>
<body>
<div id="swagger-ui"></div>
<p style="font-family:sans-serif;font-size:13px;padding:0 20px">
  文档由当前生效配置自动生成；Swagger UI 需要联网从 unpkg 加载。
  直接查看原始规范：<a id="spec-link" href="openapi.json">openapi.json</a>
</p>
<script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
<script>
var DS_TOKEN = %s;
var DS_SPEC_URL = %s;
// 连接时配置的自定义请求头（由 ?hdrs= 带进来）：fetch 规范与 Swagger 的 Try it out 都要带。
var DS_HDRS = %s;
function dsHasHeader(h, name) {
  for (var k in h) if (k.toLowerCase() === name) return true;
  return false;
}
function dsWithHeaders(base) {
  var h = {};
  for (var k in DS_HDRS) h[k] = DS_HDRS[k];
  for (var b in (base || {})) h[b] = base[b];
  if (DS_TOKEN && !dsHasHeader(h, 'authorization')) h.Authorization = 'Bearer ' + DS_TOKEN;
  return h;
}
// 服务根路径：文档页挂在 <base>/docs，<base> 可能带挂载/反代前缀（如 /backends/api/v1）。
// 不显式给 servers 时 Swagger UI 的 Try it out 会打到站点根（前缀被丢掉），
// 所以从当前页面 URL 反推 <base> 并注入 spec.servers。
var DS_BASE = (function () {
  var p = location.pathname.replace(/\/docs(\/.*)?$/, '');
  if (p === location.pathname) p = location.pathname.replace(/\/[^\/]*$/, '');
  return location.origin + p;
})();
window.onload = function () {
  var link = document.getElementById('spec-link');
  if (link) link.href = DS_SPEC_URL;
  var opts = {
    dom_id: '#swagger-ui',
    deepLinking: true,
    persistAuthorization: true,
    requestInterceptor: function (req) {
      var h = dsWithHeaders(req.headers || {});
      for (var k in h) req.headers[k] = h[k];
      return req;
    }
  };
  fetch(DS_SPEC_URL, { headers: dsWithHeaders({}) })
    .then(function (r) {
      if (!r.ok) throw new Error('加载 openapi.json 失败: HTTP ' + r.status);
      return r.json();
    })
    .then(function (spec) {
      spec.servers = [{ url: DS_BASE }];
      opts.spec = spec;
      window.ui = SwaggerUIBundle(opts);
    })
    .catch(function (e) {
      document.getElementById('swagger-ui').textContent = String(e);
    });
};
</script>
</body>
</html>
`

// buildOpenAPI 根据配置与快照生成 OpenAPI 3.0 文档结构。
func buildOpenAPI(rev int64, spec ds.Spec, snap ds.Snapshot) map[string]any {
	infos := make(map[string]ds.DataSetInfo, len(snap.DataSets))
	for _, d := range snap.DataSets {
		infos[d.Name] = d
	}

	paths := map[string]any{}
	datasets := append([]ds.DataSetSpec(nil), spec.DataSets...)
	sort.Slice(datasets, func(i, j int) bool { return datasets[i].Name < datasets[j].Name })

	for _, d := range datasets {
		info := infos[d.Name]
		path := "/datasets/" + d.Name + "/query"
		paths[path] = map[string]any{
			"get": datasetOperation(d, info),
		}
	}

	return map[string]any{
		"openapi": "3.0.3",
		"info": map[string]any{
			"title":   "datastore API",
			"version": fmt.Sprintf("rev-%d", rev),
			"description": "datastore 数据集查询接口，由当前生效配置自动生成（rev=" +
				fmt.Sprint(rev) + "）。每个数据集对应一个 GET /datasets/{数据集名}/query 端点：" +
				"参数走 query string（同名重复 key 表示数组/IN 列表），响应统一为 {code,message,data} 信封。",
		},
		"tags": []any{
			map[string]any{"name": "datasets", "description": "数据集查询"},
		},
		"security": []any{map[string]any{"bearerAuth": []any{}}},
		"paths":    paths,
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type":        "http",
					"scheme":      "bearer",
					"description": "服务端配置了 token 时需要；未配置则请求头可省略",
				},
			},
			"schemas": map[string]any{
				"ErrorEnvelope": map[string]any{
					"type":     "object",
					"required": []string{"code", "message", "data"},
					"properties": map[string]any{
						"code":    map[string]any{"type": "integer", "description": "非 0 时即 HTTP 状态码"},
						"message": map[string]any{"type": "string"},
						"data":    map[string]any{"nullable": true, "description": "失败时为 null"},
					},
				},
			},
		},
	}
}

// datasetOperation 生成单个数据集查询端点的 operation 描述。
func datasetOperation(d ds.DataSetSpec, info ds.DataSetInfo) map[string]any {
	kind, _ := d.QueryKind()
	summary := d.Description
	if strings.TrimSpace(summary) == "" {
		summary = d.Name
	}
	desc := d.Description
	if desc != "" {
		desc += "\n\n"
	}
	desc += fmt.Sprintf("数据集 %s（source: %s，kind: %s）。查询结果统一包在 {code,message,data} 信封里。",
		d.Name, d.Source, kind.String())

	responses := errorResponses()
	op := map[string]any{
		"summary":     summary,
		"tags":        []string{"datasets"},
		"parameters":  []any{},
		"responses":   responses,
		"description": desc,
		// x-dataset-* 是给配置台 UI 用的扩展字段（OpenAPI 允许 x- 前缀的自定义字段）
		"x-dataset-name":   d.Name,
		"x-dataset-kind":   kind.String(),
		"x-dataset-source": d.Source,
	}

	if kind == core.HTTPQuery {
		// HTTP 数据源是透传：不展开参数与字段。
		desc += "\nHTTP 数据源：参数与响应均透传上游，字段结构由上游接口决定。"
		if d.RawResponse {
			desc += "（raw_response=true：响应 data 即上游 JSON 原文。）"
		}
		op["description"] = desc
		responses["200"] = map[string]any{
			"description": "成功（data 为上游响应的透传结果）",
			"content": map[string]any{
				"application/json": map[string]any{
					"schema": envelopeSchema(map[string]any{
						"type":        "object",
						"description": "上游响应透传，字段由上游接口决定" + rawNote(d),
					}),
				},
			},
		}
		op["responses"] = responses
		return op
	}

	op["parameters"] = sqlParams(d, info)
	responses["200"] = map[string]any{
		"description": "成功",
		"content": map[string]any{
			"application/json": map[string]any{
				"schema": envelopeSchema(sqlDataSchema(d)),
			},
		},
	}
	op["responses"] = responses
	return op
}

func rawNote(d ds.DataSetSpec) string {
	if d.RawResponse {
		return "（raw_response 透传模式：data 即上游 JSON 原文）"
	}
	return ""
}

// sqlParams 汇总一个 sql 数据集的可查询参数：
// 声明的 params（带类型/必填/默认值/枚举/范围）+ SQL 中自动发现但未声明的参数 +
// 分页参数（limit/offset/page）+ 排序键（sort_whitelist）+ 保留参数 _limit。
func sqlParams(d ds.DataSetSpec, info ds.DataSetInfo) []any {
	out := make([]any, 0, len(d.Params)+6)
	seen := map[string]bool{}
	add := func(p map[string]any) {
		name, _ := p["name"].(string)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, p)
	}

	// 分页参数名（与 paging 配置对齐）
	pagingOn := pagingEnabled(d)
	limitName, offsetName, pageName := "", "", ""
	if pagingOn {
		limitName = d.Paging.LimitParam
		if limitName == "" {
			limitName = "limit"
		}
		offsetName = d.Paging.OffsetParam
		if offsetName == "" {
			offsetName = "offset"
		}
		pageName = d.Paging.PageParam
	}
	pagingNames := map[string]bool{limitName: true, offsetName: true, pageName: true, "sort": true}

	// 1) 显式声明的参数
	for _, p := range d.Params {
		if p.Name == "" || pagingNames[p.Name] {
			continue
		}
		schema := kindSchema(p.Kind)
		if len(p.Enum) > 0 {
			enum := make([]any, 0, len(p.Enum))
			for _, e := range p.Enum {
				enum = append(enum, e)
			}
			schema["enum"] = enum
		}
		if p.Min != nil {
			schema["minimum"] = *p.Min
		}
		if p.Max != nil {
			schema["maximum"] = *p.Max
		}
		if p.Default != nil {
			schema["default"] = p.Default
		}
		param := map[string]any{
			"name":   p.Name,
			"in":     "query",
			"schema": schema,
		}
		if p.Required {
			param["required"] = true
		}
		if d.StrictParams {
			param["description"] = "声明的参数（严格模式：只允许声明过的参数）"
		}
		add(param)
	}

	// 2) SQL 中自动发现但未声明的占位符
	for _, n := range info.Params {
		if pagingNames[n] {
			continue
		}
		add(map[string]any{
			"name":        n,
			"in":          "query",
			"description": "SQL 模板中的占位符（未显式声明类型，按字符串传入）",
			"schema":      map[string]any{"type": "string"},
		})
	}

	// 3) 分页参数
	if pagingOn {
		defLimit := d.Paging.DefaultLimit
		if defLimit <= 0 {
			defLimit = 20
		}
		maxLimit := d.Paging.MaxLimit
		if maxLimit <= 0 {
			maxLimit = 500
		}
		ls := map[string]any{
			"type":        "integer",
			"default":     defLimit,
			"minimum":     1,
			"maximum":     maxLimit,
			"description": fmt.Sprintf("每页条数（默认 %d，上限 %d）", defLimit, maxLimit),
		}
		add(map[string]any{"name": limitName, "in": "query", "schema": ls})
		add(map[string]any{
			"name":        offsetName,
			"in":          "query",
			"description": "跳过的行数（与页码参数二选一；显式传 offset 时以 offset 为准）",
			"schema":      map[string]any{"type": "integer", "default": 0, "minimum": 0},
		})
		if pageName != "" {
			add(map[string]any{
				"name":        pageName,
				"in":          "query",
				"description": "页码（从 1 开始）",
				"schema":      map[string]any{"type": "integer", "default": 1, "minimum": 1},
			})
		}
	}

	// 4) 排序白名单
	if len(d.SortWhitelist) > 0 {
		keys := make([]string, 0, len(d.SortWhitelist))
		for k := range d.SortWhitelist {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		enum := make([]any, 0, len(keys))
		for _, k := range keys {
			enum = append(enum, k)
		}
		add(map[string]any{
			"name":        "sort",
			"in":          "query",
			"description": "排序键（白名单，见 enum）",
			"schema":      map[string]any{"type": "string", "enum": enum},
		})
	}

	// 5) 保留参数 _limit
	add(map[string]any{
		"name":        "_limit",
		"in":          "query",
		"description": "本次返回行数上限（保留参数，不超过服务端 maxRows）",
		"schema":      map[string]any{"type": "integer", "minimum": 1},
	})
	return out
}

// pagingEnabled 判断数据集是否开启了 SQL 分页/总数统计。
func pagingEnabled(d ds.DataSetSpec) bool {
	if d.Paging == nil {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(d.Paging.Mode))
	count := strings.ToLower(strings.TrimSpace(d.Paging.Count))
	return (mode != "" && mode != "none") || count == "auto" || count == "sql"
}

// kindSchema 把列/参数声明的 kind 映射成 OpenAPI schema。
func kindSchema(kind string) map[string]any {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "string":
		return map[string]any{"type": "string"}
	case "int64":
		return map[string]any{"type": "integer", "format": "int64"}
	case "float64":
		return map[string]any{"type": "number", "format": "double"}
	case "bool":
		return map[string]any{"type": "boolean"}
	case "time", "datetime":
		return map[string]any{"type": "string", "format": "date-time"}
	case "decimal":
		return map[string]any{"type": "string", "description": "十进制数（精确保留为字符串）"}
	case "json":
		return map[string]any{"description": "原始 JSON 片段"}
	default: // any
		return map[string]any{"description": "任意类型（原样返回）"}
	}
}

// sqlDataSchema 生成 sql 数据集查询成功响应的 data 结构。
func sqlDataSchema(d ds.DataSetSpec) map[string]any {
	rowSchema := map[string]any{"type": "object"}
	if d.Nest != nil {
		rowSchema["description"] = "嵌套结构（由 nest 折叠后的父对象）"
	} else {
		props := make(map[string]any, len(d.Columns))
		for _, c := range d.Columns {
			props[c.Name] = kindSchema(c.Kind)
		}
		rowSchema["properties"] = props
	}
	props := map[string]any{
		"rows":      map[string]any{"type": "array", "items": rowSchema},
		"truncated": map[string]any{"type": "boolean", "description": "是否因为返回行数上限被截断"},
	}
	if pagingEnabled(d) {
		on := func(canonical string) string {
			if v := strings.TrimSpace(d.OutputNames[canonical]); v != "" {
				return v
			}
			return canonical
		}
		props[on("page")] = map[string]any{"type": "integer", "description": "当前页码（从 1 开始）"}
		props[on("page_size")] = map[string]any{"type": "integer", "description": "每页条数"}
		props[on("has_more")] = map[string]any{"type": "boolean"}
		if strings.ToLower(d.Paging.Count) == "none" || strings.ToLower(d.Paging.Count) == "" {
			props[on("total")] = map[string]any{"type": "integer", "nullable": true, "description": "未开启总数统计时为 null"}
		} else {
			props[on("total")] = map[string]any{"type": "integer"}
			props[on("total_pages")] = map[string]any{"type": "integer"}
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": props,
	}
}

// envelopeSchema 把业务 data schema 包进统一响应信封。
func envelopeSchema(data map[string]any) map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []string{"code", "message", "data"},
		"properties": map[string]any{
			"code":    map[string]any{"type": "integer", "example": 0},
			"message": map[string]any{"type": "string", "example": "ok"},
			"data":    data,
		},
	}
}

// errorResponses 是所有数据集端点的公共错误响应。
func errorResponses() map[string]any {
	ref := map[string]any{"$ref": "#/components/schemas/ErrorEnvelope"}
	return map[string]any{
		"400": map[string]any{
			"description": "参数错误（缺少必填参数、类型不对、未知参数等）",
			"content":     map[string]any{"application/json": map[string]any{"schema": ref}},
		},
		"404": map[string]any{
			"description": "数据集不存在",
			"content":     map[string]any{"application/json": map[string]any{"schema": ref}},
		},
		"500": map[string]any{
			"description": "服务端错误（数据源不可用、SQL 执行失败等）",
			"content":     map[string]any{"application/json": map[string]any{"schema": ref}},
		},
	}
}

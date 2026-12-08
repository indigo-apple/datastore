// Package api 把 datastore 引擎暴露成一组 HTTP 接口：查看配置、在线改配置、临时查询。
//
// 它只是 http.Handler，不监听端口、不持久化配置——由调用方决定挂在哪个服务、怎么鉴权、
// 配置改完要不要回写自己的配置中心。
//
//	mux := http.NewServeMux()
//	mux.Handle("/ds/", http.StripPrefix("/ds", api.New(eng,
//	    api.WithToken(os.Getenv("DS_TOKEN")),
//	)))
//	http.ListenAndServe(":8090", mux)
//
// # 路由
//
//	GET    /healthz                  存活 + 当前配置版本
//	GET    /config                   当前配置（spec + snapshot + rev）
//	PUT    /config?mode=merge|replace 整份应用配置（body 为 datastore.Spec 的 JSON）
//	GET    /sources                  所有数据源（脱敏）
//	PUT    /sources                  新增/替换一个数据源（body 为 SourceSpec）
//	POST   /sources/test             用 body 里的 SourceSpec 测一次连通性（不保存）
//	GET    /sources/{name}           单个数据源
//	DELETE /sources/{name}           删除数据源（仍被引用则 409）
//	POST   /sources/{name}/test      测试一个已保存的数据源
//	GET    /datasets                 所有查询对象
//	PUT    /datasets                 新增/替换一个查询对象（body 为 DataSetSpec）
//	POST   /datasets/test            用 body 里的 {dataset,params,limit} 试跑（不保存）
//	GET    /datasets/{name}          单个查询对象（配置 + 运行时信息）
//	DELETE /datasets/{name}          删除查询对象
//	POST   /datasets/{name}/query    以给定参数执行查询，返回若干行
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	ds "github.com/indigo-apple/datastore"
)

// maxBodyBytes 是请求体上限。
const maxBodyBytes = 4 << 20

// Option 配置 handler 行为。
type Option func(*cfg)

type cfg struct {
	token    string
	readOnly bool
	noQuery  bool
	maxRows  int
	debugErr bool
	cors     *corsRule
	store    ConfigStore
}

// ConfigStore 是配置持久化后端（可选）。
//
// api 只负责「写成功后回写整份配置」；存在哪、怎么存由调用方决定
// （内置实现见 store/mysqlstore）。
type ConfigStore interface {
	Save(ctx context.Context, spec ds.Spec) error
}

// WithStore 让每次配置变更成功后自动回写持久化后端。
func WithStore(s ConfigStore) Option {
	return func(c *cfg) { c.store = s }
}

// WithToken 要求所有请求带 Authorization: Bearer <token>。
func WithToken(token string) Option { return func(c *cfg) { c.token = token } }

// WithCORS 允许浏览器跨域访问。origins 传 "*" 表示任意来源，
// 也可以传具体来源（http://localhost:5199）。
// 不带 cookie（不使用 Allow-Credentials），鉴权走 Authorization 头。
func WithCORS(origins ...string) Option {
	return func(c *cfg) {
		if len(origins) > 0 {
			c.cors = newCORSRule(origins)
		}
	}
}

// ReadOnly 只对外提供查看接口，所有写操作返回 403。
func ReadOnly() Option { return func(c *cfg) { c.readOnly = true } }

// WithMaxRows 设置 /query 单次返回的行数上限（默认 1000）。
func WithMaxRows(n int) Option {
	return func(c *cfg) {
		if n > 0 {
			c.maxRows = n
		}
	}
}

// WithoutQuery 关闭 /datasets/{name}/query 端点（只想做配置管理时用）。
func WithoutQuery() Option { return func(c *cfg) { c.noQuery = true } }

// New 构造 handler。eng 必须非 nil 且未关闭。
func New(eng *ds.Engine, opts ...Option) http.Handler {
	c := &cfg{maxRows: 1000}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	h := &handler{eng: eng, cfg: c}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.HandleFunc("GET /config", h.getConfig)
	mux.HandleFunc("PUT /config", h.putConfig)

	mux.HandleFunc("GET /sources", h.listSources)
	mux.HandleFunc("PUT /sources", h.putSource)
	mux.HandleFunc("POST /sources/test", h.testSource)
	mux.HandleFunc("GET /sources/{name}", h.getSource)
	mux.HandleFunc("DELETE /sources/{name}", h.deleteSource)
	mux.HandleFunc("POST /sources/{name}/test", h.testSavedSource)

	mux.HandleFunc("GET /datasets", h.listDataSets)
	mux.HandleFunc("PUT /datasets", h.putDataSet)
	mux.HandleFunc("POST /datasets/test", h.testDataSet)
	mux.HandleFunc("GET /datasets/{name}", h.getDataSet)
	mux.HandleFunc("DELETE /datasets/{name}", h.deleteDataSet)
	if !c.noQuery {
		mux.HandleFunc("POST /datasets/{name}/query", h.query)
	}
	return h.guard(mux)
}

type handler struct {
	eng *ds.Engine
	cfg *cfg
}

// guard 做 CORS、鉴权与只读拦截。
func (h *handler) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.cfg.cors.apply(w, r) { // 预检请求已处理
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if h.cfg.token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(h.cfg.token)) != 1 {
				writeErr(w, http.StatusUnauthorized, "缺少或错误的 token")
				return
			}
		}
		if h.cfg.readOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusForbidden, "只读模式：不接受到写请求")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// persist 把当前生效配置（含明文凭据）回写到持久化后端。
//
// 先把变更应用到引擎、再落库：落库失败时配置已经生效，所以返回错误时必须
// 明确告诉调用方"生效了但没存下来"，否则他会以为重启后还在。
func (h *handler) persist(r *http.Request) error {
	if h.cfg.store == nil {
		return nil
	}
	return h.cfg.store.Save(r.Context(), h.eng.Export(ds.WithSecrets()))
}

// persistOrFail 落库失败时回 500 并说明配置已生效。
func (h *handler) persistOrFail(w http.ResponseWriter, r *http.Request) bool {
	if err := h.persist(r); err != nil {
		writeErr(w, http.StatusInternalServerError, "配置已生效，但保存到数据库失败（重启会丢失）: "+err.Error())
		return false
	}
	return true
}

// ============================ 查看 ============================

func (h *handler) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": h.eng.Rev()})
}

func (h *handler) getConfig(w http.ResponseWriter, r *http.Request) {
	withSecrets := r.URL.Query().Get("secrets") == "1"
	var spec ds.Spec
	if withSecrets {
		spec = h.eng.Export(ds.WithSecrets())
	} else {
		spec = h.eng.Export()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rev":      h.eng.Rev(),
		"spec":     spec,
		"snapshot": h.eng.Snapshot(),
	})
}

func (h *handler) listSources(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"sources": h.eng.Export().Sources})
}

func (h *handler) getSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, s := range h.eng.Export().Sources {
		if s.Name == name {
			writeJSON(w, http.StatusOK, s)
			return
		}
	}
	writeErr(w, http.StatusNotFound, "source 不存在: "+name)
}

func (h *handler) listDataSets(w http.ResponseWriter, _ *http.Request) {
	sp := h.eng.Export()
	snap := h.eng.Snapshot()
	infos := make(map[string]ds.DataSetInfo, len(snap.DataSets))
	for _, d := range snap.DataSets {
		infos[d.Name] = d
	}
	type item struct {
		ds.DataSetSpec
		Params []string `json:"discovered_params,omitempty"`
	}
	out := make([]item, 0, len(sp.DataSets))
	for _, d := range sp.DataSets {
		it := item{DataSetSpec: d}
		if info, ok := infos[d.Name]; ok {
			it.Params = info.Params
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"datasets": out})
}

func (h *handler) getDataSet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, d := range h.eng.Export().DataSets {
		if d.Name == name {
			writeJSON(w, http.StatusOK, map[string]any{"spec": d, "info": h.infoOf(name)})
			return
		}
	}
	writeErr(w, http.StatusNotFound, "dataset 不存在: "+name)
}

func (h *handler) infoOf(name string) *ds.DataSetInfo {
	for _, d := range h.eng.Snapshot().DataSets {
		if d.Name == name {
			d := d
			return &d
		}
	}
	return nil
}

// ============================ 改配置 ============================

func (h *handler) putConfig(w http.ResponseWriter, r *http.Request) {
	mode, err := ds.ParseApplyMode(r.URL.Query().Get("mode"))
	if err != nil {
		writeAPIErr(w, err)
		return
	}
	body, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	spec, err := ds.ParseSpec(body)
	if err != nil {
		writeAPIErr(w, err)
		return
	}
	rev, err := h.eng.ApplySpec(spec, mode)
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if !h.persistOrFail(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "mode": mode.String()})
}

func (h *handler) putSource(w http.ResponseWriter, r *http.Request) {
	var spec ds.SourceSpec
	if err := h.decode(r, &spec); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if spec.SecretsMasked {
		writeErr(w, http.StatusBadRequest, "该配置来自导出（密钥已被替换成 ***），不能直接回写")
		return
	}
	rev, err := h.eng.ApplySpec(ds.Spec{Sources: []ds.SourceSpec{spec}}, ds.ApplyMerge)
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if !h.persistOrFail(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "name": spec.Name})
}

func (h *handler) putDataSet(w http.ResponseWriter, r *http.Request) {
	var spec ds.DataSetSpec
	if err := h.decode(r, &spec); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	rev, err := h.eng.ApplySpec(ds.Spec{DataSets: []ds.DataSetSpec{spec}}, ds.ApplyMerge)
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if !h.persistOrFail(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "name": spec.Name})
}

func (h *handler) deleteSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rev, err := h.eng.Apply(ds.RemoveSource(name))
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if !h.persistOrFail(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "removed": name})
}

func (h *handler) deleteDataSet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rev, err := h.eng.Apply(ds.RemoveDataSet(name))
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if !h.persistOrFail(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "removed": name})
}

// ============================ 查询 ============================

func (h *handler) query(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	params, limit, err := parseQueryBody(body, h.cfg.maxRows)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	start := time.Now()
	cur, err := h.eng.Query(r.Context(), name, ds.Params(params))
	if err != nil {
		writeAPIErr(w, err)
		return
	}
	defer cur.Close()

	rows := make([]ds.Row, 0, 64)
	truncated := false
	for cur.Next() {
		if len(rows) >= limit {
			truncated = true
			break
		}
		rows = append(rows, cur.Row())
	}
	if err := cur.Err(); err != nil {
		writeAPIErr(w, err)
		return
	}
	out := map[string]any{
		"name":       name,
		"rev":        h.eng.Rev(),
		"columns":    cur.Columns(),
		"rows":       rows,
		"count":      len(rows),
		"truncated":  truncated,
		"elapsed_ms": time.Since(start).Milliseconds(),
	}
	pagingFields(out, cur, len(rows))
	writeJSON(w, http.StatusOK, out)
}

// pagingFields 把分页信息补进响应，对齐常见列表接口的「当前页 / 页大小 / 总数」：
//
//	page        当前页码，从 1 开始（由 offset/limit 推出）
//	page_size   每页条数（= 本次生效的 limit）
//	total       命中总行数（不受 LIMIT 影响）；count=none 时为 null
//	total_pages 总页数（total 已知时才有）
//	has_more    是否还有下一页
//
// limit / offset 也一并保留：它们是入参的原始语义，游标类前端直接用它做偏移。
// 只有 dataset 声明了 paging 才会带上这些字段：limit>0 是「开了分页」的判据。
func pagingFields(out map[string]any, cur interface{ Columns() []string }, rows int) {
	pc, ok := cur.(interface {
		Total() (int64, bool)
		Paging() (int, int)
		HasMore() bool
	})
	if !ok {
		return
	}
	limit, offset := pc.Paging()
	if limit <= 0 && offset == 0 {
		return
	}
	page := 1
	if limit > 0 {
		page = offset/limit + 1
	}
	out["limit"] = limit
	out["offset"] = offset
	out["page"] = page
	out["page_size"] = limit
	out["has_more"] = pc.HasMore()
	if total, has := pc.Total(); has {
		out["total"] = total
		if limit > 0 {
			out["total_pages"] = (total + int64(limit) - 1) / int64(limit)
		}
	} else {
		out["total"] = nil
	}
}

// parseQueryBody 支持 {"params":{...},"limit":100} 与直接传参对象两种写法。
func parseQueryBody(body []byte, cap int) (map[string]any, int, error) {
	limit := cap
	if len(body) == 0 {
		return map[string]any{}, limit, nil
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, 0, errors.New("请求体不是合法 JSON 对象: " + err.Error())
	}
	if v, ok := raw["limit"]; ok {
		if n, ok := toInt(v); ok && n > 0 {
			limit = min(n, cap)
		}
		delete(raw, "limit")
	}
	if p, ok := raw["params"].(map[string]any); ok {
		return p, limit, nil
	}
	return raw, limit, nil
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	case int:
		return x, true
	}
	return 0, false
}

// ============================ HTTP 工具 ============================

func (h *handler) decode(r *http.Request, dst any) error {
	body, err := readBody(r)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errors.New("请求体 JSON 解析失败: " + err.Error())
	}
	return nil
}

func readBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return nil, errors.New("读取请求体失败: " + err.Error())
	}
	return body, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

// writeAPIErr 把 SDK 错误映射成状态码。
func writeAPIErr(w http.ResponseWriter, err error) {
	status, kind := statusOf(err)
	writeJSON(w, status, map[string]any{"error": err.Error(), "kind": kind})
}

// writeApplyErr 处理 Apply 失败：配置整体回滚，当前 rev 不变。
func writeApplyErr(w http.ResponseWriter, err error, rev int64) {
	status, kind := statusOf(err)
	writeJSON(w, status, map[string]any{
		"error": err.Error(), "kind": kind, "rev": rev, "applied": false,
	})
}

func statusOf(err error) (int, string) {
	switch {
	case err == nil:
		return http.StatusOK, ""
	case errors.Is(err, ds.ErrNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, ds.ErrParamMissing), errors.Is(err, ds.ErrParamInvalid),
		errors.Is(err, ds.ErrParamUnknown), errors.Is(err, ds.ErrConfig):
		return http.StatusBadRequest, "bad_request"
	case errors.Is(err, ds.ErrSchemaMismatch):
		return http.StatusBadGateway, "schema_mismatch"
	case errors.Is(err, ds.ErrRateLimited):
		return http.StatusTooManyRequests, "rate_limited"
	case errors.Is(err, ds.ErrTimeout):
		return http.StatusGatewayTimeout, "timeout"
	case errors.Is(err, ds.ErrSourceUnavailable):
		return http.StatusBadGateway, "source_unavailable"
	case errors.Is(err, ds.ErrClosed):
		return http.StatusServiceUnavailable, "closed"
	case errors.Is(err, ds.ErrTooManyRows):
		return http.StatusRequestEntityTooLarge, "too_many_rows"
	}
	return http.StatusInternalServerError, "internal"
}

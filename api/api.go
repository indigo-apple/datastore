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
//	GET    /openapi.json             按当前配置自动生成的 OpenAPI 3.0 文档（原始 JSON，不套信封）
//	GET    /docs                     Swagger UI 页面（读取 /openapi.json）
//	GET    /config                   当前配置（spec + snapshot + rev）
//	PUT    /config?mode=merge|replace 整份应用配置（body 为 datastore.Spec 的 JSON）
//	GET    /sources                  所有数据源（含 version / updated_at；可过滤）
//	PUT    /sources                  新增/替换一个数据源（body 为 SourceSpec）
//	POST   /sources/test             用 body 里的 SourceSpec 测一次连通性（不保存）
//	GET    /sources/{name}           单个数据源
//	DELETE /sources/{name}           删除数据源（仍被引用则 409）
//	POST   /sources/{name}/test      测试一个已保存的数据源
//	GET    /sources/{name}/versions  历史版本列表
//	GET    /sources/{name}/versions/{version}  某个版本的正文
//	POST   /sources/{name}/versions/{version}/restore  回滚到该版本（切换 applied，不新增记录）
//	DELETE /sources/{name}/versions/{version}         删除一条历史版本（生效中的不可删）
//	GET    /datasets                 所有查询对象（含 version / updated_at；可过滤）
//	PUT    /datasets                 新增/替换一个查询对象（body 为 DataSetSpec）
//	POST   /datasets/test            用 body 里的 {dataset,params,limit} 试跑（不保存）
//	GET    /datasets/{name}          单个查询对象（配置 + 运行时信息）
//	DELETE /datasets/{name}          删除查询对象
//	GET    /datasets/{name}/versions 历史版本列表
//	GET    /datasets/{name}/versions/{version}  某个版本的正文
//	POST   /datasets/{name}/versions/{version}/restore  回滚到该版本
//	POST   /datasets/{name}/query    以给定参数执行查询，返回若干行（body: {params:{...}, limit:100}）
//	GET    /datasets/{name}/query    同上，参数走 query string（同名重复 key = 数组；_limit 覆盖返回行数上限）
//
// 列表检索参数（sources / datasets 通用）：
//
//	q=名称子串  since=2026-12-01  until=2026-12-09  version=3  source=<数据源名>(仅 datasets)
//
// since/until 支持 2006-01-02、2006-01-02 15:04:05、RFC3339；until 只给日期时含当天。
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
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
	history  HistoryStore
}

// ConfigStore 是配置持久化后端（可选），按实体写入。
//
// 每个实体一份历史：内容变才产生新版本；ApplyVersion 负责把某个旧版本
// 变回生效版本（回滚，不新增记录）；DeleteVersion 删除一条历史版本。
// 内置实现见 store/mysqlstore。
type ConfigStore interface {
	SaveSource(ctx context.Context, spec ds.SourceSpec) (int, error)
	RemoveSource(ctx context.Context, name string) (int, error)
	SaveDataSet(ctx context.Context, spec ds.DataSetSpec) (int, error)
	RemoveDataSet(ctx context.Context, name string) (int, error)
	ApplyVersion(ctx context.Context, kind, name string, version int) error
	DeleteVersion(ctx context.Context, kind, name string, version int) error
}

// HistoryStore 是历史版本查询后端（可选）。
//
// 拆成两个接口是为了让「只写不读」的调用方不必实现查询，反之亦然；
// 内置实现 store/mysqlstore 同时满足两者。
type HistoryStore interface {
	ListFiltered(ctx context.Context, kind string, f ds.ListFilter) ([]ds.VersionMeta, error)
	ListVersions(ctx context.Context, kind, name string) ([]ds.VersionMeta, error)
	GetVersion(ctx context.Context, kind, name string, version int) (ds.VersionEntry, error)
	LatestNames(ctx context.Context, kind string) ([]string, error)
}

// WithStore 让每次配置变更成功后按实体回写持久化后端。
func WithStore(s ConfigStore) Option {
	return func(c *cfg) { c.store = s }
}

// WithHistory 打开历史版本查询接口（列表 metadata、/versions、/restore）。
// 不配置时只有版本元数据的接口返回 501，配置管理本身照常可用。
func WithHistory(s HistoryStore) Option {
	return func(c *cfg) { c.history = s }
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
	mux.HandleFunc("GET /openapi.json", h.openapi)
	mux.HandleFunc("GET /docs", h.docsPage)
	mux.HandleFunc("GET /config", h.getConfig)
	mux.HandleFunc("PUT /config", h.putConfig)

	mux.HandleFunc("GET /sources", h.listSources)
	mux.HandleFunc("PUT /sources", h.putSource)
	mux.HandleFunc("POST /sources/test", h.testSource)
	mux.HandleFunc("GET /sources/{name}", h.getSource)
	mux.HandleFunc("DELETE /sources/{name}", h.deleteSource)
	mux.HandleFunc("POST /sources/{name}/test", h.testSavedSource)
	mux.HandleFunc("GET /sources/{name}/versions", h.listSourceVersions)
	mux.HandleFunc("GET /sources/{name}/versions/{version}", h.getSourceVersion)
	mux.HandleFunc("POST /sources/{name}/versions/{version}/restore", h.restoreSource)
	mux.HandleFunc("DELETE /sources/{name}/versions/{version}", h.deleteSourceVersion)

	mux.HandleFunc("GET /datasets", h.listDataSets)
	mux.HandleFunc("PUT /datasets", h.putDataSet)
	mux.HandleFunc("POST /datasets/test", h.testDataSet)
	mux.HandleFunc("GET /datasets/{name}", h.getDataSet)
	mux.HandleFunc("DELETE /datasets/{name}", h.deleteDataSet)
	mux.HandleFunc("GET /datasets/{name}/versions", h.listDataSetVersions)
	mux.HandleFunc("GET /datasets/{name}/versions/{version}", h.getDataSetVersion)
	mux.HandleFunc("POST /datasets/{name}/versions/{version}/restore", h.restoreDataSet)
	mux.HandleFunc("DELETE /datasets/{name}/versions/{version}", h.deleteDataSetVersion)
	if !c.noQuery {
		mux.HandleFunc("POST /datasets/{name}/query", h.query)
		mux.HandleFunc("GET /datasets/{name}/query", h.queryGet)
	}
	return h.guard(mux)
}

type handler struct {
	eng *ds.Engine
	cfg *cfg
	// docs 缓存按引擎 rev 生成的 OpenAPI 文档字节（见 openapi.go）。
	docs docCache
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
			ok := subtle.ConstantTimeCompare([]byte(got), []byte(h.cfg.token)) == 1
			// 文档页是在浏览器新标签里直接打开的，带不了 Authorization 头；
			// 只对 /docs 与 /openapi.json 的 GET 请求放行 ?token=xxx。
			if !ok && r.Method == http.MethodGet && isDocPath(r.URL.Path) {
				ok = subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(h.cfg.token)) == 1
			}
			if !ok {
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

// isDocPath 判断是否是文档类路径（允许用 ?token= 鉴权）。
func isDocPath(p string) bool {
	return p == "/docs" || p == "/openapi.json" ||
		strings.HasSuffix(p, "/docs") || strings.HasSuffix(p, "/openapi.json")
}

// ============================ 持久化 ============================

// saveSource 把一条数据源落库并返回它的版本号（无 store 时返回 0）。
func (h *handler) saveSource(ctx context.Context, spec ds.SourceSpec) (int, error) {
	if h.cfg.store == nil {
		return 0, nil
	}
	return h.cfg.store.SaveSource(ctx, spec)
}

// saveDataSet 把一条数据集落库并返回它的版本号。
func (h *handler) saveDataSet(ctx context.Context, spec ds.DataSetSpec) (int, error) {
	if h.cfg.store == nil {
		return 0, nil
	}
	return h.cfg.store.SaveDataSet(ctx, spec)
}

// persistOrFail 在保存失败时回 500 并说明「配置已生效但没存下来」。
// 变更先应用到引擎、再落库：顺序反过来的话，落库成功而 apply 失败会留下
// 一份从未生效过的版本。
func (h *handler) persistOrFail(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	writeErr(w, http.StatusInternalServerError, "配置已生效，但保存到数据库失败（重启会丢失）: "+err.Error())
	return false
}

// ============================ 查看 ============================

func (h *handler) healthz(w http.ResponseWriter, _ *http.Request) {
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "rev": h.eng.Rev()})
}

func (h *handler) getConfig(w http.ResponseWriter, r *http.Request) {
	withSecrets := r.URL.Query().Get("secrets") == "1"
	var spec ds.Spec
	if withSecrets {
		spec = h.eng.Export(ds.WithSecrets())
	} else {
		spec = h.eng.Export()
	}
	writeOK(w, http.StatusOK, map[string]any{
		"rev":      h.eng.Rev(),
		"spec":     spec,
		"snapshot": h.eng.Snapshot(),
	})
}

// listMeta 读取列表用的版本元信息。
//
//	filtered=false  没有检索条件，调用方按名称列出全部实体，只是顺手补上版本号/时间
//	filtered=true   命中检索条件，order 给出应展示的名称顺序（按修改时间倒序）
//
// 没有配置 HistoryStore 时返回空结果，调用方就退化成「只有配置、没有版本信息」。
type listMeta struct {
	byName   map[string]ds.VersionMeta
	order    []string
	filtered bool
}

func (h *handler) listMeta(ctx context.Context, kind string, vals url.Values) (listMeta, error) {
	out := listMeta{byName: map[string]ds.VersionMeta{}}
	if h.cfg.history == nil {
		return out, nil
	}
	f, err := parseListFilter(vals)
	if err != nil {
		return out, err
	}
	out.filtered = f.Q != "" || f.Since != nil || f.Until != nil || f.Version != nil || f.Source != ""
	metas, err := h.cfg.history.ListFiltered(ctx, kind, f)
	if err != nil {
		return out, err
	}
	for _, m := range metas {
		out.byName[m.Name] = m
		out.order = append(out.order, m.Name)
	}
	return out, nil
}

// parseListFilter 从 url 里解析 q/since/until/version/all。
// 时间接受 2006-01-02、2006-01-02 15:04:05、RFC3339；只给日期的 until 含当天。
func parseListFilter(vals url.Values) (ds.ListFilter, error) {
	f := ds.ListFilter{
		Q:      strings.TrimSpace(vals.Get("q")),
		Source: strings.TrimSpace(vals.Get("source")),
	}
	if s := strings.TrimSpace(vals.Get("since")); s != "" {
		t, _, err := parseFlexTime(s)
		if err != nil {
			return f, fmt.Errorf("since 时间格式不对: %v（用 2006-01-02 或 2006-01-02 15:04:05）", err)
		}
		f.Since = &t
	}
	if s := strings.TrimSpace(vals.Get("until")); s != "" {
		t, dateOnly, err := parseFlexTime(s)
		if err != nil {
			return f, fmt.Errorf("until 时间格式不对: %v（用 2006-01-02 或 2006-01-02 15:04:05）", err)
		}
		if dateOnly {
			// 只看日期时，"到 12-09" 的语义是含 12-09 全天。
			t = t.Add(24*time.Hour - time.Millisecond)
		}
		f.Until = &t
	}
	if s := strings.TrimSpace(vals.Get("version")); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v <= 0 {
			return f, fmt.Errorf("version 必须是正整数: %q", s)
		}
		f.Version = &v
	}
	return f, nil
}

// parseFlexTime 解析几种常见时间写法，dateOnly 表示只给了日期。
func parseFlexTime(s string) (t time.Time, dateOnly bool, err error) {
	for _, layout := range []string{"2006-01-02", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if tm, e := time.ParseInLocation(layout, s, time.Local); e == nil {
			return tm, layout == "2006-01-02", nil
		}
	}
	if tm, e := time.Parse(time.RFC3339, s); e == nil {
		return tm.Local(), false, nil
	}
	return time.Time{}, false, fmt.Errorf("无法解析 %q", s)
}

// listSources 返回全部数据源，附带最新版本号与修改时间。
// 带检索条件时只返回命中的条目，并按修改时间倒序。
func (h *handler) listSources(w http.ResponseWriter, r *http.Request) {
	sp := h.eng.Export()
	meta, err := h.listMeta(r.Context(), ds.KindSource, r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	byName := make(map[string]ds.SourceSpec, len(sp.Sources))
	for _, s := range sp.Sources {
		byName[s.Name] = s
	}
	type item struct {
		ds.SourceSpec
		Version   int        `json:"version,omitempty"`
		UpdatedAt *time.Time `json:"updated_at,omitempty"`
	}
	build := func(name string) (item, bool) {
		s, ok := byName[name]
		if !ok {
			return item{}, false
		}
		it := item{SourceSpec: s}
		if m, ok := meta.byName[name]; ok {
			it.Version = m.Version
			at := m.CreatedAt
			it.UpdatedAt = &at
		}
		return it, true
	}
	out := make([]item, 0, len(sp.Sources))
	if meta.filtered {
		for _, name := range meta.order {
			if it, ok := build(name); ok {
				out = append(out, it)
			}
		}
	} else {
		for _, s := range sp.Sources {
			if it, ok := build(s.Name); ok {
				out = append(out, it)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	}
	writeOK(w, http.StatusOK, map[string]any{"sources": out})
}

func (h *handler) getSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, s := range h.eng.Export().Sources {
		if s.Name == name {
			writeOK(w, http.StatusOK, s)
			return
		}
	}
	writeErr(w, http.StatusNotFound, "source 不存在: "+name)
}

// listDataSets 返回所有数据集，附带最新版本号与修改时间，支持 q/since/until/version 检索。
func (h *handler) listDataSets(w http.ResponseWriter, r *http.Request) {
	sp := h.eng.Export()
	snap := h.eng.Snapshot()
	meta, err := h.listMeta(r.Context(), ds.KindDataSet, r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	infos := make(map[string]ds.DataSetInfo, len(snap.DataSets))
	for _, d := range snap.DataSets {
		infos[d.Name] = d
	}
	byName := make(map[string]ds.DataSetSpec, len(sp.DataSets))
	for _, d := range sp.DataSets {
		byName[d.Name] = d
	}
	type item struct {
		ds.DataSetSpec
		Params    []string   `json:"discovered_params,omitempty"`
		Version   int        `json:"version,omitempty"`
		UpdatedAt *time.Time `json:"updated_at,omitempty"`
	}
	build := func(name string) (item, bool) {
		d, ok := byName[name]
		if !ok {
			return item{}, false
		}
		it := item{DataSetSpec: d}
		if info, ok := infos[name]; ok {
			it.Params = info.Params
		}
		if m, ok := meta.byName[name]; ok {
			it.Version = m.Version
			at := m.CreatedAt
			it.UpdatedAt = &at
		}
		return it, true
	}
	out := make([]item, 0, len(sp.DataSets))
	if meta.filtered {
		for _, name := range meta.order {
			if it, ok := build(name); ok {
				out = append(out, it)
			}
		}
	} else {
		// 没有 HistoryStore 时也得让 source 过滤生效（有 HistoryStore 时存储层已经筛过）
		src := strings.TrimSpace(r.URL.Query().Get("source"))
		for _, d := range sp.DataSets {
			if src != "" && d.Source != src {
				continue
			}
			if it, ok := build(d.Name); ok {
				out = append(out, it)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	}
	writeOK(w, http.StatusOK, map[string]any{"datasets": out})
}

func (h *handler) getDataSet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	for _, d := range h.eng.Export().DataSets {
		if d.Name == name {
			writeOK(w, http.StatusOK, map[string]any{"spec": d, "info": h.infoOf(name)})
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
	// replace 模式要删掉没列出来的实体：先把「现在有哪些」记下来，
	// apply 之后就查不到了（引擎里已经没了）。
	var staleSources, staleDataSets []string
	if mode == ds.ApplyReplace && h.cfg.history != nil {
		if names, err := h.cfg.history.LatestNames(r.Context(), ds.KindSource); err == nil {
			keep := make(map[string]bool, len(spec.Sources))
			for _, s := range spec.Sources {
				keep[s.Name] = true
			}
			for _, n := range names {
				if !keep[n] {
					staleSources = append(staleSources, n)
				}
			}
		}
		if names, err := h.cfg.history.LatestNames(r.Context(), ds.KindDataSet); err == nil {
			keep := make(map[string]bool, len(spec.DataSets))
			for _, d := range spec.DataSets {
				keep[d.Name] = true
			}
			for _, n := range names {
				if !keep[n] {
					staleDataSets = append(staleDataSets, n)
				}
			}
		}
	}
	rev, err := h.eng.ApplySpec(spec, mode)
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	// 逐条记版本：只有内容真的变了才会产生新版本，所以整份提交也不会刷版本。
	for _, s := range spec.Sources {
		if _, err := h.saveSource(r.Context(), s); !h.persistOrFail(w, err) {
			return
		}
	}
	for _, d := range spec.DataSets {
		if _, err := h.saveDataSet(r.Context(), d); !h.persistOrFail(w, err) {
			return
		}
	}
	if h.cfg.store != nil {
		for _, name := range staleSources {
			if _, err := h.cfg.store.RemoveSource(r.Context(), name); !h.persistOrFail(w, err) {
				return
			}
		}
		for _, name := range staleDataSets {
			if _, err := h.cfg.store.RemoveDataSet(r.Context(), name); !h.persistOrFail(w, err) {
				return
			}
		}
	}
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "mode": mode.String()})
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
	ver, err := h.saveSource(r.Context(), spec)
	if !h.persistOrFail(w, err) {
		return
	}
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "name": spec.Name, "version": ver})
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
	ver, err := h.saveDataSet(r.Context(), spec)
	if !h.persistOrFail(w, err) {
		return
	}
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "name": spec.Name, "version": ver})
}

func (h *handler) deleteSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rev, err := h.eng.Apply(ds.RemoveSource(name))
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if h.cfg.store != nil {
		if _, err := h.cfg.store.RemoveSource(r.Context(), name); !h.persistOrFail(w, err) {
			return
		}
	}
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "removed": name})
}

func (h *handler) deleteDataSet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rev, err := h.eng.Apply(ds.RemoveDataSet(name))
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if h.cfg.store != nil {
		if _, err := h.cfg.store.RemoveDataSet(r.Context(), name); !h.persistOrFail(w, err) {
			return
		}
	}
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "rev": rev, "removed": name})
}

// ============================ 历史版本 ============================

// noHistory 在没有配置 HistoryStore 时统一回 501。
func (h *handler) noHistory(w http.ResponseWriter) bool {
	if h.cfg.history == nil {
		writeErr(w, http.StatusNotImplemented, "未启用历史版本（启动时未提供 HistoryStore）")
		return true
	}
	return false
}

// pathVersion 解析路径里的版本号。
func pathVersion(r *http.Request) (int, error) {
	s := r.PathValue("version")
	v, err := strconv.Atoi(s)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("版本号必须是正整数: %q", s)
	}
	return v, nil
}

func (h *handler) listSourceVersions(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	h.listVersions(w, r, ds.KindSource)
}

func (h *handler) listDataSetVersions(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	h.listVersions(w, r, ds.KindDataSet)
}

func (h *handler) listVersions(w http.ResponseWriter, r *http.Request, kind string) {
	name := r.PathValue("name")
	metas, err := h.cfg.history.ListVersions(r.Context(), kind, name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if metas == nil {
		metas = []ds.VersionMeta{}
	}
	writeOK(w, http.StatusOK, map[string]any{
		"name":     name,
		"kind":     kind,
		"versions": metas,
	})
}

func (h *handler) getSourceVersion(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	h.getVersion(w, r, ds.KindSource)
}

func (h *handler) getDataSetVersion(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	h.getVersion(w, r, ds.KindDataSet)
}

func (h *handler) getVersion(w http.ResponseWriter, r *http.Request, kind string) {
	name := r.PathValue("name")
	v, err := pathVersion(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	entry, err := h.cfg.history.GetVersion(r.Context(), kind, name, v)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeOK(w, http.StatusOK, map[string]any{
		"name":       entry.Name,
		"kind":       kind,
		"version":    entry.Version,
		"created_at": entry.CreatedAt,
		"applied":    entry.Applied,
		"spec":       entry.Spec,
	})
}

func (h *handler) restoreSource(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	name := r.PathValue("name")
	v, err := pathVersion(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	entry, err := h.cfg.history.GetVersion(r.Context(), ds.KindSource, name, v)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	var spec ds.SourceSpec
	if err := json.Unmarshal(entry.Spec, &spec); err != nil {
		writeErr(w, http.StatusInternalServerError, "历史版本 JSON 损坏: "+err.Error())
		return
	}
	if spec.SecretsMasked {
		writeErr(w, http.StatusBadRequest, "该历史版本的密钥已脱敏，无法直接回滚")
		return
	}
	rev, err := h.eng.ApplySpec(ds.Spec{Sources: []ds.SourceSpec{spec}}, ds.ApplyMerge)
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	// 不新增记录：把目标版本的 applied 置 1、原版本置 0（同一个事务）。
	if h.cfg.store != nil {
		if err := h.cfg.store.ApplyVersion(r.Context(), ds.KindSource, name, v); !h.persistOrFail(w, err) {
			return
		}
	}
	writeOK(w, http.StatusOK, map[string]any{
		"ok": true, "rev": rev, "name": name, "applied_version": v,
	})
}

func (h *handler) restoreDataSet(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	name := r.PathValue("name")
	v, err := pathVersion(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	entry, err := h.cfg.history.GetVersion(r.Context(), ds.KindDataSet, name, v)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	var spec ds.DataSetSpec
	if err := json.Unmarshal(entry.Spec, &spec); err != nil {
		writeErr(w, http.StatusInternalServerError, "历史版本 JSON 损坏: "+err.Error())
		return
	}
	rev, err := h.eng.ApplySpec(ds.Spec{DataSets: []ds.DataSetSpec{spec}}, ds.ApplyMerge)
	if err != nil {
		writeApplyErr(w, err, rev)
		return
	}
	if h.cfg.store != nil {
		if err := h.cfg.store.ApplyVersion(r.Context(), ds.KindDataSet, name, v); !h.persistOrFail(w, err) {
			return
		}
	}
	writeOK(w, http.StatusOK, map[string]any{
		"ok": true, "rev": rev, "name": name, "applied_version": v,
	})
}

func (h *handler) deleteSourceVersion(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	h.deleteVersion(w, r, ds.KindSource)
}

func (h *handler) deleteDataSetVersion(w http.ResponseWriter, r *http.Request) {
	if h.noHistory(w) {
		return
	}
	h.deleteVersion(w, r, ds.KindDataSet)
}

// deleteVersion 物理删除一条历史版本。当前生效的版本会被存储层拒绝（400）。
func (h *handler) deleteVersion(w http.ResponseWriter, r *http.Request, kind string) {
	if h.cfg.store == nil {
		writeErr(w, http.StatusNotImplemented, "未启用版本存储（启动时未提供 ConfigStore）")
		return
	}
	name := r.PathValue("name")
	v, err := pathVersion(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.cfg.store.DeleteVersion(r.Context(), kind, name, v); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeOK(w, http.StatusOK, map[string]any{"ok": true, "name": name, "removed_version": v})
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
	h.runQuery(w, r, name, params, limit)
}

// queryGet 是查询的 GET 形式：业务参数走 query string。
//
//	GET /datasets/rootCauseNotFilled/query?page=1&pageSize=3
//	GET /datasets/items/query?status=on&ids=1&ids=2      → ids 为数组（IN 列表）
//
// 规则：
//   - 每个 query key 就是一个业务参数；同名重复 key 解析成数组
//   - 值一律是字符串，声明了 int64/bool 的参数由引擎 Prepare 归一化
//   - 保留参数 _limit（下划线开头）：只限制本次返回行数，不进业务参数，
//     且不超过服务端 maxRows；不传就用服务端的 maxRows
//   - 响应加 Cache-Control: no-store，避免浏览器/代理缓存查询结果
func (h *handler) queryGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	params, limit := queryParamsFromURL(r.URL.Query(), h.cfg.maxRows)
	w.Header().Set("Cache-Control", "no-store")
	h.runQuery(w, r, name, params, limit)
}

// queryParamsFromURL 把 query string 解析成业务参数与行数上限。
func queryParamsFromURL(q url.Values, cap int) (map[string]any, int) {
	limit := cap
	if v := strings.TrimSpace(q.Get("_limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = min(n, cap)
		}
	}
	params := make(map[string]any, len(q))
	for k, vs := range q {
		if k == "_limit" {
			continue
		}
		switch len(vs) {
		case 0:
			continue
		case 1:
			params[k] = vs[0]
		default:
			items := make([]any, 0, len(vs))
			for _, v := range vs {
				items = append(items, v)
			}
			params[k] = items
		}
	}
	return params, limit
}

// runQuery 执行查询并写响应（POST / GET 两种入口共用）。
func (h *handler) runQuery(w http.ResponseWriter, r *http.Request, name string, params map[string]any, limit int) {
	cur, err := h.eng.Query(r.Context(), name, ds.Params(params))
	if err != nil {
		writeAPIErr(w, err)
		return
	}
	defer cur.Close()

	// HTTP 透传响应（raw_response）：直接把整份上游 JSON 作为 data 返回
	if rc, ok := cur.(interface{ Raw() (any, bool) }); ok {
		if v, isRaw := rc.Raw(); isRaw {
			writeOK(w, http.StatusOK, v)
			return
		}
	}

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
	data := map[string]any{
		"rows":      rows,
		"truncated": truncated,
	}
	pagingFields(data, cur)
	// HTTP 源可以声明 response_fields 从响应根提取字段（total/page/任意字段），这里并进 data。
	if mc, ok := cur.(interface{ Meta() map[string]any }); ok {
		for k, v := range mc.Meta() {
			if k == "rows" || k == "truncated" {
				continue
			}
			data[k] = v
		}
	}
	// 数据集若配了 output_names，最后统一改成分页字段的自定义名字（如 pageSize / totalCount）。
	renameOutputFields(data, h.eng.OutputNames(name))
	writeOK(w, http.StatusOK, data)
}

// renameOutputFields 按 output_names 把 data 里的规范分页字段改成自定义名。
// names 为空时不做任何事；只动 names 里列出的键，其余字段原样保留。
func renameOutputFields(data map[string]any, names map[string]string) {
	for canonical, custom := range names {
		if custom == "" || custom == canonical {
			continue
		}
		v, ok := data[canonical]
		if !ok {
			continue
		}
		delete(data, canonical)
		data[custom] = v
	}
}

// pagingFields 把分页信息补进 data，对齐常见列表接口的「当前页 / 页大小 / 总数」：
//
//	page        当前页码，从 1 开始（由 offset/limit 推出）
//	page_size   每页条数（= 本次生效的 limit）
//	total       命中总行数（不受 LIMIT 影响）；count=none 时为 null
//	total_pages 总页数（total 已知时才有）
//	has_more    是否还有下一页
//
// 原始入参 limit / offset 属于内部细节，不对外暴露。
// 只有 dataset 声明了 paging 才会带上这些字段。
func pagingFields(out map[string]any, cur any) {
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

// 统一响应体：
//
//	成功 {"code":0,"message":"ok","data":...}
//	失败 {"code":<HTTP 状态码>,"message":"错误信息","data":null}
//
// code 为 0 表示成功，非 0 即失败（取 HTTP 状态码，便于调用方分支处理）。
func writeOK(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, map[string]any{"code": 0, "message": "ok", "data": data})
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"code": status, "message": msg, "data": nil})
}

// writeAPIErr 把 SDK 错误映射成状态码。
func writeAPIErr(w http.ResponseWriter, err error) {
	status, _ := statusOf(err)
	writeJSON(w, status, map[string]any{"code": status, "message": err.Error(), "data": nil})
}

// writeApplyErr 处理 Apply 失败：配置整体回滚，当前 rev 不变。
func writeApplyErr(w http.ResponseWriter, err error, rev int64) {
	status, _ := statusOf(err)
	writeJSON(w, status, map[string]any{
		"code": status, "message": err.Error(),
		"data": map[string]any{"rev": rev, "applied": false},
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

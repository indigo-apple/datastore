package api

import (
	"context"
	"net/http"
	"time"

	ds "github.com/indigo-apple/datastore"
)

// 试跑接口的行数上限与超时：目的是「验证配置对不对」，不是导出数据。
const (
	defaultTestRows = 5
	maxTestRows     = 50
	testTimeout     = 15 * time.Second
)

// ============================ 数据源连通性测试 ============================

// testSource 用请求体里**尚未保存**的数据源配置测一次连通性。
//
// 它构造一个临时数据源（不进引擎、不影响在线配置），Ping 成功后即丢弃，
// 所以「先测通再保存」不会把错配置写进运行中的引擎。
func (h *handler) testSource(w http.ResponseWriter, r *http.Request) {
	var spec ds.SourceSpec
	if err := h.decode(r, &spec); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if spec.Name == "" {
		spec.Name = "test"
	}
	src, err := ds.BuildSource(spec)
	if err != nil {
		// 配置层面的错（字段缺失 / DSN 拼不出来）也是「测试失败」，用 200 让 UI 统一展示。
		writeOK(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	defer src.Close()
	h.pingAndReport(w, spec.Name, src)
}

// testSavedSource 测试一个已经注册（正在服务）的数据源。
func (h *handler) testSavedSource(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	src, ok := h.eng.SourceDriver(name)
	if !ok {
		writeErr(w, http.StatusNotFound, "source 不存在: "+name)
		return
	}
	h.pingAndReport(w, name, src)
}

// pingAndReport 执行 Ping 并按统一结构返回结果与附加信息。
func (h *handler) pingAndReport(w http.ResponseWriter, name string, src ds.Source) {
	out := map[string]any{"ok": true, "name": name, "type": src.Type(), "addr": describeOf(src)}

	pinger, ok := src.(ds.Pinger)
	if !ok {
		out["detail"] = "该数据源类型未实现连通性自检，配置本身已通过校验"
		writeOK(w, http.StatusOK, out)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	if err := pinger.Ping(ctx); err != nil {
		out["ok"] = false
		out["error"] = err.Error()
		writeOK(w, http.StatusOK, out)
		return
	}

	switch s := src.(type) {
	case interface {
		ServerVersion(context.Context) (string, error)
	}:
		if v, err := s.ServerVersion(ctx); err == nil {
			out["server_version"] = v
		}
	case interface{ Status() int }:
		if code := s.Status(); code > 0 {
			out["http_status"] = code
		}
	}
	writeOK(w, http.StatusOK, out)
}

// describeOf 取脱敏连接描述（未实现则返回空串）。
func describeOf(s ds.Source) string {
	if d, ok := s.(interface{ Describe() string }); ok {
		return d.Describe()
	}
	return ""
}

// ============================ 数据集试跑 ============================

// testDataSetReq 把数据集定义与测试参数分开：dataset 是待测配置，params 是这次的入参。
type testDataSetReq struct {
	DataSet ds.DataSetSpec `json:"dataset"`
	Params  map[string]any `json:"params,omitempty"`
	Limit   int            `json:"limit,omitempty"`
}

// testDataSet 用尚未保存的数据集定义对一个已注册数据源试跑一次。
func (h *handler) testDataSet(w http.ResponseWriter, r *http.Request) {
	var req testDataSetReq
	if err := h.decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultTestRows
	}
	if limit > maxTestRows {
		limit = maxTestRows
	}

	cur, err := h.eng.QuerySpec(r.Context(), req.DataSet, ds.Params(req.Params))
	if err != nil {
		writeOK(w, http.StatusOK, map[string]any{
			"ok": false, "error": err.Error(),
		})
		return
	}
	defer cur.Close()

	// HTTP 透传响应（raw_response）：直接返回整份上游 JSON
	if rc, ok := cur.(interface{ Raw() (any, bool) }); ok {
		if v, isRaw := rc.Raw(); isRaw {
			writeOK(w, http.StatusOK, map[string]any{"ok": true, "raw": v})
			return
		}
	}

	rows := make([]ds.Row, 0, limit)
	truncated := false
	for cur.Next() {
		if len(rows) >= limit {
			truncated = true
			break
		}
		rows = append(rows, cur.Row())
	}
	out := map[string]any{
		"ok":        true,
		"columns":   cur.Columns(),
		"rows":      rows,
		"count":     len(rows),
		"truncated": truncated,
	}
	pagingFields(out, cur)
	if mc, ok := cur.(interface{ Meta() map[string]any }); ok {
		for k, v := range mc.Meta() {
			if k == "rows" || k == "truncated" {
				continue
			}
			out[k] = v
		}
	}
	renameOutputFields(out, req.DataSet.OutputNames)
	if err := cur.Err(); err != nil {
		// 已经拿到的行照旧返回，方便对着结果定位是哪一步出错。
		out["ok"] = false
		out["error"] = err.Error()
		writeOK(w, http.StatusOK, out)
		return
	}
	writeOK(w, http.StatusOK, out)
}

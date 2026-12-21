package datastore

import (
	"encoding/json"
	"strings"
	"testing"
)

const sampleSpecJSON = `{
  "sources": [
    {"name": "crm", "type": "mysql", "dsn": "u:p%40ss@tcp(10.0.0.5:3306)/erp?charset=utf8mb4", "pool": 20}
  ],
  "datasets": [
    {
      "name": "crm.orders",
      "source": "crm",
      "sql": "SELECT id, amount, status FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}} {{if hasKey . \"limit\"}} LIMIT :limit {{end}}",
      "sort_whitelist": {"newest": "id DESC"},
      "columns": [
        {"name": "id", "kind": "int64"},
        {"name": "amount", "kind": "decimal"},
        {"name": "status", "kind": "string"}
      ],
      "params": [{"name": "limit", "kind": "int64", "default": 100}],
      "max_rows": 500,
      "timeout": "5s"
    }
  ]
}`

func TestParseSpecAndApply(t *testing.T) {
	spec, err := ParseSpec([]byte(sampleSpecJSON))
	if err != nil {
		t.Fatalf("ParseSpec: %v", err)
	}
	eng, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	rev, err := eng.ApplySpec(spec, ApplyReplace)
	if err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}
	if rev != 2 {
		t.Fatalf("rev = %d, want 2", rev)
	}
	snap := eng.Snapshot()
	if len(snap.Sources) != 1 || snap.Sources[0].Type != "mysql" {
		t.Fatalf("sources = %+v", snap.Sources)
	}
	if len(snap.DataSets) != 1 {
		t.Fatalf("datasets = %+v", snap.DataSets)
	}
	d := snap.DataSets[0]
	if d.MaxRows != 500 || d.Timeout != "5s" {
		t.Fatalf("dataset info = %+v", d)
	}
	found := map[string]bool{}
	for _, p := range d.Params {
		found[p] = true
	}
	for _, want := range []string{"status", "limit"} {
		if !found[want] {
			t.Fatalf("params %v 缺少 %s", d.Params, want)
		}
	}

	// 合并模式：只改一个 dataset，source 保持
	rev, err = eng.ApplySpec(Spec{DataSets: []DataSetSpec{{
		Name:    "crm.orders2",
		Source:  "crm",
		SQL:     "SELECT id FROM orders",
		Columns: []ColumnSpec{{Name: "id", Kind: "int64"}},
	}}}, ApplyMerge)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if rev != 3 {
		t.Fatalf("rev = %d, want 3", rev)
	}
	if got := len(eng.Snapshot().DataSets); got != 2 {
		t.Fatalf("merge 后 datasets = %d, want 2", got)
	}

	// 替换模式：未列出的被删除
	if _, err := eng.ApplySpec(Spec{
		Sources:  spec.Sources,
		DataSets: spec.DataSets,
	}, ApplyReplace); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if got := len(eng.Snapshot().DataSets); got != 1 {
		t.Fatalf("replace 后 datasets = %d, want 1", got)
	}
}

func TestSpecValidation(t *testing.T) {
	cases := []struct {
		name string
		json string
		want string
	}{
		{"no name", `{"sources":[{"type":"mysql","dsn":"x"}]}`, "没有 name"},
		{"bad type", `{"sources":[{"name":"a","type":"redis"}]}`, "不支持的 source type"},
		{"no dsn", `{"sources":[{"name":"a","type":"mysql"}]}`, "需要 dsn，或至少同时提供 host 与 database"},
		{"no database", `{"sources":[{"name":"a","type":"mysql","host":"127.0.0.1"}]}`, "host 与 database"},
		{"bad port", `{"sources":[{"name":"a","type":"mysql","host":"h","database":"d","port":99999}]}`, "port 必须在"},
		{"no base url", `{"sources":[{"name":"a","type":"http"}]}`, "缺少 base_url"},
		{"no columns", `{"datasets":[{"name":"d","source":"s","sql":"SELECT 1"}]}`, "必须声明 columns"},
		{"no sql and no path", `{"datasets":[{"name":"d","source":"s","columns":[{"name":"id"}]}]}`, "无法推断 kind"},
		{"bad kind", `{"datasets":[{"name":"d","source":"s","sql":"SELECT 1","columns":[{"name":"id","kind":"money"}]}]}`, "未知类型"},
		{"unknown field", `{"sourcez":[]}`, "unknown field"},
	}
	for _, c := range cases {
		_, err := ParseSpec([]byte(c.json))
		if err == nil {
			t.Fatalf("%s: 期望报错", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: 错误 %q 不含 %q", c.name, err.Error(), c.want)
		}
	}
}

func TestExportMasksSecretsAndRoundTrips(t *testing.T) {
	spec, err := ParseSpec([]byte(sampleSpecJSON))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, err := eng.ApplySpec(spec, ApplyReplace); err != nil {
		t.Fatal(err)
	}

	// 默认导出：密码脱敏
	out := eng.Export()
	if len(out.Sources) != 1 {
		t.Fatalf("sources = %+v", out.Sources)
	}
	src := out.Sources[0]
	if !src.SecretsMasked {
		t.Fatal("导出应标记 secrets_masked")
	}
	if strings.Contains(src.DSN, "p%40ss") || strings.Contains(src.DSN, "p@ss") {
		t.Fatalf("DSN 未脱敏: %s", src.DSN)
	}
	if !strings.Contains(src.DSN, "***") {
		t.Fatalf("DSN 应含 ***: %s", src.DSN)
	}

	// 导出结果必须是合法可解析的配置
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := ParseSpec(b)
	if err != nil {
		t.Fatalf("导出结果不能再次解析: %v\n%s", err, b)
	}
	if len(reparsed.DataSets) != 1 || reparsed.DataSets[0].SQL == "" {
		t.Fatalf("导出丢了 dataset: %+v", reparsed.DataSets)
	}
	if reparsed.DataSets[0].MaxRows != 500 || reparsed.DataSets[0].Timeout != "5s" {
		t.Fatalf("导出丢了 dataset 设置: %+v", reparsed.DataSets[0])
	}

	// WithSecrets：返回原始明文
	raw := eng.Export(WithSecrets())
	// 明文导出以结构化字段为准（密码是 DSN 里的字面值，驱动不做转义）
	if raw.Sources[0].Password != "p%40ss" && raw.Sources[0].Password != "p@ss" {
		t.Fatalf("WithSecrets 未返回原始密码: %q", raw.Sources[0].Password)
	}
	if raw.Sources[0].Host != "10.0.0.5" || raw.Sources[0].Database != "erp" {
		t.Fatalf("WithSecrets 结构化字段丢失: %+v", raw.Sources[0])
	}
	if raw.Sources[0].SecretsMasked {
		t.Fatal("WithSecrets 不应标记脱敏")
	}
}

func TestExportHTTPMasked(t *testing.T) {
	eng, err := New(
		WithSource("h", HTTP("https://api.example.com/v2",
			Bearer("tok_123"), Header("X-Key", "secret"), QPS(5), PassThroughQuery(true))),
		WithDataSet("h.items",
			Endpoint("h", "GET", "/items", RecordsPath("data")),
			Columns(Col("id", String)),
			Pagination(CursorPagination("data.next", "cursor")),
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	out := eng.Export()
	if len(out.Sources) != 1 {
		t.Fatalf("sources = %+v", out.Sources)
	}
	s := out.Sources[0]
	if s.BaseURL != "https://api.example.com/v2" {
		t.Fatalf("base_url = %q", s.BaseURL)
	}
	if s.Bearer != "***" {
		t.Fatalf("bearer 未脱敏: %q", s.Bearer)
	}
	if s.Headers["X-Key"] != "***" {
		t.Fatalf("header 未脱敏: %+v", s.Headers)
	}
	if s.QPS != 5 || !s.PassThroughQuery {
		t.Fatalf("http 选项丢失: %+v", s)
	}
	if len(out.DataSets) != 1 {
		t.Fatalf("datasets = %+v", out.DataSets)
	}
	d := out.DataSets[0]
	if d.Path != "/items" || d.RecordsPath != "data" || d.Method != "GET" {
		t.Fatalf("http dataset = %+v", d)
	}
	if d.Pager == nil || d.Pager.Mode != "cursor" || d.Pager.CursorField != "data.next" {
		t.Fatalf("pager = %+v", d.Pager)
	}
}

func TestApplySpecFailureKeepsOldConfig(t *testing.T) {
	spec, _ := ParseSpec([]byte(sampleSpecJSON))
	eng, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	rev, err := eng.ApplySpec(spec, ApplyReplace)
	if err != nil {
		t.Fatal(err)
	}

	// 引用了不存在的 source → 整批失败，rev 不变
	bad := Spec{DataSets: []DataSetSpec{{
		Name: "x", Source: "nope", SQL: "SELECT 1", Columns: []ColumnSpec{{Name: "id"}},
	}}}
	gotRev, err := eng.ApplySpec(bad, ApplyMerge)
	if err == nil {
		t.Fatal("期望失败")
	}
	if gotRev != rev || eng.Rev() != rev {
		t.Fatalf("失败后 rev = %d/%d, want %d", gotRev, eng.Rev(), rev)
	}
	if len(eng.Snapshot().DataSets) != 1 {
		t.Fatal("失败后旧配置被破坏")
	}
}

// TestStructuredMySQLSource 验证「host/port/user/password/database」写法：
// 能拼出正确的连接串，导出时结构化字段可直接回填表单（密码脱敏）。
func TestStructuredMySQLSource(t *testing.T) {
	eng, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	sp := Spec{Sources: []SourceSpec{{
		Name: "mes", Type: "mysql",
		Host: "127.0.0.1", Port: 3308,
		User: "mes", Password: "mes123456", Database: "mes_platform",
		Params: map[string]string{"charset": "utf8mb4"},
	}}}
	if _, err := eng.ApplySpec(sp, ApplyMerge); err != nil {
		t.Fatalf("结构化 source 应用失败: %v", err)
	}

	snap := eng.Snapshot()
	if len(snap.Sources) != 1 || snap.Sources[0].Addr != "mysql://127.0.0.1:3308/mes_platform" {
		t.Fatalf("snapshot = %+v", snap.Sources)
	}

	out := eng.Export()
	if len(out.Sources) != 1 {
		t.Fatalf("export = %+v", out.Sources)
	}
	s := out.Sources[0]
	if s.Host != "127.0.0.1" || s.Port != 3308 || s.User != "mes" || s.Database != "mes_platform" {
		t.Fatalf("结构化字段回填不全: %+v", s)
	}
	if s.Password != "***" {
		t.Fatalf("密码必须脱敏: %q", s.Password)
	}
	if s.Params["charset"] != "utf8mb4" {
		t.Fatalf("附加参数丢失: %+v", s.Params)
	}

	// 导出的（脱敏）配置本身必须是合法配置，方便填好密码后整份回灌
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseSpec(b); err != nil {
		t.Fatalf("导出结果不能再解析: %v\n%s", err, b)
	}

	// 明文导出保留原文，便于整份迁移
	raw := eng.Export(WithSecrets()).Sources[0]
	if raw.Password != "mes123456" {
		t.Fatalf("WithSecrets 未返回原密码: %q", raw.Password)
	}
}

// output_names 要能经 Spec 往返（应用 → 导出不丢），并且引擎能查到。
func TestOutputNamesSpecRoundTrip(t *testing.T) {
	raw := `{
  "sources": [{"name": "erp", "type": "mysql", "dsn": "u:p@tcp(127.0.0.1:3306)/db"}],
  "datasets": [{
    "name": "orders", "source": "erp",
    "sql": "SELECT id FROM orders",
    "columns": [{"name": "id", "kind": "int64"}],
    "paging": {"mode": "auto", "count": "auto"},
    "output_names": {"page": "pageNum", "page_size": "pageSize", "total": "totalCount", "total_pages": "totalPages"}
  }]
}`
	spec, err := ParseSpec([]byte(raw))
	if err != nil {
		t.Fatalf("ParseSpec: %v", err)
	}
	eng, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, err := eng.ApplySpec(spec, ApplyReplace); err != nil {
		t.Fatalf("ApplySpec: %v", err)
	}
	names := eng.OutputNames("orders")
	if names["page"] != "pageNum" || names["page_size"] != "pageSize" || names["total"] != "totalCount" {
		t.Fatalf("引擎 OutputNames 不对: %#v", names)
	}
	out := eng.Export()
	if len(out.DataSets) != 1 || out.DataSets[0].OutputNames["total_pages"] != "totalPages" {
		t.Fatalf("Export 丢了 output_names: %#v", out.DataSets)
	}
	// 未配置 output_names 的数据集返回 nil
	if got := eng.OutputNames("nope"); got != nil {
		t.Fatalf("不存在的数据集应返回 nil: %#v", got)
	}
}

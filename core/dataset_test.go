package core

import (
	"errors"
	"strings"
	"testing"
)

func newTestDataSet() *DataSet {
	d := NewDataSet("orders")
	d.Source = "crm"
	d.Kind = SQLQuery
	d.SQLText = `SELECT id FROM orders WHERE 1=1
        {{if .status}} AND status = :status {{end}}
        {{if hasKey . "limit"}} LIMIT :limit {{end}}`
	d.Cols = []Column{Col("id", Int64)}
	d.Decls["limit"] = &ParamDecl{Kind: Int64, Default: 100, HasDef: true}
	return d
}

func TestDataSetCompileBuildInfoSpec(t *testing.T) {
	d := newTestDataSet()
	if err := d.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}

	q, args, eff, err := d.BuildSQL(Params{"status": "paid"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "status = ?") || !strings.Contains(q, "LIMIT ?") {
		t.Fatalf("sql = %q", q)
	}
	if len(args) != 2 || args[0] != "paid" || args[1] != int64(100) {
		t.Fatalf("args = %v", args)
	}
	if len(eff) != 2 {
		t.Fatalf("effective params = %v", eff)
	}
	// 不传 status → 该条件整段消失
	q2, _, _, err := d.BuildSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(q2, "status") {
		t.Fatalf("未传参数时条件未裁剪: %q", q2)
	}

	info := d.Info(7)
	if info.Name != "orders" || info.Source != "crm" || info.Kind != "sql" {
		t.Fatalf("info = %+v", info)
	}
	if info.Rev != 7 || info.MaxRows != 10000 || info.Timeout != "10s" {
		t.Fatalf("info = %+v", info)
	}
	for _, want := range []string{"status", "limit"} {
		found := false
		for _, p := range info.Params {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("info.Params %v 缺少 %s", info.Params, want)
		}
	}

	sp := d.Spec()
	if sp.Name != "orders" || sp.Source != "crm" || sp.Kind != "sql" || sp.SQL != d.SQLText {
		t.Fatalf("spec = %+v", sp)
	}
	if len(sp.Columns) != 1 || sp.Columns[0].Kind != "int64" {
		t.Fatalf("spec columns = %+v", sp.Columns)
	}
	if len(sp.Params) != 1 || sp.Params[0].Name != "limit" || sp.Params[0].Default != 100 {
		t.Fatalf("spec params = %+v", sp.Params)
	}
	// 导出的 spec 必须能通过校验（可再次应用）
	if err := sp.Validate(); err != nil {
		t.Fatalf("导出的 spec 校验失败: %v", err)
	}
}

func TestDataSetCompileErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*DataSet)
		want   string
	}{
		{"no name", func(d *DataSet) { d.Name = "" }, "名字为空"},
		{"no source", func(d *DataSet) { d.Source = "" }, "未指定 source"},
		{"no cols", func(d *DataSet) { d.Cols = nil }, "必须声明 Columns"},
		{"dup col", func(d *DataSet) { d.Cols = []Column{Col("id", Int64), Col("id", String)} }, "列名重复"},
		{"empty sql", func(d *DataSet) { d.SQLText = "  " }, "SQL 为空"},
		{"bad tpl", func(d *DataSet) { d.SQLText = "SELECT {{if}}" }, "模板"},
		{"required+default", func(d *DataSet) {
			d.Decls["x"] = &ParamDecl{Required: true, Default: 1, HasDef: true}
		}, "既是必填又有默认值"},
		{"http no path", func(d *DataSet) { d.Kind = HTTPQuery; d.Path = "" }, "HTTP path 为空"},
		{"http bad tpl", func(d *DataSet) {
			d.Kind = HTTPQuery
			d.Path = "/x"
			d.QueryTpl = "a"
		}, "缺少 ="},
	}
	for _, c := range cases {
		d := newTestDataSet()
		c.mutate(d)
		err := d.Compile()
		if err == nil {
			t.Fatalf("%s: 期望报错", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: 错误 %q 不含 %q", c.name, err.Error(), c.want)
		}
		if !errors.Is(err, ErrConfig) {
			t.Fatalf("%s: 错误未归类为 ErrConfig: %v", c.name, err)
		}
	}
}

func TestDataSetPrepare(t *testing.T) {
	d := newTestDataSet()
	d.Decls["from"] = &ParamDecl{Kind: Time, Required: true}
	d.Decls["status"] = &ParamDecl{Kind: String, Enum: []string{"paid", "pending"}}
	d.Decls["n"] = &ParamDecl{Kind: Int64, Min: ptrF(1), Max: ptrF(10)}
	if err := d.Compile(); err != nil {
		t.Fatal(err)
	}

	// 必填缺失
	if _, _, err := d.Prepare(Params{}); !errors.Is(err, ErrParamMissing) {
		t.Fatalf("必填缺失应报 ErrParamMissing: %v", err)
	}
	// enum 不通过
	if _, _, err := d.Prepare(Params{"from": "2026-01-01", "status": "x"}); !errors.Is(err, ErrParamInvalid) {
		t.Fatalf("enum 应报 ErrParamInvalid: %v", err)
	}
	// min 越界
	if _, _, err := d.Prepare(Params{"from": "2026-01-01", "n": 0}); !errors.Is(err, ErrParamInvalid) {
		t.Fatalf("min 应报 ErrParamInvalid: %v", err)
	}
	// 默认值填充
	eff, names, err := d.Prepare(Params{"from": "2026-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	if eff["limit"] != int64(100) {
		t.Fatalf("默认值未填充: %v", eff)
	}
	if len(names) != 2 { // from + limit（status 未传）
		t.Fatalf("effective names = %v", names)
	}
}

func TestPagerSpecRoundTrip(t *testing.T) {
	p := CursorPagination("data.next", "cursor").WithLimitParam("limit").MaxPages(5)
	sp := p.Spec()
	if sp == nil || sp.Mode != "cursor" || sp.CursorField != "data.next" ||
		sp.CursorParam != "cursor" || sp.LimitParam != "limit" || sp.MaxPages != 5 {
		t.Fatalf("spec = %+v", sp)
	}
	back := PagerFromSpec(*sp)
	if back.Mode() != PageCursor || back.MaxPageCount() != 5 {
		t.Fatalf("round trip = %+v", back)
	}
	if field, param := back.Cursor(); field != "data.next" || param != "cursor" {
		t.Fatalf("cursor = %s/%s", field, param)
	}
	if !back.IsKey("cursor") || !back.IsKey("limit") || back.IsKey("other") {
		t.Fatal("IsKey 判定错误")
	}
	if o := OffsetPagination("offset", "limit"); o.Spec().Mode != "offset" {
		t.Fatal("offset spec 错误")
	}
	if pg := PagePagination("page", "limit"); pg.Spec().Mode != "page" {
		t.Fatal("page spec 错误")
	}
	if (Pager{}).Spec() != nil {
		t.Fatal("无分页应返回 nil spec")
	}
}

func ptrF(f float64) *float64 { return &f }

// output_names 只允许已知的分页字段，值不能重复、不能占保留键。
func TestValidateOutputNames(t *testing.T) {
	ok := map[string]string{"page": "pageNum", "page_size": "pageSize", "total": "totalCount"}
	if err := ValidateOutputNames("d", ok); err != nil {
		t.Fatalf("合法映射被拒: %v", err)
	}
	cases := []map[string]string{
		{"foo": "bar"},    // 不支持的字段
		{"page": ""},      // 空目标名
		{"page": "rows"},  // 保留键
		{"page": "total"}, // 与默认字段冲突
		{"page_size": "pageSize", "total": "pageSize"}, // 目标名重复
	}
	for i, m := range cases {
		if err := ValidateOutputNames("d", m); err == nil {
			t.Fatalf("用例 %d 应报错: %v", i, m)
		}
	}
}

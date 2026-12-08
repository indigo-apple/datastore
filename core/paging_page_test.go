package core

import (
	"testing"
)

// ============================ 页码入参（page_param） ============================

// 声明了 page_param 后，传 page=3 & limit=10 等价于 offset=20。
func TestPagingPageParamConvertsToOffset(t *testing.T) {
	d := compile(t, newPagingSet(
		"SELECT id FROM t {{if hasKey . \"limit\"}} LIMIT :limit OFFSET :offset {{end}}",
		SQLPaging{Mode: PagingSQL, PageParam: "page", DefaultLimit: 10}))

	_, args, _, err := d.BuildSQL(Params{"page": 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != int64(10) || args[1] != int64(20) {
		t.Fatalf("page=3 limit=10 应绑定 limit=10 offset=20，实际 %#v", args)
	}

	// 显式 offset 优先：同时传 page 与 offset 时不按页码重算
	_, args2, _, err := d.BuildSQL(Params{"page": 3, "offset": 5})
	if err != nil {
		t.Fatal(err)
	}
	if args2[1] != int64(5) {
		t.Fatalf("显式 offset 应优先，实际 offset=%#v", args2[1])
	}

	// page 小于 1 按第一页处理
	_, args3, _, err := d.BuildSQL(Params{"page": 0})
	if err != nil {
		t.Fatal(err)
	}
	if args3[1] != int64(0) {
		t.Fatalf("page=0 应落到 offset=0，实际 %#v", args3[1])
	}
}

// 没声明 page_param 时，page 只是个普通参数，不参与分页换算。
func TestPagingWithoutPageParamIgnoresPage(t *testing.T) {
	d := compile(t, newPagingSet(
		"SELECT id FROM t {{if hasKey . \"limit\"}} LIMIT :limit OFFSET :offset {{end}}",
		SQLPaging{Mode: PagingSQL, DefaultLimit: 10}))
	_, args, _, err := d.BuildSQL(Params{"page": 3})
	if err != nil {
		t.Fatal(err)
	}
	if args[1] != int64(0) {
		t.Fatalf("未声明 page_param 时不该按 page 算 offset，实际 %#v", args[1])
	}
}

func TestPagingPageParamRoundTrip(t *testing.T) {
	in := SQLPaging{Mode: PagingSQL, Count: CountAuto, PageParam: "page", DefaultLimit: 10, MaxLimit: 100}
	out, err := PagingFromSpec(in.Spec())
	if err != nil {
		t.Fatal(err)
	}
	if out.PageParam != "page" {
		t.Fatalf("PageParam 未往返: %#v", out)
	}
}

// 严格模式下，引擎注入的 limit/offset/page 不该被当成未知参数。
func TestStrictModeAllowsPagingParams(t *testing.T) {
	d := newPagingSet("SELECT id FROM t ORDER BY id LIMIT 10",
		SQLPaging{Mode: PagingSQL, Count: CountAuto, PageParam: "page", DefaultLimit: 10})
	d.Strict = true
	if err := d.Compile(); err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if _, _, _, err := d.BuildSQL(Params{"page": 2}); err != nil {
		t.Fatalf("严格模式不该拦分页参数: %v", err)
	}
	// 真正的未知参数仍然要拦
	if _, _, _, err := d.BuildSQL(Params{"evil": 1}); err == nil {
		t.Fatal("严格模式应拦住未知参数")
	}
}

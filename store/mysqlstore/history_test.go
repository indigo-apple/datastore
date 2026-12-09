package mysqlstore

import (
	"encoding/json"
	"testing"
	"time"

	ds "github.com/indigo-apple/datastore"
)

// clean 清空版本化表与旧整份配置表，让每个用例从空库开始。
func clean(t *testing.T, s *Store) {
	t.Helper()
	for _, tbl := range []string{"ds_source", "ds_dataset", configTable} {
		if _, err := s.db.Exec("DELETE FROM " + tbl); err != nil {
			t.Fatalf("清空 %s: %v", tbl, err)
		}
	}
}

func srcSpec(name, host string) ds.SourceSpec {
	return ds.SourceSpec{
		Name: name, Type: "mysql", Host: host, Port: 3306,
		User: "u", Password: "p", Database: "d",
		Description: "测试数据源",
	}
}

func appliedOf(t *testing.T, s *Store, kind, name string) int {
	t.Helper()
	var v int
	err := s.db.QueryRow("SELECT COALESCE(MAX(version),0) FROM "+mustTable(t, kind)+" WHERE name = ? AND applied = 1", name).Scan(&v)
	if err != nil {
		t.Fatalf("查询 applied 版本: %v", err)
	}
	return v
}

func mustTable(t *testing.T, kind string) string {
	t.Helper()
	tbl, err := tableOf(kind)
	if err != nil {
		t.Fatal(err)
	}
	return tbl
}

func TestSourceVersioning(t *testing.T) {
	s, ctx := openTest(t)
	clean(t, s)

	v1, err := s.SaveSource(ctx, srcSpec("mes", "10.0.0.1"))
	if err != nil || v1 != 1 {
		t.Fatalf("首次保存 = v%d err=%v", v1, err)
	}
	if appliedOf(t, s, ds.KindSource, "mes") != 1 {
		t.Fatal("v1 应处于生效状态")
	}
	// 内容相同 → 不产生新版本
	if v, err := s.SaveSource(ctx, srcSpec("mes", "10.0.0.1")); err != nil || v != 1 {
		t.Fatalf("重复保存 = v%d err=%v, want v1", v, err)
	}
	// 改字段 → v2 生效
	if v, err := s.SaveSource(ctx, srcSpec("mes", "10.0.0.2")); err != nil || v != 2 {
		t.Fatalf("修改后 = v%d err=%v, want v2", v, err)
	}
	if got := appliedOf(t, s, ds.KindSource, "mes"); got != 2 {
		t.Fatalf("生效版本 = %d, want 2", got)
	}

	// 回滚到 v1：只切 applied，不新增行
	if err := s.ApplyVersion(ctx, ds.KindSource, "mes", 1); err != nil {
		t.Fatal(err)
	}
	if got := appliedOf(t, s, ds.KindSource, "mes"); got != 1 {
		t.Fatalf("回滚后生效版本 = %d, want 1", got)
	}
	metas, err := s.ListVersions(ctx, ds.KindSource, "mes")
	if err != nil || len(metas) != 2 {
		t.Fatalf("回滚后版本数 = %d err=%v, want 2（不新增）", len(metas), err)
	}
	if !metas[1].Applied || metas[0].Applied {
		t.Fatalf("applied 标记不对: %+v", metas)
	}

	// 删除历史 v2（此时不生效）→ 成功；删生效中的 v1 → 报错
	if err := s.DeleteVersion(ctx, ds.KindSource, "mes", 2); err != nil {
		t.Fatalf("删除历史版本失败: %v", err)
	}
	if err := s.DeleteVersion(ctx, ds.KindSource, "mes", 1); err == nil {
		t.Fatal("删除生效版本应报错")
	}
	// 删实体：历史保留但全部不生效
	if _, err := s.RemoveSource(ctx, "mes"); err != nil {
		t.Fatal(err)
	}
	if names, _ := s.LatestNames(ctx, ds.KindSource); len(names) != 0 {
		t.Fatalf("删除后 LatestNames = %v, want 空", names)
	}
	if metas, _ := s.ListVersions(ctx, ds.KindSource, "mes"); len(metas) != 1 {
		t.Fatalf("删除实体后历史行数 = %d, want 1", len(metas))
	}
	// 删除不存在的实体是幂等的
	if _, err := s.RemoveSource(ctx, "never-existed"); err != nil {
		t.Fatalf("删除不存在的实体应幂等: %v", err)
	}
}

func TestDataSetVersioningAndLoad(t *testing.T) {
	s, ctx := openTest(t)
	clean(t, s)

	if _, err := s.SaveSource(ctx, srcSpec("mes", "10.0.0.1")); err != nil {
		t.Fatal(err)
	}
	d := ds.DataSetSpec{
		Name: "mes.orders", Source: "mes", Kind: "sql", Description: "工单列表",
		SQL:     "SELECT id FROM t",
		Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}},
	}
	if v, err := s.SaveDataSet(ctx, d); err != nil || v != 1 {
		t.Fatalf("保存 dataset = v%d err=%v", v, err)
	}
	d.MaxRows = 500
	if v, err := s.SaveDataSet(ctx, d); err != nil || v != 2 {
		t.Fatalf("修改 dataset = v%d err=%v", v, err)
	}

	sp, ok, err := s.Load(ctx)
	if err != nil || !ok {
		t.Fatalf("Load ok=%v err=%v", ok, err)
	}
	if len(sp.Sources) != 1 || len(sp.DataSets) != 1 {
		t.Fatalf("Load = %d sources / %d datasets", len(sp.Sources), len(sp.DataSets))
	}
	if sp.DataSets[0].MaxRows != 500 {
		t.Fatalf("Load 拿到旧版本: max_rows=%d", sp.DataSets[0].MaxRows)
	}
	if sp.Sources[0].Description != "测试数据源" || sp.DataSets[0].Description != "工单列表" {
		t.Fatalf("description 丢了: %+v / %+v", sp.Sources[0], sp.DataSets[0])
	}
	if n, err := s.Rev(ctx); err != nil || n != 3 {
		t.Fatalf("Rev = %d err=%v, want 3", n, err)
	}
}

func TestListFiltered(t *testing.T) {
	s, ctx := openTest(t)
	clean(t, s)

	for _, spec := range []ds.DataSetSpec{
		{Name: "orders", Source: "mysql_a", Kind: "sql"},
		{Name: "order_items", Source: "mysql_a", Kind: "sql"},
		{Name: "users", Source: "pg_b", Kind: "sql"},
	} {
		spec.SQL = "SELECT 1"
		spec.Columns = []ds.ColumnSpec{{Name: "id", Kind: "int64"}}
		if _, err := s.SaveDataSet(ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	// users 升到 v2
	u := ds.DataSetSpec{Name: "users", Source: "pg_b", Kind: "sql", SQL: "SELECT 2",
		Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}}}
	if _, err := s.SaveDataSet(ctx, u); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Q: "order"})
	if err != nil || len(got) != 2 {
		t.Fatalf("q=order → %d err=%v, want 2", len(got), err)
	}
	one := 1
	got, _ = s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Version: &one})
	if len(got) != 2 {
		t.Fatalf("version=1 → %d, want 2", len(got))
	}
	two := 2
	got, _ = s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Version: &two})
	if len(got) != 1 || got[0].Name != "users" {
		t.Fatalf("version=2 → %+v", got)
	}

	got, _ = s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Source: "mysql_a"})
	if len(got) != 2 {
		t.Fatalf("source=mysql_a → %d, want 2", len(got))
	}
	got, _ = s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Source: "nope"})
	if len(got) != 0 {
		t.Fatalf("source=nope → %d, want 0", len(got))
	}

	future := time.Now().Add(24 * time.Hour)
	if got, _ := s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Since: &future}); len(got) != 0 {
		t.Fatalf("since=未来 → %d, want 0", len(got))
	}
	past := time.Now().Add(-24 * time.Hour)
	if got, _ := s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Since: &past}); len(got) != 3 {
		t.Fatalf("since=昨天 → %d, want 3", len(got))
	}

	// 删除后不再出现
	if _, err := s.RemoveDataSet(ctx, "users"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{}); len(got) != 2 {
		t.Fatalf("删除后列表 %d, want 2", len(got))
	}
}

// TestSeedFromLegacy 覆盖老库升级：ds_config 里的一份整份配置拆成每条 v1，且只播一次。
func TestSeedFromLegacy(t *testing.T) {
	s, ctx := openTest(t)
	clean(t, s)

	legacy := ds.Spec{
		Sources: []ds.SourceSpec{srcSpec("web", "10.0.0.9")},
		DataSets: []ds.DataSetSpec{{
			Name: "items", Source: "web", Kind: "sql",
			SQL: "SELECT 1", Columns: []ds.ColumnSpec{{Name: "id", Kind: "int64"}},
		}},
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO "+configTable+" (id, rev, spec_json) VALUES (1, 1, ?) "+
		"ON DUPLICATE KEY UPDATE rev = rev + 1, spec_json = VALUES(spec_json)", b); err != nil {
		t.Fatal(err)
	}

	n, err := s.SeedFromLegacy(ctx)
	if err != nil || n != 2 {
		t.Fatalf("播种 = %d err=%v, want 2", n, err)
	}
	if n2, err := s.SeedFromLegacy(ctx); err != nil || n2 != 0 {
		t.Fatalf("二次播种 = %d err=%v, want 0", n2, err)
	}
	sp, ok, err := s.Load(ctx)
	if err != nil || !ok || len(sp.Sources) != 1 || len(sp.DataSets) != 1 {
		t.Fatalf("播种后 Load = %+v ok=%v err=%v", sp, ok, err)
	}
}

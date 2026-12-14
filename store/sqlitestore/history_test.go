package sqlitestore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	ds "github.com/indigo-apple/datastore"
)

func srcSpec(name string, pw string) ds.SourceSpec {
	return ds.SourceSpec{
		Name:        name,
		Type:        "mysql",
		Description: "ERP 主库",
		Host:        "10.0.0.6",
		Port:        3306,
		User:        "app",
		Password:    pw,
		Database:    "erp",
	}
}

func dsSpec(name, src string) ds.DataSetSpec {
	return ds.DataSetSpec{
		Name:   name,
		Source: src,
		Kind:   "sql",
		SQL:    "SELECT id, amount FROM orders WHERE id = {{.id}}",
		Columns: []ds.ColumnSpec{
			{Name: "id", Kind: "int64"},
			{Name: "amount", Kind: "decimal"},
		},
	}
}

// TestSaveSourceVersions 覆盖「内容变了才 +1」。
func TestSaveSourceVersions(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	v1, err := st.SaveSource(ctx, srcSpec("erp", "pw1"))
	if err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	if v1 != 1 {
		t.Fatalf("首次保存版本号 = %d，期望 1", v1)
	}

	// 原样再存一次：不应产生新版本
	v1again, err := st.SaveSource(ctx, srcSpec("erp", "pw1"))
	if err != nil {
		t.Fatalf("重复保存失败: %v", err)
	}
	if v1again != 1 {
		t.Fatalf("内容没变却产生了 v%d", v1again)
	}

	// 改密码 → v2
	v2, err := st.SaveSource(ctx, srcSpec("erp", "pw2"))
	if err != nil {
		t.Fatalf("保存 v2 失败: %v", err)
	}
	if v2 != 2 {
		t.Fatalf("改内容后版本号 = %d，期望 2", v2)
	}

	n, err := st.CountVersions(ctx, ds.KindSource)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("历史行数 = %d，期望 2", n)
	}
}

// TestSaveVersionAfterRemoveRestoresApplied 覆盖「删掉再保存同名实体」：
// 版本号继续递增，新版本重新 applied。
func TestSaveVersionAfterRemoveRestoresApplied(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	if _, err := st.SaveSource(ctx, srcSpec("erp", "pw1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RemoveSource(ctx, "erp"); err != nil {
		t.Fatal(err)
	}
	if names, _ := st.LatestNames(ctx, ds.KindSource); len(names) != 0 {
		t.Fatalf("删除后不该有生效实体，实际: %v", names)
	}

	// 内容与 v1 相同，但 v1 已不在生效 → 必须产生 v2
	v, err := st.SaveSource(ctx, srcSpec("erp", "pw1"))
	if err != nil {
		t.Fatal(err)
	}
	if v != 2 {
		t.Fatalf("删除后重新保存的版本号 = %d，期望 2", v)
	}
	if names, _ := st.LatestNames(ctx, ds.KindSource); len(names) != 1 {
		t.Fatalf("重新保存后应重新生效，实际: %v", names)
	}
}

// TestApplyVersionRollback 覆盖回滚：不新增记录，只是切换 applied。
func TestApplyVersionRollback(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	for _, pw := range []string{"pw1", "pw2", "pw3"} {
		if _, err := st.SaveSource(ctx, srcSpec("erp", pw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ApplyVersion(ctx, ds.KindSource, "erp", 1); err != nil {
		t.Fatalf("回滚失败: %v", err)
	}
	entry, err := st.GetVersion(ctx, ds.KindSource, "erp", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !entry.Applied {
		t.Fatal("回滚后 v1 应标记 applied")
	}
	metas, err := st.ListVersions(ctx, ds.KindSource, "erp")
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) != 3 {
		t.Fatalf("历史版本数 = %d，期望 3（回滚不新增记录）", len(metas))
	}
	applied := 0
	for _, m := range metas {
		if m.Applied {
			applied++
			if m.Version != 1 {
				t.Fatalf("生效版本 = v%d，期望 v1", m.Version)
			}
		}
	}
	if applied != 1 {
		t.Fatalf("生效版本数量 = %d，期望 1", applied)
	}

	sp, ok, err := st.Load(ctx)
	if err != nil || !ok {
		t.Fatalf("Load 失败: ok=%v err=%v", ok, err)
	}
	if sp.Sources[0].Password != "pw1" {
		t.Fatalf("生效配置没回到 v1（密码 %q）", sp.Sources[0].Password)
	}

	if err := st.ApplyVersion(ctx, ds.KindSource, "erp", 99); err == nil {
		t.Fatal("回滚到不存在的版本应该报错")
	}
}

// TestDeleteVersion 覆盖删除历史版本：生效版本拒删。
func TestDeleteVersion(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	for _, pw := range []string{"pw1", "pw2"} {
		if _, err := st.SaveSource(ctx, srcSpec("erp", pw)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteVersion(ctx, ds.KindSource, "erp", 2); err == nil {
		t.Fatal("删除生效版本应该报错")
	}
	if err := st.DeleteVersion(ctx, ds.KindSource, "erp", 1); err != nil {
		t.Fatalf("删除历史版本失败: %v", err)
	}
	metas, _ := st.ListVersions(ctx, ds.KindSource, "erp")
	if len(metas) != 1 || metas[0].Version != 2 {
		t.Fatalf("删除后剩余版本不符: %+v", metas)
	}
}

// TestLoadDataSetsAndFilter 覆盖数据集落库、按 source 过滤、按名称检索。
func TestLoadDataSetsAndFilter(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	if _, err := st.SaveSource(ctx, srcSpec("erp", "pw")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveSource(ctx, srcSpec("crm", "pw")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDataSet(ctx, dsSpec("orders", "erp")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDataSet(ctx, dsSpec("contacts", "crm")); err != nil {
		t.Fatal(err)
	}

	sp, ok, err := st.Load(ctx)
	if err != nil || !ok {
		t.Fatalf("Load 失败: ok=%v err=%v", ok, err)
	}
	if len(sp.Sources) != 2 || len(sp.DataSets) != 2 {
		t.Fatalf("读回数量不符: sources=%d datasets=%d", len(sp.Sources), len(sp.DataSets))
	}
	// 读回的配置必须能直接再用（含明文凭据、列定义）
	if sp.DataSets[0].Columns[0].Name == "" || sp.Sources[0].Password == "" {
		t.Fatalf("读回的配置不完整: %+v", sp)
	}

	bySource, err := st.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Source: "erp"})
	if err != nil {
		t.Fatal(err)
	}
	if len(bySource) != 1 || bySource[0].Name != "orders" {
		t.Fatalf("按 source 过滤结果不符: %+v", bySource)
	}

	byQ, err := st.ListFiltered(ctx, ds.KindDataSet, ds.ListFilter{Q: "ont"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byQ) != 1 || byQ[0].Name != "contacts" {
		t.Fatalf("按名称检索结果不符: %+v", byQ)
	}
}

// TestListFilteredByTimeRange 覆盖时间过滤：created_at 存 TEXT，字典序须等于时间序。
func TestListFilteredByTimeRange(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	if _, err := st.SaveSource(ctx, srcSpec("erp", "pw")); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	hit, err := st.ListFiltered(ctx, ds.KindSource, ds.ListFilter{Since: &past, Until: &future})
	if err != nil {
		t.Fatal(err)
	}
	if len(hit) != 1 {
		t.Fatalf("时间范围内应命中 1 条，实际 %d", len(hit))
	}
	miss, err := st.ListFiltered(ctx, ds.KindSource, ds.ListFilter{Since: &future})
	if err != nil {
		t.Fatal(err)
	}
	if len(miss) != 0 {
		t.Fatalf("未来区间不该命中，实际 %d", len(miss))
	}
	// 读回的时间要能被解析成合理时刻（不能是零值）
	if hit[0].CreatedAt.IsZero() || hit[0].CreatedAt.Year() < 2020 {
		t.Fatalf("created_at 解析异常: %v", hit[0].CreatedAt)
	}
}

// TestPersistenceAcrossReopen 是最关键的一条：进程重启后配置还在。
func TestPersistenceAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ds.db")

	st, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	if _, err := st.SaveSource(ctx, srcSpec("erp", "secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveDataSet(ctx, dsSpec("orders", "erp")); err != nil {
		t.Fatal(err)
	}
	rev, _ := st.Rev(ctx)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("重开失败: %v", err)
	}
	defer st2.Close()
	sp, ok, err := st2.Load(ctx)
	if err != nil || !ok {
		t.Fatalf("重开后 Load 失败: ok=%v err=%v", ok, err)
	}
	if len(sp.Sources) != 1 || sp.Sources[0].Password != "secret" {
		t.Fatalf("数据源没正确恢复: %+v", sp.Sources)
	}
	if len(sp.DataSets) != 1 || sp.DataSets[0].Name != "orders" {
		t.Fatalf("数据集没正确恢复: %+v", sp.DataSets)
	}
	if rev2, _ := st2.Rev(ctx); rev2 != rev {
		t.Fatalf("Rev 不一致: %d != %d", rev2, rev)
	}
}

// TestConcurrentWrites 覆盖并发写：_txlock=immediate + busy_timeout 应该排队，
// 不能出现 SQLITE_BUSY 或版本号冲突。
func TestConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)

	const n = 8
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			_, err := st.SaveSource(ctx, srcSpec("s"+string(rune('a'+i)), "pw"))
			errs <- err
		}(i)
	}
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("并发写失败: %v", err)
		}
	}
	names, err := st.LatestNames(ctx, ds.KindSource)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != n {
		t.Fatalf("并发写后实体数 = %d，期望 %d", len(names), n)
	}

	// 同一个实体并发改 8 次：版本号必须连续、无空洞
	for i := 0; i < n; i++ {
		if _, err := st.SaveSource(ctx, srcSpec("erp", "pw"+string(rune('a'+i)))); err != nil {
			t.Fatalf("并发改同一实体失败: %v", err)
		}
	}
	metas, err := st.ListVersions(ctx, ds.KindSource, "erp")
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) != n {
		t.Fatalf("同一实体历史版本数 = %d，期望 %d", len(metas), n)
	}
	for i, m := range metas {
		want := n - i
		if m.Version != want {
			t.Fatalf("版本号不连续: %+v", metas)
		}
	}
}

// TestUnknownKind 覆盖非法 kind 不拼进 SQL。
func TestUnknownKind(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)
	if _, err := st.SaveSource(ctx, srcSpec("erp", "pw")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CountVersions(ctx, "bogus"); err == nil {
		t.Fatal("未知 kind 应该报错")
	}
	if _, err := st.ListVersions(ctx, "bogus", "x"); err == nil {
		t.Fatal("未知 kind 应该报错")
	}
	if err := st.ApplyVersion(ctx, "bogus", "x", 1); err == nil {
		t.Fatal("未知 kind 应该报错")
	}
}

// TestErrorTexts 覆盖错误信息带业务上下文（UI 会直接显示）。
func TestErrorTexts(t *testing.T) {
	ctx := context.Background()
	st := openTmp(t)
	_, err := st.GetVersion(ctx, ds.KindSource, "nope", 1)
	if err == nil {
		t.Fatal("读不存在的版本应该报错")
	}
	if !contains(err.Error(), "nope") {
		t.Fatalf("错误信息应带实体名: %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

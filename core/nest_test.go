package core

import (
	"encoding/json"
	"testing"
)

func str(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func sampleNest() *NestSpec {
	return &NestSpec{
		Key: []string{"order_id"},
		Fields: []NestField{
			{Name: "id", Ref: "order_id"},
			{Name: "no", Ref: "order_no"},
			{Name: "customer", Object: []NestField{
				{Name: "id", Ref: "customer_id"},
				{Name: "name", Ref: "customer_name"},
			}},
			{Name: "items", Array: &NestArray{
				Key: []string{"item_id"},
				Fields: []NestField{
					{Name: "id", Ref: "item_id"},
					{Name: "sku", Ref: "sku"},
					{Name: "qty", Ref: "qty"},
				},
			}},
		},
	}
}

// 一对多折叠 + 笛卡尔积去重 + LEFT JOIN 空子行 + 一对一对象空值。
func TestNestFoldOneToMany(t *testing.T) {
	flat := []Row{
		{"order_id": int64(1), "order_no": "SO-1", "customer_id": int64(10), "customer_name": "ACME",
			"item_id": int64(100), "sku": "A", "qty": int64(2)},
		{"order_id": int64(1), "order_no": "SO-1", "customer_id": int64(10), "customer_name": "ACME",
			"item_id": int64(101), "sku": "B", "qty": int64(1)},
		// 第二个一对多子表造成的重复子行
		{"order_id": int64(1), "order_no": "SO-1", "customer_id": int64(10), "customer_name": "ACME",
			"item_id": int64(100), "sku": "A", "qty": int64(2)},
		// 父行没有客户也没有明细（LEFT JOIN 全 NULL）
		{"order_id": int64(2), "order_no": "SO-2"},
	}
	out := sampleNest().Fold(flat)
	if len(out) != 2 {
		t.Fatalf("父行数 = %d, want 2: %s", len(out), str(out))
	}
	if out[0]["id"] != int64(1) || out[0]["no"] != "SO-1" {
		t.Fatalf("父字段 = %s", str(out[0]))
	}
	cust, _ := out[0]["customer"].(Row)
	if cust == nil || cust["name"] != "ACME" {
		t.Fatalf("一对一对象 = %s", str(out[0]["customer"]))
	}
	items, _ := out[0]["items"].([]Row)
	if len(items) != 2 {
		t.Fatalf("子行数 = %d, want 2（重复子行要去重）: %s", len(items), str(out[0]["items"]))
	}
	if items[1]["sku"] != "B" || items[1]["qty"] != int64(1) {
		t.Fatalf("子行内容 = %s", str(items[1]))
	}

	if out[1]["customer"] != nil {
		t.Fatalf("空对象应是 null: %s", str(out[1]["customer"]))
	}
	empty, ok := out[1]["items"].([]Row)
	if !ok || len(empty) != 0 {
		t.Fatalf("空数组应是 []（不是 [null]）: %s", str(out[1]["items"]))
	}
}

// 不声明 key 时不分组：一行进一行出，只做整形（适合一对一 join）。
func TestNestWithoutKey(t *testing.T) {
	n := &NestSpec{Fields: []NestField{
		{Name: "id", Ref: "id"},
		{Name: "customer", Object: []NestField{{Name: "name", Ref: "cname"}}},
	}}
	out := n.Fold([]Row{
		{"id": int64(1), "cname": "A"},
		{"id": int64(2), "cname": "B"},
	})
	if len(out) != 2 {
		t.Fatalf("行数 = %d, want 2", len(out))
	}
	if c := out[1]["customer"].(Row); c["name"] != "B" {
		t.Fatalf("对象 = %s", str(out[1]))
	}
}

func TestNestValidate(t *testing.T) {
	cases := []struct {
		name string
		spec *NestSpec
		want string
	}{
		{"ok", sampleNest(), ""},
		{"缺 name", &NestSpec{Fields: []NestField{{Ref: "id"}}}, "没有 name"},
		{"两种形态", &NestSpec{Fields: []NestField{{Name: "x", Ref: "a", Object: []NestField{{Name: "y", Ref: "b"}}}}}, "必须且只能"},
		{"空数组", &NestSpec{Fields: []NestField{{Name: "x", Array: &NestArray{}}}}, "没有 fields"},
		{"引用含空白", &NestSpec{Fields: []NestField{{Name: "x", Ref: "a b"}}}, "含空白"},
	}
	for _, c := range cases {
		err := c.spec.Validate("ds", []string{"id"})
		if c.want == "" {
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			continue
		}
		if err == nil || !contains(err.Error(), c.want) {
			t.Fatalf("%s: err = %v, want 含 %q", c.name, err, c.want)
		}
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (len(sub) == 0 || indexOf(s, sub) >= 0)
}
func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

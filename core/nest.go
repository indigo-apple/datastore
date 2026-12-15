package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ============================ 嵌套输出（JOIN 结果折叠） ============================
//
// 关系库的 JOIN 结果是扁平笛卡尔积：一行 = 父字段 + 子字段 + 孙字段…。
// 直接返回给前端就得让人自己 group，容易写错；而"输出要有结构"这件事本身
// 是**投影**问题，不是 SQL 问题——SQL 保持平铺（还能走索引、分页、聚合），
// 折叠放在取数之后做。
//
// 声明方式（DataSetSpec.nest）：
//
//	"nest": {
//	  "key": ["id"],                       // 父行主键：决定"哪些行属于同一个父对象"
//	  "fields": [                          // 输出字段（顺序即输出顺序）
//	    {"name": "id",   "ref": "order_id"},          // 引用扁平结果列
//	    {"name": "no",   "ref": "order_no"},
//	    {"name": "customer", "object": [              // 一对一：取组内第一行
//	      {"name": "id",   "ref": "customer_id"},
//	      {"name": "name", "ref": "customer_name"}
//	    ]},
//	    {"name": "items", "array": {                  // 一对多：组内所有行去重后成数组
//	      "key": ["item_id"],
//	      "fields": [
//	        {"name": "id",  "ref": "item_id"},
//	        {"name": "sku", "ref": "sku"},
//	        {"name": "qty", "ref": "qty"}
//	      ]
//	    }}
//	  ]
//	}
//
// 三个要点：
//   - key 留空 = 不折叠，一行进一行出（只做「拍平 → 嵌套对象」的整形，适合一对一 join）；
//   - array.key 用来给子行去重：一个父 join 两个一对多子表时笛卡尔积会产生重复子行；
//   - 全 NULL 的子行（LEFT JOIN 没匹配上）会被丢掉，数组输出 [] 而不是 [null]。

// MaxNestChildren 限制单个数组最多折叠多少个子对象，防止笛卡尔积把内存吃爆。
const MaxNestChildren = 1000

// NestSpec 描述如何把扁平结果折叠成嵌套结构。
type NestSpec struct {
	// Key 是父行主键（引用扁平结果列）。为空表示不分组，逐行整形。
	Key []string `json:"key,omitempty"`
	// Fields 是输出的顶层字段，顺序决定输出顺序。
	Fields []NestField `json:"fields"`
}

// NestField 是输出里的一个字段：三选一——引用扁平列 / 嵌套对象 / 嵌套数组。
type NestField struct {
	Name   string      `json:"name"`
	Ref    string      `json:"ref,omitempty"`
	Object []NestField `json:"object,omitempty"`
	Array  *NestArray  `json:"array,omitempty"`
}

// NestArray 描述一对多：组内所有行 → 一个数组。
type NestArray struct {
	// Key 是子层去重键（引用扁平结果列）。留空则不去重。
	Key []string `json:"key,omitempty"`
	// Fields 是数组元素的字段。
	Fields []NestField `json:"fields"`
}

// IsZero 判断是否为空声明（用于跳过折叠，保持原有扁平行为）。
func (n *NestSpec) IsZero() bool {
	return n == nil || len(n.Fields) == 0
}

// Validate 校验嵌套声明自身的合法性（不连数据库）。
func (n *NestSpec) Validate(dataset string, flat []string) error {
	if n == nil {
		return nil
	}
	known := make(map[string]bool, len(flat))
	for _, c := range flat {
		known[c] = true
	}
	checkRef := func(where, ref string) error {
		if strings.TrimSpace(ref) == "" {
			return ErrfWrap(ErrConfig, "spec", dataset, "",
				"nest %s 引用了空列名", where)
		}
		// 允许引用未声明的列（有些驱动会返回额外字段），但列名不能含空白
		if strings.ContainsAny(ref, " \t\n") {
			return ErrfWrap(ErrConfig, "spec", dataset, "",
				"nest %s 的列名 %q 含空白", where, ref)
		}
		_ = known
		return nil
	}
	for _, k := range n.Key {
		if err := checkRef("key", k); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, f := range n.Fields {
		if err := validateNestField(dataset, "fields", f, checkRef, seen, 1); err != nil {
			return err
		}
	}
	return nil
}

func validateNestField(dataset, where string, f NestField,
	checkRef func(string, string) error, seen map[string]bool, depth int) error {
	if depth > 4 {
		return ErrfWrap(ErrConfig, "spec", dataset, "", "nest 层级超过 4 层，请拆分 dataset")
	}
	if strings.TrimSpace(f.Name) == "" {
		return ErrfWrap(ErrConfig, "spec", dataset, "", "nest %s 里有字段没有 name", where)
	}
	if strings.ContainsAny(f.Name, " \t\n") {
		return ErrfWrap(ErrConfig, "spec", dataset, "", "nest 字段名 %q 含空白", f.Name)
	}
	kinds := 0
	if f.Ref != "" {
		kinds++
	}
	if len(f.Object) > 0 {
		kinds++
	}
	if f.Array != nil {
		kinds++
	}
	if kinds != 1 {
		return ErrfWrap(ErrConfig, "spec", dataset, "",
			"nest 字段 %q 必须且只能指定 ref / object / array 三者之一", f.Name)
	}
	if f.Ref != "" {
		return checkRef(f.Name, f.Ref)
	}
	if f.Array != nil {
		if len(f.Array.Fields) == 0 {
			return ErrfWrap(ErrConfig, "spec", dataset, "", "nest 数组 %q 没有 fields", f.Name)
		}
		for _, k := range f.Array.Key {
			if err := checkRef(f.Name+".key", k); err != nil {
				return err
			}
		}
		for _, cf := range f.Array.Fields {
			if err := validateNestField(dataset, f.Name+"[]", cf, checkRef, seen, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, cf := range f.Object {
		if err := validateNestField(dataset, f.Name, cf, checkRef, seen, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// ============================ 折叠 ============================

// Fold 把扁平结果折叠成嵌套结果。
//
// 需要把整份结果放进内存（按 key 分组），上限由 dataset 的 max_rows 控制；
// 单个数组的子对象数另有 MaxNestChildren 兜底。
func (n *NestSpec) Fold(rows []Row) []Row {
	if n.IsZero() {
		return rows
	}
	if len(n.Key) == 0 {
		// 不分组：一行进一行出
		out := make([]Row, 0, len(rows))
		for _, r := range rows {
			out = append(out, buildNestRow(n.Fields, r, r))
		}
		return out
	}

	order := make([]string, 0, len(rows))
	groups := make(map[string][]Row, len(rows))
	for _, r := range rows {
		k := groupKey(r, n.Key)
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	out := make([]Row, 0, len(order))
	for _, k := range order {
		grp := groups[k]
		out = append(out, buildNestRow(n.Fields, grp[0], grp...))
	}
	return out
}

// groupKey 拼出稳定的分组键。用 JSON 编码避免 "1" 与 1、以及分隔符碰撞。
func groupKey(r Row, keys []string) string {
	parts := make([]any, len(keys))
	for i, k := range keys {
		parts[i] = r[k]
	}
	b, err := json.Marshal(parts)
	if err != nil {
		return fmt.Sprint(parts)
	}
	return string(b)
}

// buildNestRow 用组内第一行取标量/对象，用全部行收集数组。
func buildNestRow(fields []NestField, first Row, group ...Row) Row {
	out := make(Row, len(fields))
	for _, f := range fields {
		switch {
		case f.Array != nil:
			out[f.Name] = buildNestArray(f.Array, group)
		case len(f.Object) > 0:
			if allNilRefs(f.Object, first) {
				out[f.Name] = nil // 一对一没匹配上（LEFT JOIN）→ null，而不是空对象
				continue
			}
			out[f.Name] = buildNestRow(f.Object, first, first)
		default:
			out[f.Name] = first[f.Ref]
		}
	}
	return out
}

func buildNestArray(a *NestArray, group []Row) []Row {
	out := make([]Row, 0, len(group))
	seen := make(map[string]bool, len(group))
	for _, r := range group {
		// LEFT JOIN 没匹配上的行：子字段全 NULL，跳过
		if allNilRefs(a.Fields, r) {
			continue
		}
		if len(a.Key) > 0 {
			k := groupKey(r, a.Key)
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, buildNestRow(a.Fields, r, r))
		if len(out) >= MaxNestChildren {
			break
		}
	}
	return out
}

// allNilRefs 判断这行的所有叶子引用是否全为 NULL（含嵌套层）。
func allNilRefs(fields []NestField, r Row) bool {
	for _, f := range fields {
		switch {
		case f.Array != nil:
			// 子数组里有内容就不算空
			for _, cr := range []Row{r} {
				if !allNilRefs(f.Array.Fields, cr) {
					return false
				}
			}
		case len(f.Object) > 0:
			if !allNilRefs(f.Object, r) {
				return false
			}
		default:
			if r[f.Ref] != nil {
				return false
			}
		}
	}
	return true
}

// TopNames 返回折叠后的顶层字段名（用于 Columns()）。
func (n *NestSpec) TopNames() []string {
	out := make([]string, 0, len(n.Fields))
	for _, f := range n.Fields {
		out = append(out, f.Name)
	}
	return out
}

// ============================ 游标包装 ============================

// Nest 把游标包成"折叠后"的游标。
//
// 折叠需要看到同一个父键下的所有行，所以这里会把结果读完再吐；
// 数据量由 dataset 的 max_rows 兜底，别拿它去折叠几十万行。
func (n *NestSpec) Nest(src Cursor) Cursor {
	if n.IsZero() {
		return src
	}
	return &nestCursor{src: src, spec: n}
}

// Meta 透传内层游标的响应级元信息。
func (c *nestCursor) Meta() map[string]any { return MetaOf(c.src) }

type nestCursor struct {
	src    Cursor
	spec   *NestSpec
	rows   []Row
	i      int
	loaded bool
	err    error
	closed bool
}

func (c *nestCursor) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	c.i = -1
	flat := make([]Row, 0, 64)
	for c.src.Next() {
		// Row() 返回的 map 可能被复用，拷一份
		src := c.src.Row()
		row := make(Row, len(src))
		for k, v := range src {
			row[k] = v
		}
		flat = append(flat, row)
	}
	if err := c.src.Err(); err != nil {
		c.err = err
		return
	}
	c.rows = c.spec.Fold(flat)
}

func (c *nestCursor) Next() bool {
	if c.closed {
		return false
	}
	c.load()
	if c.err != nil {
		return false
	}
	c.i++
	return c.i < len(c.rows)
}

func (c *nestCursor) Row() Row {
	if c.i < 0 || c.i >= len(c.rows) {
		return nil
	}
	return c.rows[c.i]
}

func (c *nestCursor) Scan(dest any) error {
	row := c.Row()
	if row == nil {
		return Errf(ErrNotFound, "scan", "", "", fmt.Errorf("没有当前行"))
	}
	switch d := dest.(type) {
	case *Row:
		*d = row
		return nil
	case *map[string]any:
		*d = row
		return nil
	}
	return Errf(ErrSchemaMismatch, "scan", "", "",
		fmt.Errorf("嵌套结果是 Row/JSON 结构，只能 Scan 到 *map[string]any（收到 %T）", dest))
}

func (c *nestCursor) Err() error {
	if c.err != nil {
		return c.err
	}
	return c.src.Err()
}

func (c *nestCursor) Close() error { c.closed = true; return c.src.Close() }

func (c *nestCursor) Columns() []string { return c.spec.TopNames() }

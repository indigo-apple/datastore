package core

import (
	"database/sql"
	"errors"
)

// Cursor 是查询结果的流式游标。
//
//	cur, err := eng.Query(ctx, "orders", datastore.Params{"status": "paid"})
//	defer cur.Close()
//	for cur.Next() { var o Order; cur.Scan(&o) }
//	if err := cur.Err(); err != nil { ... }
type Cursor interface {
	// Next 前进到下一行，没有更多行返回 false。
	Next() bool
	// Scan 把当前行写入 dest：*struct（按列名匹配）、*map[string]any 或 *[]any。
	Scan(dest any) error
	// Row 返回当前行的通用表示（列名 → 值）。只读，不要修改。
	Row() Row
	// Err 返回遍历过程中的第一个错误。
	Err() error
	// Close 释放底层资源（必须调用）。
	Close() error
	// Columns 返回结果列名（按声明顺序）。
	Columns() []string
}

// ============================ SQL 游标 ============================

type sqlCursor struct {
	cols   []Column
	names  []string
	rows   *sql.Rows
	vals   []any
	row    Row
	err    error
	closed bool
}

func NewSQLCursor(cols []Column, rows *sql.Rows) *sqlCursor {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.Name
	}
	return &sqlCursor{cols: cols, names: names, rows: rows}
}

func (c *sqlCursor) Next() bool {
	if c.err != nil || c.closed {
		return false
	}
	if !c.rows.Next() {
		if err := c.rows.Err(); err != nil {
			c.err = Errf(ErrSourceUnavailable, "query", "", "", err)
		}
		return false
	}
	raw := make([]any, len(c.cols))
	ptrs := make([]any, len(c.cols))
	for i := range raw {
		ptrs[i] = &raw[i]
	}
	if err := c.rows.Scan(ptrs...); err != nil {
		c.err = Errf(ErrSchemaMismatch, "query", "", "", err)
		return false
	}
	vals := make([]any, len(raw))
	row := make(Row, len(c.cols))
	for i, col := range c.cols {
		v, err := Convert(raw[i], col.Kind)
		if err != nil {
			c.err = ErrfWrap(ErrSchemaMismatch, "query", "", "", "列 %s: %v", col.Name, err)
			return false
		}
		vals[i] = v
		row[col.Name] = v
	}
	c.vals, c.row = vals, row
	return true
}

func (c *sqlCursor) Scan(dest any) error {
	if c.row == nil {
		return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "尚未调用 Next 或已无数据")
	}
	return scanInto(dest, c.cols, c.vals)
}

func (c *sqlCursor) Row() Row          { return c.row }
func (c *sqlCursor) Err() error        { return c.err }
func (c *sqlCursor) Columns() []string { return c.names }

func (c *sqlCursor) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	return c.rows.Close()
}

// ============================ 透传响应游标 ============================

// rawCursor 表示结果不是行集，而是一整份上游响应体（HTTP 透传模式）。
// Raw() 返回解析后的 JSON（对象 / 数组）。
type rawCursor struct {
	value any
}

// NewRawCursor 构造透传响应游标。
func NewRawCursor(v any) Cursor { return &rawCursor{value: v} }

func (c *rawCursor) Next() bool        { return false }
func (c *rawCursor) Row() Row          { return nil }
func (c *rawCursor) Err() error        { return nil }
func (c *rawCursor) Close() error      { return nil }
func (c *rawCursor) Columns() []string { return nil }
func (c *rawCursor) Scan(any) error {
	return errors.New("datastore: 这是透传响应（raw_response），没有行可 Scan，请直接读 Raw()")
}
func (c *rawCursor) Raw() (any, bool) { return c.value, true }

// ============================ 内存游标（HTTP 聚合后） ============================

type sliceCursor struct {
	cols  []Column
	names []string
	rows  [][]any
	i     int
	cur   []any
	row   Row
}

func NewSliceCursor(cols []Column, rows [][]any) *sliceCursor {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.Name
	}
	return &sliceCursor{cols: cols, names: names, rows: rows, i: -1}
}

func (c *sliceCursor) Next() bool {
	c.i++
	if c.i >= len(c.rows) {
		return false
	}
	c.cur = c.rows[c.i]
	c.row = make(Row, len(c.cols))
	for j, col := range c.cols {
		c.row[col.Name] = c.cur[j]
	}
	return true
}

func (c *sliceCursor) Scan(dest any) error {
	if c.cur == nil {
		return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "尚未调用 Next 或已无数据")
	}
	return scanInto(dest, c.cols, c.cur)
}

func (c *sliceCursor) Row() Row          { return c.row }
func (c *sliceCursor) Err() error        { return nil }
func (c *sliceCursor) Columns() []string { return c.names }
func (c *sliceCursor) Close() error      { return nil }

// emptyCursor 用于零结果但需要合法游标的场景。
type emptyCursor struct {
	cols  []Column
	names []string
}

func NewEmptyCursor(cols []Column) *emptyCursor {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.Name
	}
	return &emptyCursor{cols: cols, names: names}
}

func (c *emptyCursor) Next() bool        { return false }
func (c *emptyCursor) Row() Row          { return nil }
func (c *emptyCursor) Err() error        { return nil }
func (c *emptyCursor) Columns() []string { return c.names }
func (c *emptyCursor) Close() error      { return nil }
func (c *emptyCursor) Scan(any) error    { return errors.New("datastore: 没有数据") }

// ============================ 元信息游标 ============================

// MetaCursor 在游标上附带响应级元信息（如 HTTP 响应根里的 total / page）。
// 与分页信息不同：它不参与游标行为，只是把驱动读到的元信息带给上层。
type MetaCursor interface {
	Cursor
	Meta() map[string]any
}

// metaCursor 是 MetaCursor 的通用包装。
type metaCursor struct {
	Cursor
	meta map[string]any
}

// NewMetaCursor 给游标附上响应级元信息。
func NewMetaCursor(src Cursor, meta map[string]any) Cursor {
	if len(meta) == 0 {
		return src
	}
	return &metaCursor{Cursor: src, meta: meta}
}

func (c *metaCursor) Meta() map[string]any { return c.meta }

// MetaOf 取游标上的元信息（没有则返回 nil）。上层包装游标时应继续转发。
func MetaOf(c Cursor) map[string]any {
	if mc, ok := c.(interface{ Meta() map[string]any }); ok {
		return mc.Meta()
	}
	return nil
}

// ============================ 分页游标 ============================

// PagedCursor 是带分页信息的游标。
//
// Total() 的第二个返回值表示「本次是否真的统计了总数」：dataset 没声明
// paging.count 时为 false，调用方据此决定要不要显示「共 N 条」。
type PagedCursor interface {
	Cursor
	// Total 返回总行数；has 为 false 表示没有统计。
	Total() (total int64, has bool)
	// Paging 返回本次生效的 limit / offset。
	Paging() (limit, offset int)
	// HasMore 表示按 offset+len(page) 是否还有下一页（无总数时按「返回行数==limit」推断）。
	HasMore() bool
}

// pagedCursor 给普通游标挂上分页信息。
type pagedCursor struct {
	Cursor
	total    int64
	hasTotal bool
	limit    int
	offset   int
	rows     int
}

// NewPagedCursor 用分页信息包装一个游标。
func NewPagedCursor(src Cursor, total int64, hasTotal bool, limit, offset int) PagedCursor {
	return &pagedCursor{Cursor: src, total: total, hasTotal: hasTotal, limit: limit, offset: offset}
}

func (c *pagedCursor) Next() bool {
	if !c.Cursor.Next() {
		return false
	}
	c.rows++
	return true
}

// Meta 透传内层游标的响应级元信息。
func (c *pagedCursor) Meta() map[string]any { return MetaOf(c.Cursor) }

func (c *pagedCursor) Total() (int64, bool) { return c.total, c.hasTotal }
func (c *pagedCursor) Paging() (int, int)   { return c.limit, c.offset }

// HasMore 判断还有没有下一页。
//
// 有总数时按 offset+limit 判断（与「是否已经读完本页」无关，调用方还没开始
// Next() 也能立刻拿到正确答案）；没有总数时只能按「本页是否写满」推断。
func (c *pagedCursor) HasMore() bool {
	if c.hasTotal {
		return c.limit > 0 && int64(c.offset+c.limit) < c.total
	}
	return c.limit > 0 && c.rows >= c.limit
}

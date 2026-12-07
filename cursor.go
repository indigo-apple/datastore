package datastore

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

func newSQLCursor(cols []Column, rows *sql.Rows) *sqlCursor {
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
			c.err = errf(ErrSourceUnavailable, "query", "", "", err)
		}
		return false
	}
	raw := make([]any, len(c.cols))
	ptrs := make([]any, len(c.cols))
	for i := range raw {
		ptrs[i] = &raw[i]
	}
	if err := c.rows.Scan(ptrs...); err != nil {
		c.err = errf(ErrSchemaMismatch, "query", "", "", err)
		return false
	}
	vals := make([]any, len(raw))
	row := make(Row, len(c.cols))
	for i, col := range c.cols {
		v, err := convert(raw[i], col.Kind)
		if err != nil {
			c.err = errfWrap(ErrSchemaMismatch, "query", "", "", "列 %s: %v", col.Name, err)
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
		return errfWrap(ErrSchemaMismatch, "scan", "", "", "尚未调用 Next 或已无数据")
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

// ============================ 内存游标（HTTP 聚合后） ============================

type sliceCursor struct {
	cols  []Column
	names []string
	rows  [][]any
	i     int
	cur   []any
	row   Row
}

func newSliceCursor(cols []Column, rows [][]any) *sliceCursor {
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
		return errfWrap(ErrSchemaMismatch, "scan", "", "", "尚未调用 Next 或已无数据")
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

func newEmptyCursor(cols []Column) *emptyCursor {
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

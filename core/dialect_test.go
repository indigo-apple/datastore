package core

import "testing"

// 方言只影响占位符写法：MySQL/ClickHouse 用 ?，PostgreSQL 用 $N。

func bind(t *testing.T, sqlText string, p Params, style PlaceholderStyle) (string, []any) {
	t.Helper()
	segs := SplitPlaceholders(sqlText)
	q, args, err := BindSQLStyle(segs, p, "t", style)
	if err != nil {
		t.Fatalf("BindSQLStyle: %v", err)
	}
	return q, args
}

func TestBindStyleQuestion(t *testing.T) {
	q, args := bind(t, "SELECT * FROM t WHERE a = :a AND b = :b", Params{"a": 1, "b": 2}, QuestionStyle)
	if q != "SELECT * FROM t WHERE a = ? AND b = ?" {
		t.Fatalf("q = %q", q)
	}
	if len(args) != 2 || args[0] != 1 || args[1] != 2 {
		t.Fatalf("args = %v", args)
	}
}

func TestBindStyleDollar(t *testing.T) {
	q, args := bind(t, "SELECT * FROM t WHERE a = :a AND b = :b", Params{"a": 1, "b": 2}, DollarStyle)
	if q != "SELECT * FROM t WHERE a = $1 AND b = $2" {
		t.Fatalf("q = %q", q)
	}
	if len(args) != 2 || args[0] != 1 || args[1] != 2 {
		t.Fatalf("args = %v", args)
	}
}

func TestBindStyleDollarList(t *testing.T) {
	// IN 列表要按元素逐个编号，且编号与 args 顺序严格对齐。
	q, args := bind(t, "SELECT 1 WHERE id IN (:ids) AND x = :x",
		Params{"ids": []any{10, 20, 30}, "x": "k"}, DollarStyle)
	if q != "SELECT 1 WHERE id IN ($1,$2,$3) AND x = $4" {
		t.Fatalf("q = %q", q)
	}
	if len(args) != 4 || args[3] != "k" {
		t.Fatalf("args = %v", args)
	}
}

func TestBindStyleDollarRepeated(t *testing.T) {
	// 同一个参数出现两次：$1 与 $2 各占一个位置（不能复用 $1）。
	q, args := bind(t, "SELECT a, b FROM t WHERE a = :s AND b = :s", Params{"s": "v"}, DollarStyle)
	if q != "SELECT a, b FROM t WHERE a = $1 AND b = $2" {
		t.Fatalf("q = %q", q)
	}
	if len(args) != 2 || args[0] != "v" || args[1] != "v" {
		t.Fatalf("args = %v", args)
	}
}

func TestBindStyleEmptyList(t *testing.T) {
	for _, style := range []PlaceholderStyle{QuestionStyle, DollarStyle} {
		q, args := bind(t, "SELECT 1 WHERE id IN (:ids)", Params{"ids": []any{}}, style)
		if q != "SELECT 1 WHERE id IN (NULL)" {
			t.Fatalf("%s: q = %q", style, q)
		}
		if len(args) != 0 {
			t.Fatalf("%s: args = %v", style, args)
		}
	}
}

func TestBindStyleMissingParam(t *testing.T) {
	segs := SplitPlaceholders("SELECT 1 WHERE a = :a")
	if _, _, err := BindSQLStyle(segs, Params{}, "t", DollarStyle); err == nil {
		t.Fatal("缺参数应报错")
	}
}

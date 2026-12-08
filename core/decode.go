package core

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// ============================ 值转换 ============================

var timeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05.999999",
	"2006-01-02 15:04:05",
	"2006-01-02",
	"2006/01/02 15:04:05",
	"2006/01/02",
}

// convert 把底层驱动 / JSON 解出的原始值转换成 Column.Kind 指定的类型。
//
// 三种驱动给的东西并不一致：MySQL 的 numeric/decimal 是 []byte，
// PostgreSQL（pgx）给 pgtype.Numeric 这类自定义结构，ClickHouse 的
// Nullable(T) 可能是 *T、Decimal 是 shopspring/decimal。这里统一在入口
// 做两件事：先让 driver.Valuer 自报标准值，再拆掉多余的指针，
// 后面的 toXxx 就只需要处理标准类型。
func Convert(v any, k Kind) (any, error) {
	if v == nil {
		return nil, nil
	}
	if dv, ok := v.(driver.Valuer); ok {
		if std, err := dv.Value(); err == nil {
			v = std
		}
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return nil, nil
		}
		v = rv.Elem().Interface()
	}
	if v == nil {
		return nil, nil
	}
	if k == Any {
		if b, ok := v.([]byte); ok {
			return string(b), nil
		}
		return v, nil
	}
	switch k {
	case String:
		return toString(v)
	case Int64:
		return toInt64(v)
	case Float64:
		return toFloat64(v)
	case Bool:
		return toBool(v)
	case Time:
		return toTime(v)
	case Decimal:
		return toDecimal(v)
	case JSON:
		switch x := v.(type) {
		case []byte:
			return string(x), nil
		case string:
			return x, nil
		default:
			b, err := json.Marshal(x)
			if err != nil {
				return nil, err
			}
			return string(b), nil
		}
	}
	return v, nil
}

func toString(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case []byte:
		return string(x), nil
	case time.Time:
		return x.Format(time.RFC3339Nano), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(x), nil
	default:
		return fmt.Sprint(x), nil
	}
}

func toInt64(v any) (any, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case uint64:
		return int64(x), nil
	case float64:
		return int64(x), nil
	case json.Number:
		return x.Int64()
	case bool:
		if x {
			return int64(1), nil
		}
		return int64(0), nil
	case string:
		return strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	case []byte:
		return strconv.ParseInt(strings.TrimSpace(string(x)), 10, 64)
	default:
		// 兜底：PG 的 int2/int4、ClickHouse 的 UInt8/UInt16/UInt32 等宽度的整型
		// 都走这里，免得每加一种驱动就补一串 case。
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return rv.Int(), nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return int64(rv.Uint()), nil
		case reflect.Float32, reflect.Float64:
			return int64(rv.Float()), nil
		}
		return nil, fmt.Errorf("无法转换为 int64: %T(%v)", v, v)
	}
}

func toFloat64(v any) (any, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case float32:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case int:
		return float64(x), nil
	case json.Number:
		return x.Float64()
	case string:
		return strconv.ParseFloat(strings.TrimSpace(x), 64)
	case []byte:
		return strconv.ParseFloat(strings.TrimSpace(string(x)), 64)
	default:
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return float64(rv.Int()), nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return float64(rv.Uint()), nil
		case reflect.Float32, reflect.Float64:
			return rv.Float(), nil
		}
		return nil, fmt.Errorf("无法转换为 float64: %T(%v)", v, v)
	}
}

func toBool(v any) (any, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case int64:
		return x != 0, nil
	case float64:
		return x != 0, nil
	case string:
		return strconv.ParseBool(strings.TrimSpace(x))
	case []byte:
		return strconv.ParseBool(strings.TrimSpace(string(x)))
	default:
		// ClickHouse 的 Bool 实际是 UInt8，驱动给回来是 uint8（0/1）。
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return rv.Int() != 0, nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return rv.Uint() != 0, nil
		}
		return nil, fmt.Errorf("无法转换为 bool: %T(%v)", v, v)
	}
}

func toDecimal(v any) (any, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case []byte:
		return string(x), nil
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case json.Number:
		return x.String(), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case int:
		return strconv.Itoa(x), nil
	default:
		return fmt.Sprint(x), nil
	}
}

func toTime(v any) (any, error) {
	switch x := v.(type) {
	case time.Time:
		return x, nil
	case int64:
		return time.Unix(x, 0), nil
	case float64:
		return time.Unix(int64(x), 0), nil
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return nil, err
		}
		return time.Unix(n, 0), nil
	case string:
		return parseTime(x)
	case []byte:
		return parseTime(string(x))
	default:
		return nil, fmt.Errorf("无法转换为 time: %T(%v)", v, v)
	}
}

func parseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间 %q", s)
}

// ============================ Scan 到目标 ============================

// scanInto 把一行数据写入 dest。
// 支持：*struct（按列名匹配字段，忽略大小写与下划线）、*map[string]any、*[]any。
func scanInto(dest any, cols []Column, vals []any) error {
	if dest == nil {
		return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "目标为 nil")
	}
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "目标必须是非 nil 指针，收到 %T", dest)
	}
	elem := rv.Elem()

	switch elem.Kind() {
	case reflect.Struct:
		return scanToStruct(elem, cols, vals)
	case reflect.Map:
		if elem.Type().Key().Kind() != reflect.String {
			return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "map 的键必须是 string")
		}
		if elem.IsNil() {
			elem.Set(reflect.MakeMap(elem.Type()))
		}
		for i, c := range cols {
			elem.SetMapIndex(reflect.ValueOf(c.Name), reflect.ValueOf(vals[i]))
		}
		return nil
	case reflect.Slice:
		out := reflect.MakeSlice(elem.Type(), len(vals), len(vals))
		for i, v := range vals {
			if err := setValue(out.Index(i), v); err != nil {
				return err
			}
		}
		elem.Set(out)
		return nil
	case reflect.Interface:
		row := make(Row, len(cols))
		for i, c := range cols {
			row[c.Name] = vals[i]
		}
		elem.Set(reflect.ValueOf(row))
		return nil
	default:
		return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "不支持的目标类型 %T", dest)
	}
}

func scanToStruct(sv reflect.Value, cols []Column, vals []any) error {
	idx := structFieldIndex(sv.Type())
	for i, c := range cols {
		fi, ok := idx[normalizeName(c.Name)]
		if !ok {
			continue // 目标 struct 没有这个字段：忽略
		}
		if err := setValue(sv.FieldByIndex(fi), vals[i]); err != nil {
			return ErrfWrap(ErrSchemaMismatch, "scan", "", "", "列 %s: %v", c.Name, err)
		}
	}
	return nil
}

// structFieldIndex 建立「归一化列名 → 字段索引」映射，含 json tag。
func structFieldIndex(t reflect.Type) map[string][]int {
	out := make(map[string][]int, t.NumField())
	var walk func(rt reflect.Type, prefix []int)
	walk = func(rt reflect.Type, prefix []int) {
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if f.PkgPath != "" && !f.Anonymous { // 未导出
				continue
			}
			path := append(append([]int{}, prefix...), i)
			if f.Anonymous && f.Type.Kind() == reflect.Struct {
				walk(f.Type, path)
				continue
			}
			out[normalizeName(f.Name)] = path
			if tag := f.Tag.Get("json"); tag != "" {
				name := strings.Split(tag, ",")[0]
				if name != "" && name != "-" {
					out[normalizeName(name)] = path
				}
			}
		}
	}
	walk(t, nil)
	return out
}

func normalizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '_' || r == '-' || r == '.' {
			continue
		}
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// setValue 把任意值写入 reflect.Value，做常见兼容转换。
func setValue(fv reflect.Value, v any) error {
	if !fv.CanSet() {
		return nil
	}
	if v == nil {
		fv.Set(reflect.Zero(fv.Type()))
		return nil
	}
	val := reflect.ValueOf(v)
	if val.Type().AssignableTo(fv.Type()) {
		fv.Set(val)
		return nil
	}
	if val.Type().ConvertibleTo(fv.Type()) && isNumericKind(fv.Kind()) && isNumericKind(val.Kind()) {
		fv.Set(val.Convert(fv.Type()))
		return nil
	}
	switch fv.Kind() {
	case reflect.String:
		s, _ := toString(v)
		fv.SetString(s.(string))
		return nil
	case reflect.Bool:
		b, err := toBool(v)
		if err != nil {
			return err
		}
		fv.SetBool(b.(bool))
		return nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := toInt64(v)
		if err != nil {
			return err
		}
		fv.SetInt(n.(int64))
		return nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := toInt64(v)
		if err != nil {
			return err
		}
		fv.SetUint(uint64(n.(int64)))
		return nil
	case reflect.Float32, reflect.Float64:
		f, err := toFloat64(v)
		if err != nil {
			return err
		}
		fv.SetFloat(f.(float64))
		return nil
	case reflect.Slice:
		if fv.Type().Elem().Kind() == reflect.Uint8 { // []byte
			if s, ok := v.(string); ok {
				fv.SetBytes([]byte(s))
				return nil
			}
		}
	case reflect.Struct:
		if tv, ok := v.(time.Time); ok && fv.Type() == reflect.TypeOf(time.Time{}) {
			fv.Set(reflect.ValueOf(tv))
			return nil
		}
		if s, ok := v.(string); ok {
			if tv, err := parseTime(s); err == nil && fv.Type() == reflect.TypeOf(time.Time{}) {
				fv.Set(reflect.ValueOf(tv))
				return nil
			}
		}
	}
	// 兜底：stringer 转换
	if s, err := toString(v); err == nil {
		if fv.Kind() == reflect.String {
			fv.SetString(s.(string))
			return nil
		}
	}
	return fmt.Errorf("无法把 %T 写入 %s", v, fv.Type())
}

func isNumericKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

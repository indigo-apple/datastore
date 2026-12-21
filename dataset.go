package datastore

import (
	"fmt"
	"strings"
	"time"

	"github.com/indigo-apple/datastore/core"
)

// ============================ DataSet 选项 ============================

// DataSetOption 是 DataSet 的构造选项。
type DataSetOption interface {
	apply(*core.DataSet) error
}

type dsOptFunc func(*core.DataSet) error

func (f dsOptFunc) apply(d *core.DataSet) error { return f(d) }

// SQL 声明一个基于 SQL 的查询对象。text 支持 {{if .name}}...{{end}} 裁剪子句与 :name 占位符。
func SQL(source, text string) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		d.Kind = core.SQLQuery
		d.Source = source
		d.SQLText = text
		return nil
	})
}

// EndpointOption 是 HTTP Endpoint 的附加选项。
type EndpointOption func(*core.DataSet) error

// QueryTpl 设置 query string 模板，如 "status={status}&cursor={cursor}&limit={limit}"。
// 模板中出现的 {name} 若参数缺失，该键值对整对省略（不会拼出空值）。
func QueryTpl(tpl string) EndpointOption {
	return func(d *core.DataSet) error { d.QueryTpl = tpl; return nil }
}

// RecordsPath 指定响应 JSON 中记录数组的路径，如 "data.items"。空则取根。
func RecordsPath(path string) EndpointOption {
	return func(d *core.DataSet) error { d.RecordsPath = path; return nil }
}

// ResponseFields 从响应根（记录数组之外）提取字段合并进查询响应的 data。
// 例：map[string]string{"total": "data.meta.count", "total_pages": "data.meta.totalPage"}。
func ResponseFields(m map[string]string) EndpointOption {
	return func(d *core.DataSet) error {
		if len(m) == 0 {
			return nil
		}
		d.ResponseFields = make(map[string]string, len(m))
		for k, v := range m {
			d.ResponseFields[k] = v
		}
		return nil
	}
}

// OutputNames 重命名查询响应 data 里的分页字段（规范名 → 自定义名）。
// 支持 page / page_size / total / total_pages / has_more，例：
//
//	ds.OutputNames(map[string]string{"page_size": "pageSize", "total": "totalCount"})
func OutputNames(m map[string]string) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		if len(m) == 0 {
			return nil
		}
		if err := core.ValidateOutputNames(d.Name, m); err != nil {
			return err
		}
		d.OutputNames = make(map[string]string, len(m))
		for k, v := range m {
			d.OutputNames[k] = strings.TrimSpace(v)
		}
		return nil
	})
}

// RawResponse 开启「透传响应」：HTTP 查询直接把上游 JSON 响应体作为结果的 data 返回，
// 不按 records_path 打散成行、不需要 columns。参数照常走 query_tpl / pass_through_query。
func RawResponse() EndpointOption {
	return func(d *core.DataSet) error { d.RawResponse = true; return nil }
}

// MetaPaths 是 ResponseFields 的旧名，保留兼容。
//
// Deprecated: 用 ResponseFields。
func MetaPaths(m map[string]string) EndpointOption { return ResponseFields(m) }

// Endpoint 声明一个基于 HTTP 的查询对象。
func Endpoint(source, method, path string, opts ...EndpointOption) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		d.Kind = core.HTTPQuery
		d.Source = source
		d.Method = strings.ToUpper(method)
		d.Path = path
		for _, o := range opts {
			if o == nil {
				continue
			}
			if err := o(d); err != nil {
				return err
			}
		}
		return nil
	})
}

// Columns 声明结果列（必须）。列名会被 Scan 用于字段匹配。
func Columns(cols ...Column) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		d.Cols = append(d.Cols, cols...)
		return nil
	})
}

// SortWhitelist 声明可排序键 → SQL 片段。模板中用 {{order .sort}} 取。
func SortWhitelist(m map[string]string) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		for k, v := range m {
			d.Whitelist[k] = v
		}
		return nil
	})
}

// Nest 把扁平结果折叠成嵌套结构（一对一用 object，一对多用 array）。
//
//	ds.Nest(&ds.NestSpec{
//	    Key: []string{"order_id"},
//	    Fields: []ds.NestField{
//	        {Name: "id", Ref: "order_id"},
//	        {Name: "items", Array: &ds.NestArray{
//	            Key:    []string{"item_id"},
//	            Fields: []ds.NestField{{Name: "sku", Ref: "sku"}},
//	        }},
//	    },
//	})
func Nest(spec *NestSpec) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		d.Nest = spec
		return nil
	})
}

// WithPaging 声明 SQL 分页与总数统计（零值等于不分页）。
//
//	ds.WithPaging(ds.AutoPaging(true))                  // 自动包 LIMIT + count(*)
//	ds.WithPaging(core.SQLPaging{Mode: core.PagingSQL, Count: core.CountAuto,
//	    LimitParam: "limit", OffsetParam: "offset", MaxLimit: 200})
func WithPaging(p core.SQLPaging) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		d.Paging = p
		return nil
	})
}

// AutoPaging 是常见组合的快捷方式：engine 自动分页，（可选）自动统计总数。
func AutoPaging(count bool) core.SQLPaging {
	p := core.SQLPaging{Mode: core.PagingAuto}
	if count {
		p.Count = core.CountAuto
	}
	return p
}

// MaxRows 是本 DataSet 单次查询返回的最大行数。
func MaxRows(n int) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		if n <= 0 {
			return fmt.Errorf("%w: MaxRows 必须 > 0", ErrConfig)
		}
		d.MaxRows = n
		return nil
	})
}

// Timeout 是该 DataSet 单次查询的默认超时（ctx 的 deadline 优先）。
func Timeout(dur time.Duration) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		if dur <= 0 {
			return fmt.Errorf("%w: Timeout 必须 > 0", ErrConfig)
		}
		d.Timeout = dur
		return nil
	})
}

// Overrun 超过 MaxRows 时的行为：truncate（默认）或 error。
func Overrun(mode string) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		switch strings.ToLower(mode) {
		case "truncate", "":
			d.Overflow = core.OverflowTruncate
		case "error":
			d.Overflow = core.OverflowError
		default:
			return fmt.Errorf("%w: Overrun 只支持 truncate|error", ErrConfig)
		}
		return nil
	})
}

// StrictParams 开启严格参数模式（仅 SQL）：传入未在「占位符 ∪ 声明」中的参数会报 ErrParamUnknown。
func StrictParams() DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error { d.Strict = true; return nil })
}

// Pagination 设置 HTTP 分页策略。
func Pagination(p Pager) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error { d.Pager = p; return nil })
}

// ============================ 参数（可选声明） ============================

// ParamOption 是参数约束的附加选项。
type ParamOption func(*core.ParamDecl) error

// Required 标记参数必填。
func Required() ParamOption {
	return func(p *core.ParamDecl) error { p.Required = true; return nil }
}

// Default 设置默认值（未传时自动填充）。
func Default(v any) ParamOption {
	return func(p *core.ParamDecl) error { p.Default, p.HasDef = v, true; return nil }
}

// Enum 限制字符串取值。
func Enum(vals ...string) ParamOption {
	return func(p *core.ParamDecl) error { p.Enum = vals; return nil }
}

// Min 数值下限。
func Min(f float64) ParamOption {
	return func(p *core.ParamDecl) error { p.Min = &f; return nil }
}

// Max 数值上限。
func Max(f float64) ParamOption {
	return func(p *core.ParamDecl) error { p.Max = &f; return nil }
}

// OptParam 可选地声明一个参数，用于校验 / 默认值 / 类型转换。
// 不声明参数也能用——SQL 中的 :name 会被自动发现。
func OptParam(name string, k Kind, opts ...ParamOption) DataSetOption {
	return dsOptFunc(func(d *core.DataSet) error {
		decl := &core.ParamDecl{Kind: k}
		for _, o := range opts {
			if o == nil {
				continue
			}
			if err := o(decl); err != nil {
				return err
			}
		}
		d.Decls[name] = decl
		return nil
	})
}

// buildDef 用选项构造并（在 Apply 时）编译一个 DataSet。
func buildDef(name string, opts []DataSetOption) (*core.DataSet, error) {
	d := core.NewDataSet(name)
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o.apply(d); err != nil {
			return nil, err
		}
	}
	return d, nil
}

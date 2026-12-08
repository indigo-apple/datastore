package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// 错误分类。用 errors.Is 判定：
//
//	if errors.Is(err, datastore.ErrParamMissing) { ... }
var (
	ErrParamMissing      = errors.New("参数缺失")
	ErrParamInvalid      = errors.New("参数非法")
	ErrParamUnknown      = errors.New("未知参数") // 仅 StrictParams 模式
	ErrSourceUnavailable = errors.New("数据源不可用")
	ErrRateLimited       = errors.New("被限流")
	ErrTimeout           = errors.New("查询超时")
	ErrSchemaMismatch    = errors.New("列与结果不匹配")
	ErrNotFound          = errors.New("查询对象不存在")
	ErrClosed            = errors.New("引擎已关闭")
	ErrConfig            = errors.New("配置非法")
	ErrTooManyRows       = errors.New("结果超过 MaxRows")
)

// Error 是 SDK 的统一错误类型。
type Error struct {
	Kind    error  // 分类，见上方哨兵
	Op      string // new / query / apply / snapshot / spec
	DataSet string
	Source  string
	Err     error // 底层错误（驱动/网络/解码）
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("datastore: ")
	if e.Kind != nil {
		b.WriteString(e.Kind.Error())
	} else {
		b.WriteString("error")
	}
	if e.Op != "" {
		b.WriteString(" [op=")
		b.WriteString(e.Op)
		if e.DataSet != "" {
			b.WriteString(" dataset=")
			b.WriteString(e.DataSet)
		}
		if e.Source != "" {
			b.WriteString(" source=")
			b.WriteString(e.Source)
		}
		b.WriteString("]")
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

// Is 让 errors.Is 能匹配分类与底层错误。
func (e *Error) Is(target error) bool {
	return e.Kind == target || (e.Err != nil && errors.Is(e.Err, target))
}

// Unwrap 让 errors.As 能拿到驱动层错误。
func (e *Error) Unwrap() error { return e.Err }

// Errf 构造一个分类错误。
func Errf(kind error, op, dataset, source string, cause error) *Error {
	return &Error{Kind: kind, Op: op, DataSet: dataset, Source: source, Err: cause}
}

// ErrfWrap 构造一个带格式化信息的分类错误。
func ErrfWrap(kind error, op, dataset, source string, format string, a ...any) *Error {
	return Errf(kind, op, dataset, source, fmt.Errorf(format, a...))
}

// ClassifyErr 把底层错误归到 SDK 的错误分类。
func ClassifyErr(err error, op, dataset, source string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return Errf(ErrTimeout, op, dataset, source, err)
	case errors.Is(err, context.Canceled):
		return Errf(ErrTimeout, op, dataset, source, err)
	}
	var de *Error
	if errors.As(err, &de) {
		return err
	}
	return Errf(ErrSourceUnavailable, op, dataset, source, err)
}

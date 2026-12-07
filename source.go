package datastore

import (
	"context"
	"errors"
)

// Source 是数据源连接的生命周期接口。
// 内置实现见 MySQL / HTTP；自定义实现只需满足 Type 与 Close，
// 但若要被 Query 调用，需实现内部 query 方法（当前不对外支持自定义取数）。
type Source interface {
	// Type 返回类型标识，如 "mysql" / "http"。
	Type() string
	// Close 释放连接资源。引擎退役或 Close 时调用。
	Close() error
}

// sourceImpl 是引擎内部使用的取数接口。
type sourceImpl interface {
	Source
	// describe 返回脱敏后的连接描述（用于 Snapshot）。
	describe() string
	query(ctx context.Context, d *dsDef, p Params) (Cursor, error)
}

// classifyErr 把底层错误归到 SDK 的错误分类。
func classifyErr(err error, op, dataset, source string) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errf(ErrTimeout, op, dataset, source, err)
	case errors.Is(err, context.Canceled):
		return errf(ErrTimeout, op, dataset, source, err)
	}
	var de *Error
	if errors.As(err, &de) {
		return err
	}
	return errf(ErrSourceUnavailable, op, dataset, source, err)
}

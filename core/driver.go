package core

import "context"

// Source 是数据源连接的生命周期接口。
type Source interface {
	// Type 返回类型标识，如 "mysql" / "http"。
	Type() string
	// Close 释放连接资源。引擎退役或 Close 时调用。
	Close() error
}

// Driver 是完整的数据源实现：生命周期 + 脱敏描述 + 取数。
//
// 内置实现见 sources/mysql 与 sources/http。新增数据源只需实现本接口，
// Query 会收到已经编译好的 *DataSet（SQL 模板/HTTP 模板均已就绪）。
type Driver interface {
	Source
	// Describe 返回脱敏后的连接描述（用于 Snapshot，不能含密码 / token）。
	Describe() string
	// Query 按 DataSet 定义与参数取数，返回流式游标。
	Query(ctx context.Context, d *DataSet, p Params) (Cursor, error)
}

// Pinger 是可选接口：数据源可以实现它来做「测试连接」。
//
// 实现约定：真正建立一次连接（或发一次探测请求）并在失败时返回带原因的 error，
// 成功的判定要尽量便宜——不要为了测试去跑一条业务查询。
type Pinger interface {
	Ping(ctx context.Context) error
}

// CountQuerier 是可选接口：SQL 类数据源实现它来支持 paging.count。
//
// 计数必须由数据源自己跑：只有它知道方言（? 还是 $N）、连接池和超时。
// 引擎只负责决定「要不要计数、参数怎么裁」。
type CountQuerier interface {
	// QueryCount 执行 d 声明的总数查询，返回行数。
	QueryCount(ctx context.Context, d *DataSet, p Params) (int64, error)
}

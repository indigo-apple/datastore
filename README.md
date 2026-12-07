# datastore

配置即代码的**运行期数据源适配 SDK**（Go）。

面向的场景：业务手里有一批外部数据（MySQL 表、HTTP 接口……），想用同一套方式实时查，**不落库、不做跨源汇聚、不引入服务端**。

```go
import ds "github.com/indigo-apple/datastore"
```

## 它是什么 / 不是什么

| 是 | 不是 |
|---|---|
| 一个 Go 库（SDK），嵌进调用方进程 | 不是服务、不是网关、没有 HTTP API |
| Source（连接/池/限流）+ DataSet（查询对象）两层 | 不做跨源 JOIN、聚合、写入、事务、CDC |
| 配置用 Go 代码构造，运行期 `Apply` 热替换 | 不读配置文件、不持久化配置（`Snapshot` 只读） |
| 查询实时打到源上，流式返回 | 不做鉴权（由调用方决定）、不存数据 |
| 参数完全动态：SQL 里 `:name` 自动发现 | 不做 ORM、不允许任意 SQL 拼接 |

## 安装

```bash
go get github.com/indigo-apple/datastore
```

要求 Go **1.25+**。

## 快速开始

```go
eng, err := ds.New(
    ds.WithSource("crm", ds.MySQL("user:pass@tcp(10.0.0.5:3306)/erp?charset=utf8mb4",
        ds.Pool(20))),
    ds.WithSource("shop", ds.HTTP("https://api.shop.com",
        ds.Bearer(token), ds.PassThroughQuery(true), ds.QPS(10))),

    ds.WithDataSet("crm.orders",
        ds.SQL("crm", `
            SELECT id, amount, status, created_at
            FROM orders
            WHERE 1=1
            {{if .from}}   AND created_at >= :from  {{end}}
            {{if .status}} AND status = :status     {{end}}
            {{if .ids}}    AND id IN (:ids)         {{end}}
            {{if .sort}}   ORDER BY {{order .sort}} {{end}}
            {{if hasKey . "limit"}} LIMIT :limit {{end}}`),
        ds.Columns(
            ds.Col("id", ds.Int64),
            ds.Col("amount", ds.Decimal),
            ds.Col("status", ds.String),
            ds.Col("created_at", ds.Time),
        ),
        ds.SortWhitelist(map[string]string{
            "newest": "created_at DESC", "amount_desc": "amount DESC",
        }),
        ds.MaxRows(5000),
    ),

    ds.WithDataSet("shop.products",
        ds.Endpoint("shop", "GET", "/v2/products",
            ds.QueryTpl("status={status}&cursor={cursor}"), ds.RecordsPath("data.items")),
        ds.Pagination(ds.CursorPagination("data.next", "cursor").MaxPages(50)),
        ds.Columns(ds.Col("id", ds.String), ds.Col("title", ds.String), ds.Col("price", ds.Decimal)),
    ),
)
if err != nil { return err }
defer eng.Close()

// 查询：传什么就有什么条件，不传就没有条件，SQL 照跑
cur, err := eng.Query(ctx, "crm.orders", ds.Params{"status": "paid", "limit": 100})
if err != nil { return err }
defer cur.Close()

for cur.Next() {
    var o struct {
        ID        int64
        Amount    string
        Status    string
        CreatedAt time.Time
    }
    if err := cur.Scan(&o); err != nil { return err }
    // ...
}
if err := cur.Err(); err != nil { return err }
```

## 参数模型

**参数不需要声明。** SQL 里的 `:name` 会被自动发现，调用方传什么就绑什么：

```go
eng.Query(ctx, "crm.orders", nil)                                     // 无条件
eng.Query(ctx, "crm.orders", ds.Params{"status": "paid"})             // 只加 status
eng.Query(ctx, "crm.orders", ds.Params{"ids": []int64{1, 2, 3}})      // IN (?,?,?)
eng.Query(ctx, "crm.orders", ds.Params{"from": t0, "sort": "newest"}) // 时间段 + 排序
```

| 场景 | 行为 |
|---|---|
| 未传参数 | 该条件不存在（靠 `{{if}}` 裁剪），SQL 照常执行 |
| 传空列表 `[]int64{}` + `{{if}}` | 整段条件消失 |
| 传空列表但没包 `{{if}}` | `IN (NULL)`，返回空结果，不报错 |
| 占位符存在但没传值 | `ErrParamMissing`，错误信息提示用 `{{if .x}}` 包裹 |
| 数字 `0` | Go 模板把 0 视为 falsy；需要传 0 请用 `{{if hasKey . "x"}}` |

**可选声明**（只给需要校验/默认值的参数加约束，其余照样自动发现）：

```go
ds.OptParam("limit", ds.Int64, ds.Default(100), ds.Min(1), ds.Max(5000)),
ds.OptParam("status", ds.String, ds.Enum("paid", "pending", "refunded")),
ds.OptParam("from", ds.Time, ds.Required()),
```

**严格模式**（声明即全集，多传报 `ErrParamUnknown`）：

```go
ds.StrictParams()
```

## HTTP 源

| 能力 | 写法 |
|---|---|
| query 模板 | `ds.QueryTpl("status={status}&page={page}")`，缺值的键值对整对省略 |
| 路径参数 | `ds.Endpoint("api", "GET", "/users/{id}")` |
| 记录路径 | `ds.RecordsPath("data.items")`（支持 `a.b.c` / `items.0.id`） |
| 分页 | `ds.CursorPagination(...)` / `ds.OffsetPagination(...)` / `ds.PagePagination(...)` |
| 参数透传 | `ds.PassThroughQuery(true)`：SDK 不认识的参数原样拼到 query（分页保留键除外） |
| 限流 | `ds.QPS(10)` 令牌桶 |
| 重试 | `ds.MaxRetries(2)` + `ds.RetryBase(300ms)`，429/5xx/网络错误指数退避 |
| 字段路径 | `ds.Col("uid", ds.String).At("user.id")` |

## 运行时重配置（热替换）

配置是代码，所以"热加载"= 程序里调 `Apply`：

```go
rev, err := eng.Apply(
    ds.ReplaceDataSet("crm.vip", ds.SQL("crm", "SELECT ..."), ds.Columns(...)),
    ds.RemoveDataSet("shop.products"),
)
```

- 原子切换：新配置校验失败则**整体回滚**，旧配置继续服务
- 单条 DataSet 校验失败只拒绝该条（不会影响其他）
- 连接池按 DSN 复用：源地址没变就不会重建连接
- 旧版本等 in-flight 查询结束（最多 30s）后才关闭

查看当前配置（脱敏）：

```go
s := eng.Snapshot()
// s.Rev / s.Sources[{Name,Type,Addr}] / s.DataSets[{Name,Params,Declared,Columns,MaxRows,Timeout,...}]
rev := eng.Rev()
```

## 错误分类

```go
errors.Is(err, ds.ErrParamMissing)      // 占位符没传值
errors.Is(err, ds.ErrParamInvalid)      // enum/min/max/排序白名单不通过
errors.Is(err, ds.ErrParamUnknown)      // 严格模式下多传
errors.Is(err, ds.ErrSourceUnavailable) // 连不上 / 5xx / SQL 执行失败
errors.Is(err, ds.ErrRateLimited)       // 429 重试耗尽
errors.Is(err, ds.ErrTimeout)           // ctx / DataSet Timeout
errors.Is(err, ds.ErrSchemaMismatch)    // 列转换失败 / 响应结构不符
errors.Is(err, ds.ErrTooManyRows)       // 超过 MaxRows（Overrun("error") 时）
errors.Is(err, ds.ErrNotFound)          // DataSet / source / 404
errors.Is(err, ds.ErrConfig)            // 配置非法（New/Apply 时报）
errors.Is(err, ds.ErrClosed)            // 引擎已关闭
```

## 观测

```go
ds.WithHooks(ds.Hooks{
    OnQuery:  func(ev ds.QueryEvent) {},  // 遍历结束/Close 时触发：Rows、Dur、Rev、Err
    OnError:  func(ev ds.ErrorEvent) {},
    OnReload: func(ev ds.ReloadEvent) {}, // Added / Changed / Removed
})
```

不内置 metrics，接你自己的监控栈。

## 一期不做的

跨源 JOIN / 聚合、写入与事务、缓存层、鉴权、配置文件与 UI、SQL AST 自动删谓词（可选条件必须用 `{{if}}` 包裹）、PostgreSQL/Redis/Kafka（Source 接口已留好）。

## 开发

```bash
export PATH=~/sdk/go1.25.3/bin:$PATH   # 或任意 go >= 1.25
go test -race ./...
```

# datastore

配置即代码的**运行期数据源适配 SDK**（Go）。

面向的场景：业务手里有一批外部数据（MySQL 表、HTTP 接口……），想用同一套方式实时查，**不落库、不做跨源汇聚、不引入服务端**。

```go
import ds "github.com/indigo-apple/datastore"
```

## 它是什么 / 不是什么

| 是 | 不是 |
|---|---|
| 一个 Go 库（SDK），嵌进调用方进程 | 不是服务、不是网关（`api` 包只给你一个 handler，不监听端口） |
| Source（连接/池/限流）+ DataSet（查询对象）两层 | 不做跨源 JOIN、聚合、写入、事务、CDC |
| 配置用 Go 代码或 JSON `Spec` 构造，运行期 `Apply` / `ApplySpec` 热替换 | 不读配置文件、不持久化配置（`Export` 只读） |
| 查询实时打到源上，流式返回 | 不做鉴权（`api` 包给了可选 token）、不存数据 |
| 参数完全动态：SQL 里 `:name` 自动发现 | 不做 ORM、不允许任意 SQL 拼接 |

## 目录结构

```
datastore/               引擎（New / Apply / Query / Snapshot）+ 配置 API（Spec）
├── core/                基础层：Params/Kind/Column、错误、游标、解码、SQL 模板、方言、DataSet 定义
├── sources/sqlsrc/      SQL 源公共实现（惰性建池 / Ping / 版本号 / 游标 / Close）
├── sources/mysql/       MySQL 连接串语法 + parseTime + 脱敏
├── sources/postgres/    PostgreSQL 连接串语法（URL / keyword，sslmode）
├── sources/clickhouse/  ClickHouse 连接串语法（native / http，超时兜底）
├── sources/http/        HTTP 连接器（Bearer / 限流 / 重试 / 分页 / JSON 取值）
├── store/mysqlstore/    可选：把配置持久化到 MySQL（版本化 DDL + 启动校验）
├── store/sqlitestore/   可选：把配置持久化到本地 SQLite 文件（单机/桌面，无外部依赖）
└── api/                 可选 HTTP 管理接口（查看与在线改配置、临时查询、测试连接/试跑）
```

依赖方向是单向的：`sources/* → core ← datastore`，引擎不认识具体连接器，
新增数据源不用改引擎；`core` 只依赖标准库。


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

## SQL 数据源：MySQL / PostgreSQL / ClickHouse

三种都基于 `database/sql`，共用连接池 / 惰性连接 / 游标 / 脱敏导出，只有连接串语法与
占位符方言不同：

```go
eng, _ := ds.New(
    ds.WithSource("mes",  ds.MySQL("mes:pw@tcp(10.0.0.5:3306)/mes_platform?charset=utf8mb4",
        ds.Pool(20))),
    ds.WithSource("erp",  ds.Postgres("postgres://app:pw@10.0.0.6:5432/erp?sslmode=disable")),
    ds.WithSource("olap", ds.ClickHouse("clickhouse://default:pw@10.0.0.7:9000/analytics")),
)

// 结构化构造：不必手拼连接串（特殊字符由 url 编码处理）
erp, _ := ds.PostgresWithConn(ds.PostgresConn{
    Host: "10.0.0.6", User: "app", Password: "p@ss:word",
    Database: "erp", SSLMode: "require",
}, ds.Pool(10))
```

| 类型 | 驱动 | DSN 形式 | 默认端口 | 专属字段 |
|---|---|---|---|---|
| `mysql` | go-sql-driver | `user:pass@tcp(host:3306)/db?charset=utf8mb4` | 3306 | `params.charset` |
| `postgres` | pgx v5 | `postgres://user:pass@host:5432/db?sslmode=disable` | 5432 | `ssl_mode`（留空 = prefer） |
| `clickhouse` | clickhouse-go v2 | `clickhouse://user:pass@host:9000/db` 或 `http://host:8123/db` | 9000 / 8123 | `protocol`（native\|http） |

### 占位符方言（接入 PG 最常踩的坑）

**SQL 里一律写 `:name`**，引擎按数据源的方言渲染：

| 方言 | 你写的 | 实际发给数据库 |
|---|---|---|
| MySQL / ClickHouse | `AND status = :status` | `AND status = ?` |
| PostgreSQL | `AND status = :status` | `AND status = $1` |

`$N` 是**编号**不是位置占位：同一参数出现两次要占两个编号（不能复用 `$1`），
`IN (:ids)` 会逐元素编号成 `$1,$2,$3`。这些都已在 `core.BindSQLStyle` 里处理，
上层不用关心。

### 值类型差异（已在 core.Convert 统一）

| 场景 | MySQL | PostgreSQL | ClickHouse |
|---|---|---|---|
| numeric / decimal | `[]byte` | `pgtype.Numeric` | `shopspring/decimal` |
| 无符号整型 | — | — | `uint64` / `uint8` |
| bool | int / `[]byte` | `bool` | `uint8`（0/1） |
| Nullable | `nil` | `*T` 指针 | `*T` 指针 |

`Convert` 会先让 `driver.Valuer` 自报标准值、再拆指针、最后用 reflect 兜底整型宽度，
所以 `decimal` 列能稳定拿到字符串（精度不丢）、`time` 列能拿到 `time.Time`。

## 参数模型

> 模板语法、占位符规则、分页参数配合与错误速查的完整说明见 [`docs/sql-template.md`](docs/sql-template.md)。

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
| 响应字段 | `ds.ResponseFields(map[string]string{"total":"data.meta.count"})`：从响应根（记录数组之外）取任意字段并入返回的 `data` |
| 透传响应 | `ds.RawResponse()`：不解析记录，直接把上游 JSON 响应体作为查询结果的 `data` 返回（不需 columns / records_path） |

### HTTP 响应有多个顶层字段：`records_path` + `response_fields`

HTTP 响应里常有「记录数组 + 其它字段」并存（如 `{"data":[...], "total":123, "facets":{...}}` 或
NocoBase 的 `{"data":{"data":[...],"meta":{"count":23}}}`）。三类配置各管一块：

| 响应里的东西 | 配置 |
|---|---|
| 记录数组（哪一个是「行」） | `records_path`，如 `data.data` / `data` |
| 每条记录里的字段 | `columns`（`name` + `kind` + 可选 `path`） |
| 记录数组之外的任意顶层字段 | `response_fields`：`{"输出键": "从响应根起算的 JSON 路径"}` |

```json
"records_path": "data.data",
"response_fields": {
  "total": "data.meta.count",
  "page": "data.meta.page",
  "page_size": "data.meta.pageSize",
  "total_pages": "data.meta.totalPage",
  "facets": "data.meta.facets"
}
```

- 键名随你起：`total` / `page` / `page_size` / `total_pages` 会转成整数，`has_more` 转成布尔，其余原样并入（标量、对象、数组都行）；
- 只配了 `total` + `page_size` 时会自动算出 `total_pages`；
- 这些字段出现在查询响应的 `data` 顶层（与 `rows` 平级）。**列定义取不到它们**——列只能取「每条记录里」的字段；
- 响应里有多个数组时：选一个当 `records_path`（成为 `rows`），其它数组用 `response_fields` 整块取回（如 `"extra": "data.extra_items"`）；
- 旧名 `meta_paths` 仍兼容（两者同时出现时 `response_fields` 优先）。

### 透传模式 `raw_response`（不解析，直接返回上游 JSON）

不想逐个字段声明列、只想把上游接口原样代理出去时用：

```json
{
  "name": "moer-server-logs", "source": "moer", "kind": "http",
  "method": "GET", "path": "t_server_logs:list",
  "query_tpl": "pageSize={pageSize}&sort[]={sort}&appends[]={appends}&page={page}&filter={filter}",
  "raw_response": true
}
```

- 不需要 `columns`、`records_path`、`response_fields`（都不生效），也不做 pager 翻页；
- 参数照常走 `query_tpl` / `pass_through_query` 透传（数组 → 重复 key，对象 → JSON）；
- 查询响应的 `data` 就是上游 JSON 原文（不再有 `rows` / `truncated` 包装）：

```json
{"code": 0, "message": "ok", "data": {"data": [...], "meta": {"count": 23}}}
```

用这个模式时，过滤、分页、取 meta 都交给调用方（或上层系统）自己处理。

### NocoBase / qs 风格的接口（`:list` + `k[]` 参数）

NocoBase 的列表接口形如 `GET {base}/api/t_server_logs:list?pageSize=20&sort[]=-createdAt&appends[]=f_server&appends[]=createdBy&page=1&filter=%7B%7D`，
用普通 HTTP 数据源即可接：`path` 直接写 `t_server_logs:list`（冒号是路径的一部分，原样保留），
参数靠 `pass_through_query: true` 透传，或写 `query_tpl`。

参数映射规则（`query_tpl` 与透传一致）：

| 传入的参数 | 发出的 query string |
|---|---|
| 标量 `page=1` | `page=1` |
| 数组 `appends: ["f_server","createdBy"]` | 同名重复 key：`appends=a&appends=b`（配合键名 `appends[]` 即 `appends[]=a&appends[]=b`） |
| 对象 `filter: {}` | JSON 字符串：`filter=%7B%7D` |
| 模板占位符 `{appends[]}` | 允许 `[]` 后缀，且 `appends[]` 与 `appends` 参数名互相兼容 |

```json
{
  "name": "moer-server-logs", "source": "moer", "kind": "http",
  "method": "GET", "path": "t_server_logs:list", "records_path": "data.data",
  "query_tpl": "page={page}&pageSize={pageSize}&sort[]=-createdAt&appends[]={appends[]}&filter={filter}",
  "columns": [{"name": "id", "kind": "int64"}]
}
```

`source` 用 `"base_url": "http://xxx203:1333/api"`、`"pass_through_query": true`。
每页由调用方的 `page` / `pageSize` 参数直接决定，**不要**给这种接口再配 `pager`（HTTP 源的 pager 是
「引擎替你连续翻页」，`page` 模式会把页码从 1 开始自己递增）。

## 配置即数据（JSON Spec）

上面所有配置都能表达成 JSON，从 HTTP 请求体 / 数据库 / 配置中心加载，不需要重新编译：

```go
const cfg = `{
  "sources": [
    {"name": "crm", "type": "mysql",
     "dsn": "user:pass@tcp(10.0.0.5:3306)/erp?charset=utf8mb4", "pool": 20}
  ],
  "datasets": [{
    "name": "crm.orders", "source": "crm",
    "sql": "SELECT id, amount, status FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}}",
    "sort_whitelist": {"newest": "id DESC"},
    "columns": [{"name": "id", "kind": "int64"}, {"name": "amount", "kind": "decimal"}, {"name": "status", "kind": "string"}],
    "params": [{"name": "status", "kind": "string", "enum": ["paid", "pending"]}],
    "max_rows": 5000, "timeout": "10s"
  }]
}`

spec, err := ds.ParseSpec([]byte(cfg))     // 严格解析：未知字段、类型错误都会报 ErrConfig
rev, err := eng.ApplySpec(spec, ds.ApplyMerge) // 或 ds.ApplyReplace
```

- `ApplyMerge` 只增改 Spec 里列出的项；`ApplyReplace` 以 Spec 为准，未列出的一律删除
- 任何一项失败**整体回滚**，返回仍在生效的 `rev`
- 查看当前配置（默认脱敏）：

```go
sp := eng.Export()                       // Spec，密码/token 已替换成 "***"
b, _ := eng.SpecJSON()                   // 直接给 GET /config 用
raw := eng.Export(ds.WithSecrets())      // 明文（仅当配置来自 ApplySpec；勿外泄）
```

> `Export()` 的结果可以直接再 `ParseSpec` 回来，但带 `secrets_masked: true`，
> 回写前需要补上真实密钥（`api` 包会主动拒绝这种回写，避免把密码写成 `***`）。

## HTTP 管理接口（可选）

```go
mux := http.NewServeMux()
mux.Handle("/ds/", http.StripPrefix("/ds", api.New(eng,
    api.WithToken(os.Getenv("DS_TOKEN")),  // Bearer 鉴权
    api.WithMaxRows(1000),                 // 查询返回上限
    // api.ReadOnly(),                     // 只读：拒绝所有写请求
    // api.WithoutQuery(),                 // 关掉查询端点
)))
```

### 挂到 Gin 项目（可选包 `ginapi`）

宿主项目是 Gin 时不用自己改写路由，用 `ginapi` 整棵子树挂载（`api.New` 的 handler 原样复用，
鉴权/CORS/只读/统一信封/OpenAPI 文档都不变）：

```go
import (
    ds "github.com/indigo-apple/datastore"
    "github.com/indigo-apple/datastore/api"
    "github.com/indigo-apple/datastore/ginapi"
)

mod := ginapi.New(eng, ginapi.Config{
    Enabled:         true,   // 总开关：false 时 Mount/Start 都是 no-op
    Prefix:          "/ds",  // 默认 /ds；不能是 "/"（会吞掉宿主全部路由）
    RegisterRoutes:  true,   // 开关 1：把 /ds/* 注册到宿主 gin 路由
    StartHTTPServer: false,  // 开关 2：另起独立 HTTP server（与 gin 二选一或都要）
    Addr:            ":8099",
}, api.WithToken(os.Getenv("DS_TOKEN")))

mod.Mount(r)                    // RegisterRoutes=false 时不注册任何路由
if err := mod.Start(); err != nil { // StartHTTPServer=false 时返回 nil
    log.Fatal(err)
}
defer mod.Shutdown(context.Background())
```

- 挂载方式：`r.Any(prefix, wrap)` + `r.Any(prefix+"/*path", wrap)`，内部 `http.StripPrefix` 掉前缀后
  交给 `api.New` 的 `http.ServeMux`。不要逐条路由改写成 Gin 风格注册——Gin 不允许静态段与 `:param`
  同级（如 `POST /sources/test` 与 `POST /sources/:name/test` 会冲突）。
- 访问路径：`/ds/healthz`、`/ds/config`、`/ds/datasets/{name}/query`、`/ds/openapi.json`、`/ds/docs`。
- `mod.Handler()` 可拿到底层 `http.Handler`（宿主想自己接管挂载时用）；`mod.Addr()` 返回独立 server
  实际监听地址（`Addr: "127.0.0.1:0"` 时可用于测试）。

| 方法 | 路径 | 作用 |
|---|---|---|
| GET | `/healthz` | 存活 + 当前 rev |
| GET | `/config` | 当前配置（`spec` + `snapshot` + `rev`），`?secrets=1` 取明文 |
| PUT | `/config?mode=merge\|replace` | 整份应用配置 |
| GET | `/sources`、`/sources/{name}` | 查看数据源 |
| PUT | `/sources` | 新增/替换一个数据源 |
| DELETE | `/sources/{name}` | 删除（仍被 DataSet 引用 → 400） |
| GET | `/datasets`、`/datasets/{name}` | 查看查询对象（含自动发现的参数） |
| POST | `/sources/test` | 用 body 里的 `SourceSpec` 测一次连通性（**不保存**） |
| POST | `/sources/{name}/test` | 测试已保存的数据源 |
| POST | `/datasets/test` | body `{dataset,params,limit}` 试跑（**不保存**） |
| PUT | `/datasets` | 新增/替换一个查询对象 |
| DELETE | `/datasets/{name}` | 删除 |
| POST | `/datasets/{name}/query` | 执行查询：body `{"params":{...},"limit":100}` |
| GET | `/datasets/{name}/query` | 执行查询：参数走 query string（见下） |
| GET | `/openapi.json` | 按当前配置自动生成的 OpenAPI 3.0 文档（原始 JSON，不套信封） |
| GET | `/docs` | 内嵌 Swagger UI 页面（从 unpkg 加载 swagger-ui-dist，直接读 `/openapi.json`） |

### 自动生成的 API 文档（OpenAPI）

不用手写维护文档：`GET /openapi.json` 会根据**当前生效的数据集配置**实时推导出一份 OpenAPI 3.0：

- 每个数据集对应一个 `GET /datasets/{数据集名}/query` 端点，自动列出：
  - 参数：`params` 里显式声明的（类型/必填/默认值/枚举/范围）+ SQL 模板里自动发现但未声明的占位符
    + 分页参数（`limit_param`/`offset_param`/`page_param`，含默认值/上限）+ 排序白名单（`sort` 的 enum）
    + 保留参数 `_limit`；
  - 响应：`{code,message,data}` 信封 + `rows`（按 `columns` 的 kind 映射成 OpenAPI 类型）+ 分页字段
    （`page` / `page_size` / `total` / `total_pages` / `has_more`）。
- **http 类数据集是透传**，只给概要说明 + 透传响应描述，不展开参数与字段；声明了 `nest` 的数据集
  行结构只描述为嵌套对象，不展开扁平列。
- **缓存按引擎 `rev` 自动失效**：rev 不变直接返回上次生成的字节（响应头 `X-Doc-Cache: hit|miss`），
  数据集/参数一改 rev 递增，下次请求自动重建。带 `ETag: "rev-N"`，`If-None-Match` 命中返回 304。
- 文档里不含 SQL 原文、DSN、密钥；接口仍走统一 Bearer token 鉴权（`/docs` 页面的 Swagger UI
  右上角 Authorize 填 token）。
- 直接看 JSON：`curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8099/openapi.json`；
  浏览器可开 `/docs`（Swagger UI 需要能访问 unpkg）。

GET 查询的参数规则：

- 每个 query key 就是一个业务参数，值都是字符串（声明为 int64/bool 的参数由引擎归一化）
- 同名重复 key 解析成数组，用于 `IN` 列表：`?ids=1&ids=2&ids=3` → `:ids` 展成 `(?,?,?)`
- 保留参数 `_limit=n`：只限制本次返回行数（不超过服务端 maxRows），不进业务参数
- 分页参数按数据集声明传：`?page=2&pageSize=20`（取决于 `paging.limit_param` / `offset_param` / `page_param`）
- 响应带 `Cache-Control: no-store`，避免浏览器/代理缓存查询结果

```bash
curl "http://127.0.0.1:8099/datasets/rootCauseNotFilled/query?page=1&pageSize=3" -H "Authorization: Bearer $TOKEN"
```

### 统一响应体

所有接口（含错误）都返回同一个信封：

```json
{"code": 0, "message": "ok", "data": { ... }}
{"code": 404, "message": "dataset 不存在: nope", "data": null}
```

- `code`：`0` 成功；失败时取 HTTP 状态码（400 参数/配置、404 不存在、429 限流、502 源不可用、504 超时），同时仍保留对应的 HTTP 状态码，便于 RESTful 客户端判断
- `message`：成功为 `"ok"`，失败为可直接展示的错误信息
- `data`：业务数据；失败时为 `null`

查询成功的 `data`：

```json
{
  "rows": [{...}],
  "truncated": false,
  "page": 1, "page_size": 20,
  "total": 123, "total_pages": 7, "has_more": true
}
```

分页字段（`page` / `page_size` / `total` / `total_pages` / `has_more`）只在数据集声明了 `paging` 时出现；
不返回 `columns` / `count` / `elapsed_ms` / `limit` / `offset` 这类调试或内部细节——列名从 `rows[0]` 的键即可得到。

### 自定义分页输出字段名（`output_names`）

上游/调用方的命名习惯不同（驼峰、`totalCount` 之类）时，用数据集上的 `output_names` 改响应 JSON 里的键名，
**入参名不变**：

```json
"output_names": {"page": "pageNum", "page_size": "pageSize", "total": "totalCount",
                 "total_pages": "totalPages", "has_more": "hasMore"}
```

- 支持改名的字段：`page` / `page_size` / `total` / `total_pages` / `has_more`（没列的保持默认名）。
- 例：把 `page_size` 改成 `pageSize` 后，响应变成 `{"rows":[...],"pageNum":1,"pageSize":20,"totalCount":123}`。
- `rows` / `truncated` 不能改名；目标名不能重复、不能占用其它分页默认名（校验直接 400）。
- 代码里等价写法：`ds.OutputNames(map[string]string{"page_size": "pageSize"})` 作为 `ds.WithDataSet` 的选项。
- OpenAPI 文档的响应 schema 会跟着改名；配置台 UI 在数据集编辑 →「分页」Tab 底部「响应分页字段名」三个输入框。

浏览器跨域用 `api.WithCORS("*")`（或不带 cookie 的具体来源）。CORS 预检会**原样回显**
`Access-Control-Request-Headers`，所以前端配自定义头（`X-Api-Key`、`X-Tenant-Id` 之类）也能过。
`/docs` 还接受 `?hdrs=<base64url(JSON)>`，把自定义头注入到页面里 `openapi.json` 请求与 Swagger UI 的 Try it out
（新标签页带不了请求头，只能走 query）。仓库里带了一个可直接跑的服务：

```bash
go run ./cmd/datastore-server -addr :8099 -cors '*'          # 空配置启动
go run ./cmd/datastore-server -spec config.json -token s3cret # 加载初始配置 + 鉴权
```

配套的管理界面见 [datastore-ui](https://github.com/indigo-apple/datastore-ui)：
在浏览器里配数据源 / 数据集、跑查询、导入导出配置。

## 新增一种数据源

在 `sources/<name>/` 下实现 `core.Driver` 即可，不用碰引擎：

```go
type Driver interface {
    Type() string
    Close() error
    Describe() string                                     // 脱敏描述，用于 Snapshot
    Query(ctx context.Context, d *core.DataSet, p core.Params) (core.Cursor, error)
}
```

`Query` 拿到的 `*core.DataSet` 已经编译好：SQL 用 `d.BuildSQL(p)` 拿到语句与参数，
HTTP 用 `d.Prepare` / `core.RenderQueryTpl` / `d.Pager`。
再在 `datastore` 包加一个构造函数转发，`WithSource("x", mypkg.New(...))` 就能用。

**又一个 SQL 方言**（如 Doris / SQLite / StarRocks）不用重写一遍建池和游标：
`sources/sqlsrc` 已经实现好 `core.Driver`，你只需要提供连接串语法与方言：

```go
cfg := sqlsrc.Config{
    Type:       "doris",
    DriverName: "mysql",          // 复用 MySQL 协议
    DSN:        dsn,
    Style:      core.QuestionStyle, // PG 系用 core.DollarStyle
    Describe:   "doris://host:9030/db",
    Masked:     maskedSpec,         // 脱敏配置（GET /sources 用）
    Full:       fullSpec,           // 明文配置（持久化用）
}
src := sqlsrc.New(cfg, sqlsrc.Pool(20))
```

`Masked` / `Full` 里的 `Pool` / `ConnMaxLife` / `CheckConn` 由 `sqlsrc.New` 按选项自动补齐，
不用手填。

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

## 嵌套输出：JOIN 结果折叠

关系库的 JOIN 返回的是扁平笛卡尔积（一行 = 父字段 + 子字段 + 孙字段…）。
**SQL 保持平铺**（能走索引、能分页、能聚合），输出结构由 `nest` 声明在取数之后折叠：

```json
{
  "name": "crm.orderDetail",
  "source": "crm",
  "sql": "SELECT o.id AS order_id, o.no AS order_no, c.name AS customer_name, i.sku, i.qty\nFROM orders o LEFT JOIN customer c ON c.id=o.customer_id\nLEFT JOIN order_item i ON i.order_id=o.id ORDER BY o.id, i.id",
  "columns": [
    {"name":"order_id","kind":"int64"},{"name":"order_no","kind":"string"},
    {"name":"customer_name","kind":"string"},{"name":"sku","kind":"string"},{"name":"qty","kind":"int64"}
  ],
  "nest": {
    "key": ["order_id"],
    "fields": [
      {"name":"id", "ref":"order_id"},
      {"name":"no", "ref":"order_no"},
      {"name":"customer", "object":[{"name":"name","ref":"customer_name"}]},
      {"name":"items", "array":{"key":["sku"],"fields":[
        {"name":"sku","ref":"sku"},{"name":"qty","ref":"qty"}]}}
    ]
  }
}
```

输出：

```json
[{"id":1,"no":"SO-1","customer":{"name":"ACME"},
  "items":[{"sku":"A","qty":2},{"sku":"B","qty":1}]}]
```

规则：

| 声明 | 语义 |
|---|---|
| `key` | 父行主键（引用结果列）。**留空 = 不分组**，一行进一行出，只做「拍平 → 嵌套对象」整形 |
| `ref` | 叶子字段引用哪个结果列（列名即 SQL 的 AS 别名） |
| `object` | 一对一：取组内第一行；该行相关列全 NULL 时输出 `null`（不是空对象） |
| `array` | 一对多：组内所有行变成数组；`array.key` 用来**给子行去重** |
| `array.key` | 一个父 join 两个一对多子表会产生笛卡尔积，重复子行靠它去掉 |

要点与边界：

- **`columns` 仍然是扁平结果列**（决定 Scan 顺序），`nest` 只做投影，不参与扫描。
- 折叠需要把结果读完再吐（按 key 分组），内存受 `max_rows` 约束；单个数组另有 1000 个子对象上限
  （`core.MaxNestChildren`）。**不要拿它折叠几十万行**，用 `{{if}}` 加过滤条件缩小范围。
- 嵌套结果只能 `Scan` 到 `*map[string]any`（或直接 `Row()` / JSON 输出）；
  `Scan(&struct)` 是给扁平结果用的。
- `nest` 对 HTTP 源同样生效：先按列声明从 JSON 里取值成扁平行，再折叠。
- 校验在 `PUT /datasets` 时就做：`ref` 不能为空、字段必须 ref/object/array 三选一、
  层级不超过 4 层、`array` 必须有 `fields`。

Go 侧等价写法：

```go
ds.WithDataSet("crm.orderDetail",
    ds.SQL("crm", sqlText),
    ds.Columns(ds.Col("order_id", ds.Int64), ds.Col("sku", ds.String), ds.Col("qty", ds.Int64)),
    ds.Nest(&ds.NestSpec{
        Key: []string{"order_id"},
        Fields: []ds.NestField{
            {Name: "id", Ref: "order_id"},
            {Name: "items", Array: &ds.NestArray{
                Key:    []string{"sku"},
                Fields: []ds.NestField{{Name: "sku", Ref: "sku"}, {Name: "qty", Ref: "qty"}},
            }},
        },
    }),
)
```

## 分页与总数

SQL 数据源的分页是**声明式**的：告诉引擎「怎么分页」和「总数从哪来」，不用自己拼 LIMIT。

```json
{
  "name": "crm.orders", "source": "erp",
  "sql": "SELECT id, no, amount FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}} ORDER BY id",
  "columns": [{"name":"id","kind":"int64"},{"name":"no","kind":"string"},{"name":"amount","kind":"decimal"}],
  "paging": {
    "mode": "auto",       // none | auto | sql
    "unit": "row",        // row | group
    "count": "auto",      // none | auto | sql
    "page_param": "page", // 可选：用页码入参代替 offset
    "default_limit": 20,
    "max_limit": 500
  }
}
```

```go
cur, _ := eng.Query(ctx, "crm.orders", ds.Params{"page": 3, "limit": 20})
pc := cur.(ds.PagedCursor)
total, hasTotal := pc.Total()          // 命中总行数（与 LIMIT 无关）
limit, offset := pc.Paging()           // 本次生效的分页参数
more := pc.HasMore()                   // 还有下一页吗
```

### 三种分页方式

| mode | SQL 里要写什么 | 实际执行 |
|---|---|---|
| `auto` | 什么都不写（**末尾不能有 LIMIT**） | `SELECT * FROM (你的SQL) AS _ds_page LIMIT :limit OFFSET :offset` |
| `sql` | 自己写 `LIMIT :limit OFFSET :offset`，或直接写死 `LIMIT 10` | 原样执行，引擎只负责注入参数 |
| `none` | — | 不分页（默认，与旧版一致） |

`mode=sql` 时两种写法都支持：

```sql
-- A. 分页可选（不传就不分页）
... {{if hasKey . "limit"}} LIMIT :limit OFFSET :offset {{end}}

-- B. 分页必传（更自然，不用包 if）
... LIMIT :limit OFFSET :offset

-- C. 写死页大小（不做真翻页，只是限制返回条数）
... LIMIT 10
```

不传 `limit` 时用 `default_limit`，超过 `max_limit` 会被 clamp（防止一次拉全表）。
**页大小参数不接受 NaN/负数/0**，一律回落到默认值——分页参数是翻页工具，
不值得为它让整个查询失败。

想用「页码」而不是「偏移量」的话，声明 `page_param`：

```json
"paging": { "mode": "auto", "count": "auto", "page_param": "page", "default_limit": 20 }
```

之后 `page=3&limit=20` 等价于 `offset=40`。显式传了 `offset` 就以 `offset` 为准
（两者同时存在时不按页码重算，避免算出矛盾的位置）。

### 总数 = 这条 SQL 命中的行数

`count=auto` 生成的是：

```sql
SELECT count(*) AS total FROM (<你的 SQL，已去掉顶层分页子句>) AS _ds_count
```

也就是说 **total 就是「这条 SQL 命中多少行」，与你分页用的 LIMIT 无关**：`JOIN` 出来的
行按行数算，`GROUP BY` 过的按分组后的行数算，`DISTINCT` 过的按去重后的行数算，
翻到第几页都一样。

实现方式是**把顶层 LIMIT / OFFSET / FETCH 子句整段切掉**再包 count：

```sql
SELECT ... ORDER BY id LIMIT 10            → { ... ORDER BY id }
SELECT ... LIMIT :limit OFFSET :offset      → { ... }
SELECT ... LIMIT 0, 10                      → { ... }
SELECT ... FETCH FIRST 10 ROWS ONLY         → { ... }
```

所以上面 A/B/C 三种写法都能数对，**不需要为了 count 去迁就写法**。

只有「括号深度 0」的分页子句会被切掉——子查询、CTE、窗口函数里的 LIMIT 是业务语义
（比如「每组取前 3 名」），保留原样：

```sql
SELECT * FROM (SELECT ... ORDER BY v DESC LIMIT 3) x   -- 子查询 LIMIT 保留
SELECT row_number() OVER (PARTITION BY g ORDER BY n)   -- 窗口定义保留
```

字符串与注释里的 `limit` 也不会被误判：`'limit 10'`、`-- limit`、`/* LIMIT */`、
`$$...$$` 都被跳过。

**唯一要注意的**：如果你的 LIMIT 是*业务语义*（「只要最贵的 10 个」），那 `total` 会是
全部命中行数，与 rows 长度不一致——这种场景用 `count: "sql"` 自己写语义一致的计数：

```json
"paging": { "mode": "sql", "count": "sql",
            "count_sql": "SELECT count(*) FROM (SELECT ... ORDER BY amount DESC LIMIT 10) t" }
```

`count_sql` 不会被引擎改写，返回什么就是什么。

### `unit=group`：分页单位是「父对象」而不是明细行

这个只在配合 `nest` 折叠时需要，但**不知道就会踩**。

```sql
SELECT o.id AS order_id, o.no, i.sku FROM orders o LEFT JOIN items i ON i.order_id = o.id
```

这条 SQL 按行分页会怎样？`LIMIT 1` 拿到的是「订单 1 的第一条明细」，
折叠出来是**半个订单**（`items` 只有一项），而 `total` 数的是明细行数。翻页时同一个订单
会在多页里重复出现。实测的错误输出长这样：

```
total=3  has_more=True  ->  SO-1 items=[A]
total=3  has_more=True  ->  SO-1 items=[B]     ← 同一个订单又出现一次
```

声明 `unit=group` 后，引擎改成两段式：先给**父键**分页，再取这些父对象的**全部**明细。

```sql
SELECT * FROM (<原SQL>) AS _ds_page
 WHERE (order_id) IN (
   SELECT order_id FROM (                    -- 多套一层派生表：MySQL 不支持 IN (SELECT ... LIMIT n)
     SELECT order_id FROM (<原SQL>) AS _ds_keys
     GROUP BY order_id LIMIT :limit OFFSET :offset
   ) AS _ds_page_keys)
```

现在每页都是完整订单，`total` 是**订单数**（不是明细行数），前端页码才对得上。

声明了 `nest` 却没写 `unit=group` 的配置会被直接拒绝——与其给你一个「看起来能跑、
其实每页都是半个对象」的结果，不如一开始就拦住。

### 计数方式（count）

| count | 行为 |
|---|---|
| `none` | 不统计，响应里 `total: null`（默认） |
| `auto` | 切掉顶层 LIMIT/OFFSET 后包一层 `SELECT count(*) FROM (你的SQL)` |
| `sql` | 用你给的 `count_sql`（去重计数、复杂聚合时用） |

`count_sql` 与主查询共用参数（`limit` 会被填成 BIGINT 上限、`offset` 为 0，
方便你在里面写 `{{if}}` 之类的可选条件）：

```json
"paging": {
  "mode": "auto", "count": "sql",
  "count_sql": "SELECT count(DISTINCT user_id) FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}}"
}
```

### 为什么不做了 `SQL_CALC_FOUND_ROWS` / `count(*) OVER()`

- `SQL_CALC_FOUND_ROWS` 在 MySQL 8.0.17 已废弃，PostgreSQL / ClickHouse 根本不支持；
- `count(*) OVER()` 把总数塞进每一行，等于每行多传一个 int64，而且必须改动你的
  `SELECT` 列（会破坏 `nest` 的列映射）；
- 两段式（数据一条 SQL、总数一条 SQL）语义最清晰，也便于以后单独给 count 加缓存。

代价是**每次查询多一条 SQL**。表很大且 count 很慢时，两个选择：
`count: "none"` 只翻页不显示总数，或者 `count: "sql"` 自己写一条廉价的近似计数。

### 与 `max_rows` 的关系

`max_rows` 是硬上限（结果行数超过就截断或报错），`paging` 是正常翻页。
两者同时存在时 `max_rows` 仍然生效——分页参数被 clamp 到 `max_limit` 之后，
再受 `max_rows` 兜底，所以即使调用方传 `limit=999999` 也拿不到失控的数据量。

### 响应字段（对齐常见列表接口）

```json
{
  "name": "crm.orders",
  "columns": ["id","no","amount"],
  "rows": [...],
  "count": 20,          // 本次返回的行数（rows 的长度）
  "page": 3,            // 当前页，从 1 开始
  "page_size": 20,      // 每页条数（= 生效的 limit）
  "total": 137,         // 命中总行数，不受 LIMIT 影响；count=none 时为 null
  "total_pages": 7,     // 总页数，total 已知时才有
  "limit": 20,
  "offset": 40,
  "has_more": true,
  "truncated": false,   // 是否被 API 层的行数上限截断
  "elapsed_ms": 7
}
```

前端翻页只需要 `page / page_size / total`（`total_pages` 省得自己算）；
`limit / offset / has_more` 保留给需要偏移语义的调用方。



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

跨源 JOIN / 聚合、写入与事务、缓存层、配置持久化与 UI、SQL AST 自动删谓词（可选条件必须用 `{{if}}` 包裹）、PostgreSQL/Redis/Kafka（`core.Driver` 接口已留好）。

## 配置持久化（可选：MySQL / SQLite）

引擎本身不存配置。要让「UI 里改的配置重启不丢」，两个内置后端二选一：

**MySQL（`store/mysqlstore`）**：多实例 / 已有 MySQL 时用。

```bash
./datastore-server \
    -mysql 'datastore:datastore123456@tcp(127.0.0.1:3308)/datastore?charset=utf8mb4' \
    -token $DS_TOKEN
```

**SQLite（`store/sqlitestore`）**：单机 / 桌面 / 小部署用，不需要额外起库。

```bash
./datastore-server -sqlite /var/lib/datastore/ds.db -token $DS_TOKEN
```

SQLite 版的三条约束（实现里已处理）：

| 项 | 做法 |
|---|---|
| 没有 `SELECT ... FOR UPDATE` | 连接串带 `_txlock=immediate`，`BeginTx` 直接拿写锁，读-改-写照样原子 |
| 单写者 | `journal_mode=WAL` + `busy_timeout=5000`，少量并发写排队而不是报 `SQLITE_BUSY` |
| 明文凭据 | 库文件预创建并 `chmod 0600`（`-wal` / `-shm` 继承权限） |

**不要把 db 文件放 NFS / 共享卷**：SQLite 的锁在多机共享文件系统上不可靠，多实例部署请用 MySQL。

启动流程是固定的四步，任何一步失败都直接退出（不会带着残缺结构跑起来）：

1. 连库（`PingContext`）
2. **迁移**：按 `store/<后端>/ddl/000N_*.sql` 的序号补齐未执行的迁移，记到 `ds_schema_migrations`
3. **校验**：把迁移里 `CREATE TABLE` 声明的表跟实际表清单对比（MySQL 查 `information_schema`，
   SQLite 查 `sqlite_master`），缺一张就报错
4. 从版本表读生效配置 → `ApplySpec(replace)` 热加载（MySQL 老库还能回退到 `ds_config` 播种）

之后每次通过 API 改配置（PUT/DELETE），按**实体**写入对应的版本表（含明文凭据）；
落库失败会明确返回「配置已生效，但保存到数据库失败（重启会丢失）」。

表结构（开发阶段只保留 **一份** 最新 DDL：`ddl/0001_init.sql`）：

| 表 | 作用 |
|---|---|
| `ds_source` | 数据源，每个版本一行；`applied=1` 的那行是当前生效配置 |
| `ds_dataset` | 数据集，每个版本一行；多一列 `source` 用于按数据源筛选 |
| `ds_config` | 早期「一行存整份配置」，仅作为老库升级的播种来源保留（**仅 MySQL 版**；SQLite 新库不建这张表） |
| `ds_schema_migrations` | 已执行的迁移序号，保证迁移幂等 |

### 版本与回滚语义

| 操作 | 存储行为 |
|---|---|
| 保存实体 | 内容变了才插一行 `v(n+1)` 并 `applied=1`，其余置 0（同一个事务）；内容没变不产生新版本 |
| 回滚 | 目标版本 `applied=1`、其余置 0，**不新增重复记录** |
| 删除实体 | 该 name 所有版本 `applied=0`，历史保留（仍可查、可再回滚） |
| 删除历史版本 | 物理删除一行；正在生效的版本不允许删 |

每个实体至多一行 `applied=1`。列表接口只返回 `applied=1` 的实体，并附带 `version` / `updated_at`；
`created_at` 由应用写入 UTC 墙钟时间，不依赖 MySQL 服务器时区（容器默认 UTC，直接用
`CURRENT_TIMESTAMP` 会与本地时间差 8 小时）。

检索参数（sources / datasets 通用）：`q=` 名称子串、`since=` / `until=` 修改时间、
`version=` 版本号；datasets 额外支持 `source=` 按数据源过滤。

历史接口：

```
GET    /sources/{name}/versions              版本列表（含 applied 标记）
GET    /sources/{name}/versions/{v}          某个版本的正文
POST   /sources/{name}/versions/{v}/restore  回滚（切 applied，不新增记录）
DELETE /sources/{name}/versions/{v}          删除一条历史版本
```

datasets 同名接口同上。`description` 字段（数据源/数据集都可选填）只用于展示与检索，
不参与运行时；它随配置一起持久化，重启后仍在。

**加迁移的正确姿势**：开发阶段直接把最终结构写进 `ddl/0001_init.sql`（新用户部署只需要这一份，
不必理解历史演进）。进入稳定期后若还要改结构，再新增 `ddl/0002_xxx.sql`（序号连续），
迁移文件一旦提交就不要改内容——已应用过的不会重跑。

```bash
# 只跑迁移和结构校验，不启动 HTTP
./datastore-server -mysql '...' -migrate
```

集成测试（需要真库）：

```bash
DS_TEST_MYSQL_DSN='datastore:pw@tcp(127.0.0.1:3308)/datastore_test?charset=utf8mb4' \
    go test ./store/... -v
```

## 开发

```bash
export PATH=~/sdk/go1.25.3/bin:$PATH   # 或任意 go >= 1.25
go test -race ./...                    # 单元测试，不需要任何数据库
```

### 集成测试（真库）

`integration_test.go` 跑在真实的 PostgreSQL / ClickHouse 上，没配环境变量就自动 Skip：

```bash
# 起两个沙箱（端口避开本机已在跑的服务）
docker run -d --name ds-postgres -p 55432:5432 \
  -e POSTGRES_PASSWORD=dstest -e POSTGRES_DB=dsdemo postgres:16
docker run -d --name ds-clickhouse --network host \
  -e CLICKHOUSE_DB=dsdemo clickhouse/clickhouse-server:24.8

DS_TEST_PG_DSN='postgres://postgres:dstest@127.0.0.1:55432/dsdemo?sslmode=disable' \
DS_TEST_CH_DSN='clickhouse://default:@127.0.0.1:9000/dsdemo' \
go test -run Integration -v .
```

覆盖：JOIN + `nest` 折叠、`IN` 列表编号、decimal 精度、timestamptz/Date、Bool、
`{{if}}` 裁剪后无残留占位符。

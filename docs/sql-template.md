# SQL 模板与参数使用说明

适用于 `kind = "sql"` 的 DataSet（MySQL / PostgreSQL / ClickHouse）。

一句话概括执行流程：

```
SQL 文本 ──① Go 模板渲染──▶ 带 :name 占位符的 SQL ──② 占位符绑定──▶ 带 ?/$N 的 SQL + args ──③ 执行
```

**核心原则：模板只负责「拼 SQL 结构」（条件、排序、分页子句），参数值永远通过 `:name` 占位符传递，绝不用模板拼值。** 这样所有值都走预处理语句参数绑定，天然防注入。

---

## 1. 模板语法

模板是 Go `text/template` 的一个受限子集，只支持两个自定义函数。

### 1.1 条件块 `{{if}}`

```sql
SELECT id, amount, status FROM orders WHERE 1=1
{{if .status}}  AND status = :status   {{end}}
{{if .from}}    AND created_at >= :from {{end}}
{{if .to}}      AND created_at < :to   {{end}}
ORDER BY id
```

- 不传参数 → 条件整段不拼接。
- 判断依据是 Go 的「真值」：`nil`、`false`、`0`、`""`、空数组 都算**假**。
- `{{if .a}}...{{else if .b}}...{{else}}...{{end}}` 都支持。

### 1.2 `hasKey`：判断参数是否「传了」

`0` 和 `false` 是合法值但会被 `{{if .x}}` 当假，这时用 `hasKey`：

```sql
{{if hasKey . "deleted"}} AND deleted = :deleted {{end}}   -- deleted=0 也能命中
{{if hasKey . "limit"}}   LIMIT :limit {{end}}
```

`hasKey . "name"` 只要参数键存在且非 nil 就为真。

### 1.3 `order`：排序白名单

`ORDER BY` 的列名不能参数化，用 `order` 把逻辑名映射到白名单里的 SQL 片段：

```json
"sort_whitelist": { "newest": "created_at DESC", "amount_desc": "amount DESC", "id": "id" }
```

```sql
{{if .sort}} ORDER BY {{order .sort}} {{end}}
```

调用方传 `{"sort": "newest"}`。传白名单外的值会直接报参数非法，并把可用键列在错误信息里。
**不要**写成 `ORDER BY :sort`——那会被绑定成字符串常量，不是列名。

### 1.4 内置函数与比较

`and` / `or` / `not` / `eq` / `ne` / `lt` / `le` / `gt` / `ge` 都是**前缀函数**，不是中缀运算符：

```sql
{{if and .from .to}}   AND created_at BETWEEN :from AND :to {{end}}   -- ✅
{{if .from and .to}}   ...                                            -- ❌ 语法错
{{if eq .type "vip"}}  AND level = 9 {{end}}                          -- ✅
{{if gt .minAmount 100}} ... {{end}}
```

### 1.5 模板里**不能**做的事

| 不能做 | 说明 |
|---|---|
| 算术运算 | 模板没有 `+ - * /` 函数，`:page * :pageSize` 渲染出来就是字面量 `:page * :pageSize`，绑定后 SQL 非法。页码换算交给 `paging.page_param`（见 §3）。 |
| 拼接参数值 | `{{.status}}` 会原样输出未转义文本 → 注入风险，而且没有参数绑定。只用 `:status`。 |
| 调用任意方法 / 函数 | 只有 `hasKey`、`order` 和 Go 模板内置函数可用。 |
| 写中缀 `and` | 错误信息 `page is not a method but has arguments` 就是它引起的。 |

### 1.6 注释与字符串里的 `:name`

占位符扫描会跳过这些区域，不会误识别：

- 字符串字面量：`'...'`、`"..."`、`` `...` ``
- 行注释：`-- ...`、`# ...`
- 块注释：`/* ... */`
- 类型转换：`col::text`（`::` 不算占位符）

```sql
SELECT ':not_a_param' AS tag FROM t WHERE id = :id   -- 只有 :id 被绑定
```

---

## 2. 占位符 `:name` 规则

占位符名：`[A-Za-z_][A-Za-z0-9_]*`。SQL 里**一律写 `:name`**，方言差异由引擎处理：

| 方言 | 你写的 | 实际发出 |
|---|---|---|
| MySQL / ClickHouse | `:status` | `?` |
| PostgreSQL | `:status` | `$1` |

同一个参数在 SQL 里出现多次会各自占位（PG 会得到 `$1`、`$2`…，不会错位）。

### 2.1 标量值

```sql
WHERE status = :status AND id = :id
```

字符串 / 数字 / 布尔 / `time.Time` 都可以。声明了类型的参数会被归一化（§2.4）。

### 2.2 数组 → `IN` 列表

传 slice 给占位符，引擎按元素展开：

```sql
{{if .ids}} AND id IN (:ids) {{end}}
```

调用 `{"ids": [1, 2, 3]}` →

```sql
AND id IN (?,?,?)        -- args: 1, 2, 3
```

- 空数组 `[]`：展开为 `IN (NULL)`，返回空结果，不报错。
- 字符串 `"1,2,3"` 不会当数组，要传真正的数组/列表。
- HTTP GET 传数组用**同名重复 key**：`?ids=1&ids=2&ids=3`。

### 2.3 缺失 / nil 参数

如果 SQL 里写了 `:name` 但调用方没传，会报：

```
参数非法: 占位符 :name 没有对应参数；若该条件可选，请用 {{if .name}} 包裹
```

所以**可选条件必须用 `{{if .name}}` 或 `{{if hasKey . "name"}}` 包住**对应的占位符。
声明了 `required: true` 的参数缺失时，会更早报「必填参数 xx 未提供」。

### 2.4 参数声明 `params`（可选，推荐）

不声明也能用（`:name` 自动发现）；声明后获得：类型归一化、默认值、必填校验、枚举 / 范围校验、UI 自动填参。

```json
"params": [
  {"name": "status",  "kind": "string",  "enum": ["paid", "unpaid"]},
  {"name": "minAmount", "kind": "float64", "min": 0},
  {"name": "deleted", "kind": "int64", "default": 0},
  {"name": "page",    "kind": "int64", "min": 1},
  {"name": "pageSize", "kind": "int64", "default": 20, "max": 500}
]
```

| 字段 | 说明 |
|---|---|
| `name` | 参数名，与 SQL 里 `:name` 一致 |
| `kind` | `string`（默认）/ `int64` / `float64` / `bool` |
| `required` | 必填；不能和 `default` 同时用 |
| `default` | 未传时注入的默认值 |
| `enum` | 允许的字符串值集合 |
| `min` / `max` | 数值范围（越界报参数非法） |

**类型归一化很重要**：JSON 请求体里的数字会被解析成 `float64`，直接传给 MySQL 的 `LIMIT ?` 会被驱动拒绝。声明成 `int64` / `bool` 后引擎会在绑参前转换；GET 请求的参数是字符串，同样靠这一步转成数字。

`strict_params: true` 时，出现未声明、也未在 SQL 中出现的参数会直接报「严格模式下不允许未知参数」。

---

## 3. 分页与 SQL 模板

分页是**声明式**的：写好 SQL，然后在 `paging` 里声明怎么分页、总数怎么算，引擎负责注入参数和包 SQL。

```json
"paging": {
  "mode": "auto",
  "unit": "row",
  "limit_param": "pageSize",
  "offset_param": "offset",
  "page_param": "page",
  "default_limit": 20,
  "max_limit": 500,
  "count": "auto"
}
```

| 字段 | 可选值 | 说明 |
|---|---|---|
| `mode` | `none`（默认）\| `auto` \| `sql` | `auto`：SQL 里不写 LIMIT，引擎外包一层；`sql`：自己写 LIMIT/OFFSET |
| `unit` | `row`（默认）\| `group` | 声明了 `nest` 折叠时必须用 `group`，按父对象分页 |
| `limit_param` | 默认 `limit` | 页大小入参名 |
| `offset_param` | 默认 `offset` | 偏移入参名 |
| `page_param` | 可选，如 `page` | 页码入参名（从 1 开始），自动换算 `offset = (page-1)*limit`；同时传了 `offset` 以 `offset` 为准 |
| `default_limit` | 默认 20 | 未传页大小时的页大小；≤0 / 非法值回落到它 |
| `max_limit` | 默认 500 | 页大小上限，超过会被 clamp（防止一次拉全表） |
| `count` | `none`（默认）\| `auto` \| `sql` | 总数怎么统计 |
| `count_sql` | `count=sql` 时必填 | 自定义计数 SQL |

### 3.1 `mode: "auto"`（推荐）

SQL **不要**写任何 LIMIT：

```sql
SELECT id, amount FROM orders WHERE 1=1 {{if .status}} AND status = :status {{end}} ORDER BY id
```

引擎自动包成：

```sql
SELECT * FROM ( 你的 SQL ) AS _ds_page LIMIT :<limit_param> OFFSET :<offset_param>
```

> `mode=auto` 且 SQL 自己带了顶层 LIMIT 属于配置冲突，保存时直接报错：
> 「声明了 paging.mode=auto，但 SQL 自己已经带了 LIMIT；要么删掉 SQL 里的 LIMIT，要么把 mode 改成 sql 自己写」。

### 3.2 `mode: "sql"`

自己写 LIMIT 子句，占位符名必须和 `limit_param` / `offset_param` 一致：

```sql
-- 可选分页（不传就不分页）
... {{if hasKey . "pageSize"}} LIMIT :pageSize OFFSET :offset {{end}}

-- 必传分页（不包 if，参数会自动填默认值）
... LIMIT :pageSize OFFSET :offset

-- 写死页大小
... LIMIT 10
```

**常见错误**：把 `limit_param` 改成了 `pageSize`，但 SQL 里还写着 `{{if hasKey . "limit"}} ... LIMIT :limit ...`。
结果条件永远为假 → SQL 没 LIMIT → 返回全表（被 HTTP 层行数上限截断），而响应里的 `page` / `page_size` 又显示分页已生效。改参数名时 SQL 必须同步改。

### 3.3 总数 `count`

- `count: "auto"`：包一条 `SELECT count(*) FROM (你的 SQL 去掉顶层 LIMIT 子句) AS _ds_count`。
  total 永远是「命中总行数」，与当前页无关；`mode=auto|sql`、LIMIT 参数化/写死 都能数对。
  只会切掉**括号深度 0** 的顶层 LIMIT/OFFSET/FETCH：子查询、CTE、窗口函数里的 LIMIT 保留。
- `count: "sql"`：自己写 `count_sql`，参数与主查询共用（`limit` 会被填成极大值、`offset` 为 0，不要依赖它们）。适合业务语义的 LIMIT（如「只看最贵的 10 条」）或需要 `count(DISTINCT ...)` 的场景。
- `count: "none"`：不统计，响应 `total` 为 `null`。

### 3.4 `unit: "group"` 与 nest

声明了 `nest`（把 JOIN 的多行折叠成父对象 + 子数组）时，按 `row` 分页会把一个父对象切到两页去。
此时必须 `"unit": "group"`：先分页取出本页的父键，再取这些父对象的全部明细，折叠后每页都是完整对象。
`count` 也按父对象个数统计。

---

## 4. 调用方式

### 4.1 Go SDK

```go
cur, err := eng.Query(ctx, "erp.orders", ds.Params{
    "status":   "paid",
    "ids":      []int64{1, 2, 3},
    "page":     2,
    "pageSize": 20,
})
```

### 4.2 HTTP：POST 查询

```http
POST /datasets/orders/query
{"params": {"page": 2, "pageSize": 20}, "limit": 200}
```

外层 `limit` 是**本次返回行数上限**（不超过服务端 maxRows，默认 1000），与 `params.pageSize` 无关，不会进参数表。

### 4.3 HTTP：GET 查询

```http
GET /datasets/orders/query?page=2&pageSize=20&status=paid&ids=1&ids=2
```

- 每个 query key 就是一个业务参数，值都是字符串（靠 `params` 声明的 kind 归一化）。
- 同名重复 key = 数组（`IN` 列表）。
- 保留参数 `_limit=n`：覆盖本次返回行数上限，不进业务参数。

### 4.4 响应（`data` 部分）

```json
{
  "rows": [{"id": 1, "amount": "99.00"}],
  "truncated": false,
  "page": 2, "page_size": 20,
  "total": 123, "total_pages": 7, "has_more": true
}
```

分页字段只在声明了 `paging` 时出现；不返回列名/耗时等调试字段。

---

## 5. 常见错误速查

| 报错 / 现象 | 原因 | 修法 |
|---|---|---|
| `template: xxx: executing "xxx" at <.page>: page is not a method but has arguments` | 写了中缀 `{{if .page and .pageSize}}` | 改成 `{{if and .page .pageSize}}`，或直接交给 `paging` 处理 |
| `占位符 :x 没有对应参数；若该条件可选，请用 {{if .x}} 包裹` | SQL 里有 `:x` 但没传 `x` 且没包 if | 用 `{{if .x}}` / `{{if hasKey . "x"}}` 包住，或声明 `default` |
| 配置报错「SQL 自己已经带了 LIMIT」 | `mode=auto` 与 SQL 内 LIMIT 冲突 | 删 SQL 里的 LIMIT，或把 `mode` 改 `sql` |
| `page_size` 显示 20 而不是传入的 3 | `limit_param` 还是默认 `limit`，引擎不认识 `pageSize` | `limit_param` 改成 `pageSize` |
| 分页显示生效但返回行数远超 pageSize，`truncated: true` | `mode=sql` 时 SQL 里 `hasKey`/占位符参数名与 `limit_param` 不一致，LIMIT 没拼上 | SQL 里改成 `{{if hasKey . "pageSize"}} LIMIT :pageSize OFFSET :offset {{end}}`，或改 `mode=auto` |
| 每页都返回第一页 | 只传了 `page`，但 `paging.page_param` 没声明 | 声明 `page_param: "page"`（UI 在 分页 Tab「页码参数」）；或前端自己算 `offset` |
| `deleted=0` 条件不生效 | `{{if .deleted}}` 把 0 当假 | 用 `{{if hasKey . "deleted"}}` |
| `LIMIT ?` 报 `Incorrect arguments` | 参数未声明类型，JSON 数字成 float64 / GET 传的是字符串 | `params` 里声明 `"kind": "int64"` |
| 排序无效或报列不存在 | 用了 `ORDER BY :sort` | 用 `{{order .sort}}` + `sort_whitelist` |
| 模板里写 `:page * :pageSize` 后 SQL 语法错 | 模板不做算术，渲染成 `? * ?` | 用 `page_param` 让引擎换算 |

---

## 6. 完整示例

```json
{
  "name": "rootCauseNotFilled",
  "source": "odre-mysql",
  "kind": "sql",
  "description": "未填根因的工单",
  "sql": "select ticket_id from ticket t where t.root_cause_id = 0 and t.namespace = :namespace and t.finished = 0 and t.deleted = 0 {{if .assignee}} and t.assignee = :assignee {{end}} {{if .ids}} and t.id in (:ids) {{end}} order by t.id desc",
  "params": [
    {"name": "namespace", "kind": "string", "required": true},
    {"name": "assignee", "kind": "string"},
    {"name": "ids"},
    {"name": "page", "kind": "int64", "min": 1, "default": 1},
    {"name": "pageSize", "kind": "int64", "default": 20, "max": 500}
  ],
  "paging": {
    "mode": "auto",
    "count": "auto",
    "page_param": "page",
    "limit_param": "pageSize",
    "offset_param": "offset",
    "default_limit": 20,
    "max_limit": 500
  },
  "columns": [{"name": "ticket_id", "kind": "int64"}]
}
```

调用：

```bash
# GET：第 1 页，每页 3 条
curl "http://127.0.0.1:8099/datasets/rootCauseNotFilled/query?namespace=x10000_prod_05&page=1&pageSize=3" \
  -H "Authorization: Bearer $TOKEN"

# POST：等价写法（ids 传数组）
curl -X POST "http://127.0.0.1:8099/datasets/rootCauseNotFilled/query" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"params":{"namespace":"x10000_prod_05","ids":[101,102],"page":1,"pageSize":3}}'
```

# MySQL 冒烟示例

真连 MySQL 跑一遍：无参数查询、条件过滤、IN 展开、白名单排序、热替换、Snapshot。

## 1. 准备数据

```sql
CREATE DATABASE IF NOT EXISTS testdb;
USE testdb;
CREATE TABLE orders (
  id INT PRIMARY KEY,
  amount DECIMAL(10,2),
  status VARCHAR(16),
  created_at DATETIME
);
INSERT INTO orders VALUES
  (1, 12.50, 'paid',    '2026-12-01 10:00:00'),
  (2,  3.30, 'pending', '2026-12-02 11:00:00'),
  (3, 99.90, 'paid',    '2026-12-05 09:00:00');
```

## 2. 改 DSN 并运行

`main.go` 里的 DSN 默认是 `root:root@tcp(127.0.0.1:3306)/testdb`，按需修改，然后：

```bash
cd examples/mysql
go mod tidy
go run .
```

预期输出：无参数 3 行 → `status=paid` 2 行 → `ids=[1,3]` 2 行 → 按金额倒序 → 非法排序键报 `ErrParamInvalid` → `Apply` 后 `orders_v2` 立即可查 → `Snapshot` 显示脱敏后的连接与 2 个 dataset。

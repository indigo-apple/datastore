-- 0001_init: datastore 配置库的 SQLite 表结构
--
-- 与 MySQL 版（store/mysqlstore/ddl/0001_init.sql）语义完全一致，只是把
-- MySQL 专有语法换成 SQLite 的：
--   * 没有 ENGINE=/CHARSET=/COMMENT=，全部去掉
--   * VARCHAR / LONGTEXT → TEXT（SQLite 不做长度约束）
--   * TINYINT(1) → INTEGER（0/1 存布尔）
--   * created_at 用 TEXT 存 UTC 墙钟时间 "YYYY-MM-DD HH:MM:SS.mmm"，
--     字典序即时间序，范围过滤直接比字符串，不需要时区处理
--   * 索引独立成 CREATE INDEX（SQLite 不支持表内联 KEY）
--
-- 版本模型不变：
--   * 主键 (name, version)，版本号从 1 递增，历史不可变。
--   * applied=1 的那一行才是当前生效配置；每个 name 至多一行 applied=1。
--   * 回滚 = 事务内把旧版本 applied 置 1、其余置 0，不新增记录。
--   * 删除实体 = 把该 name 的所有版本 applied 置 0，历史保留可查。

CREATE TABLE IF NOT EXISTS ds_source (
  name       TEXT    NOT NULL,
  version    INTEGER NOT NULL,
  spec_json  TEXT    NOT NULL,
  applied    INTEGER NOT NULL DEFAULT 1,
  created_at TEXT    NOT NULL,
  PRIMARY KEY (name, version)
);

CREATE INDEX IF NOT EXISTS idx_ds_source_applied ON ds_source (applied);
CREATE INDEX IF NOT EXISTS idx_ds_source_created ON ds_source (created_at);

CREATE TABLE IF NOT EXISTS ds_dataset (
  name       TEXT    NOT NULL,
  version    INTEGER NOT NULL,
  spec_json  TEXT    NOT NULL,
  source     TEXT    NOT NULL DEFAULT '',
  applied    INTEGER NOT NULL DEFAULT 1,
  created_at TEXT    NOT NULL,
  PRIMARY KEY (name, version)
);

CREATE INDEX IF NOT EXISTS idx_ds_dataset_applied ON ds_dataset (applied);
CREATE INDEX IF NOT EXISTS idx_ds_dataset_source  ON ds_dataset (source);
CREATE INDEX IF NOT EXISTS idx_ds_dataset_created ON ds_dataset (created_at);

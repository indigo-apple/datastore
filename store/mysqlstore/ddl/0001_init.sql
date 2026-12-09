-- 0001_init: datastore 配置库的完整表结构（开发阶段只保留这一份最新结构）
--
-- 三张表：
--   ds_config              早期版本「一行存整份配置」，仅作为老库的播种来源保留
--   ds_source              数据源，每个版本一行
--   ds_dataset             数据集，每个版本一行
--
-- 版本模型：
--   * 主键 (name, version)，版本号从 1 递增，历史不可变。
--   * applied=1 的那一行才是当前生效配置；每个 name 至多一行 applied=1。
--   * 回滚 = 事务内把旧版本 applied 置 1、其余置 0，不新增记录。
--   * 删除实体 = 把该 name 的所有版本 applied 置 0，历史保留可查。
--   * created_at 由应用写入 UTC 墙钟时间（不依赖服务器时区，避免容器差 8 小时）。

CREATE TABLE IF NOT EXISTS ds_config (
  id         TINYINT     NOT NULL COMMENT '固定为 1：整套配置只存一行',
  rev        BIGINT      NOT NULL DEFAULT 1 COMMENT '写入次数，每次保存 +1',
  spec_json  LONGTEXT    NOT NULL COMMENT 'datastore.Spec 的 JSON（含明文凭据，库权限需收紧）',
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='datastore 旧版整份配置（仅用于升级播种）';

CREATE TABLE IF NOT EXISTS ds_source (
  name       VARCHAR(128) NOT NULL COMMENT '数据源名，唯一标识',
  version    INT          NOT NULL COMMENT '版本号，从 1 递增',
  spec_json  LONGTEXT     NOT NULL COMMENT 'datastore.SourceSpec 的 JSON（含明文凭据，库权限需收紧）',
  applied    TINYINT(1)   NOT NULL DEFAULT 1 COMMENT '1=该版本正在生效',
  created_at DATETIME(3)  NOT NULL COMMENT '该版本写入时间（UTC）',
  PRIMARY KEY (name, version),
  KEY idx_ds_source_applied (applied),
  KEY idx_ds_source_created (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='数据源历史版本（每行一个版本）';

CREATE TABLE IF NOT EXISTS ds_dataset (
  name       VARCHAR(128) NOT NULL COMMENT '数据集名，唯一标识',
  version    INT          NOT NULL COMMENT '版本号，从 1 递增',
  spec_json  LONGTEXT     NOT NULL COMMENT 'datastore.DataSetSpec 的 JSON',
  source     VARCHAR(128) NOT NULL DEFAULT '' COMMENT '所属数据源名（冗余列，用于按数据源筛选）',
  applied    TINYINT(1)   NOT NULL DEFAULT 1 COMMENT '1=该版本正在生效',
  created_at DATETIME(3)  NOT NULL COMMENT '该版本写入时间（UTC）',
  PRIMARY KEY (name, version),
  KEY idx_ds_dataset_applied (applied),
  KEY idx_ds_dataset_source (source),
  KEY idx_ds_dataset_created (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='数据集历史版本（每行一个版本）';

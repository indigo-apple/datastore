-- 0001_init: datastore 配置持久化的初始表结构
--
-- 设计要点：整套配置（sources + datasets）存一行 JSON。
-- 改配置 = 原子替换这一行，天然没有"改了一半"的中间态；
-- 配置本来就是 datastore.Spec 的 JSON 形态，导出/导入/回滚都只要一份文本。

CREATE TABLE IF NOT EXISTS ds_config (
  id         TINYINT     NOT NULL COMMENT '固定为 1：整套配置只存一行',
  rev        BIGINT      NOT NULL DEFAULT 1 COMMENT '写入次数，每次保存 +1',
  spec_json  LONGTEXT    NOT NULL COMMENT 'datastore.Spec 的 JSON（含明文凭据，库权限需收紧）',
  updated_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
  PRIMARY KEY (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='datastore 当前生效配置';

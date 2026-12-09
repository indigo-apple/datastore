package datastore

import (
	"encoding/json"
	"time"
)

// 版本化配置的实体类型。存储层与 HTTP 层用它区分两张表。
const (
	// KindSource 是数据源（连接配置）。
	KindSource = "source"
	// KindDataSet 是数据集（查询定义）。
	KindDataSet = "dataset"
)

// ValidKind 判断 kind 是否受支持。
func ValidKind(kind string) bool {
	return kind == KindSource || kind == KindDataSet
}

// VersionMeta 描述一个历史版本的元信息（不含配置正文）。
//
// 每次保存生成一行；内容与上一版相同则不产生新版本。
// 每个实体最多只有一个版本 Applied=true —— 它才是正在生效的那份配置。
// 回滚 = 把旧版本的 Applied 置 1、原版本置 0（事务），不新增重复记录；
// 删除实体 = 所有版本 Applied 置 0，历史仍然保留、可查、可再回滚。
type VersionMeta struct {
	Name      string    `json:"name"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	// Applied 表示该版本正是当前生效的配置。
	Applied bool `json:"applied"`
}

// VersionEntry 是一个历史版本的完整内容（配置正文为原始 JSON）。
type VersionEntry struct {
	VersionMeta
	Spec json.RawMessage `json:"spec"`
}

// ListFilter 是列表 / 检索条件。零值表示不过滤。
//
// 名称按子串匹配（大小写不敏感由数据库 collation 决定）；
// Since/Until 作用于该实体**最新版本**的创建时间，闭区间。
type ListFilter struct {
	Q       string
	Since   *time.Time
	Until   *time.Time
	Version *int
	// Source 只对数据集有效：按所属数据源过滤。空串表示不过滤。
	Source string
}

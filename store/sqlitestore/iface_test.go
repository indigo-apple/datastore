package sqlitestore_test

import (
	"testing"

	"github.com/indigo-apple/datastore/api"
	"github.com/indigo-apple/datastore/store/sqlitestore"
)

// 编译期确认：sqlitestore.Store 能直接喂给 api.New（配置持久化 + 历史查询）。
// 少实现一个方法这里就编译不过，不用等到 main.go 里才发现。
var (
	_ api.ConfigStore  = (*sqlitestore.Store)(nil)
	_ api.HistoryStore = (*sqlitestore.Store)(nil)
)

// TestStoreSatisfiesAPI 只是为了让上面两组断言也出现在 -v 输出里。
func TestStoreSatisfiesAPI(t *testing.T) {
	var _ api.ConfigStore = (*sqlitestore.Store)(nil)
}

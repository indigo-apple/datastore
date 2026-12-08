package datastore

import "time"

// ============================ Hooks ============================

// QueryEvent 是每次查询结束时的观测事件。
type QueryEvent struct {
	DataSet string
	Source  string
	Params  []string // 实际生效的参数名（已应用默认值）
	Rows    int
	Dur     time.Duration
	Rev     int64
	Err     error
}

// ErrorEvent 是内部错误的观测事件（除了返回给调用方，也可打点）。
type ErrorEvent struct {
	Op      string
	DataSet string
	Source  string
	Err     error
	Rev     int64
}

// ReloadEvent 是 Apply 成功后的事件。
type ReloadEvent struct {
	Rev     int64
	Added   []string
	Changed []string
	Removed []string
}

// Hooks 是可选回调，SDK 本身不绑定任何监控栈。
type Hooks struct {
	OnQuery  func(QueryEvent)
	OnError  func(ErrorEvent)
	OnReload func(ReloadEvent)
}

func (h Hooks) query(ev QueryEvent) {
	if h.OnQuery != nil {
		h.OnQuery(ev)
	}
}

func (h Hooks) fail(ev ErrorEvent) {
	if h.OnError != nil {
		h.OnError(ev)
	}
}

func (h Hooks) reload(ev ReloadEvent) {
	if h.OnReload != nil {
		h.OnReload(ev)
	}
}

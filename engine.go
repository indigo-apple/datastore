package datastore

import (
	"context"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/indigo-apple/datastore/core"
)

// ============================ 配置 ============================

type engineConfig struct {
	sources map[string]core.Driver
	sets    map[string]*core.DataSet
}

// EngineOption 是 New / Apply 的选项。
type EngineOption interface {
	applyEngine(*engineConfig) error
}

type engineOptFunc func(*engineConfig) error

func (f engineOptFunc) applyEngine(c *engineConfig) error { return f(c) }

// WithSource 注册一个数据源。
func WithSource(name string, s Source) EngineOption {
	return engineOptFunc(func(c *engineConfig) error {
		if name == "" {
			return core.ErrfWrap(ErrConfig, "apply", "", "", "source 名字为空")
		}
		if s == nil {
			return core.ErrfWrap(ErrConfig, "apply", "", name, "source 为 nil")
		}
		drv, ok := s.(core.Driver)
		if !ok {
			return core.ErrfWrap(ErrConfig, "apply", "", name,
				"source %q 未实现 core.Driver（只能用 sources/ 下的连接器或自定义 Driver）", name)
		}
		c.sources[name] = drv
		return nil
	})
}

// WithDataSet 注册一个查询对象。
func WithDataSet(name string, opts ...DataSetOption) EngineOption {
	return engineOptFunc(func(c *engineConfig) error {
		d, err := buildDef(name, opts)
		if err != nil {
			return err
		}
		c.sets[name] = d
		return nil
	})
}

// WithHooks 设置观测回调（引擎级配置，不参与 Apply 的运行时重配）。
func WithHooks(h Hooks) EngineOption {
	return hooksOpt{hooks: h}
}

// ReplaceDataSet 替换一个已存在的 DataSet；不存在则新增。
func ReplaceDataSet(name string, opts ...DataSetOption) EngineOption {
	return WithDataSet(name, opts...)
}

// RemoveDataSet 删除一个 DataSet。
func RemoveDataSet(name string) EngineOption {
	return engineOptFunc(func(c *engineConfig) error {
		delete(c.sets, name)
		return nil
	})
}

// ReplaceSource 替换一个数据源；不存在则新增。
func ReplaceSource(name string, s Source) EngineOption {
	return WithSource(name, s)
}

// RemoveSource 删除一个数据源；若仍有 DataSet 引用会失败。
func RemoveSource(name string) EngineOption {
	return engineOptFunc(func(c *engineConfig) error {
		delete(c.sources, name)
		return nil
	})
}

// ============================ Runtime ============================

type sourceRef struct {
	impl core.Driver
	refs atomic.Int32
}

type runtime struct {
	rev     int64
	sources map[string]*sourceRef
	sets    map[string]*core.DataSet
	wg      sync.WaitGroup
	closed  atomic.Bool
}

func (r *runtime) close() {
	if !r.closed.CompareAndSwap(false, true) {
		return
	}
	for _, s := range r.sources {
		if s.refs.Add(-1) <= 0 {
			_ = s.impl.Close()
		}
	}
}

func buildRuntime(cfg *engineConfig, rev int64, prev *runtime) (*runtime, error) {
	for name, d := range cfg.sets {
		if d.Name == "" {
			d.Name = name
		}
		if _, ok := cfg.sources[d.Source]; !ok {
			return nil, core.ErrfWrap(ErrConfig, "apply", name, d.Source,
				"DataSet %q 引用了不存在的 source %q", name, d.Source)
		}
	}
	for name, d := range cfg.sets {
		if err := d.Compile(); err != nil {
			return nil, core.ErrfWrap(ErrConfig, "apply", name, d.Source, "%v", err)
		}
	}
	rt := &runtime{rev: rev, sources: make(map[string]*sourceRef, len(cfg.sources)), sets: cfg.sets}
	for name, drv := range cfg.sources {
		if prev != nil {
			if old, ok := prev.sources[name]; ok && old.impl == drv {
				old.refs.Add(1)
				rt.sources[name] = old
				continue
			}
		}
		rt.sources[name] = &sourceRef{impl: drv}
		rt.sources[name].refs.Store(1)
	}
	return rt, nil
}

// ============================ Engine ============================

// Engine 持有当前生效的一整套配置，支持原子热替换。
type Engine struct {
	cur    atomic.Pointer[runtime]
	rev    atomic.Int64
	hooks  Hooks
	mu     sync.Mutex
	closed atomic.Bool

	// desc 记录每个实体的「描述」这类纯展示元数据。
	// 它不参与运行（不影响查询），但必须能随 Export 原样导出——
	// 否则存进库里再读出来，描述就丢了。key 形如 "source:crm"。
	descMu sync.RWMutex
	desc   map[string]string
}

// setDescription 记录实体的描述（纯展示元数据）。空串表示清掉。
func (e *Engine) setDescription(kind, name, desc string) {
	e.descMu.Lock()
	defer e.descMu.Unlock()
	if e.desc == nil {
		e.desc = map[string]string{}
	}
	if desc == "" {
		delete(e.desc, kind+":"+name)
		return
	}
	e.desc[kind+":"+name] = desc
}

// description 读回实体的描述。
func (e *Engine) description(kind, name string) string {
	e.descMu.RLock()
	defer e.descMu.RUnlock()
	return e.desc[kind+":"+name]
}

// New 构造引擎。默认惰性连接：不会主动连数据库。
func New(opts ...EngineOption) (*Engine, error) {
	cfg := &engineConfig{sources: map[string]core.Driver{}, sets: map[string]*core.DataSet{}}
	var hooks Hooks
	for _, o := range opts {
		if o == nil {
			continue
		}
		if h, ok := o.(hooksOpt); ok {
			hooks = h.hooks
			continue
		}
		if err := o.applyEngine(cfg); err != nil {
			return nil, err
		}
	}
	rt, err := buildRuntime(cfg, 1, nil)
	if err != nil {
		for _, s := range cfg.sources {
			_ = s.Close()
		}
		return nil, err
	}
	e := &Engine{hooks: hooks}
	e.cur.Store(rt)
	e.rev.Store(1)
	return e, nil
}

type hooksOpt struct{ hooks Hooks }

func (h hooksOpt) applyEngine(*engineConfig) error { return nil }

// Rev 返回当前配置版本号（每次成功 Apply 递增）。
func (e *Engine) Rev() int64 { return e.rev.Load() }

// Query 执行一次查询，返回流式游标。必须 Close。
func (e *Engine) Query(ctx context.Context, name string, p Params) (Cursor, error) {
	rt := e.cur.Load()
	if rt == nil || e.closed.Load() {
		return nil, core.Errf(ErrClosed, "query", name, "", nil)
	}
	rt.wg.Add(1)
	defer rt.wg.Done()
	if rt.closed.Load() {
		return nil, core.ErrfWrap(ErrClosed, "query", name, "", "该版本配置已退役，请重试")
	}
	d, ok := rt.sets[name]
	if !ok {
		return nil, core.ErrfWrap(ErrNotFound, "query", name, "", "查询对象不存在")
	}
	ref, ok := rt.sources[d.Source]
	if !ok {
		return nil, core.ErrfWrap(ErrNotFound, "query", name, d.Source, "source 不存在")
	}

	start := time.Now()
	qctx := ctx
	var cancel context.CancelFunc
	if d.Timeout > 0 {
		qctx, cancel = context.WithTimeout(ctx, d.Timeout)
	}

	cur, err := openQuery(qctx, ref.impl, d, p)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		e.hooks.fail(ErrorEvent{Op: "query", DataSet: name, Source: d.Source, Err: err, Rev: rt.rev})
		e.hooks.query(QueryEvent{DataSet: name, Source: d.Source, Rows: 0, Dur: time.Since(start), Rev: rt.rev, Err: err})
		return nil, err
	}
	return &observedCursor{
		Cursor: cur,
		e:      e,
		cancel: cancel,
		ev: QueryEvent{
			DataSet: name,
			Source:  d.Source,
			Rev:     rt.rev,
		},
		start:   start,
		max:     d.MaxRows,
		overrun: d.Overflow,
	}, nil
}

// OutputNames 返回某个数据集的分页输出字段重命名表（规范名 → 自定义名）。
// 未配置时返回 nil；调用方据此把响应里的 page / page_size / total 等改名。
func (e *Engine) OutputNames(name string) map[string]string {
	rt := e.cur.Load()
	if rt == nil {
		return nil
	}
	d, ok := rt.sets[name]
	if !ok || len(d.OutputNames) == 0 {
		return nil
	}
	out := make(map[string]string, len(d.OutputNames))
	for k, v := range d.OutputNames {
		out[k] = v
	}
	return out
}

// SourceDriver 返回已注册数据源的驱动（「测试已保存的数据源」等只读用途）。
func (e *Engine) SourceDriver(name string) (Source, bool) {
	rt := e.cur.Load()
	if rt == nil {
		return nil, false
	}
	ref, ok := rt.sources[name]
	if !ok {
		return nil, false
	}
	return ref.impl, true
}

// QuerySpec 用一份**未注册**的 DataSetSpec 对已注册的 source 试跑一次查询。
//
// 给「测试数据集」用：改完 SQL / 列定义可以先试跑看结果，满意了再 PUT /datasets。
// 它不改变引擎配置，也不触发 OnQuery 钩子；返回的游标必须 Close。
func (e *Engine) QuerySpec(ctx context.Context, d DataSetSpec, p Params) (Cursor, error) {
	rt := e.cur.Load()
	if rt == nil || e.closed.Load() {
		return nil, core.Errf(ErrClosed, "query", d.Name, d.Source, nil)
	}
	if strings.TrimSpace(d.Name) == "" {
		d.Name = "test"
	}
	opts, err := optionsFromSpec(d)
	if err != nil {
		return nil, err
	}
	def, err := buildDef(d.Name, opts)
	if err != nil {
		return nil, err
	}
	// 必须编译：SQL 模板 / HTTP 模板在这一步才就绪，否则 Query 会空指针。
	if err := def.Compile(); err != nil {
		return nil, core.ErrfWrap(ErrConfig, "query", d.Name, d.Source, "%v", err)
	}
	ref, ok := rt.sources[def.Source]
	if !ok {
		return nil, core.ErrfWrap(ErrNotFound, "query", def.Name, def.Source,
			"数据源 %q 不存在", def.Source)
	}
	rt.wg.Add(1)
	defer rt.wg.Done()

	qctx := ctx
	var cancel context.CancelFunc
	if def.Timeout > 0 {
		qctx, cancel = context.WithTimeout(ctx, def.Timeout)
	}
	cur, err := openQuery(qctx, ref.impl, def, p)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, err
	}
	return &testCursor{Cursor: cur, cancel: cancel, max: def.MaxRows, overrun: def.Overflow}, nil
}

// openQuery 执行一次查询，并按 dataset 的声明套上 nest 折叠、分页信息与行数上限。
//
// 顺序很重要：先 nest（折叠要读完整个游标），再套分页信息（总数是外部算出来的），
// 最后交给 observedCursor 做行数上限与钩子。
func openQuery(ctx context.Context, impl core.Driver, d *core.DataSet, p core.Params) (core.Cursor, error) {
	var (
		total    int64
		hasTotal bool
	)
	// 先数总数：数据集变了也只影响这一次翻页，比先取数据再数更符合「先给出总数」的直觉。
	if d.Paging.Count != core.CountOff {
		cq, ok := impl.(core.CountQuerier)
		if !ok {
			return nil, core.ErrfWrap(ErrConfig, "query", d.Name, d.Source,
				"数据源类型 %s 不支持 paging.count，请去掉该项或改用 sql 类数据源", impl.Type())
		}
		n, err := cq.QueryCount(ctx, d, p)
		if err != nil {
			return nil, err
		}
		total, hasTotal = n, true
	}
	cur, err := impl.Query(ctx, d, p)
	if err != nil {
		return nil, err
	}
	cur = d.Nest.Nest(cur) // 声明了 nest 就把扁平行折叠成嵌套结构
	if d.Paging.Enabled() {
		limit, offset := d.ResolvePaging(p)
		cur = core.NewPagedCursor(cur, total, hasTotal, limit, offset)
	}
	return cur, nil
}

// testCursor 在 Close 时释放试跑用的超时 context。
type testCursor struct {
	Cursor
	cancel  context.CancelFunc
	max     int
	overrun core.OverflowMode
	n       int
	err     error
}

func (c *testCursor) Next() bool {
	if c.err != nil {
		return false
	}
	if c.max > 0 && c.n >= c.max {
		if c.overrun == core.OverflowError {
			c.err = core.ErrfWrap(ErrTooManyRows, "query", "", "",
				"结果超过 max_rows=%d", c.max)
		}
		return false
	}
	if !c.Cursor.Next() {
		return false
	}
	c.n++
	return true
}

// Err 优先返回本地错误（超 max_rows），否则透传内部游标。
func (c *testCursor) Err() error {
	if c.err != nil {
		return c.err
	}
	return c.Cursor.Err()
}

func (c *testCursor) Close() error {
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	return c.Cursor.Close()
}

// Total / Paging / HasMore 透传给内部分页游标（没有声明 paging 时 has=false）。
func (c *testCursor) Total() (int64, bool) {
	if pc, ok := c.Cursor.(core.PagedCursor); ok {
		return pc.Total()
	}
	return 0, false
}

func (c *testCursor) Paging() (int, int) {
	if pc, ok := c.Cursor.(core.PagedCursor); ok {
		return pc.Paging()
	}
	return 0, 0
}

func (c *testCursor) HasMore() bool {
	if pc, ok := c.Cursor.(core.PagedCursor); ok {
		return pc.HasMore()
	}
	return false
}

// observedCursor 在遍历结束 / Close 时触发 OnQuery。
type observedCursor struct {
	Cursor
	e       *Engine
	cancel  context.CancelFunc
	ev      QueryEvent
	start   time.Time
	n       int
	max     int
	overrun core.OverflowMode
	once    sync.Once
}

func (c *observedCursor) Next() bool {
	// max_rows 是硬上限：SQL 源以前根本没有这道闸（HTTP 源才有），
	// 一条 SELECT * 就能把内存打满。超出时按 overrun 决定截断还是报错。
	if c.max > 0 && c.n >= c.max {
		if c.overrun == core.OverflowError {
			c.finish(core.ErrfWrap(ErrTooManyRows, "query", c.ev.DataSet, c.ev.Source,
				"结果超过 max_rows=%d（调大 max_rows 或改成 overrun=truncate）", c.max))
			return false
		}
		c.finish(nil)
		return false
	}
	if c.Cursor.Next() {
		c.n++
		return true
	}
	c.finish(c.Cursor.Err())
	return false
}

// Raw 透传内层游标的整份响应体；非透传响应返回 (nil, false)。
func (c *observedCursor) Raw() (any, bool) {
	if rc, ok := c.Cursor.(interface{ Raw() (any, bool) }); ok {
		return rc.Raw()
	}
	return nil, false
}

// Meta 透传内层游标的响应级元信息（HTTP 源的 total/page 等）。
func (c *observedCursor) Meta() map[string]any {
	return core.MetaOf(c.Cursor)
}

// Total / Paging / HasMore 透传内部分页游标；未声明 paging 时 Total 返回 false。
func (c *observedCursor) Total() (int64, bool) {
	if pc, ok := c.Cursor.(core.PagedCursor); ok {
		return pc.Total()
	}
	return 0, false
}

func (c *observedCursor) Paging() (int, int) {
	if pc, ok := c.Cursor.(core.PagedCursor); ok {
		return pc.Paging()
	}
	return 0, 0
}

func (c *observedCursor) HasMore() bool {
	if pc, ok := c.Cursor.(core.PagedCursor); ok {
		return pc.HasMore()
	}
	return false
}

func (c *observedCursor) Close() error {
	err := c.Cursor.Close()
	c.finish(err)
	return err
}

func (c *observedCursor) finish(err error) {
	c.once.Do(func() {
		if c.cancel != nil {
			c.cancel()
		}
		c.ev.Rows = c.n
		c.ev.Dur = time.Since(c.start)
		c.ev.Err = err
		c.e.hooks.query(c.ev)
	})
}

// Apply 原子替换配置。失败时旧配置继续服务，返回当前仍生效的 rev。
func (e *Engine) Apply(opts ...EngineOption) (int64, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed.Load() {
		return 0, core.Errf(ErrClosed, "apply", "", "", nil)
	}
	prev := e.cur.Load()
	cfg := &engineConfig{
		sources: make(map[string]core.Driver, len(prev.sources)),
		sets:    make(map[string]*core.DataSet, len(prev.sets)),
	}
	for k, s := range prev.sources {
		cfg.sources[k] = s.impl
	}
	for k, d := range prev.sets {
		cfg.sets[k] = d
	}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o.applyEngine(cfg); err != nil {
			return prev.rev, err
		}
	}
	newRev := prev.rev + 1
	rt, err := buildRuntime(cfg, newRev, prev)
	if err != nil {
		return prev.rev, err
	}
	e.cur.Store(rt)
	e.rev.Store(newRev)
	go retire(prev)
	e.hooks.reload(ReloadEvent{Rev: newRev, Added: diffNames(prev.sets, rt.sets),
		Changed: changedNames(prev.sets, rt.sets),
		Removed: diffNames(rt.sets, prev.sets)})
	return newRev, nil
}

// retire 等旧版本的 in-flight 查询结束（最多 30s）后关闭它。
func retire(rt *runtime) {
	done := make(chan struct{})
	go func() {
		rt.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
	}
	rt.close()
}

func diffNames(a, b map[string]*core.DataSet) []string {
	var out []string
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func changedNames(a, b map[string]*core.DataSet) []string {
	var out []string
	for k, nb := range b {
		ob, ok := a[k]
		if !ok {
			continue
		}
		if ob != nb {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// Close 关闭引擎：等待 in-flight 查询后释放所有连接。
func (e *Engine) Close() error {
	if !e.closed.CompareAndSwap(false, true) {
		return nil
	}
	rt := e.cur.Load()
	if rt == nil {
		return nil
	}
	rt.wg.Wait()
	rt.close()
	return nil
}

// ============================ Snapshot ============================

// SourceInfo 是 Snapshot 中单个数据源的描述（脱敏）。
type SourceInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Addr string `json:"addr"` // 脱敏后：mysql://host:port/db 或 http host
}

// Snapshot 是当前生效配置的只读快照。
type Snapshot struct {
	Rev      int64         `json:"rev"`
	Sources  []SourceInfo  `json:"sources"`
	DataSets []DataSetInfo `json:"datasets"`
}

// Snapshot 返回当前配置的可读快照（DSN / token 已脱敏）。
func (e *Engine) Snapshot() Snapshot {
	rt := e.cur.Load()
	if rt == nil {
		return Snapshot{}
	}
	s := Snapshot{Rev: rt.rev}
	for name, ref := range rt.sources {
		s.Sources = append(s.Sources, SourceInfo{
			Name: name,
			Type: ref.impl.Type(),
			Addr: ref.impl.Describe(),
		})
	}
	sort.Slice(s.Sources, func(i, j int) bool { return s.Sources[i].Name < s.Sources[j].Name })
	for _, d := range rt.sets {
		s.DataSets = append(s.DataSets, d.Info(rt.rev))
	}
	sort.Slice(s.DataSets, func(i, j int) bool { return s.DataSets[i].Name < s.DataSets[j].Name })
	return s
}

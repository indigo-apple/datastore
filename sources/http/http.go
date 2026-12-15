// Package http 提供基于 HTTP/JSON 的数据源连接器。
//
//	src := httpsrc.New("https://api.shop.com", httpsrc.Bearer(token), httpsrc.QPS(10))
//	eng, _ := datastore.New(datastore.WithSource("shop", src), ...)
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/indigo-apple/datastore/core"
)

// maxBodyBytes 单次响应上限 64MB。
const maxBodyBytes = 64 << 20

// Option 是 HTTP Source 的构造选项。
type Option func(*Source)

// Source 是 HTTP 连接器：负责鉴权、限流、重试、分页翻页与 JSON 取值。
type Source struct {
	base        *url.URL
	baseErr     error
	client      *http.Client
	bearer      string
	headers     map[string]string
	passThrough bool
	maxRetries  int
	retryBase   time.Duration
	check       bool
	bucket      *bucket
	lastStatus  int // 最近一次 Ping 的 HTTP 状态码
}

// New 构造一个 HTTP 数据源。base 如 https://api.example.com
func New(base string, opts ...Option) *Source {
	s := &Source{
		client:     &http.Client{Timeout: 30 * time.Second},
		headers:    map[string]string{},
		maxRetries: 2,
		retryBase:  300 * time.Millisecond,
	}
	u, err := url.Parse(base)
	if err != nil {
		s.baseErr = fmt.Errorf("%w: base URL 非法: %v", core.ErrConfig, err)
	} else {
		s.base = u
	}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

// Bearer 设置 Authorization: Bearer <token>。
func Bearer(token string) Option {
	return func(s *Source) { s.bearer = token }
}

// Header 追加一个固定请求头。
func Header(k, v string) Option {
	return func(s *Source) { s.headers[k] = v }
}

// PassThroughQuery 打开参数透传：未被 QueryTpl 消费、且不是分页保留键的参数，
// 会原样拼到 query string 上（SDK 不认识的参数也能用）。
func PassThroughQuery(b bool) Option {
	return func(s *Source) { s.passThrough = b }
}

// QPS 设置每秒请求上限（令牌桶），burst 为突发容量（默认 = QPS）。
func QPS(perSecond float64) Option {
	return func(s *Source) {
		if perSecond > 0 {
			b := perSecond
			if b < 1 {
				b = 1
			}
			s.bucket = &bucket{rate: perSecond, cap: b}
		}
	}
}

// MaxRetries 设置重试次数（429 / 5xx / 网络错误），默认 2。
func MaxRetries(n int) Option {
	return func(s *Source) {
		if n >= 0 {
			s.maxRetries = n
		}
	}
}

// RetryBase 设置指数退避基数（默认 300ms）。
func RetryBase(d time.Duration) Option {
	return func(s *Source) {
		if d > 0 {
			s.retryBase = d
		}
	}
}

// HTTPClient 注入自定义 http.Client。
func HTTPClient(c *http.Client) Option {
	return func(s *Source) {
		if c != nil {
			s.client = c
		}
	}
}

// Type 返回类型标识。
func (s *Source) Type() string { return "http" }

// Close 释放资源（HTTP 无长连接需要显式关闭）。
func (s *Source) Close() error { return nil }

// Describe 返回脱敏后的连接描述（不含 token / query）。
func (s *Source) Describe() string {
	if s.base == nil {
		return "http://<invalid-base>"
	}
	return s.base.Scheme + "://" + s.base.Host
}

// Ping 探测 base URL 是否可达：带上配置的鉴权头请求一次 base URL，
// 只要拿到 HTTP 响应（< 500）就算连通——403/404 也说明网络和证书是通的。
func (s *Source) Ping(ctx context.Context) error {
	code, err := s.probe(ctx)
	s.lastStatus = code
	return err
}

// Status 返回最近一次 Ping 拿到的 HTTP 状态码（未探测或失败返回 0）。
func (s *Source) Status() int { return s.lastStatus }

// probe 发一次探测请求，返回状态码。
func (s *Source) probe(ctx context.Context) (int, error) {
	if s.baseErr != nil {
		return 0, core.ErrfWrap(core.ErrConfig, "open", "", "http", "%v", s.baseErr)
	}
	if s.base == nil {
		return 0, core.ErrfWrap(core.ErrConfig, "open", "", "http", "base URL 未设置")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base.String(), nil)
	if err != nil {
		return 0, core.ErrfWrap(core.ErrSourceUnavailable, "open", "", "http", "构造请求失败: %v", err)
	}
	if s.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+s.bearer)
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, core.ErrfWrap(core.ErrSourceUnavailable, "open", "", "http", "%v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 500 {
		return resp.StatusCode, core.ErrfWrap(core.ErrSourceUnavailable, "open", "", "http",
			"服务端返回 %d（网络可达但对方异常）", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// SpecMasked 导出脱敏后的配置（token / header 值替换为 ***）。
func (s *Source) SpecMasked() core.SourceSpec {
	out := core.SourceSpec{Type: "http", PassThroughQuery: s.passThrough}
	if s.base != nil {
		out.BaseURL = s.base.Scheme + "://" + s.base.Host + strings.TrimRight(s.base.Path, "/")
	}
	if s.bearer != "" {
		out.Bearer = "***"
	}
	if len(s.headers) > 0 {
		out.Headers = make(map[string]string, len(s.headers))
		for k := range s.headers {
			out.Headers[k] = "***"
		}
	}
	if s.bucket != nil {
		out.QPS = s.bucket.rate
	}
	if s.maxRetries != 2 {
		n := s.maxRetries
		out.MaxRetries = &n
	}
	if s.retryBase > 0 {
		out.RetryBase = s.retryBase.String()
	}
	if s.client != nil && s.client.Timeout > 0 {
		out.ClientTimeout = s.client.Timeout.String()
	}
	return out
}

// Query 执行 HTTP 类 DataSet 查询（含分页翻页）。
func (s *Source) Query(ctx context.Context, d *core.DataSet, p core.Params) (core.Cursor, error) {
	if s.baseErr != nil {
		return nil, s.baseErr
	}
	eff, _, err := d.Prepare(p)
	if err != nil {
		return nil, err
	}

	if d.RawResponse {
		return s.queryRaw(ctx, d, eff)
	}

	limit := d.Pager.LimitOf(eff)
	var (
		cursor string
		offset int
		page   = 1
		out    [][]any
		meta   map[string]any
	)
	seen := map[string]bool{}
	maxPages := d.Pager.MaxPageCount()

	for i := 0; i < maxPages; i++ {
		u, err := s.buildURL(d, eff, cursor, offset, page, limit)
		if err != nil {
			return nil, err
		}
		body, err := s.do(ctx, u, d)
		if err != nil {
			return nil, err
		}
		root, err := decodeJSON(body)
		if err != nil {
			return nil, core.ErrfWrap(core.ErrSchemaMismatch, "query", d.Name, "http", "响应不是合法 JSON: %v", err)
		}
		recs, err := recordsOf(root, d.RecordsPath, d.Name)
		if err != nil {
			return nil, err
		}
		if len(d.ResponseFields) > 0 {
			if m := extractResponseFields(root, d.ResponseFields); len(m) > 0 {
				meta = m
			}
		}

		for _, rec := range recs {
			vals := make([]any, len(d.Cols))
			for j, c := range d.Cols {
				raw := getPath(rec, c.Path)
				v, err := core.Convert(raw, c.Kind)
				if err != nil {
					return nil, core.ErrfWrap(core.ErrSchemaMismatch, "query", d.Name, "http",
						"列 %s 转换失败: %v", c.Name, err)
				}
				vals[j] = v
			}
			out = append(out, vals)
		}
		if len(out) > d.MaxRows {
			if d.Overflow == core.OverflowError {
				return nil, core.ErrfWrap(core.ErrTooManyRows, "query", d.Name, "http",
					"结果超过 MaxRows=%d（可调大 MaxRows 或改用 truncate）", d.MaxRows)
			}
			out = out[:d.MaxRows]
			break
		}

		// 下一页判定
		switch d.Pager.Mode() {
		case core.PageNone:
			i = maxPages
		case core.PageCursor:
			field, _ := d.Pager.Cursor()
			next := strOf(getPath(root, field))
			if next == "" || seen[next] {
				i = maxPages
				break
			}
			seen[next] = true
			cursor = next
		case core.PageOffset:
			if len(recs) < limit {
				i = maxPages
				break
			}
			offset += limit
		case core.PagePage:
			if len(recs) < limit {
				i = maxPages
				break
			}
			page++
		}
		if maxPages == 1 {
			break
		}
	}

	if out == nil {
		return core.NewMetaCursor(core.NewEmptyCursor(d.Cols), meta), nil
	}
	return core.NewMetaCursor(core.NewSliceCursor(d.Cols, out), meta), nil
}

// extractResponseFields 按 response_fields 从响应根（不是记录）提取字段，合并进查询响应的 data。
// 已知分页字段按类型归一化（total/total_pages/page/page_size 转 int64、has_more 转 bool），
// 其它键原样返回（对象 / 数组 / 标量都行）；有 total + page_size 但没给 total_pages 时自动算出来。
func extractResponseFields(root any, paths map[string]string) map[string]any {
	out := make(map[string]any, len(paths)+1)
	for k, path := range paths {
		v := getPath(root, path)
		if v == nil {
			continue
		}
		switch k {
		case "total", "total_pages", "page", "page_size":
			if n, err := core.Convert(v, core.Int64); err == nil {
				out[k] = n
			}
		case "has_more":
			if b, err := core.Convert(v, core.Bool); err == nil {
				out[k] = b
			}
		default:
			out[k] = v
		}
	}
	if _, has := out["total_pages"]; !has {
		t, ok1 := out["total"].(int64)
		ps, ok2 := out["page_size"].(int64)
		if ok1 && ok2 && ps > 0 {
			out["total_pages"] = (t + ps - 1) / ps
		}
	}
	return out
}

// queryRaw 透传模式：按 query_tpl / pass_through 拼好 URL 打一次请求，
// 直接把上游 JSON 响应体（对象或数组）返回，不解析记录数组、不翻页、不套 columns。
func (s *Source) queryRaw(ctx context.Context, d *core.DataSet, eff core.Params) (core.Cursor, error) {
	// 透传模式下不让 pager 改写 page/limit：页面/页大小由调用方参数原样透传
	noPager := *d
	noPager.Pager = core.Pager{}
	u, err := s.buildURL(&noPager, eff, "", 0, 1, 0)
	if err != nil {
		return nil, err
	}
	body, err := s.do(ctx, u, d)
	if err != nil {
		return nil, err
	}
	root, err := decodeJSON(body)
	if err != nil {
		return nil, core.ErrfWrap(core.ErrSchemaMismatch, "query", d.Name, "http", "响应不是合法 JSON: %v", err)
	}
	return core.NewRawCursor(root), nil
}

func (s *Source) buildURL(d *core.DataSet, p core.Params, cursor string, offset, page, limit int) (string, error) {
	path, err := core.RenderPathTpl(d.Path, p)
	if err != nil {
		return "", err
	}
	u := *s.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(path, "/")

	q := u.Query()
	tplVals, consumed := core.RenderQueryTpl(d.QueryTpl, p)
	for k, vs := range tplVals {
		for _, v := range vs {
			q.Add(k, v)
		}
	}

	switch d.Pager.Mode() {
	case core.PageCursor:
		_, param := d.Pager.Cursor()
		if cursor != "" {
			q.Set(param, cursor)
		}
		if lp := d.Pager.LimitParam(); lp != "" {
			q.Set(lp, strconv.Itoa(limit))
		}
	case core.PageOffset:
		q.Set(d.Pager.Offset(), strconv.Itoa(offset))
		q.Set(d.Pager.LimitParam(), strconv.Itoa(limit))
	case core.PagePage:
		q.Set(d.Pager.Page(), strconv.Itoa(page))
		q.Set(d.Pager.LimitParam(), strconv.Itoa(limit))
	}

	if s.passThrough {
		for k, v := range p {
			if v == nil || consumed[k] || d.Pager.IsKey(k) {
				continue
			}
			// 数组 → 同名重复 key（appends[]=a&appends[]=b）；对象 → JSON 字符串（filter={}）
			q.Del(k)
			for _, sv := range core.QueryStrings(v) {
				q.Add(k, sv)
			}
		}
	}

	u.RawQuery = q.Encode()
	return u.String(), nil
}

// do 执行一次请求，含限流与重试。
func (s *Source) do(ctx context.Context, rawURL string, d *core.DataSet) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= s.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := s.retryBase * (1 << (attempt - 1))
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil, core.Errf(core.ErrTimeout, "query", d.Name, "http", ctx.Err())
			}
		}
		if s.bucket != nil {
			if err := s.bucket.take(ctx); err != nil {
				return nil, core.Errf(core.ErrTimeout, "query", d.Name, "http", err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, d.Method, rawURL, nil)
		if err != nil {
			return nil, core.ErrfWrap(core.ErrConfig, "query", d.Name, "http", "构造请求失败: %v", err)
		}
		req.Header.Set("Accept", "application/json")
		for k, v := range s.headers {
			req.Header.Set(k, v)
		}
		if s.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+s.bearer)
		}

		resp, err := s.client.Do(req)
		if err != nil {
			lastErr = core.ClassifyErr(err, "query", d.Name, "http")
			if ctx.Err() != nil {
				return nil, core.Errf(core.ErrTimeout, "query", d.Name, "http", ctx.Err())
			}
			continue // 网络错误可重试
		}

		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = core.ErrfWrap(core.ErrRateLimited, "query", d.Name, "http",
				"429: %s", strings.TrimSpace(string(body)))
			continue
		case resp.StatusCode >= 500:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = core.ErrfWrap(core.ErrSourceUnavailable, "query", d.Name, "http",
				"%d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		case resp.StatusCode >= 400:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			kind := core.ErrSourceUnavailable
			if resp.StatusCode == http.StatusNotFound {
				kind = core.ErrNotFound
			}
			return nil, core.ErrfWrap(kind, "query", d.Name, "http",
				"%d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if err != nil {
			lastErr = core.ClassifyErr(err, "query", d.Name, "http")
			continue
		}
		return body, nil
	}
	if lastErr == nil {
		lastErr = core.Errf(core.ErrSourceUnavailable, "query", d.Name, "http", nil)
	}
	return nil, lastErr
}

// ============================ JSON 工具 ============================

func decodeJSON(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // 保留数字精度（decimal 需要）
	var root any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	return root, nil
}

func recordsOf(root any, path, dataset string) ([]any, error) {
	node := root
	if path != "" {
		node = getPath(root, path)
	}
	if node == nil {
		return nil, nil
	}
	arr, ok := node.([]any)
	if !ok {
		return nil, core.ErrfWrap(core.ErrSchemaMismatch, "query", dataset, "http",
			"记录路径 %q 不是数组（实际 %T）", path, node)
	}
	return arr, nil
}

// getPath 按 a.b.c / items.0.id 取值。
func getPath(v any, path string) any {
	if path == "" {
		return v
	}
	cur := v
	for _, part := range strings.Split(path, ".") {
		if part == "" {
			continue
		}
		switch node := cur.(type) {
		case map[string]any:
			cur = node[part]
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		default:
			return nil
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}

func strOf(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(x)
	}
}

// ============================ 令牌桶 ============================

type bucket struct {
	mu     sync.Mutex
	tokens float64
	cap    float64
	rate   float64
	last   time.Time
}

func (b *bucket) take(ctx context.Context) error {
	for {
		b.mu.Lock()
		now := time.Now()
		if b.last.IsZero() {
			b.last = now
			b.tokens = b.cap
		}
		b.tokens += now.Sub(b.last).Seconds() * b.rate
		if b.tokens > b.cap {
			b.tokens = b.cap
		}
		b.last = now
		if b.tokens >= 1 {
			b.tokens--
			b.mu.Unlock()
			return nil
		}
		wait := time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
		b.mu.Unlock()
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// SpecFull 导出**含明文 token / header** 的配置（持久化用，勿写日志）。
func (s *Source) SpecFull() core.SourceSpec {
	out := s.SpecMasked()
	out.Bearer = s.bearer
	if len(s.headers) > 0 {
		out.Headers = make(map[string]string, len(s.headers))
		for k, v := range s.headers {
			out.Headers[k] = v
		}
	}
	out.SecretsMasked = false
	return out
}

var (
	_ core.Driver = (*Source)(nil)
	_ core.Pinger = (*Source)(nil)
)

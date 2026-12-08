package datastore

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
)

// ============================ HTTP Source ============================

const maxBodyBytes = 64 << 20 // 单次响应上限 64MB

// HTTPOption 是 HTTP Source 的构造选项。
type HTTPOption func(*httpSource)

type httpSource struct {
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
}

// HTTP 构造一个 HTTP 数据源。base 如 https://api.example.com
func HTTP(base string, opts ...HTTPOption) Source {
	s := &httpSource{
		client:     &http.Client{Timeout: 30 * time.Second},
		headers:    map[string]string{},
		maxRetries: 2,
		retryBase:  300 * time.Millisecond,
	}
	u, err := url.Parse(base)
	if err != nil {
		s.baseErr = fmt.Errorf("%w: base URL 非法: %v", ErrConfig, err)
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
func Bearer(token string) HTTPOption {
	return func(s *httpSource) { s.bearer = token }
}

// Header 追加一个固定请求头。
func Header(k, v string) HTTPOption {
	return func(s *httpSource) { s.headers[k] = v }
}

// PassThroughQuery 打开参数透传：未被 QueryTpl 消费、且不是分页保留键的参数，
// 会原样拼到 query string 上（SDK 不认识的参数也能用）。
func PassThroughQuery(b bool) HTTPOption {
	return func(s *httpSource) { s.passThrough = b }
}

// QPS 设置每秒请求上限（令牌桶），burst 为突发容量（默认 = QPS）。
func QPS(perSecond float64) HTTPOption {
	return func(s *httpSource) {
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
func MaxRetries(n int) HTTPOption {
	return func(s *httpSource) {
		if n >= 0 {
			s.maxRetries = n
		}
	}
}

// RetryBase 设置指数退避基数（默认 300ms）。
func RetryBase(d time.Duration) HTTPOption {
	return func(s *httpSource) {
		if d > 0 {
			s.retryBase = d
		}
	}
}

// HTTPClient 注入自定义 http.Client。
func HTTPClient(c *http.Client) HTTPOption {
	return func(s *httpSource) {
		if c != nil {
			s.client = c
		}
	}
}

func (s *httpSource) Type() string { return "http" }
func (s *httpSource) Close() error { return nil }

// SpecMasked 导出脱敏后的配置（token / header 值替换为 ***）。
func (s *httpSource) SpecMasked() SourceSpec {
	out := SourceSpec{Type: "http", PassThroughQuery: s.passThrough}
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

// describe 返回脱敏后的连接描述（不含 token / query）。
func (s *httpSource) describe() string {
	if s.base == nil {
		return "http://<invalid-base>"
	}
	return s.base.Scheme + "://" + s.base.Host
}

func (s *httpSource) query(ctx context.Context, d *dsDef, p Params) (Cursor, error) {
	if s.baseErr != nil {
		return nil, s.baseErr
	}
	eff, _, err := d.prepare(p)
	if err != nil {
		return nil, err
	}

	limit := d.pager.limitOf(eff)
	var (
		cursor string
		offset int
		page   = 1
		out    [][]any
	)
	seen := map[string]bool{}
	maxPages := d.pager.maxPages
	if maxPages <= 0 {
		maxPages = 1
	}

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
			return nil, errfWrap(ErrSchemaMismatch, "query", d.name, "http", "响应不是合法 JSON: %v", err)
		}
		recs, err := recordsOf(root, d.recordsPath, d.name)
		if err != nil {
			return nil, err
		}

		for _, rec := range recs {
			vals := make([]any, len(d.cols))
			for j, c := range d.cols {
				raw := getPath(rec, c.Path)
				v, err := convert(raw, c.Kind)
				if err != nil {
					return nil, errfWrap(ErrSchemaMismatch, "query", d.name, "http",
						"列 %s 转换失败: %v", c.Name, err)
				}
				vals[j] = v
			}
			out = append(out, vals)
		}
		if len(out) > d.maxRows {
			if d.overflow == overflowError {
				return nil, errfWrap(ErrTooManyRows, "query", d.name, "http",
					"结果超过 MaxRows=%d（可调大 MaxRows 或改用 truncate）", d.maxRows)
			}
			out = out[:d.maxRows]
			break
		}

		// 下一页判定
		switch d.pager.mode {
		case pageNone:
			i = maxPages
		case pageCursor:
			next := strOf(getPath(root, d.pager.cursorField))
			if next == "" || seen[next] {
				i = maxPages
				break
			}
			seen[next] = true
			cursor = next
		case pageOffset:
			if len(recs) < limit {
				i = maxPages
				break
			}
			offset += limit
		case pagePage:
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
		return newEmptyCursor(d.cols), nil
	}
	return newSliceCursor(d.cols, out), nil
}

func (s *httpSource) buildURL(d *dsDef, p Params, cursor string, offset, page, limit int) (string, error) {
	path, err := renderPathTpl(d.path, p)
	if err != nil {
		return "", errf(err.(*Error).Kind, "query", d.name, "http", err)
	}
	u := *s.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(path, "/")

	q := u.Query()
	tplVals, consumed := renderQueryTpl(d.queryTpl, p)
	for k, vs := range tplVals {
		for _, v := range vs {
			q.Add(k, v)
		}
	}

	switch d.pager.mode {
	case pageCursor:
		if cursor != "" {
			q.Set(d.pager.cursorParam, cursor)
		}
		if d.pager.limitParam != "" {
			q.Set(d.pager.limitParam, strconv.Itoa(limit))
		}
	case pageOffset:
		q.Set(d.pager.offsetParam, strconv.Itoa(offset))
		q.Set(d.pager.limitParam, strconv.Itoa(limit))
	case pagePage:
		q.Set(d.pager.pageParam, strconv.Itoa(page))
		q.Set(d.pager.limitParam, strconv.Itoa(limit))
	}

	if s.passThrough {
		for k, v := range p {
			if v == nil || consumed[k] || isPagerKey(d.pager, k) {
				continue
			}
			q.Set(k, valueString(v))
		}
	}

	u.RawQuery = q.Encode()
	return u.String(), nil
}

func isPagerKey(p Pager, k string) bool {
	switch p.mode {
	case pageCursor:
		return k == p.cursorParam || k == p.limitParam
	case pageOffset:
		return k == p.offsetParam || k == p.limitParam
	case pagePage:
		return k == p.pageParam || k == p.limitParam
	}
	return false
}

// do 执行一次请求，含限流与重试。
func (s *httpSource) do(ctx context.Context, rawURL string, d *dsDef) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= s.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := s.retryBase * (1 << (attempt - 1))
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil, errf(ErrTimeout, "query", d.name, "http", ctx.Err())
			}
		}
		if s.bucket != nil {
			if err := s.bucket.take(ctx); err != nil {
				return nil, errf(ErrTimeout, "query", d.name, "http", err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, d.method, rawURL, nil)
		if err != nil {
			return nil, errfWrap(ErrConfig, "query", d.name, "http", "构造请求失败: %v", err)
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
			lastErr = classifyErr(err, "query", d.name, "http")
			if ctx.Err() != nil {
				return nil, errf(ErrTimeout, "query", d.name, "http", ctx.Err())
			}
			continue // 网络错误可重试
		}

		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = errfWrap(ErrRateLimited, "query", d.name, "http",
				"429: %s", strings.TrimSpace(string(body)))
			continue
		case resp.StatusCode >= 500:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = errfWrap(ErrSourceUnavailable, "query", d.name, "http",
				"%d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		case resp.StatusCode >= 400:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			kind := ErrSourceUnavailable
			if resp.StatusCode == http.StatusNotFound {
				kind = ErrNotFound
			}
			return nil, errfWrap(kind, "query", d.name, "http",
				"%d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		resp.Body.Close()
		if err != nil {
			lastErr = classifyErr(err, "query", d.name, "http")
			continue
		}
		return body, nil
	}
	if lastErr == nil {
		lastErr = errf(ErrSourceUnavailable, "query", d.name, "http", nil)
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
		return nil, errfWrap(ErrSchemaMismatch, "query", dataset, "http",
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

package ginapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
	"github.com/indigo-apple/datastore/ginapi"
)

func init() { gin.SetMode(gin.TestMode) }

func newEngine(t *testing.T) *ds.Engine {
	t.Helper()
	eng, err := ds.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func doReq(t *testing.T, h http.Handler, method, path, token string) (*httptest.ResponseRecorder, envelope) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var env envelope
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return w, env
}

// TestMountSwitches 覆盖开关：Enabled/RegisterRoutes 任一为 false 都不注册路由。
func TestMountSwitches(t *testing.T) {
	eng := newEngine(t)

	cases := []struct {
		name string
		cfg  ginapi.Config
	}{
		{"disabled", ginapi.Config{Enabled: false, RegisterRoutes: true}},
		{"register_off", ginapi.Config{Enabled: true, RegisterRoutes: false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			mod := ginapi.New(eng, tc.cfg)
			mod.Mount(r)
			w, _ := doReq(t, r, http.MethodGet, "/ds/healthz", "")
			if w.Code != http.StatusNotFound {
				t.Fatalf("期望 404（未注册路由），得到 %d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

// TestMountUnderPrefix 覆盖整棵子树挂载：健康检查、配置、文档、前缀本身、鉴权。
func TestMountUnderPrefix(t *testing.T) {
	eng := newEngine(t)
	r := gin.New()
	// 宿主自己的路由不能受影响
	r.GET("/api/ping", func(c *gin.Context) { c.String(http.StatusOK, "pong") })

	mod := ginapi.New(eng, ginapi.Config{
		Enabled:        true,
		Prefix:         "/ds",
		RegisterRoutes: true,
	}, api.WithToken("s3cret"))
	mod.Mount(r)

	// 宿主路由正常
	w, _ := doReq(t, r, http.MethodGet, "/api/ping", "")
	if w.Code != http.StatusOK || w.Body.String() != "pong" {
		t.Fatalf("宿主路由受影响: %d %s", w.Code, w.Body.String())
	}

	// 未带 token → 401 统一信封
	w, env := doReq(t, r, http.MethodGet, "/ds/healthz", "")
	if w.Code != http.StatusUnauthorized || env.Code != http.StatusUnauthorized {
		t.Fatalf("期望 401，得到 http=%d env=%+v", w.Code, env)
	}

	// 带 token → 200 统一信封
	w, env = doReq(t, r, http.MethodGet, "/ds/healthz", "s3cret")
	if w.Code != http.StatusOK || env.Code != 0 || env.Message != "ok" {
		t.Fatalf("期望 200/code=0，得到 http=%d env=%+v body=%s", w.Code, env, w.Body.String())
	}

	// /ds/config
	w, env = doReq(t, r, http.MethodGet, "/ds/config", "s3cret")
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("/ds/config 期望 200，得到 %d %s", w.Code, w.Body.String())
	}

	// /ds/openapi.json（原始 spec，不套信封）
	w, _ = doReq(t, r, http.MethodGet, "/ds/openapi.json", "s3cret")
	if w.Code != http.StatusOK {
		t.Fatalf("/ds/openapi.json 期望 200，得到 %d", w.Code)
	}
	var spec map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &spec); err != nil || spec["openapi"] == nil {
		t.Fatalf("/ds/openapi.json 不是 OpenAPI 文档: %v body=%s", err, w.Body.String())
	}

	// /ds/docs 是 HTML（不是被 guard 的 JSON Content-Type 覆盖）
	w, _ = doReq(t, r, http.MethodGet, "/ds/docs", "s3cret")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") == "" ||
		w.Header().Get("Content-Type")[:9] != "text/html" {
		t.Fatalf("/ds/docs 期望 text/html，得到 %d %q", w.Code, w.Header().Get("Content-Type"))
	}

	// 前缀本身 /ds → 走 normalizeEmptyPath，不再被 ServeMux 301 到 "/"
	w, _ = doReq(t, r, http.MethodGet, "/ds", "s3cret")
	if w.Code != http.StatusNotFound {
		t.Fatalf("/ds 期望 404（未命中具体端点），得到 %d %s", w.Code, w.Body.String())
	}

	// 前缀下的未知路径同样走 datastore 的统一信封
	w, env = doReq(t, r, http.MethodGet, "/ds/datasets/nope/query", "s3cret")
	if w.Code != http.StatusNotFound || env.Code != http.StatusNotFound {
		t.Fatalf("未知 dataset 期望 404 信封，得到 %d %s", w.Code, w.Body.String())
	}
}

// TestMountCustomPrefix 覆盖自定义前缀。
func TestMountCustomPrefix(t *testing.T) {
	eng := newEngine(t)
	r := gin.New()
	ginapi.New(eng, ginapi.Config{Enabled: true, Prefix: "datastore/", RegisterRoutes: true}).Mount(r)

	w, env := doReq(t, r, http.MethodGet, "/datastore/healthz", "")
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("自定义前缀期望 200，得到 %d %s", w.Code, w.Body.String())
	}
	if w, _ := doReq(t, r, http.MethodGet, "/ds/healthz", ""); w.Code != http.StatusNotFound {
		t.Fatalf("旧前缀不应存在，得到 %d", w.Code)
	}
}

// TestStartSwitches 覆盖独立 server 开关。
func TestStartSwitches(t *testing.T) {
	eng := newEngine(t)

	// 总开关关：Start 不监听
	mod := ginapi.New(eng, ginapi.Config{Enabled: false, StartHTTPServer: true, Addr: "127.0.0.1:0"})
	if err := mod.Start(); err != nil {
		t.Fatal(err)
	}
	if mod.Addr() != "" {
		t.Fatalf("总开关关闭时不应监听，Addr=%q", mod.Addr())
	}

	// StartHTTPServer 关：Mount 可以正常用，但不起独立 server
	mod = ginapi.New(eng, ginapi.Config{Enabled: true, RegisterRoutes: true, Addr: "127.0.0.1:0"})
	if err := mod.Start(); err != nil {
		t.Fatal(err)
	}
	if mod.Addr() != "" {
		t.Fatalf("StartHTTPServer 关闭时不应监听，Addr=%q", mod.Addr())
	}
}

// TestStartAndShutdown 覆盖独立 server 的启停与 addr 返回。
func TestStartAndShutdown(t *testing.T) {
	eng := newEngine(t)
	mod := ginapi.New(eng, ginapi.Config{
		Enabled:         true,
		StartHTTPServer: true,
		Addr:            "127.0.0.1:0",
	}, api.WithToken("tok"))

	if err := mod.Start(); err != nil {
		t.Fatal(err)
	}
	addr := mod.Addr()
	if addr == "" {
		t.Fatal("启动后 Addr 不应为空")
	}

	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/healthz", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	_ = json.NewDecoder(resp.Body).Decode(&env)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || env.Code != 0 {
		t.Fatalf("独立 server healthz 期望 200，得到 %d %+v", resp.StatusCode, env)
	}

	// 重复启动报错
	if err := mod.Start(); err == nil {
		t.Fatal("重复 Start 应返回错误")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := mod.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// 关闭后再请求应失败
	client := &http.Client{Timeout: 500 * time.Millisecond}
	if _, err := client.Get("http://" + addr + "/healthz"); err == nil {
		t.Fatal("Shutdown 后仍能访问")
	}
	// 关闭后再次 Shutdown 是 no-op
	if err := mod.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	// 关闭后可以重新启动
	if err := mod.Start(); err != nil {
		t.Fatalf("Shutdown 后重新 Start 失败: %v", err)
	}
	_ = mod.Shutdown(ctx)
}

// TestStartListenError 覆盖端口占用错误同步返回。
func TestStartListenError(t *testing.T) {
	eng := newEngine(t)
	mod := ginapi.New(eng, ginapi.Config{Enabled: true, StartHTTPServer: true, Addr: "127.0.0.1:-1"})
	if err := mod.Start(); err == nil {
		t.Fatal("非法地址应返回错误")
	}
}

// Package ginapi 把 datastore 的 HTTP 接口挂载到宿主项目的 Gin 路由上，
// 或按配置另外启动一个独立的 HTTP server。
//
// 它只是 api.New 的薄封装：底层仍然是同一个 http.Handler，所以鉴权、CORS、
// 只读模式、统一响应体、/openapi.json 与 /docs 全部保持不变。
//
// 三个开关互相独立：
//
//	Enabled          总开关；false 时 Mount / Start 都是 no-op
//	RegisterRoutes   是否把接口注册到宿主传入的 Gin 路由
//	StartHTTPServer  是否额外起一个独立的 HTTP server（Addr 默认 :8099）
//
// 用法：
//
//	mod := ginapi.New(eng, ginapi.Config{
//	    Enabled:         true,
//	    Prefix:          "/ds", // 默认 /ds；不能是 "/"（会吞掉宿主全部路由）
//	    RegisterRoutes:  true,
//	    StartHTTPServer: false,
//	    Addr:            ":8099",
//	}, api.WithToken(os.Getenv("DS_TOKEN")))
//
//	mod.Mount(r) // RegisterRoutes=false 时不挂任何路由
//	if err := mod.Start(); err != nil { // StartHTTPServer=false 时直接返回 nil
//	    log.Fatal(err)
//	}
//	defer mod.Shutdown(context.Background())
package ginapi

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

// Config 控制 datastore 在宿主项目中的启动行为。
type Config struct {
	// Enabled 是总开关；false 时 Mount 和 Start 都不做任何事。
	Enabled bool
	// Prefix 是挂到 Gin 上的路径前缀，默认 "/ds"。
	// 不能是 "/" 或空串——整套接口挂在根上会与宿主路由冲突。
	Prefix string
	// RegisterRoutes 控制是否把接口注册到宿主 Gin 路由。
	RegisterRoutes bool
	// StartHTTPServer 控制是否另起一个独立 HTTP server。
	StartHTTPServer bool
	// Addr 是独立 HTTP server 的监听地址，默认 ":8099"；传 "127.0.0.1:0" 让系统分配端口。
	Addr string
}

// Module 是一个配置好的 datastore HTTP 模块。
type Module struct {
	cfg     Config
	handler http.Handler

	mu   sync.Mutex
	srv  *http.Server
	addr string
}

// New 构建模块（只准备 handler，不挂路由、不监听端口）。
func New(eng *ds.Engine, cfg Config, opts ...api.Option) *Module {
	if cfg.Prefix == "" {
		cfg.Prefix = "/ds"
	}
	cfg.Prefix = strings.TrimRight(cfg.Prefix, "/")
	if cfg.Prefix != "" && !strings.HasPrefix(cfg.Prefix, "/") {
		cfg.Prefix = "/" + cfg.Prefix
	}
	if cfg.Addr == "" {
		cfg.Addr = ":8099"
	}
	return &Module{cfg: cfg, handler: api.New(eng, opts...)}
}

// Handler 返回底层 http.Handler（宿主自己接管路由时可以用它）。
func (m *Module) Handler() http.Handler { return m.handler }

// Config 返回生效后的配置（已填好默认值）。
func (m *Module) Config() Config { return m.cfg }

// Mount 把整套接口挂到 Gin 路由前缀下。
//
// 只有在 Enabled 且 RegisterRoutes 同时为 true 时才真的注册，否则是 no-op。
// 采用整棵子树挂载（r.Any(prefix+"/*path", …)），不逐条改写成 Gin 路由，
// 因此不会遇到 Gin「静态段与 :param 同级冲突」的问题。
func (m *Module) Mount(r gin.IRouter) *Module {
	if m == nil || r == nil || !m.cfg.Enabled || !m.cfg.RegisterRoutes {
		return m
	}
	if m.cfg.Prefix == "" {
		panic("ginapi: Prefix 不能为空或 \"/\"，请使用 /ds 这样的前缀")
	}
	h := gin.WrapH(http.StripPrefix(m.cfg.Prefix, normalizeEmptyPath(m.handler)))
	r.Any(m.cfg.Prefix, h)
	r.Any(m.cfg.Prefix+"/*path", h)
	return m
}

// Start 启动独立 HTTP server（非阻塞，Serve 在后台 goroutine 里跑）。
//
// 只有在 Enabled 且 StartHTTPServer 同时为 true 时才监听，否则直接返回 nil。
// 端口占用等监听错误会同步返回；运行期错误只打日志。
func (m *Module) Start() error {
	if m == nil || !m.cfg.Enabled || !m.cfg.StartHTTPServer {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.srv != nil {
		return errors.New("ginapi: HTTP server 已启动")
	}
	ln, err := net.Listen("tcp", m.cfg.Addr)
	if err != nil {
		return err
	}
	m.addr = ln.Addr().String()
	srv := &http.Server{Handler: m.handler}
	m.srv = srv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("ginapi: datastore HTTP server 退出: %v", err)
		}
	}()
	return nil
}

// Addr 返回独立 HTTP server 实际监听的地址（启动前为空）。
// 传入 ":0" 时可用它拿到系统分配的端口。
func (m *Module) Addr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addr
}

// Shutdown 关闭独立 HTTP server（未启动时是 no-op）。
func (m *Module) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	srv := m.srv
	m.srv = nil
	m.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// normalizeEmptyPath 把 StripPrefix 之后的空路径（请求的正好是前缀本身）改成 "/"，
// 避免 ServeMux 因为路径不以 "/" 开头返回 400。
func normalizeEmptyPath(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" {
			r2 := r.Clone(r.Context())
			u := *r.URL
			u.Path = "/"
			r2.URL = &u
			r = r2
		}
		next.ServeHTTP(w, r)
	})
}

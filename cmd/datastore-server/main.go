// Command datastore-server 把 datastore 引擎和 api 包跑成一个独立 HTTP 服务，
// 供 datastore-ui 之类的管理界面连接。
//
// 用法：
//
//	go run ./cmd/datastore-server \
//	    -addr :8099 \
//	    -spec ./config.json \      # 可选：启动时加载的初始配置
//	    -token s3cret \            # 可选：要求 Bearer token
//	    -cors '*'                  # 默认允许任意来源（不带 cookie）
//
// 注意：配置只在内存里，进程重启后回到 -spec 文件（或不含任何配置）。
// 需要持久化就把 UI 里"导出配置"的结果写回 spec 文件，或在你的服务里自己存。
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	ds "github.com/indigo-apple/datastore"
	"github.com/indigo-apple/datastore/api"
)

func main() {
	var (
		addr     = flag.String("addr", ":8099", "监听地址")
		specFile = flag.String("spec", "", "启动时加载的配置文件（JSON Spec）")
		token    = flag.String("token", os.Getenv("DS_TOKEN"), "可选：要求 Authorization: Bearer <token>")
		cors     = flag.String("cors", "*", "允许的跨域来源，逗号分隔；* 表示任意；空串表示关闭")
		readOnly = flag.Bool("readonly", false, "只读模式：拒绝所有写请求")
	)
	flag.Parse()

	eng, err := ds.New()
	if err != nil {
		log.Fatalf("初始化引擎失败: %v", err)
	}
	defer eng.Close()

	if *specFile != "" {
		body, err := os.ReadFile(*specFile)
		if err != nil {
			log.Fatalf("读取 %s 失败: %v", *specFile, err)
		}
		spec, err := ds.ParseSpec(body)
		if err != nil {
			log.Fatalf("解析 %s 失败: %v", *specFile, err)
		}
		rev, err := eng.ApplySpec(spec, ds.ApplyReplace)
		if err != nil {
			log.Fatalf("加载配置失败: %v", err)
		}
		log.Printf("已加载 %s：rev=%d，sources=%d，datasets=%d",
			*specFile, rev, len(spec.Sources), len(spec.DataSets))
	}

	opts := []api.Option{api.WithMaxRows(2000)}
	if *token != "" {
		opts = append(opts, api.WithToken(*token))
		log.Println("已启用 Bearer token 鉴权")
	}
	if o := splitOrigins(*cors); len(o) > 0 {
		opts = append(opts, api.WithCORS(o...))
		log.Printf("已开启 CORS：%s", strings.Join(o, ", "))
	}
	if *readOnly {
		opts = append(opts, api.ReadOnly())
		log.Println("只读模式：写请求会被拒绝")
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           api.New(eng, opts...),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("datastore-server 监听 %s（rev=%d）", *addr, eng.Rev())
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("监听失败: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	log.Println("正在关闭…")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func splitOrigins(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

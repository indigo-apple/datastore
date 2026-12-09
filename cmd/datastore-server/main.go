// Command datastore-server 把 datastore 引擎和 api 包跑成一个独立 HTTP 服务，
// 供 datastore-ui 之类的管理界面连接。
//
// 用法：
//
//	go run ./cmd/datastore-server \
//	    -addr :8099 \
//	    -mysql 'datastore:datastore123456@tcp(127.0.0.1:3308)/datastore?charset=utf8mb4' \
//	    -token s3cret \
//	    -cors '*'
//
// 配置持久化：给 -mysql 就存 MySQL（UI 上改的配置重启不丢），不给则纯内存，
// 只在启动时加载 -spec 文件。启动流程：
//
//	连库 → 执行 DDL 迁移 → 校验表结构 → 从库里读配置 → 热加载进引擎
//
// 库里还没有配置时才回退到 -spec 文件（首次播种/迁移用）。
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
	"github.com/indigo-apple/datastore/store/mysqlstore"
)

func main() {
	var (
		addr     = flag.String("addr", ":8099", "监听地址")
		specFile = flag.String("spec", "", "启动时加载的配置文件（JSON Spec）；配了 -mysql 时仅在库为空时使用")
		mysqlDSN = flag.String("mysql", os.Getenv("DS_MYSQL_DSN"), "配置持久化用的 MySQL DSN（留空=纯内存）")
		token    = flag.String("token", os.Getenv("DS_TOKEN"), "可选：要求 Authorization: Bearer <token>")
		cors     = flag.String("cors", "*", "允许的跨域来源，逗号分隔；* 表示任意；空串表示关闭")
		readOnly = flag.Bool("readonly", false, "只读模式：拒绝所有写请求")
		migrate  = flag.Bool("migrate", false, "只执行 DDL 迁移与结构校验，然后退出")
	)
	flag.Parse()

	ctx := context.Background()
	eng, err := ds.New()
	if err != nil {
		log.Fatalf("初始化引擎失败: %v", err)
	}
	defer eng.Close()

	opts := []api.Option{api.WithMaxRows(2000)}

	// ---------- 持久化：连库 + 迁移 + 校验 ----------
	var store *mysqlstore.Store
	if *mysqlDSN != "" {
		st, err := mysqlstore.Open(ctx, *mysqlDSN)
		if err != nil {
			log.Fatalf("配置库初始化失败（DDL/连接问题，直接退出而不是带着残缺结构跑）: %v", err)
		}
		store = st
		defer store.Close()
		log.Println("配置库就绪：DDL 已同步，表结构校验通过")
		opts = append(opts, api.WithStore(store), api.WithHistory(store))
		if *migrate {
			log.Println("-migrate 指定，迁移完成后退出")
			return
		}
	}

	// ---------- 配置来源：库优先，其次 -spec ----------
	loaded := false
	if store != nil {
		sp, ok, err := store.Load(ctx)
		if err != nil {
			log.Fatalf("从配置库读取配置失败: %v", err)
		}
		if ok {
			// 逐条容错：库里某一条配置坏了只跳过它，其余照常服务。
			// 以前这里是整体 Apply，一条坏配置就让整个服务起不来——所有能用的
			// 数据源跟着一起挂，代价太大。
			n, issues := eng.ApplySpecLenient(sp)
			for _, is := range issues {
				log.Printf("⚠ 跳过无法生效的配置：%v", is)
			}
			if n == 0 && len(sp.Sources)+len(sp.DataSets) > 0 {
				log.Fatalf("配置库里的配置全部无法生效（%d 项），请检查迁移/结构兼容性", len(issues))
			}
			if rev, _ := store.Rev(ctx); rev > 0 {
				log.Printf("已从配置库加载配置：rev=%d（库写入 %d 次）sources=%d datasets=%d 跳过=%d",
					eng.Rev(), rev, len(sp.Sources), len(sp.DataSets), len(issues))
			}
			loaded = true
		}
	}
	if !loaded && *specFile != "" {
		body, err := os.ReadFile(*specFile)
		if err != nil {
			log.Fatalf("读取 %s 失败: %v", *specFile, err)
		}
		spec, err := ds.ParseSpec(body)
		if err != nil {
			log.Fatalf("解析 %s 失败: %v", *specFile, err)
		}
		n, issues := eng.ApplySpecLenient(spec)
		for _, is := range issues {
			log.Printf("⚠ 跳过无法生效的配置：%v", is)
		}
		log.Printf("已加载 %s：rev=%d，sources=%d，datasets=%d，生效=%d，跳过=%d",
			*specFile, eng.Rev(), len(spec.Sources), len(spec.DataSets), n, len(issues))
		if store != nil {
			// 播种：把文件里的配置写进库，后续就以库为准。
			if err := store.Save(ctx, eng.Export(ds.WithSecrets())); err != nil {
				log.Fatalf("把 %s 写入配置库失败: %v", *specFile, err)
			}
			log.Println("已把 -spec 配置播种进配置库")
		}
	}
	if store == nil && *specFile == "" {
		log.Println("⚠ 未配置 -mysql 也未给 -spec：配置只在内存里，重启后丢失")
	}

	// ---------- HTTP ----------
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
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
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

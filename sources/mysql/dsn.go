package mysql

import (
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	mysqldrv "github.com/go-sql-driver/mysql"

	"github.com/indigo-apple/datastore/core"
)

// DefaultPort 是 MySQL 默认端口。
const DefaultPort = 3306

// Conn 是 MySQL 的结构化连接参数：配置里可以完全不写 DSN。
//
//	Conn{Host: "127.0.0.1", Port: 3308, User: "mes", Password: "***", Database: "mes_platform"}
//
// 拼出来的 DSN 等价于 mes:***@tcp(127.0.0.1:3308)/mes_platform。
type Conn struct {
	Host     string
	Port     int // 0 = DefaultPort
	User     string
	Password string
	Database string
	// Params 是附加 DSN 参数（charset / timeout / tls / readTimeout ...）。
	Params map[string]string
}

// BuildDSN 用结构化参数拼出 go-sql-driver 的 DSN。
// Host 与 Database 必填；Port 为 0 时用 3306。IP 或 IPv6 字面量都能处理（自动加方括号）。
func BuildDSN(c Conn) (string, error) {
	host := strings.TrimSpace(c.Host)
	if host == "" {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "mysql", "host 不能为空")
	}
	dbname := strings.TrimSpace(c.Database)
	if dbname == "" {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "mysql", "database 不能为空")
	}
	port := c.Port
	if port == 0 {
		port = DefaultPort
	}
	if port < 1 || port > 65535 {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "mysql", "port 非法: %d", c.Port)
	}

	cfg := mysqldrv.NewConfig()
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(host, strconv.Itoa(port))
	cfg.User = c.User
	cfg.Passwd = c.Password
	cfg.DBName = dbname
	cfg.ParseTime = true // DATETIME 直接解成 time.Time
	cfg.Loc = time.UTC
	if len(c.Params) > 0 {
		cfg.Params = make(map[string]string, len(c.Params))
		for k, v := range c.Params {
			if k = strings.TrimSpace(k); k != "" {
				cfg.Params[k] = v
			}
		}
	}

	dsn := cfg.FormatDSN()
	// 再解一遍：确保 charset/tls 这类被驱动单独消费的参数没有拼错。
	if _, err := mysqldrv.ParseDSN(dsn); err != nil {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "mysql", "拼出的 DSN 非法: %v", err)
	}
	return dsn, nil
}

// SplitDSN 把 DSN 拆回结构化字段，供导出配置与 UI 回填。
//
// 参数取自规范化 DSN 的 query 段：charset 这类被驱动单独消费、不出现在
// Config.Params 里的参数也能拿回来；parseTime / loc 是 SDK 自动加的，不再回填。
func SplitDSN(dsn string) (Conn, error) {
	cfg, err := mysqldrv.ParseDSN(dsn)
	if err != nil {
		return Conn{}, err
	}
	c := Conn{User: cfg.User, Password: cfg.Passwd, Database: cfg.DBName}
	addr := cfg.Addr
	if addr == "" {
		addr = "127.0.0.1:" + strconv.Itoa(DefaultPort)
	}
	if host, portStr, err := net.SplitHostPort(addr); err == nil {
		c.Host = host
		if n, err := strconv.Atoi(portStr); err == nil {
			c.Port = n
		}
	} else {
		c.Host = addr
		c.Port = DefaultPort
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}

	params := map[string]string{}
	if i := strings.IndexByte(cfg.FormatDSN(), '?'); i >= 0 {
		if vals, err := url.ParseQuery(cfg.FormatDSN()[i+1:]); err == nil {
			for k, v := range vals {
				if k == "parseTime" || k == "loc" {
					continue
				}
				if len(v) > 0 && v[0] != "" {
					params[k] = v[0]
				}
			}
		}
	}
	if len(params) > 0 {
		c.Params = params
	}
	return c, nil
}

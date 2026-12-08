package postgres

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/indigo-apple/datastore/core"
)

// DefaultPort 是 PostgreSQL 默认端口。
const DefaultPort = 5432

// SSLModes 是 libpq / pgx 支持的 sslmode 取值。
var SSLModes = []string{"disable", "allow", "prefer", "require", "verify-ca", "verify-full"}

// DefaultSSLMode 是未指定 sslmode 时用的值。
//
// prefer 与 libpq / pgx 的默认一致：先试 TLS，服务端不支持再退回明文，
// 这样内网裸 PG 与云端强制 TLS 的实例都能连上。
const DefaultSSLMode = "prefer"

// Conn 是 PostgreSQL 的结构化连接参数：配置里可以完全不写 DSN。
//
//	Conn{Host: "10.0.0.9", Port: 5432, User: "app", Password: "***", Database: "erp", SSLMode: "disable"}
//
// 拼出来的 DSN 等价于 postgres://app:***@10.0.0.9:5432/erp?sslmode=disable。
type Conn struct {
	Host     string
	Port     int // 0 = DefaultPort
	User     string
	Password string
	Database string
	// SSLMode 留空用 prefer（见 DefaultSSLMode）。
	SSLMode string
	// Params 是附加连接参数（connect_timeout / application_name / search_path ...）。
	Params map[string]string
}

// BuildDSN 用结构化参数拼出 postgres:// URL 形式的 DSN。
// Host 与 Database 必填；Port 为 0 时用 5432。
func BuildDSN(c Conn) (string, error) {
	host := strings.TrimSpace(c.Host)
	if host == "" {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "postgres", "host 不能为空")
	}
	dbname := strings.TrimSpace(c.Database)
	if dbname == "" {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "postgres", "database 不能为空")
	}
	port := c.Port
	if port == 0 {
		port = DefaultPort
	}
	if port < 1 || port > 65535 {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "postgres", "port 非法: %d", c.Port)
	}
	mode := strings.ToLower(strings.TrimSpace(c.SSLMode))
	if mode == "" {
		mode = DefaultSSLMode
	}
	if !validSSLMode(mode) {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "postgres",
			"sslmode 非法: %q（可选 %s）", c.SSLMode, strings.Join(SSLModes, "|"))
	}

	u := url.URL{
		Scheme: "postgres",
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
		Path:   "/" + dbname,
	}
	if c.User != "" || c.Password != "" {
		u.User = url.UserPassword(c.User, c.Password)
	}
	q := url.Values{}
	q.Set("sslmode", mode)
	for k, v := range c.Params {
		if k = strings.TrimSpace(k); k != "" && k != "sslmode" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// SplitDSN 把 URL 形式的 DSN 拆回结构化字段，供导出配置与 UI 回填。
// 非 URL 形式（keyword/value）返回错误：那种写法请直接放在 dsn 字段里用。
func SplitDSN(dsn string) (Conn, error) {
	s := strings.TrimSpace(dsn)
	if !strings.HasPrefix(s, "postgres://") && !strings.HasPrefix(s, "postgresql://") {
		return Conn{}, core.ErrfWrap(core.ErrConfig, "spec", "", "postgres",
			"只支持 postgres:// URL 形式的 DSN（keyword/value 写法请直接使用 dsn 字段）")
	}
	u, err := url.Parse(s)
	if err != nil {
		return Conn{}, core.ErrfWrap(core.ErrConfig, "spec", "", "postgres", "DSN 非法: %v", err)
	}
	c := Conn{Database: strings.TrimPrefix(u.Path, "/"), Port: DefaultPort}
	if u.User != nil {
		c.User = u.User.Username()
		c.Password, _ = u.User.Password()
	}
	if host, portStr, err := net.SplitHostPort(u.Host); err == nil {
		c.Host = host
		if n, err := strconv.Atoi(portStr); err == nil {
			c.Port = n
		}
	} else {
		c.Host = u.Host // 没有端口
	}
	q := u.Query()
	c.SSLMode = q.Get("sslmode")
	if c.SSLMode == "" {
		c.SSLMode = DefaultSSLMode
	}
	params := map[string]string{}
	for k, vs := range q {
		if k == "sslmode" || len(vs) == 0 || vs[0] == "" {
			continue
		}
		params[k] = vs[0]
	}
	if len(params) > 0 {
		c.Params = params
	}
	return c, nil
}

func validSSLMode(m string) bool {
	for _, v := range SSLModes {
		if v == m {
			return true
		}
	}
	return false
}

// keywordPasswordRE 匹配 keyword/value 形式 DSN 里的 password=值。
var keywordPasswordRE = regexp.MustCompile(`(?i)(password\s*=\s*)('(?:[^'\\]|\\.)*'|\S+)`)

// MaskDSN 把 DSN 里的密码替换成 ***，两种写法都覆盖：
//
//	postgres://u:***@host:5432/db?sslmode=disable
//	host=… user=u password=*** dbname=…
func MaskDSN(dsn string) string {
	s := strings.TrimSpace(dsn)
	if strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://") {
		u, err := url.Parse(s)
		if err != nil {
			return "<invalid-dsn>"
		}
		if u.User != nil {
			if _, has := u.User.Password(); has {
				u.User = url.UserPassword(u.User.Username(), "***")
			}
		}
		// url 会把 *** 转义成 %2A%2A%2A，脱敏串是给人看的，这里还原回来。
		return strings.ReplaceAll(u.String(), "%2A%2A%2A", "***")
	}
	return keywordPasswordRE.ReplaceAllString(s, "${1}***")
}

// Describe 生成脱敏连接描述：postgres://host:port/db。
func Describe(c Conn) string {
	host := c.Host
	if host == "" {
		host = "unknown"
	}
	port := c.Port
	if port == 0 {
		port = DefaultPort
	}
	db := c.Database
	if db == "" {
		db = "?"
	}
	return "postgres://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/" + db
}

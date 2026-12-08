package clickhouse

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/indigo-apple/datastore/core"
)

// 端口：native 协议（clickhouse-go 默认）走 9000，HTTP 协议走 8123。
const (
	DefaultPortNative = 9000
	DefaultPortHTTP   = 8123
)

// Protocols 是支持的传输协议。
var Protocols = []string{"native", "http"}

// Conn 是 ClickHouse 的结构化连接参数。
//
//	Conn{Host: "10.0.0.9", Port: 9000, User: "default", Password: "***", Database: "analytics"}
//
// 拼出来的 DSN 等价于 clickhouse://default:***@10.0.0.9:9000/analytics。
type Conn struct {
	Host     string
	Port     int // 0 = 按 Protocol 取默认端口
	User     string
	Password string
	Database string
	// Protocol 留空 = native（9000 端口，二进制协议，查询快）；
	// 需要走 HTTP（8123，过代理/网关时有用）就填 http。
	Protocol string
	// Params 是附加连接参数（dial_timeout / read_timeout / compress / secure ...）。
	Params map[string]string
}

// BuildDSN 用结构化参数拼出 clickhouse:// 或 http:// 形式的 DSN。
// Host 与 Database 必填；Port 为 0 时按协议取默认端口。
func BuildDSN(c Conn) (string, error) {
	host := strings.TrimSpace(c.Host)
	if host == "" {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "clickhouse", "host 不能为空")
	}
	dbname := strings.TrimSpace(c.Database)
	if dbname == "" {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "clickhouse", "database 不能为空")
	}
	proto := strings.ToLower(strings.TrimSpace(c.Protocol))
	if proto == "" {
		proto = "native"
	}
	scheme, defPort, err := schemeOf(proto)
	if err != nil {
		return "", err
	}
	port := c.Port
	if port == 0 {
		port = defPort
	}
	if port < 1 || port > 65535 {
		return "", core.ErrfWrap(core.ErrConfig, "spec", "", "clickhouse", "port 非法: %d", c.Port)
	}

	u := url.URL{
		Scheme: scheme,
		Host:   net.JoinHostPort(host, strconv.Itoa(port)),
		Path:   "/" + dbname,
	}
	if c.User != "" || c.Password != "" {
		u.User = url.UserPassword(c.User, c.Password)
	}
	q := url.Values{}
	for k, v := range c.Params {
		if k = strings.TrimSpace(k); k != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// SplitDSN 把 DSN 拆回结构化字段，供导出配置与 UI 回填。
func SplitDSN(dsn string) (Conn, error) {
	s := strings.TrimSpace(dsn)
	u, err := url.Parse(s)
	if err != nil {
		return Conn{}, core.ErrfWrap(core.ErrConfig, "spec", "", "clickhouse", "DSN 非法: %v", err)
	}
	c := Conn{Database: strings.TrimPrefix(u.Path, "/")}
	switch strings.ToLower(u.Scheme) {
	case "clickhouse", "tcp":
		c.Protocol = "native"
		c.Port = DefaultPortNative
	case "http", "https":
		c.Protocol = "http"
		c.Port = DefaultPortHTTP
	default:
		return Conn{}, core.ErrfWrap(core.ErrConfig, "spec", "", "clickhouse",
			"不支持的 DSN 协议 %q（clickhouse:// 或 http://）", u.Scheme)
	}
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
		c.Host = u.Host
	}
	params := map[string]string{}
	for k, vs := range u.Query() {
		if len(vs) == 0 || vs[0] == "" {
			continue
		}
		params[k] = vs[0]
	}
	if len(params) > 0 {
		c.Params = params
	}
	return c, nil
}

func schemeOf(proto string) (scheme string, defPort int, err error) {
	switch proto {
	case "native", "tcp":
		return "clickhouse", DefaultPortNative, nil
	case "http":
		return "http", DefaultPortHTTP, nil
	case "https":
		return "https", DefaultPortHTTP, nil
	}
	return "", 0, core.ErrfWrap(core.ErrConfig, "spec", "", "clickhouse",
		"protocol 非法: %q（可选 native|http）", proto)
}

// keywordPasswordRE 匹配 keyword/value 形式 DSN 里的 password=值。
var keywordPasswordRE = regexp.MustCompile(`(?i)(password\s*=\s*)('(?:[^'\\]|\\.)*'|\S+)`)

// MaskDSN 把 DSN 里的密码替换成 ***。
func MaskDSN(dsn string) string {
	s := strings.TrimSpace(dsn)
	if i := strings.Index(s, "://"); i < 0 {
		return keywordPasswordRE.ReplaceAllString(s, "${1}***")
	}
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

// Describe 生成脱敏连接描述：clickhouse://host:9000/db。
func Describe(c Conn) string {
	proto := strings.ToLower(strings.TrimSpace(c.Protocol))
	scheme, defPort, err := schemeOf(proto)
	if err != nil {
		scheme, defPort = "clickhouse", DefaultPortNative
	}
	host := c.Host
	if host == "" {
		host = "unknown"
	}
	port := c.Port
	if port == 0 {
		port = defPort
	}
	db := c.Database
	if db == "" {
		db = "?"
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/" + db
}

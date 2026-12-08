package mysql

import (
	"strings"
	"testing"
)

func TestBuildDSN(t *testing.T) {
	dsn, err := BuildDSN(Conn{
		Host: "127.0.0.1", Port: 3308,
		User: "mes", Password: "p@ss:w/rd", Database: "mes_platform",
		Params: map[string]string{"charset": "utf8mb4"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 驱动按位置解析（最后一个 @ 前、最后一个 / 后），特殊字符不编码也能还原，
	// 所以这里只验证往返一致 —— 这是导出配置能否被再次使用的前提。
	c, err := SplitDSN(dsn)
	if err != nil {
		t.Fatalf("SplitDSN(%s): %v", dsn, err)
	}
	if c.Host != "127.0.0.1" || c.Port != 3308 || c.User != "mes" ||
		c.Password != "p@ss:w/rd" || c.Database != "mes_platform" {
		t.Fatalf("往返不一致: %+v", c)
	}
	if c.Params["charset"] != "utf8mb4" {
		t.Fatalf("charset 丢失: %+v", c.Params)
	}
}

func TestBuildDSNDefaults(t *testing.T) {
	dsn, err := BuildDSN(Conn{Host: "db.internal", Database: "d"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dsn, "tcp(db.internal:3306)/d") {
		t.Fatalf("默认端口未生效: %s", dsn)
	}
	// parseTime 必须打开，DATETIME 才会解成 time.Time
	if !strings.Contains(dsn, "parseTime=true") {
		t.Fatalf("缺少 parseTime: %s", dsn)
	}
	c, _ := SplitDSN(dsn)
	if c.Port != DefaultPort {
		t.Fatalf("port = %d", c.Port)
	}
	if c.Params["parseTime"] != "" {
		t.Fatalf("parseTime 是 SDK 自动加的，不该回填: %+v", c.Params)
	}
}

func TestBuildDSNIPv6(t *testing.T) {
	dsn, err := BuildDSN(Conn{Host: "::1", Port: 3307, Database: "d"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dsn, "tcp([::1]:3307)/d") {
		t.Fatalf("IPv6 未加方括号: %s", dsn)
	}
}

func TestBuildDSNErrors(t *testing.T) {
	cases := []struct {
		name string
		conn Conn
		want string
	}{
		{"no host", Conn{Database: "d"}, "host 不能为空"},
		{"no db", Conn{Host: "h"}, "database 不能为空"},
		{"bad port", Conn{Host: "h", Database: "d", Port: 70000}, "port 非法"},
	}
	for _, c := range cases {
		_, err := BuildDSN(c.conn)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err = %v, want 含 %q", c.name, err, c.want)
		}
	}
}

func TestNewWithConnAndMaskedSpec(t *testing.T) {
	s, err := NewWithConn(Conn{
		Host: "10.0.0.5", Port: 3306, User: "u", Password: "s3cret", Database: "erp",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if got := s.Describe(); got != "mysql://10.0.0.5:3306/erp" {
		t.Fatalf("Describe = %q", got)
	}
	sp := s.SpecMasked()
	// 结构化字段要能直接回填 UI
	if sp.Host != "10.0.0.5" || sp.Port != 3306 || sp.User != "u" || sp.Database != "erp" {
		t.Fatalf("结构化字段不对: %+v", sp)
	}
	if sp.Password != "***" {
		t.Fatalf("密码未脱敏: %q", sp.Password)
	}
	// 兼容：脱敏 DSN 也照旧给出
	if !strings.Contains(sp.DSN, "***") || strings.Contains(sp.DSN, "s3cret") {
		t.Fatalf("DSN 未脱敏: %s", sp.DSN)
	}
}

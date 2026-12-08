package postgres

import (
	"net/url"
	"strings"
	"testing"
)

func TestBuildDSN(t *testing.T) {
	dsn, err := BuildDSN(Conn{
		Host:     "10.0.0.9",
		User:     "app",
		Password: "p@ss:word",
		Database: "erp",
		SSLMode:  "disable",
	})
	if err != nil {
		t.Fatalf("BuildDSN: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("拼出的 DSN 不是合法 URL: %v", err)
	}
	if u.Scheme != "postgres" || u.Host != "10.0.0.9:5432" || u.Path != "/erp" {
		t.Fatalf("dsn = %s", dsn)
	}
	// 密码含特殊字符必须被正确转义
	if pw, _ := u.User.Password(); pw != "p@ss:word" {
		t.Fatalf("password = %q", pw)
	}
	if got := u.Query().Get("sslmode"); got != "disable" {
		t.Fatalf("sslmode = %q", got)
	}
}

func TestBuildDSNPortDefaults(t *testing.T) {
	dsn, err := BuildDSN(Conn{Host: "h", Database: "d"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dsn, ":5432/") {
		t.Fatalf("默认端口应为 5432: %s", dsn)
	}
	if !strings.Contains(dsn, "sslmode=prefer") {
		t.Fatalf("默认 sslmode 应为 prefer: %s", dsn)
	}
}

func TestBuildDSNErrors(t *testing.T) {
	cases := []Conn{
		{Database: "d"},              // 缺 host
		{Host: "h"},                  // 缺 database
		{Host: "h", Database: "d", Port: 70000},
		{Host: "h", Database: "d", SSLMode: "sometimes"},
	}
	for i, c := range cases {
		if _, err := BuildDSN(c); err == nil {
			t.Fatalf("case %d 应该报错: %+v", i, c)
		}
	}
}

func TestSplitDSNRoundTrip(t *testing.T) {
	in := Conn{
		Host:     "db.local",
		Port:     6432,
		User:     "u",
		Password: "p w",
		Database: "mydb",
		SSLMode:  "require",
		Params:   map[string]string{"application_name": "datastore"},
	}
	dsn, err := BuildDSN(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := SplitDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if out.Host != in.Host || out.Port != in.Port || out.User != in.User ||
		out.Password != in.Password || out.Database != in.Database || out.SSLMode != in.SSLMode {
		t.Fatalf("out = %+v", out)
	}
	if out.Params["application_name"] != "datastore" {
		t.Fatalf("params = %v", out.Params)
	}
}

func TestSplitDSNNoPort(t *testing.T) {
	c, err := SplitDSN("postgres://u:p@db.local/mydb")
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "db.local" || c.Port != 5432 || c.SSLMode != DefaultSSLMode {
		t.Fatalf("c = %+v", c)
	}
}

func TestSplitDSNRejectsKeywordForm(t *testing.T) {
	if _, err := SplitDSN("host=h dbname=d"); err == nil {
		t.Fatal("keyword/value 形式应返回错误")
	}
}

func TestMaskDSN(t *testing.T) {
	got := MaskDSN("postgres://u:secret@h:5432/d?sslmode=disable")
	if strings.Contains(got, "secret") {
		t.Fatalf("密码没被遮住: %s", got)
	}
	if !strings.Contains(got, "u:***@h:5432") {
		t.Fatalf("got = %s", got)
	}
	// keyword/value 形式同样要遮
	got = MaskDSN("host=h user=u password=secret dbname=d")
	if strings.Contains(got, "secret") {
		t.Fatalf("密码没被遮住: %s", got)
	}
}

func TestDescribe(t *testing.T) {
	got := Describe(Conn{Host: "h", Port: 5432, Database: "d"})
	if got != "postgres://h:5432/d" {
		t.Fatalf("got = %s", got)
	}
}

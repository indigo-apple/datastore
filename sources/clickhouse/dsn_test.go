package clickhouse

import (
	"strings"
	"testing"
)

func TestBuildDSN(t *testing.T) {
	dsn, err := BuildDSN(Conn{
		Host:     "10.0.0.9",
		User:     "default",
		Password: "pw",
		Database: "analytics",
	})
	if err != nil {
		t.Fatalf("BuildDSN: %v", err)
	}
	if !strings.HasPrefix(dsn, "clickhouse://default:pw@10.0.0.9:9000/analytics") {
		t.Fatalf("dsn = %s", dsn)
	}
}

func TestBuildDSNHTTP(t *testing.T) {
	dsn, err := BuildDSN(Conn{Host: "h", Database: "d", Protocol: "http"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dsn, "http://h:8123/d") {
		t.Fatalf("dsn = %s", dsn)
	}
}

func TestBuildDSNErrors(t *testing.T) {
	cases := []Conn{
		{Database: "d"},
		{Host: "h"},
		{Host: "h", Database: "d", Port: 70000},
		{Host: "h", Database: "d", Protocol: "grpc"},
	}
	for i, c := range cases {
		if _, err := BuildDSN(c); err == nil {
			t.Fatalf("case %d 应该报错: %+v", i, c)
		}
	}
}

func TestSplitDSNRoundTrip(t *testing.T) {
	in := Conn{
		Host: "ch.local", Port: 9000, User: "u", Password: "p", Database: "db1",
		Params: map[string]string{"compress": "lz4"},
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
		out.Password != in.Password || out.Database != in.Database || out.Protocol != "native" {
		t.Fatalf("out = %+v", out)
	}
	if out.Params["compress"] != "lz4" {
		t.Fatalf("params = %v", out.Params)
	}
}

func TestNormalizeAddsTimeouts(t *testing.T) {
	got := normalize("clickhouse://h:9000/d")
	if !strings.Contains(got, "dial_timeout=5s") || !strings.Contains(got, "read_timeout=30s") {
		t.Fatalf("got = %s", got)
	}
	// 已有查询参数时用 & 连接
	got = normalize("clickhouse://h:9000/d?compress=lz4")
	if !strings.Contains(got, "?compress=lz4&") {
		t.Fatalf("got = %s", got)
	}
	// 显式写过的超时不能被覆盖
	got = normalize("clickhouse://h:9000/d?dial_timeout=9s")
	if strings.Contains(got, "dial_timeout=5s") {
		t.Fatalf("不应覆盖已有的 dial_timeout: %s", got)
	}
	if !strings.Contains(got, "dial_timeout=9s") {
		t.Fatalf("got = %s", got)
	}
}

func TestMaskDSN(t *testing.T) {
	got := MaskDSN("clickhouse://u:secret@h:9000/d")
	if strings.Contains(got, "secret") || !strings.Contains(got, "u:***@h:9000") {
		t.Fatalf("got = %s", got)
	}
}

func TestDescribe(t *testing.T) {
	if got := Describe(Conn{Host: "h", Database: "d"}); got != "clickhouse://h:9000/d" {
		t.Fatalf("got = %s", got)
	}
	if got := Describe(Conn{Host: "h", Database: "d", Protocol: "http"}); got != "http://h:8123/d" {
		t.Fatalf("got = %s", got)
	}
}

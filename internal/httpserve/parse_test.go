package httpserve

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	got, err := ParseTrustedProxies(" 10.1.2.3/8, 192.0.2.10 ,, 2001:db8::/32, ::ffff:10.0.0.0/104, 2001:db8::7 ")
	if err != nil {
		t.Fatal(err)
	}
	want := "10.0.0.0/8,192.0.2.10/32,2001:db8::/32,10.0.0.0/8,2001:db8::7/128"
	if s := FormatPrefixes(got); s != want {
		t.Errorf("ParseTrustedProxies = %s, want %s", s, want)
	}
	if got, err := ParseTrustedProxies(""); err != nil || len(got) != 0 {
		t.Errorf(`ParseTrustedProxies("") = %v, %v; want empty, nil`, got, err)
	}
	for _, bad := range []string{"10.0.0.0/33", "proxy.internal", "10.0.0.1:80", "*", "fe80::1%eth0"} {
		if _, err := ParseTrustedProxies("10.0.0.0/8," + bad); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("ParseTrustedProxies(%q) error = %v, want one naming the entry", bad, err)
		}
	}
}

func TestParseOrigins(t *testing.T) {
	o, err := ParseOrigins([]string{"HTTP://LocalHost:5174", "https://play.example.com:443/", "http://[::1]:80", "http://localhost:5174"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://localhost:5174", "https://play.example.com", "http://[::1]"}
	if !reflect.DeepEqual(o.List(), want) {
		t.Errorf("List = %q, want %q", o.List(), want)
	}
	if got := o.WebSocketPatterns(); got[2] != `http://\[::1\]` {
		t.Errorf("WebSocketPatterns()[2] = %q, want escaped brackets", got[2])
	}
	for _, bad := range []string{"*", "localhost:5174", "https://*.example.com", "https://play.example.com/app",
		"https://u@play.example.com", "https://play.example.com?x", "play.example.com", "null", "https://"} {
		if _, err := ParseOrigins([]string{bad}); err == nil {
			t.Errorf("ParseOrigins(%q) accepted; want an error", bad)
		}
	}
	if (Origins{}).Allows("http://localhost:5174") {
		t.Error("the zero Origins allows an origin")
	}
}

package uc

import (
	"math"
	"strings"
	"testing"
)

func TestSignatureInputs(t *testing.T) {
	p := Params{{"i", "a b"}, {"h", "x=y"}, {"e", "a+b&c=d"}, {"d", "中文 测试"}, {"c", false}, {"b", ""}, {"a", 0}, {"null", nil}}
	input, err := UCInput(p)
	if err != nil || input != "a=0b=c=falsed=中文 测试e=a+b&c=dh=x=yi=a bqBAvyeFk9uNJfd17" || len(input) != 62 {
		t.Fatalf("UC input: %q %v", input, err)
	}
	input, err = UtokenInput(Params{{"shareSecret", "xxxxxxxx"}, {"identifier", "!"}, {"clipboard", "SYNTHETIC_CLIPBOARD"}, {"app", "QUARK"}, {"timestamp", "ignored"}}, "1700000000000")
	if err != nil || input != "QUARKSYNTHETIC_CLIPBOARD!xxxxxxxx1700000000000" || len(input) != 46 {
		t.Fatalf("utoken input: %q %v", input, err)
	}
	input, _ = UtokenInput(Params{{"x", nil}}, "1")
	if input != "null1" {
		t.Fatal("utoken null concatenation differs from JavaScript")
	}
	content, _ := SignContent(Params{{"\uffff", 2}, {"\U00010000", 1}})
	if content != "\U00010000=1\uffff=2" {
		t.Fatal("keys did not sort as UTF-16")
	}
}

func TestFormEncoding(t *testing.T) {
	got, err := FormEncode(Params{{"empty", ""}, {"zero", 0}, {"false", false}, {"nil", nil}, {"x", "中文 a+b&c=d!~*'()"}})
	if err != nil || got != "empty=&zero=0&false=false&x=%E4%B8%AD%E6%96%87%20a%2Bb%26c%3Dd!~*'()" {
		t.Fatalf("form %q %v", got, err)
	}
	if _, err := FormEncode(Params{{"bad", []int{1}}}); err == nil {
		t.Fatal("unsupported value silently omitted")
	}
	if _, err := UCInput(Params{{"bad", "\xff"}}); err == nil {
		t.Fatal("invalid UTF-8 silently changed")
	}
	for _, tc := range []struct {
		value float64
		want  string
	}{
		{math.Copysign(0, -1), "0"}, {1e-6, "0.000001"}, {1e-7, "1e-7"}, {1e20, "100000000000000000000"}, {1e21, "1e+21"}, {math.Inf(1), "Infinity"}, {math.NaN(), "NaN"},
	} {
		if got := formatJSNumber(tc.value); got != tc.want {
			t.Fatalf("number %s != %s", got, tc.want)
		}
	}
	info := NewClientInfo("darwin", "test-raw-id").String()
	if len(strings.Split(info, "`")) != 14 || strings.HasSuffix(info, "`") || !strings.Contains(info, "utdid:test-raw-id`") {
		t.Fatal("incorrect client_info")
	}
}

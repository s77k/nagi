package textutil

import (
	"encoding/json"
	"testing"
)

func TestAnyString(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, ""},
		{"string", "abc", "abc"},
		{"json.Number", json.Number("12345"), "12345"},
		{"整型 float", float64(123456789), "123456789"},
		{"小数 float", 1.5, "1.5"},
		{"int", 42, "42"},
		{"int64", int64(-7), "-7"},
		{"其他类型", true, "true"},
	}
	for _, c := range cases {
		if got := AnyString(c.in); got != c.want {
			t.Errorf("%s: AnyString(%#v)=%q，应为 %q", c.name, c.in, got, c.want)
		}
	}
}

package main

import "testing"

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.0", "1.1.2", 1},
		{"1.2.0", "1.2.0", 0},
		{"1.2.0", "1.2.1", -1},
		{"v1.10.0", "1.9.9", 1},
		{"2.0", "1.99.99", 1},
		{"1.2.0-beta", "1.2.0", 0},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestIsHex64(t *testing.T) {
	if !isHex64("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef") {
		t.Fatal("valid hex64 rejected")
	}
	if isHex64("xyz") || isHex64("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdeg") {
		t.Fatal("invalid hex64 accepted")
	}
}

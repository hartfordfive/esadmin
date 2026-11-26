package server

import "testing"

func TestAllowedReadOnly(t *testing.T) {
	cases := []struct {
		m, p string
		ok   bool
	}{
		{"GET", "_cat/indices", true},
		{"POST", "logs/_search", true},
		{"POST", "_sql", true},
		{"DELETE", "logs", false},
		{"PUT", "logs", false},
		{"POST", "logs/_close", false},
		{"POST", "_tasks/x:1/_cancel", false},
	}
	for _, c := range cases {
		if got := allowedReadOnly(c.m, c.p); got != c.ok {
			t.Errorf("%s %s: got %v want %v", c.m, c.p, got, c.ok)
		}
	}
}

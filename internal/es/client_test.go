package es

import "testing"

func TestEndpointLabel(t *testing.T) {
	cases := map[string]string{
		"":                                "/",
		"_cluster/health?pretty":          "_cluster/health",
		"logs-2024.01/_search":            "{index}/_search",
		"_tasks/abc:12/_cancel":           "_tasks/{id}/_cancel",
		"_cat/indices/logs-*?format=json": "_cat/indices",
		"_snapshot/repo/snap-1":           "_snapshot",
		"my-index":                        "{index}",
		"my-index/_doc/1":                 "{index}/_doc",
	}
	for in, want := range cases {
		if got := EndpointLabel(in); got != want {
			t.Errorf("EndpointLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

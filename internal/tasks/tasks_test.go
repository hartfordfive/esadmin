package tasks

import "testing"

const sample = `{"tasks":[
 {"node":"n1","id":1,"type":"transport","action":"indices:data/write/reindex","start_time_in_millis":1,"running_time_in_nanos":9000,"cancellable":true},
 {"node":"n1","id":2,"type":"transport","action":"indices:data/write/bulk","running_time_in_nanos":500,"cancellable":false,"parent_task_id":"n1:1"},
 {"node":"n2","id":7,"type":"transport","action":"indices:data/write/bulk[s]","running_time_in_nanos":800,"parent_task_id":"n1:2"},
 {"node":"n2","id":8,"type":"transport","action":"indices:data/read/search","running_time_in_nanos":100,"parent_task_id":"n9:99"},
 {"node":"n2","id":9,"type":"direct","action":"cluster:monitor/tasks/lists","running_time_in_nanos":10}
]}`

func TestBuildTree(t *testing.T) {
	list, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	roots := BuildTree(list)
	if len(roots) != 3 {
		t.Fatalf("want 3 roots, got %d", len(roots))
	}
	r := roots[0]
	if r.ID != "n1:1" || r.Descendants != 2 || len(r.Children) != 1 {
		t.Fatalf("unexpected first root %+v", r)
	}
	grand := r.Children[0].Children[0]
	if grand.ID != "n2:7" || grand.Depth != 2 {
		t.Fatalf("unexpected grandchild %+v", grand)
	}
	var orphan *Task
	for _, x := range roots {
		if x.ID == "n2:8" {
			orphan = x
		}
	}
	if orphan == nil || !orphan.ParentMissing {
		t.Fatalf("orphan with missing parent should be a flagged root")
	}
	s := Summarize(list, roots)
	if s.Total != 5 || s.Cancellable != 1 || s.LongestID != "n1:1" || s.Roots != 3 {
		t.Fatalf("bad summary %+v", s)
	}
}

func TestParseGroupByNodes(t *testing.T) {
	body := `{"nodes":{"n1":{"name":"es-data-1","tasks":{"n1:5":{"node":"n1","id":5,"action":"x"}}}}}`
	list, err := Parse([]byte(body))
	if err != nil || len(list) != 1 || list[0].NodeName != "es-data-1" || list[0].ID != "n1:5" {
		t.Fatalf("got %+v %v", list, err)
	}
}

func TestActionFamily(t *testing.T) {
	if got := ActionFamily("indices:data/read/search[phase/query]"); got != "indices:data/read/search" {
		t.Fatal(got)
	}
}

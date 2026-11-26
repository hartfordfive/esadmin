// Package tasks turns the flat output of GET _tasks into a parent -> child
// tree plus a few summary numbers for the top-like view.
package tasks

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Task is one Elasticsearch task, normalised.
type Task struct {
	ID              string            `json:"id"` // "nodeId:number"
	Node            string            `json:"node"`
	NodeName        string            `json:"node_name,omitempty"`
	Number          int64             `json:"number"`
	Type            string            `json:"type"`
	Action          string            `json:"action"`
	Description     string            `json:"description,omitempty"`
	StartTimeMillis int64             `json:"start_time_in_millis"`
	RunningNanos    int64             `json:"running_time_in_nanos"`
	Cancellable     bool              `json:"cancellable"`
	Cancelled       bool              `json:"cancelled"`
	ParentTaskID    string            `json:"parent_task_id,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Status          json.RawMessage   `json:"status,omitempty"`

	// Filled in by BuildTree.
	Depth         int     `json:"depth"`
	Descendants   int     `json:"descendants"`
	ParentMissing bool    `json:"parent_missing,omitempty"`
	Children      []*Task `json:"children,omitempty"`
}

// rawTask mirrors the JSON emitted by Elasticsearch.
type rawTask struct {
	Node               string            `json:"node"`
	ID                 int64             `json:"id"`
	Type               string            `json:"type"`
	Action             string            `json:"action"`
	Description        string            `json:"description"`
	StartTimeInMillis  int64             `json:"start_time_in_millis"`
	RunningTimeInNanos int64             `json:"running_time_in_nanos"`
	Cancellable        bool              `json:"cancellable"`
	Cancelled          bool              `json:"cancelled"`
	ParentTaskID       string            `json:"parent_task_id"`
	Headers            map[string]string `json:"headers"`
	Status             json.RawMessage   `json:"status"`
}

// Parse accepts the body of GET _tasks?detailed&group_by=none (array form)
// as well as the default group_by=nodes form.
func Parse(body []byte) ([]*Task, error) {
	var probe struct {
		Tasks json.RawMessage `json:"tasks"`
		Nodes map[string]struct {
			Name  string             `json:"name"`
			Tasks map[string]rawTask `json:"tasks"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, fmt.Errorf("parse _tasks: %w", err)
	}
	var raws []rawTask
	names := map[string]string{}
	switch {
	case len(probe.Tasks) > 0 && probe.Tasks[0] == '[':
		if err := json.Unmarshal(probe.Tasks, &raws); err != nil {
			return nil, err
		}
	case len(probe.Tasks) > 0 && probe.Tasks[0] == '{':
		m := map[string]rawTask{}
		if err := json.Unmarshal(probe.Tasks, &m); err != nil {
			return nil, err
		}
		for _, t := range m {
			raws = append(raws, t)
		}
	default:
		for nodeID, n := range probe.Nodes {
			names[nodeID] = n.Name
			for _, t := range n.Tasks {
				raws = append(raws, t)
			}
		}
	}
	out := make([]*Task, 0, len(raws))
	for _, r := range raws {
		out = append(out, &Task{
			ID: fmt.Sprintf("%s:%d", r.Node, r.ID), Node: r.Node, NodeName: names[r.Node], Number: r.ID,
			Type: r.Type, Action: r.Action, Description: r.Description,
			StartTimeMillis: r.StartTimeInMillis, RunningNanos: r.RunningTimeInNanos,
			Cancellable: r.Cancellable, Cancelled: r.Cancelled, ParentTaskID: r.ParentTaskID,
			Headers: r.Headers, Status: r.Status,
		})
	}
	return out, nil
}

// BuildTree links children to parents and returns the roots. Children whose
// parent is not in the list (it finished, or lives outside the filter) become
// roots flagged ParentMissing. Siblings are sorted longest-running first.
func BuildTree(list []*Task) []*Task {
	byID := make(map[string]*Task, len(list))
	for _, t := range list {
		t.Children = nil
		byID[t.ID] = t
	}
	var roots []*Task
	for _, t := range list {
		if t.ParentTaskID == "" {
			roots = append(roots, t)
			continue
		}
		if p, ok := byID[t.ParentTaskID]; ok && p != t {
			p.Children = append(p.Children, t)
			continue
		}
		t.ParentMissing = true
		roots = append(roots, t)
	}
	var walk func(ts []*Task, depth int) int
	walk = func(ts []*Task, depth int) int {
		sortTasks(ts)
		total := 0
		for _, t := range ts {
			t.Depth = depth
			t.Descendants = walk(t.Children, depth+1)
			total += 1 + t.Descendants
		}
		return total
	}
	walk(roots, 0)
	return roots
}

func sortTasks(ts []*Task) {
	sort.SliceStable(ts, func(i, j int) bool {
		if ts[i].RunningNanos != ts[j].RunningNanos {
			return ts[i].RunningNanos > ts[j].RunningNanos
		}
		return ts[i].ID < ts[j].ID
	})
}

// Summary holds the header numbers of the top-like view.
type Summary struct {
	Total        int            `json:"total"`
	Cancellable  int            `json:"cancellable"`
	Cancelled    int            `json:"cancelled"`
	Roots        int            `json:"roots"`
	ByNode       map[string]int `json:"by_node"`
	ByAction     []ActionStat   `json:"by_action"`
	LongestNanos int64          `json:"longest_nanos"`
	LongestID    string         `json:"longest_id,omitempty"`
}

type ActionStat struct {
	Action   string `json:"action"`
	Count    int    `json:"count"`
	MaxNanos int64  `json:"max_nanos"`
	SumNanos int64  `json:"sum_nanos"`
}

func Summarize(list []*Task, roots []*Task) Summary {
	s := Summary{Total: len(list), Roots: len(roots), ByNode: map[string]int{}}
	acts := map[string]*ActionStat{}
	for _, t := range list {
		if t.Cancellable {
			s.Cancellable++
		}
		if t.Cancelled {
			s.Cancelled++
		}
		n := t.NodeName
		if n == "" {
			n = t.Node
		}
		s.ByNode[n]++
		a := acts[t.Action]
		if a == nil {
			a = &ActionStat{Action: t.Action}
			acts[t.Action] = a
		}
		a.Count++
		a.SumNanos += t.RunningNanos
		if t.RunningNanos > a.MaxNanos {
			a.MaxNanos = t.RunningNanos
		}
		if t.RunningNanos > s.LongestNanos {
			s.LongestNanos, s.LongestID = t.RunningNanos, t.ID
		}
	}
	for _, a := range acts {
		s.ByAction = append(s.ByAction, *a)
	}
	sort.Slice(s.ByAction, func(i, j int) bool {
		if s.ByAction[i].Count != s.ByAction[j].Count {
			return s.ByAction[i].Count > s.ByAction[j].Count
		}
		return s.ByAction[i].Action < s.ByAction[j].Action
	})
	return s
}

// ActionFamily collapses "indices:data/read/search[phase/query]" into
// "indices:data/read/search" so metrics stay low-cardinality.
func ActionFamily(action string) string {
	if i := strings.IndexByte(action, '['); i >= 0 {
		return action[:i]
	}
	return action
}

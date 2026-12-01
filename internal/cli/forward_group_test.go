package cli

import (
	"slices"
	"testing"
)

func TestForwardWaveWaitsForParent(t *testing.T) {
	items := []forwardItem{{task: domainTask{Name: "www.example.test"}}, {task: domainTask{Name: "other.test"}}, {task: domainTask{Name: "example.test"}}}
	if got := forwardWave(items); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("first wave %v", got)
	}
	items[1].done = true
	items[2].done = true
	if got := forwardWave(items); !slices.Equal(got, []int{0}) {
		t.Fatalf("child wave %v", got)
	}
}

func TestPreviewIncludesChildOfRebuiltParent(t *testing.T) {
	items := []forwardItem{
		{task: domainTask{Name: "child.example.test"}, row: domainTaskResult{State: "unchanged"}, plan: changeResult{Views: []int64{1, 2}, State: "unchanged"}},
		{task: domainTask{Name: "example.test"}, plan: changeResult{Steps: []step{{Action: "delete_zone", ViewID: 2}}}},
	}
	markRebuiltParents(items)
	if got := items[0]; got.row.State != "planned" || !slices.Equal(got.plan.RecheckViews, []int64{2}) {
		t.Fatalf("child preview %+v", got)
	}
}

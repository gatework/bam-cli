package cli

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
)

func TestForwardWaveWaitsForParent(t *testing.T) {
	items := []forwardItem{
		{task: domainTask{Name: "www.sub.example.test"}},
		{task: domainTask{Name: "notexample.test"}},
		{task: domainTask{Name: "example.test"}},
		{task: domainTask{Name: "a.gap.www.sub.example.test"}},
	}
	linkForwardParents(items)
	if got := forwardWave(items); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("first wave %v", got)
	}
	items[1].done = true
	items[2].done = true
	if got := forwardWave(items); !slices.Equal(got, []int{0}) {
		t.Fatalf("child wave %v", got)
	}
	items[0].done = true
	if got := forwardWave(items); !slices.Equal(got, []int{3}) {
		t.Fatalf("grandchild wave %v", got)
	}
}

func TestPreviewIncludesChildOfRebuiltParent(t *testing.T) {
	items := []forwardItem{
		{task: domainTask{Name: "child.example.test"}, row: domainTaskResult{State: "unchanged"}, plan: changeResult{Views: []int64{1, 2}, State: "unchanged"}},
		{task: domainTask{Name: "example.test"}, plan: changeResult{Steps: []step{{Action: "delete_zone", ViewID: 2}}}},
	}
	linkForwardParents(items)
	markRebuiltParents(items)
	if got := items[0]; got.row.State != "planned" || !slices.Equal(got.plan.RecheckViews, []int64{2}) {
		t.Fatalf("child preview %+v", got)
	}
}

func BenchmarkForwardWave(b *testing.B) {
	for _, count := range []int{16, 256, 1024} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			items := make([]forwardItem, count)
			for i := range items {
				items[i].task.Name = fmt.Sprintf("host%d.example.test", i)
			}
			items[count-1].task.Name = "example.test"
			b.ReportAllocs()
			for b.Loop() {
				items[count-1].done = false
				linkForwardParents(items)
				first := forwardWave(items)
				items[count-1].done = true
				next := forwardWave(items)
				if len(first) != 1 || len(next) != count-1 {
					b.Fatal("incorrect parent and child waves")
				}
			}
		})
	}
}

package workflow_test

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"

	"github.com/gatework/bam-cli/internal/workflow"
)

type hostLab struct {
	mu                       sync.Mutex
	allocated, associated    bool
	allocations, attachments int
	loseReply                bool
}

var labIP = workflow.HostIP{ID: 91, IP: netip.MustParseAddr("192.0.2.8")}

func labRequest() workflow.HostRequest {
	return workflow.HostRequest{Scope: "fixture", Network: netip.MustParsePrefix("192.0.2.0/24"), Name: "node.example.test", Views: []int64{1}}
}

func (*hostLab) Network(context.Context, workflow.HostRequest) (int64, error) { return 5, nil }
func (lab *hostLab) View(_ context.Context, _ workflow.HostRequest, id int64) (workflow.HostView, error) {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	v := workflow.HostView{ViewID: id, ZoneID: 11}
	if lab.associated {
		v.RecordID = 21
		v.Original = []workflow.HostIP{labIP}
	}
	return v, nil
}
func (lab *hostLab) Address(context.Context, workflow.HostRequest, int64, netip.Addr) (workflow.HostIP, error) {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	if lab.allocated {
		return labIP, nil
	}
	return workflow.HostIP{}, nil
}
func (*hostLab) Targets(context.Context, workflow.HostRun) ([]int64, error) {
	return nil, errors.New("unexpected deployment")
}
func (lab *hostLab) Allocate(context.Context, workflow.HostRequest, int64) (workflow.HostIP, error) {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	lab.allocations++
	lab.allocated = true
	return labIP, nil
}
func (lab *hostLab) Attach(context.Context, workflow.HostRequest, workflow.HostView, workflow.HostIP) (int64, error) {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	lab.attachments++
	lab.associated = true
	if lab.loseReply {
		return 0, context.Canceled
	}
	return 21, nil
}

func TestConcurrentHostRequestsShareOneAllocation(t *testing.T) {
	t.Parallel()
	lab, root := &hostLab{}, t.TempDir()
	start := make(chan struct{})
	var group sync.WaitGroup
	for range 2 {
		group.Go(func() {
			<-start
			r, err := workflow.RunHost(t.Context(), root, labRequest(), "", workflow.HostOptions{Apply: true}, lab, nil)
			if err != nil || !r.Verified || r.Address != labIP {
				t.Errorf("execution=%+v err=%v", r, err)
			}
		})
	}
	close(start)
	group.Wait()
	if lab.allocations != 1 || lab.attachments != 1 {
		t.Fatalf("allocations=%d attachments=%d", lab.allocations, lab.attachments)
	}
}

func TestHostResumeReconcilesLostRecordReceipt(t *testing.T) {
	t.Parallel()
	lab, root := &hostLab{loseReply: true}, t.TempDir()
	opts := workflow.HostOptions{Apply: true}
	first, err := workflow.RunHost(t.Context(), root, labRequest(), "", opts, lab, nil)
	if !errors.Is(err, context.Canceled) || first.Verified || first.ID == "" || first.Records[0].Write.State != "unconfirmed" {
		t.Fatalf("execution=%+v err=%v", first, err)
	}
	other := labRequest()
	other.Scope = "other"
	if _, err = workflow.RunHost(t.Context(), root, other, first.ID, opts, lab, nil); err == nil {
		t.Fatal("accepted another configuration")
	}
	resumed, err := workflow.RunHost(t.Context(), root, labRequest(), first.ID, opts, lab, nil)
	if err != nil || !resumed.Verified || resumed.Records[0].RecordID != 21 || lab.allocations != 1 || lab.attachments != 1 {
		t.Fatalf("resume=%+v err=%v allocations=%d attachments=%d", resumed, err, lab.allocations, lab.attachments)
	}
}

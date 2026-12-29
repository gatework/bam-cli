package workflow_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
	"github.com/gatework/netops/v2/store/journal"
)

type hostLab struct {
	mu                       sync.Mutex
	allocated, associated    bool
	allocations, attachments int
	loseReply                bool
	stopAfterAllocation      bool
	cancelAfterAllocation    context.CancelFunc
}

var labIP = workflow.HostIP{ID: 91, IP: netip.MustParseAddr("192.0.2.8")}

func labRequest() workflow.HostRequest {
	return workflow.HostRequest{Scope: "fixture", Network: netip.MustParsePrefix("192.0.2.0/24"), Name: "node.example.test", Views: []int64{1}}
}

func (*hostLab) Network(context.Context, workflow.HostRequest) (int64, error) { return 5, nil }
func (lab *hostLab) View(_ context.Context, _ workflow.HostRequest, id int64) (workflow.HostView, error) {
	lab.mu.Lock()
	defer lab.mu.Unlock()
	if lab.allocated && lab.stopAfterAllocation {
		return workflow.HostView{}, context.Canceled
	}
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
	if lab.cancelAfterAllocation != nil {
		lab.cancelAfterAllocation()
	}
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

func TestHostCancellationPersistsAllocation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	root := t.TempDir()
	lab := &hostLab{cancelAfterAllocation: cancel}
	opts := workflow.HostOptions{Apply: true}
	first, err := workflow.RunHost(ctx, root, labRequest(), "", opts, lab, nil)
	if !errors.Is(err, context.Canceled) || first.ID == "" || lab.allocations != 1 || lab.attachments != 0 {
		t.Fatalf("expected cancellation after the one allocation, got %+v, %v", first, err)
	}
	resumed, err := workflow.RunHost(t.Context(), root, labRequest(), first.ID, opts, lab, nil)
	if err != nil || !resumed.Verified || resumed.Address != labIP || lab.allocations != 1 || lab.attachments != 1 {
		t.Fatalf("resumed=%+v err=%v allocations=%d attachments=%d", resumed, err, lab.allocations, lab.attachments)
	}
}

func TestHostResumeRejectsIncompleteReceipt(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"address", "record write state"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			lab := &hostLab{stopAfterAllocation: missing == "address", loseReply: missing != "address"}
			root := t.TempDir()
			opts := workflow.HostOptions{Apply: true}
			first, err := workflow.RunHost(t.Context(), root, labRequest(), "", opts, lab, nil)
			if !errors.Is(err, context.Canceled) || first.ID == "" || first.Address.ID == 0 {
				t.Fatalf("expected an interrupted allocation, got %+v, %v", first, err)
			}
			st, err := store.OpenExisting(root)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("attempts", first.ID, "host.json")
			var saved workflow.HostRun
			if err := st.ReadJSON(t.Context(), path, 1<<20, &saved); err != nil {
				t.Fatal(err)
			}
			if missing == "address" {
				saved.Address = workflow.HostIP{}
			} else {
				saved.Records[0].Write = workflow.HostWrite{}
			}
			if _, err := st.WriteJSON(t.Context(), path, saved); err != nil {
				t.Fatal(err)
			}
			lab.stopAfterAllocation, lab.associated, lab.loseReply = false, false, false
			before := lab.attachments
			_, err = workflow.RunHost(t.Context(), root, labRequest(), first.ID, opts, lab, nil)
			if err == nil || lab.allocations != 1 || lab.attachments != before {
				t.Fatalf("incomplete receipt replayed: allocations=%d attachments=%d err=%v", lab.allocations, lab.attachments, err)
			}
		})
	}
}

func TestHostPlanSurvivesRelocation(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "old")
	lab := &hostLab{loseReply: true}
	preview, err := workflow.RunHost(t.Context(), root, labRequest(), "", workflow.HostOptions{}, lab, nil)
	if err != nil || preview.ID != "" || !evidence.Digest(preview.PlanDigest).Valid() {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	path := filepath.Join("plans", preview.PlanDigest+".json")
	body, err := os.ReadFile(filepath.Join(root, path))
	if err != nil || string(evidence.DigestOf(body)) != preview.PlanDigest {
		t.Fatalf("plan missing or damaged: %v", err)
	}
	for _, name := range []string{"journal.sqlite", "attempts", "owners"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("preview created %s", name)
		}
	}
	opts := workflow.HostOptions{Apply: true}
	first, err := workflow.RunHost(t.Context(), root, labRequest(), "", opts, lab, nil)
	if !errors.Is(err, context.Canceled) || first.PlanDigest != preview.PlanDigest {
		t.Fatalf("unbound attempt: %+v, %v", first, err)
	}
	moved := filepath.Join(parent, "new")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	a, err := journal.OpenAttempt(t.Context(), moved, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil || a.Plan != preview.PlanDigest {
		t.Fatalf("journal points at another plan: %q %v", a.Plan, err)
	}
	done, err := workflow.RunHost(t.Context(), moved, labRequest(), first.ID, opts, lab, nil)
	if err != nil || !done.Verified || done.PlanDigest != first.PlanDigest || lab.allocations != 1 || lab.attachments != 1 {
		t.Fatalf("unexpected recovery: %+v %v", done, err)
	}
}

func TestHostRejectsInconsistentPlan(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing", "changed", "receipt", "link", "oversized_receipt"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			lab := &hostLab{stopAfterAllocation: true}
			opts := workflow.HostOptions{Apply: true}
			first, err := workflow.RunHost(t.Context(), root, labRequest(), "", opts, lab, nil)
			if !errors.Is(err, context.Canceled) || first.ID == "" {
				t.Fatal(first, err)
			}
			st, err := store.OpenExisting(root)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "plans", first.PlanDigest+".json")
			switch damage {
			case "oversized_receipt":
				err = os.Truncate(filepath.Join(root, "attempts", first.ID, "host.json"), (4<<20)+1)
			case "missing":
				err = os.Remove(path)
			case "changed":
				err = os.WriteFile(path, []byte("{}"), 0600)
			case "receipt":
				first.Records[0].PTR = !first.Records[0].PTR
				_, err = st.WriteJSON(t.Context(), filepath.Join("attempts", first.ID, "host.json"), first)
			case "link":
				other := filepath.Join(t.TempDir(), "plan.json")
				if err = os.Rename(path, other); err == nil {
					err = os.Symlink(other, path)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := workflow.ReadHostStatus(t.Context(), root, first.ID, labRequest().Scope); err == nil {
				t.Error("status accepted damaged ledger")
			}
			lab.stopAfterAllocation = false
			if _, err := workflow.RunHost(t.Context(), root, labRequest(), first.ID, opts, lab, nil); err == nil || lab.allocations != 1 || lab.attachments != 0 {
				t.Fatalf("replayed damaged history: %v", err)
			}
		})
	}
}

func TestHostRejectsLinkedLedger(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".locks", "owners", "plans", "attempts", "journal.sqlite"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, foreign := t.TempDir(), t.TempDir()
			if err := os.Symlink(foreign, filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
			lab := &hostLab{}
			_, err := workflow.RunHost(t.Context(), root, labRequest(), "", workflow.HostOptions{Apply: true}, lab, nil)
			if err == nil || lab.allocations != 0 || lab.attachments != 0 {
				t.Fatalf("accepted linked ledger %s", name)
			}
			if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
		})
	}
}

func BenchmarkHostStatus(b *testing.B) {
	root, lab := b.TempDir(), &hostLab{}
	r, err := workflow.RunHost(b.Context(), root, labRequest(), "", workflow.HostOptions{Apply: true}, lab, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if current, err := workflow.ReadHostStatus(b.Context(), root, r.ID, r.Request.Scope); err != nil || !current.Verified {
			b.Fatal(err)
		}
	}
}

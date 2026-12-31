package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam-cli/registration"
)

func testMultiView(t *testing.T) *changeResult {
	t.Helper()
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	return &changeResult{Environment: "default", Server: "https://example.test", Configuration: 2, Views: []int64{10, 11}, fingerprint: strings.Repeat("a", 64), Steps: []step{
		{ViewID: 10, Action: "create_record", State: "not_started", Detail: "private data"},
		{ViewID: 11, Action: "create_record", State: "not_started"},
	}, Targets: []deploymentTarget{{ServerID: 100}, {ServerID: 101}}}
}

func readMultiView(ctx context.Context, t *testing.T, j *viewJournal) viewReceipt {
	t.Helper()
	var saved viewReceipt
	if err := j.st.ReadJSON(ctx, j.receipt.ID+".json", viewReceiptLimit, &saved); err != nil {
		t.Fatal(err)
	}
	if err := saved.reconcile(j.receipt.ID, j.receipt.Scope); err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestViewJournalCrashBoundary(t *testing.T) {
	result := testMultiView(t)
	j, err := startViews(t.Context(), result)
	if err != nil {
		t.Fatal(err)
	}
	var writes int
	result.Steps[0].Apply = func(ctx context.Context) (any, error) {
		if r := readMultiView(ctx, t, j); r.Steps[0].State != "unconfirmed" || r.Steps[1].State != "not_started" {
			t.Fatalf("intent not durable: %+v", r)
		}
		writes++
		return map[string]any{"id": 11, "secret": "private data"}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lost := errors.New("lost response")
	result.Steps[1].Apply = func(ctx context.Context) (any, error) {
		if r := readMultiView(ctx, t, j); r.Steps[0].State != "complete" || r.Steps[0].Object != 11 || r.Steps[1].State != "unconfirmed" {
			t.Fatalf("incomplete checkpoint: %+v", r)
		}
		writes++
		cancel()
		return nil, lost
	}
	if err := j.apply(ctx, result.Steps, nil); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	saved := readMultiView(t.Context(), t, j)
	if saved.Steps[1].State != "unconfirmed" || writes != 2 {
		t.Fatalf("replayed or hidden failure %+v", saved)
	}
	raw, err := j.st.Read(t.Context(), j.receipt.ID+".json", viewReceiptLimit)
	if err != nil || strings.Contains(string(raw), "private data") || strings.Contains(string(raw), "lost response") {
		t.Fatalf("receipt leaks data: %v", err)
	}
	if err := saved.reconcile(saved.ID, "foreign"); err == nil {
		t.Fatal("wrong environment accepted")
	}
}

func TestViewJournalStopsOnStorageFailure(t *testing.T) {
	result := testMultiView(t)
	j, err := startViews(t.Context(), result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(j.st.Root(), j.st.Root()+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(j.st.Root(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	result.Steps[0].Apply = func(context.Context) (any, error) { t.Fatal("sent without durable intent"); return nil, nil }
	if err := j.apply(t.Context(), result.Steps, nil); err == nil {
		t.Fatal("storage failure ignored")
	}
}

func TestViewJournalParallelAndDeployment(t *testing.T) {
	result := testMultiView(t)
	j, err := startViews(t.Context(), result)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	for i := range result.Steps {
		result.Steps[i].Apply = func(context.Context) (any, error) { calls.Add(1); return nil, nil }
	}
	groups := workflow.GroupViews(result.Steps)
	if err := workflow.RunParallel(t.Context(), len(groups), func(i int) error { return j.apply(t.Context(), groups[i], nil) }); err != nil {
		t.Fatal(err)
	}
	r := readMultiView(t.Context(), t, j)
	if calls.Load() != 2 || r.Steps[0].State != "complete" || r.Steps[1].State != "complete" {
		t.Fatalf("lost acknowledgement: %+v", r)
	}
	for _, d := range []deploymentResult{{ServerID: 100, TaskID: 5, State: "COMPLETED"}, {ServerID: 101, State: "write_intent"}} {
		if err := j.deployment(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	r = readMultiView(t.Context(), t, j)
	if r.Deployments[0].Task != 5 || r.Deployments[1].State != "unconfirmed" {
		t.Fatalf("interrupted: %+v", r)
	}
	if err := j.deployment(t.Context(), deploymentResult{ServerID: 101, TaskID: 5, State: "COMPLETED"}); err != nil {
		t.Fatal(err)
	}
	r = readMultiView(t.Context(), t, j)
	if r.Deployments[0].State != "unconfirmed" || r.Deployments[1].State != "unconfirmed" {
		t.Fatal("task id reused")
	}
}

func TestLookupAttemptDoesNotReplaceNewerFailure(t *testing.T) {
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	ctx := t.Context()
	scope := registration.QueryScope{ConfigurationID: 1, Server: "https://example.test", Operation: "bam.dns.lookup", QueryDigest: strings.Repeat("a", 64), ViewDigest: strings.Repeat("b", 64)}
	st, a, err := startLookup(ctx, "default", scope)
	if err != nil {
		t.Fatal(err)
	}
	history := []registration.QuerySnapshot{{At: time.Now().UTC(), ID: "snapshot-A"}}
	if err := a.finish(ctx, st, history[0].ID); err != nil {
		t.Fatal(err)
	}
	check := func(gap string) {
		t.Helper()
		if got, err := lookupGap(ctx, st, scope, history, time.Now().UTC()); err != nil || got != gap {
			t.Fatalf("got %q, want %q (%v)", got, gap, err)
		}
	}
	check("")
	_, prior, err := startLookup(ctx, "default", scope)
	if err != nil {
		t.Fatal(err)
	}
	check("latest_attempt_incomplete")
	_, latest, err := startLookup(ctx, "default", scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := latest.finish(ctx, st, ""); err != nil {
		t.Fatal(err)
	}
	if err := prior.finish(ctx, st, "late-success"); err != nil {
		t.Fatal(err)
	}
	check("latest_attempt_failed")
	scope.ConfigurationID++
	check("latest_attempt_unknown")
	if _, err := os.Stat(filepath.Join(st.Root(), latest.Scope+".json")); err != nil {
		t.Fatal(err)
	}
}

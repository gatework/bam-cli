package cli

import (
	"strings"
	"testing"

	"github.com/gatework/bam-cli/internal/cache"
)

func TestManifestDoesNotInferActionsFromInvalidValues(t *testing.T) {
	for _, field := range []string{"addresses: null", "addresses: []", "addresses: [null]", "ttl: null", "ttl: 1.7", "replace: yes", "force: null", "cname: ''", "type: ''"} {
		t.Run(field, func(t *testing.T) {
			tasks, err := readDomainTasks(strings.NewReader("tasks: [{action: record, name: app.example.test, data: 192.0.2.2, " + field + "}]"))
			if err != nil || len(tasks) != 1 || tasks[0].invalid == nil {
				t.Fatalf("got tasks %+v, error %v", tasks, err)
			}
		})
	}
}

func TestBatchCountsDoNotRequireAnErrorMessage(t *testing.T) {
	for _, state := range []string{"partial", "unconfirmed", "pending", "rejected", "invalid", "failed", "unknown", ""} {
		if done, failed, pending := countBatchResults([]domainTaskResult{{State: state}}); done != 0 || failed != 1 || pending != 0 {
			t.Errorf("state %q yielded done=%d failed=%d pending=%d", state, done, failed, pending)
		}
	}
}

func TestBatchApprovalIncludesResolvedFlushHosts(t *testing.T) {
	o := options{}
	tasks := []domainTask{{Action: "record", Name: "app.example.test"}, {Action: "flush", Name: "app.example.test"}}
	digest := func(host, ha string) string {
		t.Helper()
		rows := []domainTaskResult{
			{Result: changeResult{PlanDigest: "delete", fingerprint: "delete"}},
			{Result: []cache.Result{{Host: host, HA: ha, State: "planned"}}},
		}
		got, err := o.reviewBatch(nil, tasks, rows)
		if err != nil || got == "" {
			t.Fatalf("invalid batch approval, error %v", err)
		}
		return got
	}
	d := digest("192.0.2.1", "active")
	if d == digest("192.0.2.2", "active") || d == digest("192.0.2.1", "no_resources") {
		t.Fatal("approval reused after the configured target or HA state changed")
	}
}

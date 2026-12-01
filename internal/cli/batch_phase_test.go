package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gatework/bam"
)

func TestBatchWaitsForDeploymentBeforeExplicitFlush(t *testing.T) {
	t.Parallel()
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject=%t", reject), func(t *testing.T) {
			t.Parallel()
			var mutex sync.Mutex
			var events []string
			record := func(event string) {
				mutex.Lock()
				defer mutex.Unlock()
				events = append(events, event)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v2/servers/20/deployments":
					record("submit")
					if reject {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 30, "type": "FullDeployment", "state": "QUEUED"})
				case "GET /api/v2/deployments/30":
					record("confirm")
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 30, "type": "FullDeployment", "state": "COMPLETED"})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			client, err := bam.New(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			connection := commandSession{api: &session{client: client}}
			defer func() { _ = connection.close(t.Context()) }()
			cmd := &cobra.Command{Use: "batch"}
			cmd.SetContext(t.Context())
			var out strings.Builder
			cmd.SetOut(&out)

			tasks := []domainTask{
				{Action: "record", Name: "before.example.test"},
				{Action: "flush", Name: "before.example.test"},
				{Action: "record", Name: "after.example.test"},
			}
			opts := options{quiet: true, json: true}
			err = opts.runDomainBatch(cmd, tasks, &connection, func(task domainTask, opts *options) error {
				if task.Action == "flush" {
					record("flush")
					return nil
				}
				record(task.Name)
				opts.capture(changeResult{State: "complete", Targets: []deploymentTarget{{ServerID: 20}}})
				return nil
			})
			want := []string{"before.example.test", "submit", "confirm", "flush", "after.example.test", "submit"}
			if reject {
				want = []string{"before.example.test", "submit", "after.example.test"}
			}
			mutex.Lock()
			seen := slices.Clone(events)
			mutex.Unlock()
			if (err != nil) != reject || !slices.Equal(seen, want) {
				t.Fatalf("events = %v, want %v; error = %v; result = %s", seen, want, err, &out)
			}
			var document struct {
				Schema string
				Result []struct {
					Error  string
					Result changeResult
				}
			}
			if err := json.Unmarshal([]byte(out.String()), &document); err != nil || document.Schema != "batch.v1" || len(document.Result) != 3 {
				t.Fatalf("invalid result document %s: %v", &out, err)
			}
			if reject && (!strings.Contains(document.Result[1].Error, "缓存刷新未执行") || !document.Result[2].Result.DeploymentBlocked) {
				t.Fatalf("missing blocked results: %s", &out)
			}
		})
	}
}

func TestBlockedDryRunReportDescribesPreflight(t *testing.T) {
	opts := options{dryRun: true}
	rows := []domainTaskResult{{
		Task: 1, Action: "record", Name: "app.example.test", State: "partial",
		Error:  "BAM 已写入，合并部署暂停，请核对前序变更",
		Result: changeResult{State: "partial", DeploymentBlocked: true},
	}}
	var out strings.Builder
	if err := opts.writeBatchReport(&out, rows, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "预检未完成") || strings.Contains(out.String(), "已写入") {
		t.Fatalf("blocked preview: %s", &out)
	}
}

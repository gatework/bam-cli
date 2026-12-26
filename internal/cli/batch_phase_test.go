package cli

import (
	"encoding/json"
	"errors"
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
			opts := options{quiet: true, json: true, apply: true, deploy: true}
			err = opts.runDomainBatch(cmd, tasks, &connection, func(task domainTask, opts *options) error {
				if !opts.apply {
					return nil
				}
				if task.Action == "flush" {
					record("flush")
					return nil
				}
				record(task.Name)
				opts.task.Result = changeResult{State: "complete", Targets: []deploymentTarget{{ServerID: 20}}}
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
	t.Parallel()
	for _, tt := range []struct{ json, noDeploy bool }{{}, {json: true}, {json: true, noDeploy: true}} {
		cmd := &cobra.Command{Use: "batch"}
		cmd.SetContext(t.Context())
		var out strings.Builder
		cmd.SetOut(&out)
		opts := options{quiet: true, json: tt.json, deploy: !tt.noDeploy}
		tasks := []domainTask{
			{Action: "record", Name: "app.example.test"},
			{Action: "forward", Name: "alias.example.test", CNAMEGroup: true},
			{Action: "flush", Name: "app.example.test"},
		}
		flushed := false
		err := opts.runDomainBatch(cmd, tasks, &commandSession{}, func(task domainTask, opts *options) error {
			switch task.Action {
			case "forward":
				return errors.New("CNAME preflight failed")
			case "flush":
				flushed = true
			default:
				opts.task.Result = changeResult{State: "planned", Targets: []deploymentTarget{{ServerID: 20}}}
			}
			return nil
		})
		if err == nil || flushed != tt.noDeploy || strings.Contains(out.String(), "已写入") {
			t.Fatalf("json=%t no-deploy=%t: flush=%t, err=%v, report=%s", tt.json, tt.noDeploy, flushed, err, &out)
		}
		if !tt.noDeploy && !strings.Contains(out.String(), "预检未完成") {
			t.Errorf("missing blocked preview: %s", &out)
		}
		if tt.json && !tt.noDeploy {
			var doc struct{ Result []domainTaskResult }
			if err := json.Unmarshal([]byte(out.String()), &doc); err != nil || len(doc.Result) != len(tasks) ||
				doc.Result[0].State != "planned" || doc.Result[2].State != "not_started" {
				t.Fatalf("unexpected preview receipts: %s", &out)
			}
		}
	}
}

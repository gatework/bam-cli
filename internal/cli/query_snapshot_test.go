package cli_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam-cli/operator"
	op "github.com/gatework/netops/v2/operator"
)

func TestOfflineMissRefreshesOriginalScope(t *testing.T) {
	var requests atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/api/v2/configurations/1/servers":
			send(t, w, resourcePage())
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "/api/v2/zones":
			send(t, w, resourcePage(`{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`))
		case "/api/v2/zones/43/resourceRecords":
			send(t, w, resourcePage(`{"id":101,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.10"}`))
		default:
			send(t, w, resourcePage())
		}
	})
	for _, tc := range []struct {
		query, other []string
		refresh      string
	}{
		{[]string{"bdds", "--detail"}, []string{"bdds"}, "bam.bdds.refresh"},
		{[]string{"dns", "record", "list", "app.example.test", "--zone", "example.test", "--detail"},
			[]string{"dns", "record", "list", "--zone", "example.test", "--detail"}, "bam.dns.record.list.refresh"},
		{[]string{"dns", "record", "list", "app.example.test"}, []string{"dns", "record", "list", "another.example.test"}, "bam.dns.record.list.refresh"},
		{[]string{"dns", "app.example.test", "--view", "10"}, []string{"dns", "lookup", "app.example.test", "--view", "11"}, "bam.dns.lookup.refresh"},
	} {
		t.Run(strings.Join(tc.query, " "), func(t *testing.T) {
			before := requests.Load()
			offline := slices.Concat(tc.query, []string{"--json", "--offline"})
			code, out, diag := invokeNative(t, path, offline...)
			var miss struct {
				Actions []struct {
					Operation string
					CLI       []string
				} `json:"next_actions"`
			}
			if code != 1 || requests.Load() != before || json.Unmarshal([]byte(out), &miss) != nil || len(miss.Actions) != 1 || miss.Actions[0].Operation != tc.refresh {
				t.Fatalf("offline miss: %d %s %s", code, out, diag)
			}
			args := miss.Actions[0].CLI
			if len(args) == 0 || args[0] != "bam" || slices.Contains(args, "--offline") || slices.Contains(args, "--live") {
				t.Fatalf("invalid suggested command: %q", args)
			}
			code, out, diag = invokeNative(t, path, args[1:]...)
			after := requests.Load()
			if code != 0 || after <= before || evidenceSource(t, out) != "collected" {
				t.Fatalf("refresh %q: %d %s %s", args, code, out, diag)
			}
			code, out, diag = invokeNative(t, path, offline...)
			if code != 0 || requests.Load() != after || evidenceSource(t, out) != "stored" {
				t.Fatalf("replay %q: %d %s %s", offline, code, out, diag)
			}
			code, out, diag = invokeNative(t, path, slices.Concat(tc.other, []string{"--json", "--offline"})...)
			if code != 1 || requests.Load() != after || !strings.Contains(out, "not_collected") {
				t.Fatalf("cross-scope lookup %q: %d %s %s", tc.other, code, out, diag)
			}
		})
	}
}

func TestLinkedReadNeedsExplicitRefreshAndNeverFallsBack(t *testing.T) {
	var requests atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			send(t, w, resourcePage())
			return
		}
		w.WriteHeader(http.StatusForbidden)
	})
	t.Setenv("BAM_CONFIG", path)
	reg, err := op.NewRegistry(operator.OperationsForEnvironment("default", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, status string
		calls      int32
	}{
		{"bam.bdds", "partial", 0},
		{"bam.bdds.refresh", "ok", 1},
		{"bam.bdds", "ok", 1},
		{"bam.bdds.refresh", "failed", 2},
		{"bam.bdds", "ok", 2},
	} {
		doc, err := reg.Call(t.Context(), tc.id, map[string]any{"detail": true}, op.Grants{"collect": true})
		if err != nil || doc["status"] != tc.status || requests.Load() != tc.calls {
			t.Fatalf("%s expected %d requests and %s, got %d %v %v", tc.id, tc.calls, tc.status, requests.Load(), doc, err)
		}
	}
	t.Setenv("BAM_BEARER_TOKEN", "")
	if code, out, diag := invokeNative(t, path, "bdds", "--json", "--detail"); code == 0 || evidenceSource(t, out) == "stored" {
		t.Fatalf("live query fell back to old data: %s %s", out, diag)
	}
	if code, out, diag := invokeNative(t, path, "bdds", "--offline", "--json", "--detail"); code != 0 || evidenceSource(t, out) != "stored" {
		t.Fatalf("offline query required authentication: %s %s", out, diag)
	}
}

func evidenceSource(t *testing.T, raw string) string {
	t.Helper()
	var doc struct {
		Schema   string
		Evidence json.RawMessage
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc.Schema != "gatework.operation.v2" {
		t.Fatalf("invalid operation JSON: %v", err)
	}
	if string(doc.Evidence) == "[]" {
		return ""
	}
	var source struct{ Source string }
	if err := json.Unmarshal(doc.Evidence, &source); err != nil {
		t.Fatalf("invalid evidence: %v", err)
	}
	return source.Source
}

func hasView(t *testing.T, raw string, id int) bool {
	t.Helper()
	var doc struct {
		Result []struct {
			ID int `json:"view_id"`
		}
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for _, item := range doc.Result {
		if item.ID == id {
			return true
		}
	}
	return false
}

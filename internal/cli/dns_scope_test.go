package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

type scopeBAM struct {
	requests, viewReads, discovery, writes atomic.Int64
}

func mockDNSScope(t *testing.T, lastViewConfiguration int) (string, *scopeBAM) {
	t.Helper()
	bam := new(scopeBAM)
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		bam.requests.Add(1)
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/")
		if r.Method != http.MethodGet {
			bam.writes.Add(1)
			w.WriteHeader(http.StatusConflict)
			return
		}
		const empty = `{"count":0,"data":[]}`
		switch {
		case parts[0] == "views" && len(parts) == 2:
			bam.viewReads.Add(1)
			configuration := 1
			if parts[1] == "14" {
				configuration = lastViewConfiguration
			}
			send(t, w, fmt.Sprintf(`{"type":"View","id":%s,"configuration":{"id":%d}}`, parts[1], configuration))
		case r.URL.Path == "/api/v2/zones":
			filter := r.URL.Query().Get("filter")
			if !strings.Contains(filter, `absoluteName:eq("example.test")`) {
				send(t, w, empty)
				return
			}
			_, value, _ := strings.Cut(filter, "view.id:eq(")
			value, _, _ = strings.Cut(value, ")")
			view, err := strconv.Atoi(value)
			if err != nil || view < 10 || view > 14 {
				t.Errorf("unexpected zone scope in %q", filter)
			}
			send(t, w, fmt.Sprintf(`{"count":1,"data":[{"id":%d,"type":"Zone","name":"example","absoluteName":"example.test","view":{"id":%d}}]}`, 100+view, view))
		case parts[0] == "zones" && len(parts) == 3 && parts[2] == "resourceRecords":
			send(t, w, `{"count":1,"data":[{"id":900,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.1"}]}`)
		case r.URL.Path == "/api/v2/views/10/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case r.URL.Path == "/api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface"}]}`)
		case r.URL.Path == "/api/v2/interfaces/101", r.URL.Path == "/api/v2/interfaces/102":
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`, parts[1]))
		case r.URL.Path == "/api/v2/interfaces/103":
			bam.discovery.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/v2/servers/200":
			send(t, w, `{"id":200,"type":"Server","name":"resolver-a","configuration":{"id":1}}`)
		case r.URL.Path == "/api/v2/addresses", strings.HasSuffix(r.URL.Path, "/deploymentOptions"), strings.HasSuffix(r.URL.Path, "/deploymentRoles"):
			send(t, w, empty)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	config := fmt.Sprintf(`bam: {url: %s, configuration_id: 1, ca_file: server.pem, username: operator}
dns:
  default_view: 10
  view_groups: {default: [13, 10, 12, 11, 14], one: [12], '7': [11]}
  forward_profiles: {local: {primary: 102}, global: {primary: 103}}
`, endpoint)
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, bam
}

func TestDailyDNSScope(t *testing.T) {
	path, _ := mockDNSScope(t, 1)
	for _, tt := range []struct {
		name  string
		flags []string
		want  []int64
	}{
		{"default", nil, []int64{13, 10, 12, 11, 14}},
		{"view", []string{"--view=11"}, []int64{11}},
		{"named group", []string{"--view-group=one"}, []int64{12}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, args := range [][]string{
				{"dns", "lookup", "app.example.test"},
				{"dns", "app.example.test", "192.0.2.2"},
				{"dns-forward", "new.example.test"},
			} {
				code, out, errText := invoke(t, path, append(args, tt.flags...)...)
				if code != 0 {
					t.Fatalf("%v %v: exit %d, %s %s", args, tt.flags, code, out, errText)
				}
				var views []int64
				if args[0] == "dns" && args[1] == "lookup" {
					var rows []struct {
						ViewID int64 `json:"view_id"`
					}
					if err := json.Unmarshal([]byte(out), &rows); err != nil {
						t.Fatal(err)
					}
					for _, row := range rows {
						views = append(views, row.ViewID)
					}
				} else {
					var result struct {
						Views []int64 `json:"view_ids"`
						Steps []struct {
							ViewID int64 `json:"view_id"`
						} `json:"steps"`
					}
					if err := json.Unmarshal([]byte(out), &result); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(result.Views, tt.want) {
						t.Fatalf("%v: reported views %v, want %v", args, result.Views, tt.want)
					}
					for _, step := range result.Steps {
						views = append(views, step.ViewID)
					}
					views = slices.Compact(views)
				}
				if !slices.Equal(views, tt.want) {
					t.Fatalf("%v: got views %v, want %v", args, views, tt.want)
				}
			}
		})
	}
}

func TestDailyDNSQueryHasStableShape(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	for _, tt := range []struct {
		args []string
		raw  bool
		want int64
	}{
		{[]string{"dns", "app.example.test"}, false, 5},
		{[]string{"dns", "app.example.test", "--view-group=one"}, false, 1},
		{[]string{"dns", "--view=12", "app.example.test"}, false, 1},
		{[]string{"dns", "record", "list", "app.example.test"}, true, 1},
	} {
		bam.viewReads.Store(0)
		code, out, errs := invoke(t, path, tt.args...)
		var rows []struct {
			ID     int64  `json:"id"`
			Kind   string `json:"type"`
			ViewID int64  `json:"view_id"`
		}
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatal(err)
		}
		if code != 0 || bam.viewReads.Load() != tt.want || int64(len(rows)) != tt.want {
			t.Fatalf("%v: exit %d, reads %d, %s %s", tt.args, code, bam.viewReads.Load(), out, errs)
		}
		for _, row := range rows {
			if (row.ID == 900 && row.Kind == "GenericRecord") != tt.raw || (row.ViewID > 0) == tt.raw {
				t.Fatalf("%v: unexpected row %+v", tt.args, row)
			}
		}
	}
}

func TestInvalidDNSScopeStopsBeforeBAM(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	t.Setenv("BAM_BEARER_TOKEN", "")
	t.Setenv("BAM_PASSWORD", "fixture-password")
	for _, flags := range [][]string{
		{"--view=0"}, {"--view=-1"}, {"--view-group="}, {"--view-group= "}, {"--view-group=unknown"},
		{"--view=0", "--view-group=production"}, {"--view=12", "--view-group="},
	} {
		for _, args := range [][]string{
			{"dns", "app.example.test"}, {"dns", "lookup", "app.example.test"},
			{"dns", "app.example.test", "192.0.2.2", "--apply"},
			{"dns-forward", "app.example.test", "--profile", "global"},
		} {
			code, out, errs := invoke(t, path, append(args, flags...)...)
			if code != 2 || out != "" || errs == "" || bam.requests.Load() != 0 {
				t.Fatalf("%v %v: exit %d, requests %d, %s %s", args, flags, code, bam.requests.Load(), out, errs)
			}
		}
	}
}

func TestDNSScopePreflightsLaterViewBeforeWrites(t *testing.T) {
	path, bam := mockDNSScope(t, 2)
	for _, args := range [][]string{{"dns", "app.example.test", "192.0.2.2"}, {"dns-forward", "new.example.test"}} {
		code, out, errs := invokeHuman(t, path, append(args, "--apply")...)
		if code != 1 || !strings.Contains(errs, "14") || !strings.Contains(errs, "Configuration") || bam.writes.Load() != 0 {
			t.Fatalf("%v: exit %d, writes %d, %s %s", args, code, bam.writes.Load(), out, errs)
		}
	}
}

func TestManifestDNSScopeIsolatedPerTask(t *testing.T) {
	path, bam := mockDNSScope(t, 1)
	var manifest strings.Builder
	manifest.WriteString("tasks:\n")
	invalid := []string{
		"view: 0", "view: -1", "view: null", "view: ''", "view: 12.7",
		"view_group: ''", "view_group: ' '", "view_group: null", "view_group: unknown", "view_group: 7",
		"view: 12, view_group: production", "view: null, view_group: one",
	}
	for _, fields := range invalid {
		fmt.Fprintf(&manifest, "  - {action: forward, name: bad.example.test, profile: global, %s}\n", fields)
		fmt.Fprintf(&manifest, "  - {action: record, name: bad.example.test, addresses: [192.0.2.2], %s}\n", fields)
	}
	manifest.WriteString("  - {action: record, name: app.example.test, view: 12, addresses: [192.0.2.2]}\n")
	file := filepath.Join(filepath.Dir(path), "tasks.yml")
	if err := os.WriteFile(file, []byte(manifest.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invoke(t, path, "batch", "-f", file)
	var rows []struct {
		State  string `json:"state"`
		Result struct {
			Views []int64 `json:"view_ids"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	if code != 1 || len(rows) != 2*len(invalid)+1 || bam.viewReads.Load() != 1 || bam.discovery.Load() != 0 || bam.writes.Load() != 0 {
		t.Fatalf("exit %d, views %d, discovery %d, writes %d, %s %s", code, bam.viewReads.Load(), bam.discovery.Load(), bam.writes.Load(), out, errs)
	}
	for i, row := range rows[:len(rows)-1] {
		if row.State != "invalid" {
			t.Fatalf("task %d: state %q", i+1, row.State)
		}
	}
	if last := rows[len(rows)-1]; last.State != "planned" || !slices.Equal(last.Result.Views, []int64{12}) {
		t.Fatalf("valid task: %+v", last)
	}
}

func TestManifestDNSScopeUsesDailyDefaults(t *testing.T) {
	path, _ := mockDNSScope(t, 1)
	file := filepath.Join(filepath.Dir(path), "tasks.yml")
	const manifest = `tasks:
  - {action: record, name: app.example.test, addresses: [192.0.2.2]}
  - {action: forward, name: new.example.test}
  - {action: forward, name: other.example.test, view_group: '7'}
`
	if err := os.WriteFile(file, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invoke(t, path, "batch", "-f", file)
	if code != 0 {
		t.Fatalf("exit %d, %s %s", code, out, errs)
	}
	var rows []struct {
		Result struct {
			Views []int64 `json:"view_ids"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	defaults := []int64{13, 10, 12, 11, 14}
	if len(rows) != 3 || !slices.Equal(rows[0].Result.Views, defaults) || !slices.Equal(rows[1].Result.Views, defaults) ||
		!slices.Equal(rows[2].Result.Views, []int64{11}) {
		t.Fatalf("unexpected manifest views: %s", out)
	}
}

func TestMultiViewInterruptedReadback(t *testing.T) {
	path, api := mockDNSScope(t, 1)
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	code, out, diag := invoke(t, path, "dns", "app.example.test", "192.0.2.2", "--apply")
	var reply struct {
		ID string `json:"execution_id"`
	}
	if code == 0 || api.writes.Load() == 0 || json.Unmarshal([]byte(out), &reply) != nil || reply.ID == "" {
		t.Fatalf("missing failed receipt: writes=%d %s %s", api.writes.Load(), out, diag)
	}
	calls := api.requests.Load()
	code, out, diag = invoke(t, path, "receipt", reply.ID)
	if code != 0 || !strings.Contains(out, reply.ID) || !strings.Contains(out, "rejected") || api.requests.Load() != calls {
		t.Fatalf("cannot verify offline: %s %s", out, diag)
	}
	code, out, diag = invokeHuman(t, path, "receipt")
	if code != 0 || !strings.Contains(out, reply.ID) || !strings.Contains(out, "已拒绝") || api.requests.Load() != calls {
		t.Fatalf("missing local list: %d %s %s", code, out, diag)
	}
	code, out, diag = invokeNative(t, path, "receipt", "not-an-id")
	if code != 2 || api.requests.Load() != calls {
		t.Fatalf("invalid ID: %d %s %s", code, out, diag)
	}
}

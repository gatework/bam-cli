package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReplacementApprovalBindsScopeAndValues(t *testing.T) {
	path, api := mockDNSScope(t, 1)
	base := []string{"dns", "app.example.test", "192.0.2.2", "--view=12", "--replace", "--apply"}
	approved := confirmed(t, path, base...)
	digest := approved[len(approved)-1]
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"missing", base, 2},
		{"short", append(slices.Clone(base), "--confirm", digest[:8]), 2},
		{"new value", slices.Replace(slices.Clone(approved), 2, 3, "192.0.2.3"), 1},
		{"new view", slices.Replace(slices.Clone(approved), 3, 4, "--view=13"), 1},
		{"new deployment", append(slices.Clone(approved), "--deploy"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, diag := invoke(t, path, tc.args...)
			if code != tc.want || api.writes.Load() != 0 {
				t.Fatalf("exit %d, writes %d, %s %s", code, api.writes.Load(), out, diag)
			}
		})
	}
}

func TestDeleteApprovalBindsLiveRecordContents(t *testing.T) {
	var value, writes atomic.Int64
	value.Store(1)
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		const record = `{"id":51,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.%d","view":{"id":10},"_links":{"up":{"href":"/api/v2/zones/90"}}}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			send(t, w, resourcePage(`{"id":90,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`))
		case "GET /api/v2/zones/90/resourceRecords":
			send(t, w, resourcePage(fmt.Sprintf(record, value.Load())))
		case "GET /api/v2/resourceRecords/51":
			send(t, w, fmt.Sprintf(record, 3))
		case "DELETE /api/v2/resourceRecords/51":
			writes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	args := []string{"dns", "record", "delete", "51", "--zone", "example.test", "--apply"}
	original := confirmed(t, path, args...)
	value.Store(2)
	updated := confirmed(t, path, args...)
	if slices.Equal(original, updated) {
		t.Fatal("changed A value did not invalidate approval")
	}
	for _, approval := range [][]string{original, updated} {
		code, out, diag := invoke(t, path, approval...)
		if code != 1 || writes.Load() != 0 {
			t.Fatalf("exit %d, writes %d, %s %s", code, writes.Load(), out, diag)
		}
	}
}

func TestBatchApplyRejectsInvalidTailBeforeWriting(t *testing.T) {
	path, api := mockDNSScope(t, 2)
	for _, tc := range []struct {
		name, command, file string
		code                int
	}{
		{"malformed last record", "dns", "app.example.test 192.0.2.2\napp.example.test 192.0.2.999\n", 2},
		{"injected flag", "dns", "app.example.test 192.0.2.2\napp.example.test --apply\n", 2},
		{"foreign last view", "batch", `tasks:
  - {action: record, name: app.example.test, addresses: [192.0.2.2], view: 12}
  - {action: record, name: app.example.test, addresses: [192.0.2.3], view: 14}
`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "input")
			if err := os.WriteFile(file, []byte(tc.file), 0600); err != nil {
				t.Fatal(err)
			}
			before := api.requests.Load()
			code, out, diag := invoke(t, path, tc.command, "--apply", "-f", file)
			if code != tc.code || api.writes.Load() != 0 || tc.code == 2 && api.requests.Load() != before {
				t.Fatalf("exit %d, %d writes, %s %s", code, api.writes.Load(), out, diag)
			}
		})
	}
}

func TestDNSFileUsesOneApprovalForTheOrderedBatch(t *testing.T) {
	path, api := mockDNSScope(t, 1)
	file := filepath.Join(t.TempDir(), "records")
	lines := []string{"app.example.test 192.0.2.2", "app.example.test 192.0.2.3"}
	save := func() {
		t.Helper()
		if err := os.WriteFile(file, []byte("# records\n"+strings.Join(lines, "\n")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	args := []string{"dns", "-f", file, "--replace", "--view=12"}
	code, out, diag := invoke(t, path, args...)
	var rows []struct {
		Digest string `json:"plan_digest"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 || len(rows[0].Digest) != 64 || rows[0].Digest != rows[1].Digest {
		t.Fatalf("exit %d, %s %s", code, out, diag)
	}
	slices.Reverse(lines)
	save()
	code, out, diag = invoke(t, path, append(args, "--apply", "--confirm", rows[0].Digest)...)
	if code != 1 || api.writes.Load() != 0 {
		t.Fatalf("exit %d, %d writes, %s %s", code, api.writes.Load(), out, diag)
	}
}

func TestHostReplacementStopsIfNewAddressAppears(t *testing.T) {
	const host = `{"id":51,"type":"HostRecord","absoluteName":"app.example.test","view":{"id":10},"reverseRecord":true,"_links":{"up":{"href":"/api/v2/zones/90"}}}`
	var reads, writes atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
				send(t, w, resourcePage(`{"id":90,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`))
			} else {
				send(t, w, resourcePage())
			}
		case "GET /api/v2/zones/90/deploymentRoles":
			send(t, w, resourcePage())
		case "GET /api/v2/zones/90/resourceRecords":
			send(t, w, resourcePage(host))
		case "GET /api/v2/resourceRecords/51":
			send(t, w, host)
		case "GET /api/v2/resourceRecords/51/addresses":
			addresses := []string{`{"id":83,"type":"IPv4Address","address":"192.0.2.1"}`, `{"id":84,"type":"IPv4Address","address":"192.0.2.2"}`}
			if reads.Add(1) > 2 {
				addresses = append(addresses, `{"id":85,"type":"IPv6Address","address":"2001:db8::1"}`)
			}
			send(t, w, resourcePage(addresses...))
		case "PUT /api/v2/resourceRecords/51":
			writes.Add(1)
			send(t, w, host)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	args := confirmed(t, path, "dns", "app.example.test", "192.0.2.2", "--replace", "--apply")
	code, out, diag := invoke(t, path, args...)
	if code != 1 || reads.Load() != 3 || writes.Load() != 0 || !strings.Contains(out, `"state":"not_started"`) {
		t.Fatalf("exit %d, %d reads, %d writes, %s %s", code, reads.Load(), writes.Load(), out, diag)
	}
}

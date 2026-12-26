package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// A second, valid response can still be outside the plan the operator reviewed.
func TestBatchRejectsDriftBeforeOrdinaryCreation(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		changeZone, changeServer, partial bool
	}{
		{name: "parent zone changed", changeZone: true},
		{name: "deployment destination changed", changeServer: true},
		{name: "partial response looks like an empty zone", partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var zoneReads, posts atomic.Int64
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v2/views/10":
					send(t, w, `{"type":"View","id":10,"configuration":{"id":1}}`)
				case "GET /api/v2/zones":
					if !strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
						send(t, w, resourcePage())
						return
					}
					id := 43
					if zoneReads.Add(1) > 1 && tc.changeZone {
						id++
					}
					send(t, w, resourcePage(fmt.Sprintf(`{"id":%d,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`, id)))
				case "GET /api/v2/zones/43/deploymentRoles", "GET /api/v2/zones/44/deploymentRoles", "GET /api/v2/addresses":
					send(t, w, resourcePage())
				case "GET /api/v2/zones/43/resourceRecords", "GET /api/v2/zones/44/resourceRecords":
					if tc.partial {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusPartialContent)
					}
					send(t, w, resourcePage())
				case "GET /api/v2/views/10/deploymentRoles":
					send(t, w, resourcePage(`{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}`))
				case "GET /api/v2/deploymentRoles/70/interfaces":
					send(t, w, resourcePage(`{"id":101,"type":"NetworkInterface"}`))
				case "GET /api/v2/interfaces/101":
					id := 200
					if zoneReads.Load() > 1 && tc.changeServer {
						id++
					}
					send(t, w, fmt.Sprintf(`{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":%d}}`, id))
				case "GET /api/v2/servers/200", "GET /api/v2/servers/201":
					send(t, w, fmt.Sprintf(`{"id":%s,"type":"Server","configuration":{"id":1}}`, strings.TrimPrefix(r.URL.Path, "/api/v2/servers/")))
				default:
					if r.Method != http.MethodGet {
						posts.Add(1)
						w.WriteHeader(http.StatusConflict)
						return
					}
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			file := filepath.Join(t.TempDir(), "records.txt")
			if err := os.WriteFile(file, []byte("app.example.test 192.0.2.2\n"), 0600); err != nil {
				t.Fatal(err)
			}
			code, out, diag := invoke(t, path, "dns", "--view=10", "-f", file, "--apply", "--deploy")
			var rows []struct{ State, Error string }
			if code != 1 || posts.Load() != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || rows[0].Error == "" {
				t.Fatalf("exit %d writes %d, %s %s", code, posts.Load(), out, diag)
			}
		})
	}
}

func TestBatchOverlapFailsBeforeFirstWrite(t *testing.T) {
	path, api := mockDNSScope(t, 1)
	file := filepath.Join(t.TempDir(), "tasks.yml")
	const manifest = `tasks:
  - {action: record, name: APP.example.test., view: 12, addresses: [192.0.2.2]}
  - {action: record, name: app.example.test, view: 12, addresses: [192.0.2.3]}
`
	if err := os.WriteFile(file, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, diag := invoke(t, path, "batch", "-f", file)
	var rows []struct {
		ConflictsWith int `json:"conflicts_with"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 || rows[1].ConflictsWith != 1 {
		t.Fatalf("preview exit %d, %s %s", code, out, diag)
	}
	code, out, diag = invoke(t, path, "batch", "-f", file, "--apply")
	if code != 1 || api.writes.Load() != 0 {
		t.Fatalf("exit %d, writes %d, %s %s", code, api.writes.Load(), out, diag)
	}
}

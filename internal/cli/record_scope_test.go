package cli_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDNSRecordWritesVerifyScopedIdentity(t *testing.T) {
	const zone = `{"id":90,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}`
	const record = `{"id":51,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.31","view":{"id":10},"_links":{"up":{"href":"/api/v2/zones/90"}}}`
	const put, remove = "PUT /resourceRecords/51", "DELETE /resourceRecords/51"
	raw := []string{"dns", "record", "update", "51", "--zone", "app.example.test", "--ttl", "600"}
	del := []string{"dns", "record", "delete", "51", "--zone", "app.example.test"}
	override := []string{"dns", "override", "set", "app.example.test", "--data", "192.0.2.32"}
	for _, tc := range []struct {
		name     string
		args     []string
		override map[string]string
		writes   []string
		state    string
	}{
		{"selected record", raw, nil, []string{put, "POST /servers/201/deployments DNS"}, "submitted"},
		{"foreign parent in preset list", override, map[string]string{"GET /zones/90/resourceRecords": resourcePage(strings.Replace(record, "/zones/90", "/zones/91", 1))}, nil, ""},
		{"other view before update", raw, map[string]string{"GET /resourceRecords/51": strings.Replace(record, `"view":{"id":10}`, `"view":{"id":11}`, 1)}, nil, "not_started"},
		{"renamed before delete", del, map[string]string{"GET /resourceRecords/51": strings.Replace(record, "app.example.test", "other.example.test", 1)}, nil, "not_started"},
		{"changed generic type before preset", override, map[string]string{"GET /resourceRecords/51": strings.Replace(record, `"recordType":"A"`, `"recordType":"TXT"`, 1)}, nil, "not_started"},
		{"foreign parent in update receipt", raw, map[string]string{put: strings.Replace(record, "/zones/90", "/zones/91", 1)}, []string{put}, "unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interfaces := resourcePage(`{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`)
			responses := map[string]string{
				"GET /zones": resourcePage(zone), "GET /zones/90/resourceRecords": resourcePage(record),
				"GET /zones/90/deploymentRoles":      resourcePage(`{"id":71,"type":"DNSDeploymentRole","roleType":"PRIMARY"}`),
				"GET /deploymentRoles/70/interfaces": interfaces, "GET /deploymentRoles/71/interfaces": interfaces,
				"GET /resourceRecords/51": record, put: record, remove: "",
			}
			maps.Copy(responses, tc.override)
			path, calls := mockDHCPTargets(t, responses, "")
			code, out, stderr := invoke(t, path, tc.args...)
			var result struct{ State string }
			if writes := writeCalls(calls()); (code == 0) != (tc.state == "submitted") || !slices.Equal(writes, tc.writes) ||
				tc.state != "" && (json.Unmarshal([]byte(out), &result) != nil || result.State != tc.state) {
				t.Errorf("exit %d, writes %v, result %s, stderr %s", code, writes, out, stderr)
			}
		})
	}
}

func TestScopedHostMetadataUpdatePreservesAllLinks(t *testing.T) {
	const host = `{"id":51,"type":"HostRecord","absoluteName":"app.example.test","view":{"id":10},"reverseRecord":true,"extra":"keep","_links":{"up":{"href":"/api/v2/zones/90"}}}`
	var writes atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			send(t, w, resourcePage(`{"id":90,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`))
		case "GET /api/v2/zones/90/resourceRecords":
			send(t, w, resourcePage(host))
		case "GET /api/v2/resourceRecords/51":
			send(t, w, host)
		case "GET /api/v2/resourceRecords/51/addresses":
			send(t, w, resourcePage(`{"id":84,"type":"IPv4Address"}`, `{"id":86,"type":"IPv6Address"}`))
		case "PUT /api/v2/resourceRecords/51":
			writes.Add(1)
			data := readObject(t, r)
			if string(data["addresses"]) != `[{"id":84,"type":"IPv4Address"},{"id":86,"type":"IPv6Address"}]` ||
				string(data["reverseRecord"]) != "true" || string(data["extra"]) != `"keep"` ||
				string(data["ttl"]) != "600" || data["_links"] != nil {
				t.Errorf("incomplete Host replacement: %s", data)
			}
			data["absoluteName"] = json.RawMessage(`"APP.Example.Test."`)
			sendObject(t, w, data)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, stderr := invoke(t, path, "dns", "record", "update", "51", "--zone", "example.test", "--ttl", "600", "--no-deploy")
	if code != 0 || writes.Load() != 1 || !strings.Contains(out, `"state":"complete"`) {
		t.Errorf("exit %d, writes %d, result %s, stderr %s", code, writes.Load(), out, stderr)
	}
}

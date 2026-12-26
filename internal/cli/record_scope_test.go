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
	updated := strings.Replace(record, `"id":51`, `"id":51,"ttl":600`, 1)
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
		{"value changed before update", []string{"dns", "record", "update", "51", "--zone", "app.example.test", "--data", "192.0.2.32"}, map[string]string{"GET /resourceRecords/51": strings.Replace(record, "192.0.2.31", "192.0.2.30", 1)}, nil, "not_started"},
		{"renamed before delete", del, map[string]string{"GET /resourceRecords/51": strings.Replace(record, "app.example.test", "other.example.test", 1)}, nil, "not_started"},
		{"changed generic type before preset", override, map[string]string{"GET /resourceRecords/51": strings.Replace(record, `"recordType":"A"`, `"recordType":"TXT"`, 1)}, nil, "not_started"},
		{"missing explicit TTL in update receipt", raw, map[string]string{put: record}, []string{put}, "unconfirmed"},
		{"wrong value in update receipt", raw, map[string]string{put: strings.Replace(updated, ".31", ".32", 1)}, []string{put}, "unconfirmed"},
		{"wrong TTL in update receipt", raw, map[string]string{put: strings.Replace(record, `"id":51`, `"id":51,"ttl":601`, 1)}, []string{put}, "unconfirmed"},
		{"foreign parent in update receipt", raw, map[string]string{put: strings.Replace(record, "/zones/90", "/zones/91", 1)}, []string{put}, "unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			interfaces := resourcePage(`{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`)
			responses := map[string]string{
				"GET /zones": resourcePage(zone), "GET /zones/90/resourceRecords": resourcePage(record),
				"GET /zones/90/deploymentRoles":      resourcePage(`{"id":71,"type":"DNSDeploymentRole","roleType":"PRIMARY"}`),
				"GET /deploymentRoles/70/interfaces": interfaces, "GET /deploymentRoles/71/interfaces": interfaces,
				"GET /resourceRecords/51": record, put: updated, remove: "",
			}
			maps.Copy(responses, tc.override)
			path, calls := mockDHCPTargets(t, responses, "")
			args := append(slices.Clone(tc.args), "--apply", "--deploy")
			if args[2] == "delete" || tc.state != "" && slices.Contains(args, "--data") {
				args = confirmed(t, path, args...)
			}
			code, out, stderr := invoke(t, path, args...)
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
	code, out, stderr := invoke(t, path, "dns", "record", "update", "51", "--zone", "example.test", "--ttl", "600", "--apply")
	if code != 0 || writes.Load() != 1 || !strings.Contains(out, `"state":"complete"`) {
		t.Errorf("exit %d, writes %d, result %s, stderr %s", code, writes.Load(), out, stderr)
	}
}

func TestDNSReplacementVerifiesNewDataBeforeRemovingOld(t *testing.T) {
	const zone = `{"id":90,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}`
	const old = `{"id":51,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.31","ttl":300}`
	const created = `{"id":52,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.32","ttl":300}`
	const post = "POST /zones/90/resourceRecords"
	for _, tc := range []struct{ name, receipt string }{
		{"wrong address", strings.Replace(created, ".32", ".33", 1)},
		{"wrong generic type", strings.Replace(created, `"A"`, `"TXT"`, 1)},
		{"wrong TTL", strings.Replace(created, "300", "30", 1)},
		{"wrong view", strings.Replace(created, `"id":52`, `"id":52,"view":{"id":11}`, 1)},
		{"wrong parent", strings.Replace(created, `"id":52`, `"id":52,"_links":{"up":{"href":"/api/v2/zones/91"}}`, 1)},
		{"missing address", strings.Replace(created, `"rdata":"192.0.2.32",`, "", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockDHCPTargets(t, map[string]string{
				"GET /zones": resourcePage(zone), "GET /zones/90/resourceRecords": resourcePage(old),
				"GET /zones/90/deploymentRoles": resourcePage(), "GET /resourceRecords/51": old,
				"DELETE /resourceRecords/51": "", post: tc.receipt,
			}, "")
			args := confirmed(t, path, "dns", "app.example.test", "192.0.2.32", "--view=10", "--replace", "--apply", "--deploy")
			code, out, diag := invoke(t, path, args...)
			var result struct {
				State string
				Steps []struct {
					State  string
					Result struct{ ID int64 }
				}
			}
			if writes := writeCalls(calls()); code != 1 || !slices.Equal(writes, []string{post}) ||
				json.Unmarshal([]byte(out), &result) != nil || result.State != "unconfirmed" || len(result.Steps) != 2 ||
				result.Steps[0].Result.ID != 52 || result.Steps[1].State != "not_started" {
				t.Fatalf("exit %d writes %v, %s %s", code, writes, out, diag)
			}
		})
	}
}

func TestDNSRecordGetChecksReturnedDocument(t *testing.T) {
	const record = `{"id":51,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.31","view":{"id":10}}`
	path, _ := mockDHCPTargets(t, map[string]string{
		"GET /zones":                    resourcePage(`{"id":90,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}`),
		"GET /zones/90/resourceRecords": resourcePage(record),
		"GET /resourceRecords/51":       strings.Replace(record, `"id":10`, `"id":11`, 1),
	}, "")
	code, out, diag := invoke(t, path, "dns", "record", "get", "51", "--zone", "app.example.test")
	if code != 1 || strings.Contains(out+diag, "192.0.2.31") {
		t.Fatalf("exit %d, %s %s", code, out, diag)
	}
}

func TestHostDeleteBindsEveryAddressToApproval(t *testing.T) {
	const host = `{"id":51,"type":"HostRecord","absoluteName":"app.example.test","view":{"id":10},"reverseRecord":true}`
	for _, tc := range []struct {
		after int64
		name  string
	}{{1, "after preview"}, {2, "before delete"}, {3, "stable"}} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, writes atomic.Int64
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
					const v4 = `{"id":11,"type":"IPv4Address","address":"192.0.2.2"}`
					if reads.Add(1) > tc.after {
						send(t, w, resourcePage(v4, `{"id":12,"type":"IPv6Address","address":"2001:db8::1"}`))
						return
					}
					send(t, w, resourcePage(v4))
				case "DELETE /api/v2/resourceRecords/51":
					writes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			args := confirmed(t, path, "dns", "record", "delete", "51", "--zone", "example.test", "--apply")
			code, out, diag := invoke(t, path, args...)
			if tc.after == 3 && (code != 0 || writes.Load() != 1) ||
				tc.after < 3 && (code != 1 || writes.Load() != 0) {
				t.Fatalf("exit %d, reads %d, writes %d, %s %s", code, reads.Load(), writes.Load(), out, diag)
			}
		})
	}
}

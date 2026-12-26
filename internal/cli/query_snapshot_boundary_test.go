package cli_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam-cli/operator"
	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/bootstrap"
	op "github.com/gatework/netops/operator"
	"github.com/gatework/netops/store/environment"
)

func TestOfflineReadsRejectMisplacedEnvironment(t *testing.T) {
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	t.Setenv("GATEWORK_CONFIG_HOME", t.TempDir())
	t.Setenv("GATEWORK_ENVIRONMENT", "default")
	root := (bootstrap.Env{Environ: bootstrap.Environ(os.Environ())}).DataRoot()
	var requests atomic.Int32
	path, server := mockBAM(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		send(t, w, resourcePage(`{"id":1,"type":"Server","name":"private-bdds","profile":"BLUECAT_CORE","configuration":{"id":1}}`))
	})
	if code, out, diag := invokeNative(t, path, "bdds", "--json"); code != 0 || !strings.Contains(out, "private-bdds") {
		t.Fatalf("collect: %d %s %s", code, out, diag)
	}
	src, err := environment.Path(root, "default")
	if err != nil {
		t.Fatal(err)
	}
	const subject = "192.0.2.13"
	_, err = registration.Save(t.Context(), src, "default", registration.Lookup{
		Server: server, ConfigurationID: 1, Subject: subject, ObservedAt: time.Now(),
		Addresses: []registration.Address{{Address: subject, Name: "private-ip", State: "STATIC"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dest, err := environment.Path(root, "lab")
	if err != nil {
		t.Fatal(err)
	}
	if err := environment.Export(t.Context(), src, dest, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lab := filepath.Join(t.TempDir(), "lab.yml")
	if err := os.WriteFile(lab, append(data, []byte("environment: lab\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BAM_CONFIG", lab)
	reg, err := op.NewRegistry(operator.OperationsForEnvironment("lab", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		args map[string]any
	}{
		{"bam.bdds", nil},
		{"bam.ip", map[string]any{"target": subject}},
	} {
		doc, err := reg.Call(t.Context(), tc.id, tc.args, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(doc)
		if err != nil || doc["status"] == "ok" || strings.Contains(string(body), "private-") || strings.Contains(string(body), ".refresh") || requests.Load() != 1 {
			t.Errorf("%s returned evidence from another environment: %s %v", tc.id, body, err)
		}
	}
}

func TestQueryScopeRespectsExactViewGroupNames(t *testing.T) {
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	var requests atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "/api/v2/zones":
			send(t, w, resourcePage(`{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`))
		default:
			send(t, w, resourcePage())
		}
	})
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(body), "site: [10, 11, 12, 13, 14]", `site: [10], "site ": [11]`, 1)
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	if code, out, diag := invokeNative(t, path, "dns", "app.example.test", "--json", "--view-group", "site"); code != 0 || !strings.Contains(out, `"view_id": 10`) {
		t.Fatalf("collect: %d %s %s", code, out, diag)
	}
	before := requests.Load()
	if code, out, diag := invokeNative(t, path, "dns", "app.example.test", "--json", "--view-group", "site ", "--offline"); code == 0 || requests.Load() != before || strings.Contains(out, `"view_id": 10`) {
		t.Fatalf("cross-group replay: %d %s %s", code, out, diag)
	}
}

func TestMismatchedMACDoesNotReplaceCompletedLookup(t *testing.T) {
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	const target = "02:00:00:00:00:20"
	const parent = `{"id":9,"type":"MACAddress","address":"02-00-00-00-00-20"}`
	const historical = `{"id":1,"type":"IPv4Address","address":"192.0.2.1","state":"DHCP_FREE"}`
	const current = `{"id":2,"type":"IPv4Address","address":"192.0.2.2","state":"DHCP_RESERVED","macAddress":`
	var association atomic.Value
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/configurations/1/macAddresses":
			send(t, w, resourcePage(parent))
		case "/api/v2/macAddresses/9/addresses":
			send(t, w, resourcePage(historical, current+association.Load().(string)+"}"))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, args := range [][]string{{"ip", target}, {"ipam", "address", "list", "--mac", target}} {
		association.Store(`{"id":9}`)
		code, full, diag := invoke(t, path, args...)
		if code != 0 || !strings.Contains(full, "DHCP_FREE") || !strings.Contains(full, "DHCP_RESERVED") {
			t.Fatalf("collect %q: %d %s %s", args, code, full, diag)
		}
		if args[0] == "ip" && strings.Count(full, target) != 3 {
			t.Fatalf("missing subject MAC on an abbreviated address link: %s", full)
		}
		for _, invalid := range []string{`{"id":8}`, `{"id":9,"address":"02-00-00-00-00-21"}`, `{"configuration":{"id":2}}`, `{"type":"Other"}`} {
			association.Store(invalid)
			code, out, diag := invoke(t, path, args...)
			if code == 0 || strings.Contains(out, "DHCP_RESERVED") {
				t.Errorf("wrong association %q: %d %s %s", args, code, out, diag)
			}
		}
		code, stored, diag := invoke(t, path, slices.Concat(args, []string{"--offline"})...)
		if code != 0 || !strings.Contains(stored, "DHCP_FREE") || !strings.Contains(stored, "DHCP_RESERVED") || strings.Contains(stored, "00-21") || strings.Contains(stored, "00:21") {
			t.Errorf("lost completed lookup %q: %d %s %s", args, code, stored, diag)
		}
	}
}

func TestDNSQueriesRejectContradictoryScopeBeforePublication(t *testing.T) {
	const zone = `{"id":43,"type":"Zone","name":"example.test","absoluteName":"example.test","view":{"id":10},"configuration":{"id":1}}`
	const record = `{"id":101,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.10","view":{"id":10},"configuration":{"id":1},"_links":{"up":{"href":"/api/v2/zones/43"}}}`
	const config = `"configuration":{"id":1}`
	const otherConfig = `"configuration":{"id":2}`
	const otherView = `"view":{"id":11}`
	const view = `"view":{"id":10}`
	recordList := []string{"dns", "record", "list", "--zone", "example.test"}
	for _, tc := range []struct {
		name               string
		args               []string
		badZone, badRecord string
	}{
		{"foreign zone", []string{"dns", "zone", "get", "example.test"}, strings.Replace(zone, config, otherConfig, 1), record},
		{"wrong view in listing", []string{"dns", "zone", "list"}, strings.Replace(zone, view, otherView, 1), record},
		{"foreign zone in listing", []string{"dns", "zone", "list"}, strings.Replace(zone, config, otherConfig, 1), record},
		{"foreign zone in lookup", []string{"dns", "app.example.test"}, strings.Replace(zone, config, otherConfig, 1), record},
		{"foreign record", recordList, zone, strings.Replace(record, config, otherConfig, 1)},
		{"wrong view", recordList, zone, strings.Replace(record, view, otherView, 1)},
		{"wrong parent", recordList, zone, strings.Replace(record, "/zones/43", "/zones/44", 1)},
		{"wrong name", recordList, zone, strings.Replace(record, "app.example.test", "app.other.test", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
			var invalid atomic.Bool
			var requests atomic.Int32
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				z, rr := zone, record
				if invalid.Load() {
					z, rr = tc.badZone, tc.badRecord
				}
				switch r.URL.Path {
				case "/api/v2/views/10":
					send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
				case "/api/v2/zones", "/api/v2/views/10/zones":
					send(t, w, resourcePage(z))
				case "/api/v2/zones/43/resourceRecords":
					send(t, w, resourcePage(rr))
				default:
					send(t, w, resourcePage())
				}
			})
			args := slices.Concat(tc.args, []string{"--json"})
			code, ok, diag := invokeNative(t, path, args...)
			var doc struct {
				Evidence struct {
					ID string `json:"snapshot_id"`
				}
			}
			if code != 0 || json.Unmarshal([]byte(ok), &doc) != nil || doc.Evidence.ID == "" {
				t.Fatalf("collect: %d %s %s", code, ok, diag)
			}
			invalid.Store(true)
			if code, out, diag := invokeNative(t, path, args...); code == 0 || strings.Contains(out, `"source": "collected"`) {
				t.Errorf("unexpected success: %d %s %s", code, out, diag)
			}
			before := requests.Load()
			if code, out, diag := invokeNative(t, path, append(args, "--offline")...); code != 0 || requests.Load() != before || !strings.Contains(out, doc.Evidence.ID) {
				t.Errorf("lost previous snapshot: %d %s %s", code, out, diag)
			}
		})
	}
}

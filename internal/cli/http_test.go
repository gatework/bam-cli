package cli_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam-cli/internal/cli"
)

func mockBAM(t *testing.T, handler http.HandlerFunc) (string, string) {
	t.Helper()
	t.Setenv("BAM_PASSWORD", "")
	t.Setenv("BAM_API_TOKEN", "")
	t.Setenv("BAM_BEARER_TOKEN", "synthetic-token")
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "server.pem")
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(ca, pemData, 0o600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: server.pem}\ndns:\n  default_view: 10\n  view_groups: {site: [10, 11, 12, 13, 14]}\n  primary_interfaces: {10: 101, 11: 101, 12: 101, 13: 101, 14: 101}\ndhcp: {default_dns: [10.250.101.243]}\nipam: {protected_network_ids: [60]}\n", server.URL)
	path := filepath.Join(dir, "bam.yml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, server.URL
}

func invoke(t *testing.T, path string, args ...string) (int, string, string) {
	t.Helper()
	code, output, stderr := invokeHuman(t, path, append([]string{"--json"}, args...)...)
	if strings.TrimSpace(output) == "" {
		return code, output, stderr
	}
	var document struct {
		Schema      string
		Operation   string
		Version     int    `json:"result_version"`
		Request     string `json:"request_id"`
		Generated   time.Time
		Result      json.RawMessage
		Status      string
		Evidence    json.RawMessage
		Issues      []json.RawMessage
		NextActions []json.RawMessage `json:"next_actions"`
	}
	if err := json.Unmarshal([]byte(output), &document); err != nil || document.Schema != "gatework.operation.v2" || !strings.HasPrefix(document.Operation, "bam.") || document.Version != 1 || document.Request == "" || document.Generated.IsZero() || document.Result == nil {
		t.Fatalf("invalid BAM result document %s: %v", output, err)
	}
	if document.Status == "" || document.Status == "unreported" || document.Evidence == nil || document.Issues == nil || document.NextActions == nil {
		t.Fatalf("incomplete operation outcome: %s", output)
	}
	// A typed early failure has no domain payload.
	if code != 0 && string(document.Result) == "null" {
		return code, "", stderr
	}
	var result bytes.Buffer
	if err := json.Compact(&result, document.Result); err != nil {
		t.Fatal(err)
	}
	return code, result.String(), stderr
}

func invokeHuman(t *testing.T, path string, args ...string) (int, string, string) {
	t.Helper()
	return invokeNative(t, path, args...)
}

func invokeNative(t *testing.T, path string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args = append([]string{"--config", path, "--quiet"}, args...)
	code := cli.Run(t.Context(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestGroupedLookupDistinguishesMissingViewFromMissingDomain(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/views/11", "GET /api/v2/views/12", "GET /api/v2/views/13", "GET /api/v2/views/14":
			w.WriteHeader(http.StatusNotFound)
		case "GET /api/v2/zones":
			send(t, w, `{"count":0,"data":[]}`)
		default:
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deploymentOptions") {
				send(t, w, `{"count":0,"data":[]}`)
				return
			}
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dns", "app.example.test", "--view-group", "site")
	if code == 0 || !strings.Contains(errs, "operation_failed") {
		t.Fatalf("lookup: exit %d, result %s, errors %s", code, out, errs)
	}
	var rows []struct {
		ViewID        int64  `json:"view_id"`
		Configuration string `json:"configuration"`
		Error         string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 || rows[0].ViewID != 10 || rows[0].Configuration == "" || rows[0].Error != "" ||
		rows[1].ViewID != 11 || rows[1].Configuration != "" || rows[1].Error == "" {
		t.Fatalf("unexpected lookup rows: %s", out)
	}
}

func send(t *testing.T, w http.ResponseWriter, value string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if _, err := fmt.Fprint(w, value); err != nil {
		t.Error(err)
	}
}

func TestFiveViewsPreflightAndPartialResult(t *testing.T) {
	var writes atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/")
		switch {
		case parts[0] == "views" && len(parts) == 2 && r.Method == http.MethodGet:
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"View","configuration":{"id":1}}`, parts[1]))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/views/10/deploymentRoles"):
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deploymentRoles/70/interfaces"):
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/interfaces/101"):
			send(t, w, `{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/zones":
			send(t, w, `{"count":0,"data":[]}`)
		case parts[0] == "views" && len(parts) == 3 && parts[2] == "zones":
			if r.Method == http.MethodGet {
				send(t, w, `{"count":0,"data":[]}`)
				return
			}
			writes.Add(1)
			if parts[1] == "12" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				send(t, w, `{"id":909,"type":"WorkflowRequest"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			id, _ := strconv.Atoi(parts[1])
			send(t, w, fmt.Sprintf(`{"id":%d,"type":"Zone","name":"app.example.test","absoluteName":"app.example.test","view":{"id":%d}}`, id+500, id))
		case parts[0] == "zones" && len(parts) == 3 && r.Method == http.MethodPost:
			writes.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			if parts[2] == "resourceRecords" {
				if r.Header.Get("x-bcn-same-as-zone") != "true" {
					t.Error("missing apex header")
				}
				send(t, w, `{"id":600,"type":"GenericRecord","recordType":"A","rdata":"192.0.2.42","absoluteName":"app.example.test"}`)
			} else {
				send(t, w, `{"id":700,"type":"DNSDeploymentRole","roleType":"PRIMARY"}`)
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	args := []string{"dns", "override", "set", "app.example.test", "--view-group", "site", "--data", "192.0.2.42", "--apply"}
	code, out, errs := invoke(t, path, args[:len(args)-1]...)
	if code != 0 || writes.Load() != 0 || !strings.Contains(out, `"view_id":14`) {
		t.Fatalf("preview: exit %d, writes %d, result %s, errors %s", code, writes.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, args...)
	if code != 1 || writes.Load() != 7 || !strings.Contains(out, `"state":"partial"`) || !strings.Contains(out, `"state":"pending"`) {
		t.Fatalf("apply: exit %d, writes %d, result %s, errors %s", code, writes.Load(), out, errs)
	}
}

func TestReservationFixAndProtectedNetwork(t *testing.T) {
	var writes, deployments atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		const network = `{"id":60,"type":"IPv4Network","configuration":{"id":1},"range":"192.0.2.0/24","gateway":"192.0.2.254"}`
		const address = `{"id":8,"type":"IPv4Address","configuration":{"id":1},"address":"192.0.2.20","state":"DHCP_LEASED","macAddress":{"id":9,"address":"02:00:00:00:00:20"},"opaque":123}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, `{"count":1,"data":[`+network+`]}`)
		case "GET /api/v2/networks/60/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DHCPDeploymentRole","roleType":"PRIMARY"}]}`)
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}]}`)
		case "GET /api/v2/interfaces/101":
			send(t, w, `{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`)
		case "GET /api/v2/servers/200":
			send(t, w, `{"id":200,"type":"Server","configuration":{"id":1}}`)
		case "POST /api/v2/servers/200/deployments":
			deployments.Add(1)
			if writes.Load() != 1 {
				t.Error("deployment submitted before writing the reservation")
			}
			send(t, w, `{"id":103,"type":"FullDeployment","service":"DHCPv4","state":"FAILED","message":"DHCP - Role is not defined"}`)
		case "GET /api/v2/addresses":
			send(t, w, `{"count":1,"data":[`+address+`]}`)
		case "GET /api/v2/addresses/8":
			send(t, w, address)
		case "PUT /api/v2/addresses/8":
			writes.Add(1)
			var doc map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
				t.Error(err)
			}
			if string(doc["state"]) != `"DHCP_RESERVED"` || string(doc["opaque"]) != "123" {
				t.Errorf("unexpected address update: %v", doc)
			}
			send(t, w, strings.Replace(address, "DHCP_LEASED", "DHCP_RESERVED", 1))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	preview, plan, errors := invoke(t, path, "ip-assign", "192.0.2.20", "--deploy")
	if preview != 0 || !strings.Contains(plan, `"deployment_servers":[200]`) || writes.Load() != 0 || deployments.Load() != 0 {
		t.Fatalf("preview: exit %d, result %s, errors %s", preview, plan, errors)
	}
	code, out, errs := invoke(t, path, "ip-assign", "192.0.2.20", "--apply", "--deploy")
	if code != 1 || writes.Load() != 1 || deployments.Load() != 1 || !strings.Contains(out, "DHCP_RESERVED") ||
		!strings.Contains(out, `"state":"partial"`) || !strings.Contains(out, "Role is not defined") {
		t.Fatalf("fix: exit %d, result %s, errors %s", code, out, errs)
	}
	code, _, errs = invokeHuman(t, path, "ipam", "network", "delete", "192.0.2.0/24", "--apply")
	if code != 1 || writes.Load() != 1 || !strings.Contains(errs, "受保护") {
		t.Fatalf("delete: exit %d, writes %d, errors %s", code, writes.Load(), errs)
	}
}

func TestExplicitDeploymentUsesInterfaceOwner(t *testing.T) {
	const retained = `{"id":78,"type":"ResponsePolicyItem","name":"Retained.Example.Test."}`
	var writes, wrongDeletes atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/responsePolicies/50":
			send(t, w, `{"id":50,"type":"ResponsePolicy","configuration":{"id":1},"policyType":"BLOCKLIST"}`)
		case "GET /api/v2/responsePolicies/50/policyItems":
			send(t, w, resourcePage(retained))
		case "GET /api/v2/policyItems/78":
			send(t, w, retained)
		case "DELETE /api/v2/policyItems/78":
			wrongDeletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/views/10/deploymentRoles":
			if r.URL.Query().Get("filter") != "" {
				t.Error("BAM 9.6 rejects filters on child roles")
			}
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":2,"data":[{"id":101,"type":"PublishedInterface"},{"id":102,"type":"NetworkInterface"}]}`)
		case "GET /api/v2/interfaces/101":
			send(t, w, `{"id":101,"type":"PublishedInterface","server":{"id":200}}`)
		case "GET /api/v2/interfaces/102":
			send(t, w, `{"id":102,"type":"NetworkInterface","server":{"id":200}}`)
		case "GET /api/v2/servers/200":
			send(t, w, `{"id":200,"type":"Server","configuration":{"id":1}}`)
		case "POST /api/v2/responsePolicies/50/policyItems":
			if n := writes.Add(1); n != 1 {
				t.Error("unexpected mutation order")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			send(t, w, `{"id":77,"type":"ResponsePolicyItem","name":"unwanted.example.test"}`)
		case "POST /api/v2/servers/200/deployments":
			if n := writes.Add(1); n != 2 {
				t.Error("unexpected deployment ordering or duplicate deployment")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			send(t, w, `{"id":103,"type":"FullDeployment","service":"DNS","state":"QUEUED"}`)
		case "GET /api/v2/deployments/103":
			send(t, w, `{"id":103,"type":"FullDeployment","service":"DNS","state":"COMPLETED_WITH_WARNINGS"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dns", "blacklist", "delete", "missing.example.test", "--policy-id", "50", "--apply")
	if code == 0 || wrongDeletes.Load() != 0 {
		t.Errorf("wrong item deletion: exit %d, deletes %d, result %s, errors %s", code, wrongDeletes.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, "dns", "blacklist", "get", "retained.example.test", "--policy-id", "50")
	if code != 0 || !strings.Contains(out, `"id":78`) {
		t.Fatalf("existing item: exit %d, result %s, errors %s", code, out, errs)
	}
	code, out, errs = invoke(t, path, "dns", "blacklist", "add", "unwanted.example.test", "--policy-id", "50", "--apply", "--deploy", "--wait")
	if code != 0 || writes.Load() != 2 || !strings.Contains(out, `"task_id":103,"state":"COMPLETED_WITH_WARNINGS"`) {
		t.Fatalf("deploy: exit %d, writes %d, result %s, errors %s", code, writes.Load(), out, errs)
	}
}

func TestReplaceZonePreviewIncludesExistingResources(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("preview wrote %s", r.Method)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "/api/v2/zones":
			if !strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("app.example.test")`) {
				send(t, w, `{"count":0,"data":[]}`)
				return
			}
			send(t, w, `{"count":1,"data":[{"id":90,"type":"Zone","name":"app.example.test","absoluteName":"app.example.test","view":{"id":10}}]}`)
		case "/api/v2/views/10/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case "/api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface"}]}`)
		case "/api/v2/interfaces/101":
			send(t, w, `{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`)
		case "/api/v2/zones/90/resourceRecords":
			send(t, w, `{"count":1,"data":[{"id":778,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.21"}]}`)
		case "/api/v2/zones/90/zones", "/api/v2/zones/90/deploymentRoles", "/api/v2/zones/90/deploymentOptions":
			send(t, w, `{"count":0,"data":[]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dns", "override", "set", "app.example.test", "--data", "192.0.2.22", "--force")
	for _, fragment := range []string{`"action":"delete_zone"`, `"object_id":90`, `"id":778`, `"action":"create_apex_record"`} {
		if code != 0 || !strings.Contains(out, fragment) {
			t.Fatalf("preview: exit %d, result %s, errors %s", code, out, errs)
		}
	}
}

func TestRecordListFindsExactOwnerInDefaultView(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			filter := r.URL.Query().Get("filter")
			if !strings.Contains(filter, "view.id:eq(10)") || strings.Contains(filter, "type:eq(") {
				t.Error("unexpected zone lookup scope")
			}
			if strings.Contains(filter, `absoluteName:eq("app.example.test")`) {
				send(t, w, `{"count":0,"data":[]}`)
			} else {
				send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","name":"example.test","absoluteName":"example.test","view":{"id":10}}]}`)
			}
		case "GET /api/v2/zones/43/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":90,"type":"DNSDeploymentRole","roleType":"PRIMARY"}]}`)
		case "GET /api/v2/zones/43/resourceRecords":
			send(t, w, `{"count":3,"data":[{"id":101,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.10"},{"id":102,"type":"TXTRecord","absoluteName":"App.Example.Test.","text":"test"},{"id":103,"type":"GenericRecord","absoluteName":"other.example.test","recordType":"A","rdata":"192.0.2.11"}]}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dns", "record", "list", "APP.EXAMPLE.TEST.")
	if code != 0 || !strings.Contains(out, `"id":101`) || !strings.Contains(out, `"id":102`) || strings.Contains(out, `"id":103`) {
		t.Fatalf("lookup exit %d, result %s, errors %s", code, out, errs)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"--config", path, "dns", "record", "list", "app.example.test"}
	code = cli.Run(t.Context(), args, &stdout, &stderr)
	out = stdout.String()
	if code != 0 || !strings.Contains(out, "本地记录") || !strings.Contains(out, "192.0.2.10") || strings.Contains(out, "other.example.test") {
		t.Fatalf("human lookup exit %d, result %s, errors %s", code, out, stderr.String())
	}

}

func TestForwardProfileUsesDifferentResolverAndTarget(t *testing.T) {
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/configurations/1":
			send(t, w, `{"id":1,"type":"Configuration"}`)
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/views/10/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface"}]}`)
		case "GET /api/v2/interfaces/101", "GET /api/v2/interfaces/102":
			id := filepath.Base(r.URL.Path)
			send(t, w, `{"id":`+id+`,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, target := range []int{101, 102} {
		body := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: server.pem}\ndns: {default_view: 10, forward_profiles: {local: {primary: %d}}}\n", endpoint, target)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		code, _, errs := invokeHuman(t, path, "config", "check", "--live")
		if target != 101 {
			if code != 0 {
				t.Fatalf("distinct interfaces: exit %d %s", code, errs)
			}
			continue
		}
		const conflict = "转发目标接口不能与解析接口相同"
		if code != 2 || !strings.Contains(errs, conflict) {
			t.Fatalf("config check: exit %d %s", code, errs)
		}
		code, _, errs = invokeHuman(t, path, "dns-forward", "fixture.example.test", "--deploy")
		if code != 2 || !strings.Contains(errs, conflict) {
			t.Fatalf("forward: exit %d %s", code, errs)
		}
	}
}

func TestBAMPasswordFromEnvironment(t *testing.T) {
	password := rand.Text()
	sessionCredential := base64.StdEncoding.EncodeToString([]byte("operator:" + rand.Text()))
	var logins atomic.Int64
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v2/sessions":
			logins.Add(1)
			var body struct{ Username, Password string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Username != "operator" || body.Password != password {
				t.Error("incorrect login request")
			}
			send(t, w, fmt.Sprintf(`{"id":1,"type":"UserSession","basicAuthenticationCredentials":%q}`, sessionCredential))
		case "GET /api/v2/configurations/1":
			if r.Header.Get("Authorization") != "Basic "+sessionCredential {
				t.Error("BAM session token is missing")
			}
			send(t, w, `{"id":1,"type":"Configuration"}`)
		case "PATCH /api/v2/sessions/current":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	t.Setenv("BAM_BEARER_TOKEN", "")
	source := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: server.pem, username: operator}", endpoint)
	t.Setenv("BAM_PASSWORD", password)
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := invoke(t, path, "config", "check", "--live")
	if code != 0 || logins.Load() != 1 || strings.Contains(out+errs, password) {
		t.Fatalf("expected one protected login, got exit %d and %d login requests", code, logins.Load())
	}
}

func TestRecordListExplainsForwardedName(t *testing.T) {
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","name":"Office","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			switch filter := r.URL.Query().Get("filter"); {
			case strings.Contains(filter, "oa.example.test"):
				send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"oa.example.test","view":{"id":10}}]}`)
			case strings.Contains(filter, "app.example.test"):
				send(t, w, `{"count":1,"data":[{"id":44,"type":"Zone","absoluteName":"app.example.test","view":{"id":10}}]}`)
			default:
				send(t, w, `{"count":0,"data":[]}`)
			}
		case "GET /api/v2/zones/44/resourceRecords":
			send(t, w, `{"count":1,"data":[{"id":104,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.10","ttl":3600}]}`)
		case "GET /api/v2/zones/44/deploymentRoles":
			send(t, w, `{"count":0,"data":[]}`)
		case "GET /api/v2/zones/43/resourceRecords":
			send(t, w, `{"count":0,"data":[]}`)
		case "GET /api/v2/zones/43/deploymentRoles":
			send(t, w, `{"count":2,"data":[{"id":91,"type":"DNSDeploymentRole","roleType":"FORWARDING"},{"id":92,"type":"DNSDeploymentRole","roleType":"PRIMARY"}]}`)
		case "GET /api/v2/deploymentRoles/91/interfaces":
			send(t, w, `{"count":1,"data":[{"id":11,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE","servicesIpv4Address":"192.0.2.200"}]}`)
		case "GET /api/v2/deploymentRoles/92/interfaces":
			send(t, w, `{"count":1,"data":[{"id":12,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE","managementAddress":"8.8.8.8"}]}`)
		default:
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deploymentOptions") {
				send(t, w, `{"count":0,"data":[]}`)
				return
			}
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	source := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: server.pem}\ndns: {default_view: 10, forwarder_groups: {global: ['8.8.8.8']}}", endpoint)
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := cli.Run(t.Context(), []string{"--config", path, "dns", "record", "list", "oa.example.test"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "国际转发") || !strings.Contains(stdout.String(), "8.8.8.8") || strings.Contains(stdout.String(), "192.0.2.200") {
		t.Fatalf("exit %d, result %q, errors %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = cli.Run(t.Context(), []string{"--config", path, "dns-forward", "get", "oa.example.test"}, &stdout, &stderr)
	expected := "oa.example.test · 国际转发\n  转发服务器  8.8.8.8\n"
	if code != 0 || stdout.String() != expected {
		t.Fatalf("forward get exit %d, result %q, errors %q", code, stdout.String(), stderr.String())
	}
	jsonCode, jsonOut, jsonErrs := invoke(t, path, "dns-forward", "get", "oa.example.test")
	if jsonCode != 0 || !strings.Contains(jsonOut, `"roles":[`) || !strings.Contains(jsonOut, `"profile":"custom"`) {
		t.Fatalf("forward JSON exit %d, result %q, errors %q", jsonCode, jsonOut, jsonErrs)
	}

	stdout.Reset()
	stderr.Reset()
	code = cli.Run(t.Context(), []string{"--config", path, "dns", "oa.example.test", "--view", "10"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "国际转发") || !strings.Contains(stdout.String(), "8.8.8.8") {
		t.Fatalf("lookup shortcut exit %d, result %q, errors %q", code, stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = cli.Run(t.Context(), []string{"--config", path, "dns", "lookup", "app.example.test", "oa.example.test"}, &stdout, &stderr)
	want := "app.example.test · 本地记录\n  视图  Office（ID 10）\n  A  192.0.2.10\n\n" + strings.Replace(expected, "\n", "\n  视图  Office（ID 10）\n", 1)
	if code != 0 || stdout.String() != want {
		t.Fatalf("batch lookup exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
	stdout.Reset()
	stderr.Reset()
	code = cli.Run(t.Context(), []string{"--config", path, "dns", "app.example.test", "--detail"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "记录 ID 104 · TTL 3600 秒") || !strings.Contains(stdout.String(), "视图  Office（ID 10）") {
		t.Fatalf("detail exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
	}
	batchCode, batchOut, batchErrs := invoke(t, path, "dns", "lookup", "missing.example.test", "oa.example.test")
	if batchCode != 1 || !strings.Contains(batchOut, `"name":"missing.example.test"`) ||
		!strings.Contains(batchOut, `"forwarders":["8.8.8.8"]`) {
		t.Fatalf("batch JSON exit %d, stdout %s, stderr %s", batchCode, batchOut, batchErrs)
	}

	code, out, errs := invoke(t, path, "dns", "record", "list", "oa.example.test")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("JSON exit %d, result %q, errors %q", code, out, errs)
	}
}

func TestForwardLookupDistinguishesLocalZoneFromIncompleteLookup(t *testing.T) {
	for _, test := range []struct {
		name, roles, label string
		exit               int
	}{
		{"local", `{"count":1,"data":[{"id":90,"type":"DNSDeploymentRole","roleType":"PRIMARY"}]}`, "区域未设置转发", 0},
		{"incomplete", "", "转发配置未查全", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v2/views/10":
					send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
				case "GET /api/v2/zones":
					send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"app.example.test","view":{"id":10}}]}`)
				case "GET /api/v2/zones/43/deploymentRoles":
					if test.roles == "" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					send(t, w, test.roles)
				case "GET /api/v2/deploymentRoles/90/interfaces":
					send(t, w, `{"count":0,"data":[]}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			var stdout, stderr bytes.Buffer
			code := cli.Run(t.Context(), []string{"--config", path, "dns-forward", "get", "app.example.test", "--view", "10"}, &stdout, &stderr)
			if code != test.exit || stdout.String() != "app.example.test · 视图 10 · "+test.label+"\n" {
				t.Fatalf("exit %d, result %q, errors %q", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestLookupReusesSharedZoneAndPreservesOwnerMatching(t *testing.T) {
	var zones, records, roles atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/views/10/deploymentOptions":
			send(t, w, `{"count":0,"data":[]}`)
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "/api/v2/zones":
			zones.Add(1)
			if !strings.Contains(r.URL.Query().Get("filter"), "absoluteName:eq") {
				t.Error("unfiltered zone query")
			}
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("child.example.test")`) {
				send(t, w, `{"count":1,"data":[{"id":44,"type":"Zone","absoluteName":"child.example.test","view":{"id":10}}]}`)
				return
			}
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
				send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}]}`)
				return
			}
			send(t, w, `{"count":0,"data":[]}`)
		case "/api/v2/zones/43/resourceRecords":
			records.Add(1)
			if filter := r.URL.Query().Get("filter"); !strings.Contains(filter, `absoluteName:eq("a.sub.example.test")`) || !strings.Contains(filter, `absoluteName:eq("b.sub.example.test")`) || strings.Contains(filter, "child.example.test") {
				t.Errorf("unexpected owner filter %q", filter)
			}
			if r.URL.Query().Get("offset") == "1" {
				send(t, w, `{"count":1,"data":[{"id":51,"type":"GenericRecord","absoluteName":"b.sub.example.test","recordType":"A","rdata":"192.0.2.2"}]}`)
				return
			}
			send(t, w, `{"count":1,"data":[{"id":50,"type":"GenericRecord","absoluteName":"A.SUB.EXAMPLE.TEST.","recordType":"A","rdata":"192.0.2.1"}],"_links":{"next":{"href":"?offset=1"}}}`)
		case "/api/v2/zones/44/resourceRecords":
			records.Add(1)
			if !strings.Contains(r.URL.Query().Get("filter"), "c.child.example.test") {
				t.Errorf("missing child owner: %s", r.URL)
			}
			send(t, w, `{"count":1,"data":[{"id":52,"type":"GenericRecord","absoluteName":"c.child.example.test","recordType":"A","rdata":"192.0.2.3"}]}`)
		case "/api/v2/zones/43/deploymentRoles", "/api/v2/zones/44/deploymentRoles":
			roles.Add(1)
			send(t, w, `{"count":0,"data":[]}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dns", "lookup", "a.sub.example.test", "B.SUB.EXAMPLE.TEST.", "c.child.example.test", "--view", "10")
	if code != 0 || zones.Load() != 3 || records.Load() != 3 || roles.Load() != 2 ||
		!strings.Contains(out, `"value":"192.0.2.1"`) || !strings.Contains(out, `"value":"192.0.2.2"`) || !strings.Contains(out, `"value":"192.0.2.3"`) {
		t.Fatalf("exit %d, zone/records/roles %d/%d/%d, stdout %s, stderr %s", code, zones.Load(), records.Load(), roles.Load(), out, errs)
	}
}

func TestGroupedLookupRunsViewsConcurrentlyAndShowsNames(t *testing.T) {
	var started atomic.Int64
	ready := make(chan struct{})
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/views/10", "/api/v2/views/11":
			id := strings.TrimPrefix(r.URL.Path, "/api/v2/views/")
			if started.Add(1) == 2 {
				close(ready)
			}
			select {
			case <-ready:
			case <-time.After(time.Second):
				t.Error("view reads ran serially")
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"View","name":"Office-%s","configuration":{"id":1}}`, id, id))
		case "/api/v2/views/12", "/api/v2/views/13", "/api/v2/views/14":
			id := strings.TrimPrefix(r.URL.Path, "/api/v2/views/")
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"View","name":"Office-%s","configuration":{"id":1}}`, id, id))
		case "/api/v2/zones":
			send(t, w, `{"count":0,"data":[]}`)
		default:
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deploymentOptions") {
				send(t, w, `{"count":0,"data":[]}`)
				return
			}
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	var out, stderr bytes.Buffer
	if code := cli.Run(t.Context(), []string{"--config", path, "dns", "app.example.test", "--view-group", "site"}, &out, &stderr); code != 0 ||
		!strings.Contains(out.String(), "视图  Office-10（ID 10）、Office-11（ID 11）、Office-12（ID 12）、Office-13（ID 13）、Office-14（ID 14）") {
		t.Fatalf("exit=%d, stdout=%s, stderr=%s", code, &out, &stderr)
	}
}

func TestLookupReportsInheritedForwardingOption(t *testing.T) {
	var projected, complete atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","name":"Office","configuration":{"id":1}}`)
		case "/api/v2/views/10/deploymentOptions":
			if r.URL.Query().Get("fields") == "id,type,name" {
				projected.Add(1)
				send(t, w, `{"count":1,"data":[{"id":69,"type":"DNSOption","name":"match-clients"}]}`)
				return
			}
			complete.Add(1)
			send(t, w, `{"count":1,"data":[{"id":69,"type":"DNSOption","name":"match-clients","value":["!192.0.2.1","192.0.2.0/24","OfficeClients"]}]}`)
		case "/api/v2/zones":
			send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10},"deploymentEnabled":false}]}`)
		case "/api/v2/zones/43/resourceRecords", "/api/v2/zones/43/deploymentRoles":
			send(t, w, `{"count":0,"data":[]}`)
		case "/api/v2/zones/43/deploymentOptions":
			send(t, w, fmt.Sprintf(`{"count":1,"data":[{"id":70,"type":"DNSOption","name":"forwarding","value":["no","127.0.0.1"],"_links":{"up":{"href":"https://%s/api/v2/views/10"}}}]}`, r.Host))
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	var stdout, stderr bytes.Buffer
	code := cli.Run(t.Context(), []string{"--config", path, "dns", "app.example.test"}, &stdout, &stderr)
	for _, want := range []string{"无直接记录 · 继承转发选项", "视图 Office（ID 10）", "127.0.0.1", "未启用部署", "Office（ID 10）［客户端匹配］"} {
		if code != 0 || !strings.Contains(stdout.String(), want) {
			t.Fatalf("missing %q, exit %d, stdout %s, stderr %s", want, code, &stdout, &stderr)
		}
	}
	if strings.Contains(stdout.String(), "OfficeClients") || strings.Contains(stdout.String(), "192.0.2.0/24") {
		t.Fatalf("default output exposed client rules: %s", &stdout)
	}

	for _, args := range [][]string{
		{"dns", "app.example.test", "--client-matches"},
		{"dns", "lookup", "app.example.test", "--client-matches"},
	} {
		stdout.Reset()
		stderr.Reset()
		code := cli.Run(t.Context(), append([]string{"--config", path}, args...), &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "1. !192.0.2.1\n    2. 192.0.2.0/24\n    3. OfficeClients") {
			t.Fatalf("exit %d, stdout %s, stderr %s", code, &stdout, &stderr)
		}
	}

	for _, flags := range [][]string{{"--json", "--quiet=false"}, {"--format", "json", "--quiet"}} {
		var doc struct {
			Operation string
			Version   int `json:"result_version"`
			Schema    string
			Result    []struct {
				ClientMatches []struct{ Entries []string } `json:"client_matches"`
			}
		}
		code, out, errs := invokeHuman(t, path, append([]string{"dns", "lookup", "app.example.test"}, flags...)...)
		err := json.Unmarshal([]byte(out), &doc)
		if err != nil || code != 0 || errs != "" || doc.Schema != "gatework.operation.v2" || doc.Operation != "bam.dns.lookup" || doc.Version != 1 || len(doc.Result) != 1 ||
			len(doc.Result[0].ClientMatches) != 1 || strings.Join(doc.Result[0].ClientMatches[0].Entries, ",") != "!192.0.2.1,192.0.2.0/24,OfficeClients" {
			t.Fatalf("%v: exit %d, JSON %s, stderr %s, decode %v", flags, code, out, errs, err)
		}
	}
	if projected.Load() != 0 || complete.Load() != 5 {
		t.Fatalf("received %d projected and %d complete rule requests", projected.Load(), complete.Load())
	}

}

func TestLookupKeepsInterruptedReceiptAcrossFormats(t *testing.T) {
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/views/10" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				cancel()
				<-r.Context().Done()
			})
			var out, errs bytes.Buffer
			code := cli.Run(ctx, []string{"--config", path, "--quiet", "--format", format, "dns", "lookup", "app.example.test"}, &out, &errs)
			if code != 130 || !strings.Contains(out.String(), "app.example.test") || !strings.Contains(out.String(), "操作已取消") {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, &out, &errs)
			}
		})
	}
}

func TestLookupIsolatesRecordBatchFailures(t *testing.T) {
	var calls atomic.Int32
	var paged atomic.Bool
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "/api/v2/zones":
			send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}]}`)
		case "/api/v2/zones/43/resourceRecords":
			calls.Add(1)
			if strings.Contains(r.URL.Query().Get("filter"), "n8.example.test") || r.URL.Query().Get("offset") == "1" {
				if paged.Load() && r.URL.Query().Get("offset") != "1" {
					send(t, w, `{"count":1,"data":[{"id":88,"type":"GenericRecord","absoluteName":"n8.example.test","recordType":"A","rdata":"192.0.2.8"}],"_links":{"next":{"href":"?offset=1"}}}`)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				return
			}
			send(t, w, `{"count":1,"data":[{"id":81,"type":"GenericRecord","absoluteName":"n0.example.test","recordType":"A","rdata":"192.0.2.1"}]}`)
		default:
			send(t, w, `{"count":0,"data":[]}`)
		}
	})
	args := []string{"dns", "lookup"}
	for i := range 9 {
		args = append(args, fmt.Sprintf("n%d.example.test", i))
	}
	code, out, _ := invoke(t, path, args...)
	var rows []struct {
		Name, Error string
		Records     []struct{ ID int64 }
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 9 {
		t.Fatalf("rows=%s err=%v", out, err)
	}
	if code != 1 || calls.Load() != 2 || len(rows[0].Records) != 1 || rows[0].Records[0].ID != 81 || !strings.Contains(rows[8].Error, "403") {
		t.Fatalf("exit=%d requests=%d rows=%s", code, calls.Load(), out)
	}
	for _, row := range rows[:8] {
		if row.Error != "" {
			t.Errorf("%s: %s", row.Name, row.Error)
		}
	}
	paged.Store(true)
	code, out, diag := invoke(t, path, "dns", "n8.example.test", "--view", "10")
	if code != 1 || !strings.Contains(out, `"id":88`) || !strings.Contains(diag, "operation_failed") {
		t.Fatalf("partial page: exit=%d result=%s stderr=%s", code, out, diag)
	}

}

func TestLookupChecksRecordScopeAndKeepsHostAddressPages(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "/api/v2/zones":
			send(t, w, resourcePage(`{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}`))
		case "/api/v2/zones/43/resourceRecords":
			send(t, w, resourcePage(
				`{"id":99,"type":"HostRecord","absoluteName":"a.example.test","view":{"id":10},"_links":{"up":{"href":"/api/v2/zones/7"}}}`,
				`{"id":81,"type":"GenericRecord","absoluteName":"a.example.test","recordType":"A","rdata":"192.0.2.1"}`,
				`{"id":82,"type":"HostRecord","absoluteName":"b.example.test"}`,
				`{"id":83,"type":"GenericRecord","absoluteName":"c.example.test","recordType":"A","rdata":"192.0.2.3"}`,
			))
		case "/api/v2/resourceRecords/99/addresses":
			t.Error("read addresses for a record belonging to a different zone")
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/resourceRecords/82/addresses":
			if r.URL.Query().Get("offset") == "1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			send(t, w, `{"count":1,"data":[{"id":24,"type":"IPv4Address","address":"192.0.2.24"}],"_links":{"next":{"href":"?offset=1"}}}`)
		default:
			send(t, w, `{"count":0,"data":[]}`)
		}
	})
	code, out, _ := invoke(t, path, "dns", "lookup", "a.example.test", "b.example.test", "c.example.test", "--view=10")
	var rows []struct {
		Error   string
		Records []struct {
			ID    int64
			Value string
		}
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil || code != 1 || len(rows) != 3 ||
		!strings.Contains(rows[0].Error, "99") || len(rows[0].Records) != 1 || rows[0].Records[0].ID != 81 ||
		!strings.Contains(rows[1].Error, "403") || len(rows[1].Records) != 1 || rows[1].Records[0].Value != "192.0.2.24" ||
		rows[2].Error != "" || len(rows[2].Records) != 1 || rows[2].Records[0].ID != 83 {
		t.Fatalf("exit %d, rows %s, decode error %v", code, out, err)
	}
	code, out, diag := invoke(t, path, "dns", "b.example.test", "--view=10")
	if code != 1 || !strings.Contains(out, `"value":"192.0.2.24"`) || !strings.Contains(diag, "operation_failed") {
		t.Fatalf("single-domain lookup: exit %d, rows %s, stderr %s", code, out, diag)
	}
}

func TestSavedNetworkListDoesNotContactBAM(t *testing.T) {
	var requests atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/api/v2/networks" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		send(t, w, resourcePage(dhcpNetwork))
	})
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	run := func(env string, live bool) int {
		t.Helper()
		out.Reset()
		diag.Reset()
		config := filepath.Join(filepath.Dir(path), env+".yml")
		if err := os.WriteFile(config, append([]byte("environment: "+env+"\n"), body...), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--config", config, "--json", "--environment", env, "ipam", "network", "list"}
		if !live {
			args = append(args, "--offline")
		}
		return cli.Run(t.Context(), args, &out, &diag)
	}
	if code := run("lab-a", true); code != 0 {
		t.Fatalf("collect: %d %s", code, &diag)
	}
	after := requests.Load()
	if code := run("lab-a", false); code != 0 || requests.Load() != after || evidenceSource(t, out.String()) != "stored" {
		t.Fatalf("replay: %d %s%s", code, &diag, &out)
	}
	if code := run("lab-b", false); code == 0 || requests.Load() != after || !strings.Contains(out.String(), "not_collected") {
		t.Fatalf("other environment: %d %s%s", code, &diag, &out)
	}
}

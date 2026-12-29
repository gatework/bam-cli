package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam-cli/internal/cli"
)

func TestBatchReportsInvalidItemsAndContinues(t *testing.T) {
	t.Setenv("BAM_SSH_PASSWORD", "")
	dir := t.TempDir()
	config := filepath.Join(dir, "bam.yml")
	if err := os.WriteFile(config, []byte("cache_node_ssh: {username: operator, hosts: [192.0.2.1]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(dir, "tasks.yml")
	const manifest = `tasks:
  - {action: forward, name: invalid, profile: local}
  - {action: flush, name: empty.example.test, servers: []}
  - {action: flush, name: null.example.test, servers: null}
  - {action: flush, name: cache.example.test}
`
	if err := os.WriteFile(list, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	status, output, stderr := invoke(t, config, "batch", "-f", list, "--deploy")
	if status != 1 || !strings.Contains(output, "cache.example.test") || !strings.Contains(output, "请设置 BAM_SSH_PASSWORD") || !strings.Contains(output, `"state":"invalid"`) {
		t.Fatalf("exit %d, stdout %q, stderr %q", status, output, stderr)
	}
	var rows []struct{ State, Error string }
	if err := json.Unmarshal([]byte(output), &rows); err != nil || len(rows) != 4 {
		t.Fatalf("unexpected batch report: %s", output)
	}
	for _, row := range rows[1:3] {
		if row.State != "invalid" || !strings.Contains(row.Error, "servers") {
			t.Errorf("explicit empty target list reached cache authentication: %+v", row)
		}
	}
}

func TestForwardBatchForceContinuesAfterFailedRecreation(t *testing.T) {
	var removed, created, roles, deployments atomic.Int64
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		const empty = `{"count":0,"data":[]}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/views/10/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface"}]}`)
		case "GET /api/v2/interfaces/101":
			send(t, w, `{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`)
		case "GET /api/v2/interfaces/102":
			send(t, w, `{"id":102,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":201}}`)
		case "GET /api/v2/interfaces/103":
			send(t, w, `{"id":103,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":202}}`)
		case "GET /api/v2/servers/200":
			send(t, w, `{"id":200,"type":"Server","configuration":{"id":1}}`)
		case "POST /api/v2/servers/200/deployments":
			deployments.Add(1)
			if roles.Load() != 2 {
				t.Error("deployment requested before the successful domain was fully written")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			send(t, w, `{"id":103,"type":"FullDeployment","service":"DNS","state":"QUEUED"}`)
		case "GET /api/v2/zones":
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("old.example.test")`) {
				send(t, w, `{"count":1,"data":[{"id":90,"type":"Zone","name":"old.example.test","absoluteName":"old.example.test","view":{"id":10}}]}`)
			} else {
				send(t, w, empty)
			}
		case "GET /api/v2/zones/90/zones", "GET /api/v2/zones/90/resourceRecords",
			"GET /api/v2/zones/90/deploymentRoles", "GET /api/v2/zones/90/deploymentOptions":
			send(t, w, empty)
		case "GET /api/v2/zones/90":
			send(t, w, `{"id":90,"type":"Zone","name":"old.example.test","absoluteName":"old.example.test","view":{"id":10}}`)
		case "DELETE /api/v2/zones/90":
			removed.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v2/views/10/zones":
			created.Add(1)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if strings.Contains(string(body), "old.example.test") {
				if removed.Load() != 1 {
					t.Error("existing zone was not removed before recreating it")
				}
				w.WriteHeader(http.StatusConflict)
				return
			}
			if !strings.Contains(string(body), "new.example.test") {
				t.Errorf("unexpected zone body %s", body)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			send(t, w, `{"id":91,"type":"Zone","name":"new.example.test","absoluteName":"new.example.test","view":{"id":10}}`)
		case "POST /api/v2/zones/91/deploymentRoles":
			roles.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			send(t, w, `{"id":710,"type":"DNSDeploymentRole"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	source := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: server.pem}\ndns: {default_view: 10, forward_profiles: {local: {primary: 102}, global: {primary: 103}}}", endpoint)
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(filepath.Dir(path), "domains.txt")
	if err := os.WriteFile(file, []byte("# Domains\nold.example.test\nnew.example.test\nNEW.EXAMPLE.TEST. # Duplicate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"dns-forward", "--file", file, "--force"}
	code, out, errs := invoke(t, path, append(args, "--deploy")...)
	if code != 0 || removed.Load() != 0 || created.Load() != 0 || deployments.Load() != 0 ||
		!strings.Contains(out, `"action":"delete_zone"`) || !strings.Contains(out, `"state":"planned"`) || strings.Contains(out, `"task":3`) {
		t.Fatalf("preview exit %d, removed %d, created %d, stdout %s, stderr %s", code, removed.Load(), created.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, "dns-forward", "new.example.test", "--profile", "global", "--follow-cname=false", "--deploy")
	if code != 0 || !strings.Contains(out, `"interfaces":[{"id":103`) || created.Load() != 0 || deployments.Load() != 0 {
		t.Fatalf("international preview exit %d, stdout %s, stderr %s", code, out, errs)
	}
	manifest := filepath.Join(filepath.Dir(path), "changes.yml")
	data := []byte("tasks:\n  - {action: forward, name: old.example.test, profile: local, force: true}\n  - {action: forward, name: new.example.test}")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{args, {"batch", "-f", manifest}} {
		removed.Store(0)
		created.Store(0)
		roles.Store(0)
		deployments.Store(0)
		code, out, errs := invoke(t, path, confirmed(t, path, append(args, "--apply", "--deploy")...)...)
		if code != 1 || removed.Load() != 1 || created.Load() != 2 || roles.Load() != 2 || deployments.Load() != 0 ||
			!strings.Contains(out, `"name":"old.example.test","state":"partial"`) ||
			!strings.Contains(out, `"name":"new.example.test","state":"partial"`) ||
			!strings.Contains(out, `"state":"not_started"`) {
			t.Fatalf("%v: exit %d, removed %d, created %d, roles %d, stdout %s, stderr %s", args, code, removed.Load(), created.Load(), roles.Load(), out, errs)
		}
	}
}

func TestDHCPRangeListOnBAM96(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, `{"count":1,"data":[{"id":60,"type":"IPv4Network","configuration":{"id":1},"range":"192.0.2.0/24"}]}`)
		case "GET /api/v2/networks/60/ranges":
			if r.URL.Query().Has("filter") {
				t.Error("BAM 9.6 rejects a filter on this child collection")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			send(t, w, `{"count":2,"data":[{"id":9,"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.20"},{"id":10,"type":"IPv6DHCPRange"}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dhcp", "range", "list", "--network", "192.0.2.0/24")
	if code != 0 || !strings.Contains(out, `"id":9`) || strings.Contains(out, `"id":10`) {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestBatchMergesDNSDeploymentsAndReusesLogin(t *testing.T) {
	var logins, logouts, writes, posts atomic.Int64
	ready := make(chan struct{})
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/")
		switch {
		case r.Method == http.MethodPost && parts[0] == "sessions":
			logins.Add(1)
			send(t, w, `{"id":1,"type":"UserSession","basicAuthenticationCredentials":"b3BlcmF0b3I6dG9rZW4="}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v2/sessions/current":
			logouts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/views/10/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":5,"data":[{"id":101,"type":"NetworkInterface"},{"id":102,"type":"NetworkInterface"},{"id":103,"type":"NetworkInterface"},{"id":104,"type":"NetworkInterface"},{"id":105,"type":"NetworkInterface"}]}`)
		case r.Method == http.MethodGet && parts[0] == "interfaces":
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":%s}}`, parts[1], parts[1]))
		case r.Method == http.MethodGet && parts[0] == "servers":
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"Server","name":"BDDS-%s","configuration":{"id":1}}`, parts[1], parts[1]))
		case r.Method == http.MethodGet && parts[0] == "zones" && len(parts) == 1:
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
				send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}]}`)
				return
			}
			send(t, w, `{"count":0,"data":[]}`)
		case r.Method == http.MethodGet && (parts[0] == "zones" || parts[0] == "addresses"):
			send(t, w, `{"count":0,"data":[]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/zones/43/resourceRecords":
			writes.Add(1)
			doc := readObject(t, r)
			doc["id"] = []byte("44")
			doc["absoluteName"] = []byte(fmt.Sprintf(`"%s.example.test"`, strings.Trim(string(doc["name"]), `"`)))
			sendObject(t, w, doc)
		case r.Method == http.MethodPost && parts[0] == "servers":
			if posts.Add(1) == 5 {
				close(ready)
			}
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
				t.Error("DNS deployments did not submit concurrently")
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			if writes.Load() != 3 {
				t.Error("deployment submitted before all records were written")
			}
			switch parts[1] {
			case "101":
				w.WriteHeader(http.StatusBadRequest)
				return
			case "105":
				panic(http.ErrAbortHandler) // Close the connection before the submission response.
			}
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"FullDeployment","state":"QUEUED","service":"DNS"}`, parts[1]))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	t.Setenv("BAM_BEARER_TOKEN", "")
	t.Setenv("BAM_PASSWORD", "fixture")
	cfg := fmt.Sprintf("bam: {url: %s, configuration_id: 1, username: operator, ca_file: server.pem}\ndns: {default_view: 10}\n", endpoint)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(filepath.Dir(path), "changes.yml")
	data := []byte("tasks:\n  - {action: record, name: a.example.test, addresses: [192.0.2.1]}\n  - {action: record, name: b.example.test, addresses: [192.0.2.2]}\n  - {action: record, name: c.example.test, addresses: [192.0.2.3]}\n")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	code := cli.Run(t.Context(), []string{"--config", path, "--quiet", "batch", "-f", manifest, "--apply", "--deploy"}, &out, &errs)
	if code != 1 || writes.Load() != 3 || posts.Load() != 5 || logins.Load() != 1 || logouts.Load() != 1 {
		t.Fatalf("exit %d, writes %d, deployments %d, login/logout %d/%d, stdout %s, stderr %s", code, writes.Load(), posts.Load(), logins.Load(), logouts.Load(), &out, &errs)
	}
	if strings.Count(out.String(), "BDDS-101 · BAM 拒绝提交部署") != 1 || !strings.Contains(out.String(), "BDDS-102 102") ||
		!strings.Contains(out.String(), "BDDS-105 · 提交结果未确认") || strings.Contains(errs.String(), "/api/v2/") {
		t.Fatalf("unexpected deployment report: stdout %s stderr %s", &out, &errs)
	}
}

package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam-cli/internal/cli"
	"github.com/gatework/bam-cli/internal/workflow"
)

func TestCRUDSubmitsDeploymentWithoutServerFlag(t *testing.T) {
	var deleted, updated, dnsSubmitted, dhcpSubmitted atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		const record = `{"id":44,"type":"GenericRecord","name":"app","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.20"}`
		const pool = `{"id":9,"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.20"}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/zones":
			send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}]}`)
		case "GET /api/v2/zones/43/resourceRecords":
			send(t, w, `{"count":1,"data":[`+record+`]}`)
		case "GET /api/v2/resourceRecords/44":
			send(t, w, record)
		case "DELETE /api/v2/resourceRecords/44":
			deleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/v2/networks":
			send(t, w, `{"count":1,"data":[{"id":60,"type":"IPv4Network","configuration":{"id":1},"range":"192.0.2.0/24"}]}`)
		case "GET /api/v2/networks/60/ranges":
			send(t, w, `{"count":1,"data":[`+pool+`]}`)
		case "GET /api/v2/networks/60/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":71,"type":"DHCPDeploymentRole","roleType":"PRIMARY"}]}`)
		case "GET /api/v2/deploymentRoles/71/interfaces":
			// Standalone DHCP roles may omit the interface responsibility.
			send(t, w, `{"count":1,"data":[{"id":102,"type":"NetworkInterface"}]}`)
		case "GET /api/v2/ranges/9":
			send(t, w, pool)
		case "PUT /api/v2/ranges/9":
			updated.Add(1)
			send(t, w, pool)
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/views/10/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":2,"data":[{"id":101,"type":"NetworkInterface"},{"id":102,"type":"NetworkInterface"}]}`)
		case "GET /api/v2/interfaces/101":
			send(t, w, `{"id":101,"type":"NetworkInterface","server":{"id":200},"configuration":{"id":1}}`)
		case "GET /api/v2/interfaces/102":
			send(t, w, `{"id":102,"type":"NetworkInterface","server":{"id":201},"configuration":{"id":1}}`)
		case "GET /api/v2/servers/200":
			send(t, w, `{"id":200,"type":"Server","configuration":{"id":1}}`)
		case "GET /api/v2/servers/201":
			send(t, w, `{"id":201,"type":"Server","configuration":{"id":1}}`)
		case "POST /api/v2/servers/200/deployments", "POST /api/v2/servers/201/deployments":
			var payload struct{ Type, Service string }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Type != "FullDeployment" {
				t.Errorf("deployment request %+v: %v", payload, err)
			}
			switch payload.Service {
			case "DNS":
				dnsSubmitted.Add(1)
				if deleted.Load() != 1 {
					t.Error("DNS deployment submitted before delete")
				}
				if strings.HasSuffix(r.URL.Path, "/200/deployments") {
					w.WriteHeader(http.StatusConflict)
					return
				}
			case "DHCPv4":
				dhcpSubmitted.Add(1)
				if !strings.HasSuffix(r.URL.Path, "/201/deployments") {
					t.Error("DHCP deployment submitted to DNS-only server")
				}
				if updated.Load() != 1 {
					t.Error("DHCP deployment submitted before update")
				}
			default:
				t.Errorf("unexpected deployment service %q", payload.Service)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			send(t, w, fmt.Sprintf(`{"id":103,"type":"FullDeployment","service":%q,"state":"QUEUED"}`, payload.Service))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dns", "record", "delete", "44", "--zone", "example.test")
	if code != 1 || deleted.Load() != 1 || dnsSubmitted.Load() != 2 ||
		!strings.Contains(out, `"state":"partial"`) ||
		!strings.Contains(out, `"server_id":201,"task_id":103,"state":"QUEUED"`) {
		t.Fatalf("DNS exit %d, deleted %d, submissions %d, stdout %s, stderr %s", code, deleted.Load(), dnsSubmitted.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, "dhcp", "range", "update", "9", "--network", "192.0.2.0/24", "--name", "office")
	if code != 0 || updated.Load() != 1 || dhcpSubmitted.Load() != 1 || !strings.Contains(out, `"state":"submitted"`) {
		t.Fatalf("DHCP exit %d, updated %d, submissions %d, stdout %s, stderr %s", code, updated.Load(), dhcpSubmitted.Load(), out, errs)
	}
}

func TestDeployWaitReportsUnconfirmedTaskAndServer(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/servers/200":
			send(t, w, `{"id":200,"type":"Server","name":"BDDS01","configuration":{"id":1}}`)
		case "POST /api/v2/servers/200/deployments":
			send(t, w, `{"id":103,"type":"FullDeployment","state":"QUEUED","service":"DNS"}`)
		case "GET /api/v2/deployments/103":
			w.WriteHeader(http.StatusGatewayTimeout)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "deploy", "dns", "--server-id", "200", "--wait")
	if code != 1 || !strings.Contains(out, `"server_name":"BDDS01"`) || !strings.Contains(out, `"task_id":103`) ||
		!strings.Contains(out, `"wait_unconfirmed":true`) || strings.Contains(errs, "/api/v2/") {
		t.Fatalf("unexpected wait outcome: exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestDeployWaitNeedsAnObservation(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/deployments/42" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusGatewayTimeout)
	})
	for _, format := range []string{"text", "json"} {
		code, out, diag := invokeHuman(t, path, "deploy", "wait", "42", "--format", format)
		if code != 1 || out != "" || !strings.Contains(diag, "部署任务 42") {
			t.Errorf("%s: exit %d, report %q, diagnostic %q", format, code, out, diag)
		}
	}
}

func TestDeployWaitObservesOtherServersBeforeInterruptedTask(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var polls, submissions atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/servers/1", "GET /api/v2/servers/2", "GET /api/v2/servers/3":
			id := strings.TrimPrefix(r.URL.Path, "/api/v2/servers/")
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"Server","configuration":{"id":1}}`, id))
		case "POST /api/v2/servers/1/deployments", "POST /api/v2/servers/2/deployments", "POST /api/v2/servers/3/deployments":
			submissions.Add(1)
			id := strings.Split(r.URL.Path, "/")[4]
			state := "QUEUED"
			if id == "3" {
				state = "COMPLETED_WITH_WARNINGS"
			}
			send(t, w, fmt.Sprintf(`{"id":10%s,"type":"FullDeployment","state":%q}`, id, state))
		case "GET /api/v2/deployments/101":
			if polls.Add(1) == 2 {
				cancel()
				<-r.Context().Done()
				return
			}
			send(t, w, `{"id":101,"type":"FullDeployment","state":"RUNNING"}`)
		case "GET /api/v2/deployments/102":
			send(t, w, `{"id":102,"type":"FullDeployment","state":"COMPLETED"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	var out, diagnostic bytes.Buffer
	code := cli.Run(ctx, []string{"--config", path, "--json", "deploy", "dns", "--server-id", "1,2,3", "--wait"}, &out, &diagnostic)
	var report struct{ Result []workflow.Deployment }
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || code != 130 || len(report.Result) != 3 || submissions.Load() != 3 {
		t.Fatalf("exit %d, submissions %d, report %s, diagnostic %s", code, submissions.Load(), &out, &diagnostic)
	}
	a, b, c := report.Result[0], report.Result[1], report.Result[2]
	if a.TaskID != 101 || a.State != "RUNNING" || !a.WaitUnconfirmed || b.TaskID != 102 || b.State != "COMPLETED" ||
		b.WaitUnconfirmed || c.TaskID != 103 || c.State != "COMPLETED_WITH_WARNINGS" || c.WaitUnconfirmed {
		t.Fatalf("unexpected task receipts: %+v", report.Result)
	}
}

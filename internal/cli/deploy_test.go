package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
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

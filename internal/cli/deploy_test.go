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
	"time"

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
			send(t, w, resourcePage(
				`{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}`,
				`{"id":72,"type":"DNSDeploymentRole","roleType":"FORWARDING"}`,
			))
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, resourcePage(
				`{"id":101,"type":"NetworkInterface"}`,
				`{"id":102,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`,
				`{"id":103,"type":"NetworkInterface","deploymentRoleInterfaceType":"MANAGEMENT"}`,
			))
		case "GET /api/v2/deploymentRoles/72/interfaces":
			send(t, w, resourcePage(`{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`))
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
	code, out, errs := invoke(t, path, confirmed(t, path, "dns", "record", "delete", "44", "--zone", "example.test", "--apply", "--deploy")...)
	if code != 1 || deleted.Load() != 1 || dnsSubmitted.Load() != 2 ||
		!strings.Contains(out, `"state":"partial"`) ||
		!strings.Contains(out, `"server_id":201,"task_id":103,"state":"QUEUED"`) {
		t.Fatalf("DNS exit %d, deleted %d, submissions %d, stdout %s, stderr %s", code, deleted.Load(), dnsSubmitted.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, "dhcp", "range", "update", "9", "--network", "192.0.2.0/24", "--name", "office", "--apply", "--deploy")
	if code != 0 || updated.Load() != 1 || dhcpSubmitted.Load() != 1 || !strings.Contains(out, `"state":"submitted"`) {
		t.Fatalf("DHCP exit %d, updated %d, submissions %d, stdout %s, stderr %s", code, updated.Load(), dhcpSubmitted.Load(), out, errs)
	}
}

func TestDeployOptionsRequireService(t *testing.T) {
	t.Parallel()
	for _, options := range [][]string{
		{"--apply"}, {"--server-id=10"}, {"--network", "192.0.2.0/24"}, {"--apply", "--wait"},
	} {
		code, out, diag := invokeHuman(t, "/missing/bam.yml", append([]string{"deploy"}, options...)...)
		if code != 2 || out != "" || !strings.Contains(diag, "bam deploy dns") || !strings.Contains(diag, "bam deploy dhcp") {
			t.Errorf("%v exit %d, stdout %s, stderr %s", options, code, out, diag)
		}
	}
}

func TestDeployPreviewExplainsHowToApply(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/servers/200" {
			t.Errorf("unexpected deployment request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		send(t, w, `{"id":200,"type":"Server","name":"BDDS01","configuration":{"id":1}}`)
	})
	code, out, errs := invokeHuman(t, path, "deploy", "dns", "--server-id", "200")
	if code != 0 || !strings.Contains(out, "BDDS01") || !strings.Contains(out, "--apply") || !strings.Contains(out, "完整服务部署") {
		t.Fatalf("preview exit %d, stdout %s, stderr %s", code, out, errs)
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
	code, out, errs := invoke(t, path, "deploy", "dns", "--apply", "--server-id", "200", "--wait")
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
		empty := out == ""
		if format == "json" {
			var d struct {
				Status string
				Result json.RawMessage
			}
			empty = json.Unmarshal([]byte(out), &d) == nil && d.Status == "incomplete" && string(d.Result) == "null"
		}
		want := "部署任务 42"
		if format == "json" {
			want = "operation_failed"
		}
		if code != 1 || !empty || !strings.Contains(diag, want) {
			t.Errorf("%s: exit %d, report %q, diagnostic %q", format, code, out, diag)
		}
	}
}

func TestDeployChecksTaskIdentityOnSubmissionAndWait(t *testing.T) {
	for _, tc := range []struct{ name, kind, service string }{
		{"kind", "ValidationDeployment", "DNS"},
		{"service", "FullDeployment", "DHCPv4"},
	} {
		for _, onSubmit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/submit=%t", tc.name, onSubmit), func(t *testing.T) {
				var polls atomic.Int32
				mismatch := fmt.Sprintf(`{"id":30,"type":%q,"service":%q,"state":"COMPLETED"}`, tc.kind, tc.service)
				path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /api/v2/servers/20":
						send(t, w, `{"id":20,"type":"Server","configuration":{"id":1}}`)
					case "POST /api/v2/servers/20/deployments":
						if onSubmit {
							send(t, w, mismatch)
						} else {
							send(t, w, `{"id":30,"type":"FullDeployment","state":"QUEUED"}`)
						}
					case "GET /api/v2/deployments/30":
						polls.Add(1)
						send(t, w, mismatch)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				})
				code, out, _ := invoke(t, path, "deploy", "dns", "--apply", "--server-id=20", "--wait")
				var rows []workflow.Deployment
				if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || code != 1 {
					t.Fatalf("exit %d, result %s, parse error %v", code, out, err)
				}
				r := rows[0]
				if onSubmit {
					if r.State != "unconfirmed" || r.TaskID != 0 || polls.Load() != 0 {
						t.Errorf("tracked a different operation: %+v, polls %d", r, polls.Load())
					}
				} else if r.State != "QUEUED" || r.TaskID != 30 || !r.WaitUnconfirmed || polls.Load() != 1 {
					t.Errorf("lost the last verified receipt: %+v, polls %d", r, polls.Load())
				}
			})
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
	code := cli.Run(ctx, []string{"--config", path, "--json", "deploy", "dns", "--apply", "--server-id", "1,2,3", "--wait"}, &out, &diagnostic)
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

func TestDeployUsesFreeSlotForSixthServer(t *testing.T) {
	submitted, polled := make(chan struct{}), make(chan struct{})
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.Path, "/")
		id := parts[4]
		if parts[3] == "servers" && r.Method == http.MethodGet {
			send(t, w, fmt.Sprintf(`{"id":%s,"type":"Server","configuration":{"id":1}}`, id))
			return
		}
		release, state := submitted, "QUEUED"
		if parts[3] == "deployments" {
			release, state = polled, "COMPLETED"
		}
		switch id {
		case "6":
			close(release)
		case "1":
			select {
			case <-release:
			case <-time.After(2 * time.Second):
				t.Errorf("server 6 did not start while server 1 was pending (%s)", r.Method)
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			case <-r.Context().Done():
				return
			}
		}
		send(t, w, fmt.Sprintf(`{"id":%s,"type":"FullDeployment","state":%q}`, id, state))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var out, diag bytes.Buffer
	code := cli.Run(ctx, []string{"--config", path, "--json", "deploy", "dns", "--apply", "--server-id=1,2,3,4,5,6", "--wait"}, &out, &diag)
	var report struct{ Result []workflow.Deployment }
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || code != 0 || len(report.Result) != 6 {
		t.Fatalf("exit=%d error=%v report=%s stderr=%s", code, err, &out, &diag)
	}
	for i, row := range report.Result {
		if row.State != "COMPLETED" || row.TaskID != int64(i+1) {
			t.Errorf("unexpected receipt %+v", row)
		}
	}
}

func TestDeployRejectsTaskIDSharedByServers(t *testing.T) {
	for _, wait := range []bool{false, true} {
		t.Run(fmt.Sprint(wait), func(t *testing.T) {
			var sharedPolls, otherPolls atomic.Int32
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				parts := strings.Split(r.URL.Path, "/")
				id := parts[4]
				if parts[3] == "servers" && r.Method == http.MethodGet {
					send(t, w, fmt.Sprintf(`{"id":%s,"type":"Server","configuration":{"id":1}}`, id))
					return
				}
				if parts[3] == "servers" {
					if id != "3" {
						id = "75"
					}
					send(t, w, fmt.Sprintf(`{"id":%s,"type":"FullDeployment","state":"QUEUED"}`, id))
					return
				}
				if id == "75" {
					sharedPolls.Add(1)
				} else {
					otherPolls.Add(1)
				}
				send(t, w, fmt.Sprintf(`{"id":%s,"type":"FullDeployment","state":"COMPLETED"}`, id))
			})
			args := []string{"deploy", "dns", "--apply", "--server-id=1,2,3"}
			want := "QUEUED"
			if wait {
				args = append(args, "--wait")
				want = "COMPLETED"
			}
			code, out, _ := invoke(t, path, args...)
			var rows []workflow.Deployment
			if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 3 || code != 1 {
				t.Fatalf("exit=%d result=%s", code, out)
			}
			for _, r := range rows[:2] {
				if r.State != "unconfirmed" || r.TaskID != 75 || !strings.Contains(r.Message, "75") {
					t.Errorf("shared receipt: %+v", r)
				}
			}
			if rows[2].State != want || sharedPolls.Load() != 0 || (otherPolls.Load() == 1) != wait {
				t.Fatalf("result=%s shared/other polls=%d/%d", out, sharedPolls.Load(), otherPolls.Load())
			}
		})
	}
}

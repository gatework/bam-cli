package cli_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/internal/cli"
)

func TestAddressLookupShowsAllocationSummary(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, `{"count":1,"data":[{"id":60,"type":"IPv4Network","name":"Office","configuration":{"id":1},"range":"192.0.2.0/24","gateway":"192.0.2.254","usage":{"assigned":128,"total":254,"unassigned":126}}]}`)
		case "GET /api/v2/addresses":
			if !strings.Contains(r.URL.Query().Get("filter"), "192.0.2.20") {
				send(t, w, `{"count":0,"data":[]}`)
				return
			}
			send(t, w, `{"count":1,"data":[{"id":8,"type":"IPv4Address","name":"office-client","configuration":{"id":1},"address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"id":9,"address":"C0-C7-DB-D1-EA-E8"},"leaseDateTime":"2026-11-25T06:53:26Z","leaseExpirationDateTime":"2026-11-25T14:53:26Z"}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, args := range [][]string{{"ipam", "address", "get", "192.0.2.20"}, {"192.0.2.20"}, {"ip", "192.0.2.20"}} {
		var out, errs bytes.Buffer
		code := cli.Run(t.Context(), append([]string{"--config", path}, args...), &out, &errs)
		for _, want := range []string{"192.0.2.20 · DHCP 固定绑定", "office-client", "C0:C7:DB:D1:EA:E8", "192.0.2.0/24 · Office", "192.0.2.254", "租约到期", "UTC"} {
			if code != 0 || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "configuration") {
				t.Fatalf("%v, exit %d, missing %q, stdout %q, stderr %q", args, code, want, out.String(), errs.String())
			}
		}
		if strings.Contains(out.String(), "地址用量") || strings.Contains(out.String(), "租约开始") {
			t.Fatalf("summary included detailed fields: %s", &out)
		}
		out.Reset()
		errs.Reset()
		code = cli.Run(t.Context(), append(append([]string{"--config", path}, args...), "--detail"), &out, &errs)
		for _, want := range []string{"已分配 128 / 254（50.4%）", "126 个地址", "租约开始"} {
			if code != 0 || !strings.Contains(out.String(), want) {
				t.Fatalf("%v --detail, exit %d, missing %q, stdout %q, stderr %q", args, code, want, out.String(), errs.String())
			}
		}
	}
	code, out, errs := invoke(t, path, "ipam", "address", "get", "192.0.2.20")
	if code != 0 || !strings.Contains(out, `"state":"DHCP_RESERVED"`) || !strings.Contains(out, `"network":`) {
		t.Fatalf("JSON exit %d, stdout %s, stderr %s", code, out, errs)
	}
	var stdout, stderr bytes.Buffer
	code = cli.Run(t.Context(), []string{"--config", path, "ipam", "address", "get", "192.0.2.21"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "192.0.2.21 · 未找到分配记录") || !strings.Contains(stdout.String(), "192.0.2.0/24") {
		t.Fatalf("unallocated exit %d, stdout %s, stderr %s", code, &stdout, &stderr)
	}
}

func TestIPAssignShowsExistingBinding(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, `{"count":1,"data":[{"id":60,"type":"IPv4Network","configuration":{"id":1},"name":"Office","range":"192.0.2.0/24","gateway":"192.0.2.254"}]}`)
		case "GET /api/v2/addresses":
			send(t, w, `{"count":1,"data":[{"id":8,"type":"IPv4Address","name":"office-client","configuration":{"id":1},"address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"id":9,"address":"02:00:00:00:00:20"}}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, fixture := range []struct {
		extra []string
		exit  int
	}{{nil, 0}, {[]string{"02:00:00:00:00:20"}, 0}, {[]string{"02:00:00:00:00:21"}, 2}} {
		var out, stderr bytes.Buffer
		args := append([]string{"--config", path, "ip-assign", "192.0.2.20"}, fixture.extra...)
		code := cli.Run(t.Context(), args, &out, &stderr)
		for _, field := range []string{"192.0.2.20", "02:00:00:00:00:20", "office-client", "192.0.2.0/24", "192.0.2.254"} {
			if code != fixture.exit || !strings.Contains(out.String(), field) {
				t.Fatalf("exit %d, missing %q, stdout %s, stderr %s", code, field, &out, &stderr)
			}
		}
	}
	code, result, errs := invoke(t, path, "ip-assign", "192.0.2.20")
	if code != 0 || !strings.Contains(result, `"state":"unchanged"`) || !strings.Contains(result, `"binding":{"address":`) {
		t.Fatalf("JSON exit %d, stdout %s, stderr %s", code, result, errs)
	}
}

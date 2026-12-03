package cli_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam-cli/internal/cli"
)

func TestMACLookupChecksAssociationAndPreservesEarlierPages(t *testing.T) {
	const mac = `{"id":9,"type":"MACAddress","address":"02-00-00-00-00-20"}`
	const address = `{"id":8,"type":"IPv6Address","address":"2001:db8::20","state":"DHCP_FREE"}`
	for _, tc := range []struct {
		name, parent, page string
		visits             int32
		hasAddress         bool
	}{
		{"wrong MAC from search", strings.Replace(mac, "00-20", "00-21", 1), resourcePage(address), 0, false},
		{"foreign MAC from search", strings.Replace(mac, `"id":9`, `"id":9,"configuration":{"id":2}`, 1), resourcePage(address), 0, false},
		{"foreign associated IP", mac, resourcePage(strings.Replace(address, `"id":8`, `"id":8,"configuration":{"id":2}`, 1)), 1, false},
		{"IPv4 record with IPv6 address", mac, resourcePage(strings.Replace(address, "IPv6Address", "IPv4Address", 1)), 1, false},
		{"later address page unavailable", mac, `{"count":1,"data":[` + address + `],"_links":{"next":{"href":"?offset=1"}}}`, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var visits atomic.Int32
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/configurations/1/macAddresses":
					send(t, w, resourcePage(tc.parent))
				case "/api/v2/macAddresses/9/addresses":
					visits.Add(1)
					if r.URL.Query().Get("offset") == "1" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					send(t, w, tc.page)
				default:
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			code, out, errs := invoke(t, path, "ipam", "address", "list", "--mac", "02:00:00:00:00:20")
			if code != 1 || errs == "" || visits.Load() != tc.visits || strings.Contains(out, "2001:db8::20") != tc.hasAddress {
				t.Fatalf("exit %d, address requests %d, result %s, stderr %s", code, visits.Load(), out, errs)
			}
		})
	}
}

func TestNetworkLookupStopsOnceAmbiguityIsProven(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		pages      int32
		wantErr    string
	}{
		{"two exact networks", resourcePage(dhcpNetwork, strings.Replace(dhcpNetwork, `"id":61`, `"id":62`, 1)), 1, "匹配到多项"},
		{"unread page can still contain a match", resourcePage(dhcpNetwork), 2, "403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages atomic.Int32
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/networks" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				pages.Add(1)
				if r.URL.Query().Get("offset") == "20" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				send(t, w, strings.TrimSuffix(tc.data, "}")+`,"_links":{"next":{"href":"?offset=20"}}}`)
			})
			code, out, errs := invokeHuman(t, path, "ipam", "network", "add", dhcpCIDR, "--no-deploy")
			if code != 1 || out != "" || pages.Load() != tc.pages || !strings.Contains(errs, tc.wantErr) {
				t.Fatalf("exit %d, pages %d, result %s, stderr %s", code, pages.Load(), out, errs)
			}
		})
	}
}

func TestIPAMListsKeepResultsInTheRequestedScope(t *testing.T) {
	const reservation = `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED","configuration":{"id":1}}`
	for _, tc := range []struct {
		name  string
		args  []string
		route string
		row   string
	}{
		{"global network filter ignored", []string{"ipam", "network", "list"}, "GET /networks",
			strings.Replace(dhcpNetwork, `"configuration":{"id":1}`, `"configuration":{"id":2}`, 1)},
		{"different allocation state", []string{"dhcp", "reservation", "list", "--network", dhcpCIDR},
			"GET /networks/61/addresses", strings.Replace(reservation, "DHCP_RESERVED", "DHCP_FREE", 1)},
		{"reservation outside the subnet", []string{"dhcp", "reservation", "list", "--network", dhcpCIDR},
			"GET /networks/61/addresses", strings.Replace(reservation, "192.0.2.20", "198.51.100.20", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockDHCPTargets(t, map[string]string{tc.route: resourcePage(tc.row)}, "")
			code, out, errs := invoke(t, path, tc.args...)
			if code != 1 || errs == "" || out != "" || len(writeCalls(calls())) != 0 {
				t.Fatalf("exit %d, requests %v, result %s, stderr %s", code, calls(), out, errs)
			}
		})
	}
}

func TestAddressLookupShowsAllocationSummary(t *testing.T) {
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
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
		args = append(args, "--live")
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
	code, out, errs := invokeNative(t, "/no-bam-credentials", "--json", "ipam", "address", "get", "192.0.2.20")
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(out)); err != nil {
		t.Fatal(err)
	}
	out = compact.String()
	if code != 0 || !strings.Contains(out, `"state":"DHCP_RESERVED"`) || !strings.Contains(out, `"network_cidr":"192.0.2.0/24"`) || !strings.Contains(out, `"source":"stored"`) {
		t.Fatalf("JSON exit %d, stdout %s, stderr %s", code, out, errs)
	}
	var stdout, stderr bytes.Buffer
	code = cli.Run(t.Context(), []string{"--config", path, "ipam", "address", "get", "192.0.2.21", "--live"}, &stdout, &stderr)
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

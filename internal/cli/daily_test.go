package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam-cli/internal/cli"
)

func TestDailyRecordSet(t *testing.T) {
	var writes, external atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		const old = `{"id":51,"type":"GenericRecord","name":"app","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.20","ttl":300}`
		const other = `{"id":52,"type":"TXTRecord","name":"app","absoluteName":"app.example.test","text":"keep"}`
		const host = `{"id":53,"type":"HostRecord","name":"target","absoluteName":"target.example.test"}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
				send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","name":"example.test","absoluteName":"example.test","view":{"id":10}}]}`)
			} else {
				send(t, w, `{"count":0,"data":[]}`)
			}
		case "GET /api/v2/views/10/zones":
			send(t, w, `{"count":1,"data":[{"id":45,"type":"ExternalHostsZone","view":{"id":10}}]}`)
		case "GET /api/v2/zones/45/resourceRecords":
			send(t, w, `{"count":0,"data":[]}`)
		case "POST /api/v2/zones/45/resourceRecords":
			external.Add(1)
			data := readObject(t, r)
			if string(data["name"]) != `"origin.external.test"` {
				t.Errorf("unexpected external host: %s", data)
			}
			data["id"] = json.RawMessage("55")
			sendObject(t, w, data)
		case "GET /api/v2/zones/43/deploymentRoles":
			send(t, w, `{"count":0,"data":[]}`)
		case "GET /api/v2/zones/43/resourceRecords":
			send(t, w, `{"count":3,"data":[`+old+`,`+other+`,`+host+`]}`)
		case "POST /api/v2/zones/43/resourceRecords":
			writes.Add(1)
			data := readObject(t, r)
			switch string(data["type"]) {
			case `"GenericRecord"`:
				if string(data["ttl"]) != "300" || string(data["rdata"]) != `"192.0.2.21"` {
					t.Errorf("unexpected A record: %s", data)
				}
			case `"AliasRecord"`:
				want := `{"id":53}`
				if string(data["name"]) == `"external"` {
					want = `{"id":55,"type":"ExternalHostRecord"}`
				}
				if string(data["linkedRecord"]) != want {
					t.Errorf("unexpected target: %s", data)
				}
			default:
				t.Errorf("unexpected record: %s", data)
			}
			data["id"] = json.RawMessage("54")
			data["absoluteName"] = json.RawMessage(strings.TrimSuffix(string(data["name"]), `"`) + `.example.test"`)
			sendObject(t, w, data)
		case "GET /api/v2/resourceRecords/51":
			send(t, w, old)
		case "DELETE /api/v2/resourceRecords/51":
			writes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	check := func(wantWrites int64, args ...string) string {
		t.Helper()
		code, out, stderr := invoke(t, path, append(args, "--no-deploy")...)
		if code != 0 || writes.Load() != wantWrites {
			t.Fatalf("%v: exit %d, writes %d, stdout %s, stderr %s", args, code, writes.Load(), out, stderr)
		}
		return out
	}
	check(0, "dns", "app.example.test", "192.0.2.20", "192.0.2.21", "--dry-run")
	check(1, "dns", "app.example.test", "192.0.2.20", "192.0.2.21", "192.0.2.21")
	check(3, "dns", "app.example.test", "192.0.2.21", "--replace")
	check(4, "dns", "alias.example.test", "--cname", "target.example.test")
	check(5, "dns", "external.example.test", "--cname", "origin.external.test", "--external")
	if external.Load() != 1 {
		t.Fatal("external host was not created")
	}
}

func TestDailyPoolDefaultsAndOverrides(t *testing.T) {
	var writes atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, `{"count":0,"data":[]}`)
		case "GET /api/v2/blocks":
			send(t, w, `{"count":1,"data":[{"id":5,"type":"IPv4Block","range":"192.0.0.0/16","configuration":{"id":1}}]}`)
		case "POST /api/v2/blocks/5/networks":
			data := readObject(t, r)
			if string(data["gateway"]) != `"192.0.2.254"` {
				t.Errorf("unexpected network: %s", data)
			}
			writes.Add(1)
			data["id"] = json.RawMessage("60")
			sendObject(t, w, data)
		case "POST /api/v2/networks/60/deploymentOptions":
			data := readObject(t, r)
			if code := string(data["code"]); code == "3" && string(data["value"]) != `["192.0.2.254"]` ||
				code == "6" && string(data["value"]) != `["10.250.101.243"]` || code != "3" && code != "6" {
				t.Errorf("unexpected DHCP option: %s", data)
			}
			writes.Add(1)
			data["id"] = json.RawMessage("61")
			sendObject(t, w, data)
		case "POST /api/v2/networks/60/ranges":
			data := readObject(t, r)
			if string(data["range"]) != `"192.0.2.1-192.0.2.200"` {
				t.Errorf("unexpected range: %s", data)
			}
			writes.Add(1)
			data["id"] = json.RawMessage("62")
			sendObject(t, w, data)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "dhcp-pool", "add", "192.0.2.0/24", "--gateway", "192.0.2.1", "--dns", "192.0.2.53,192.0.2.54", "--no-deploy", "--dry-run")
	if code != 0 || writes.Load() != 0 || !strings.Contains(out, "192.0.2.2-192.0.2.200") ||
		!strings.Contains(out, `"value":["192.0.2.53","192.0.2.54"]`) {
		t.Fatalf("preview: exit %d, writes %d, stdout %s, stderr %s", code, writes.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, "dhcp-pool", "add", "192.0.2.0/24", "--no-deploy")
	if code != 0 || writes.Load() != 4 {
		t.Fatalf("create: exit %d, writes %d, stdout %s, stderr %s", code, writes.Load(), out, errs)
	}
}

func readObject(t *testing.T, r *http.Request) map[string]json.RawMessage {
	t.Helper()
	data := make(map[string]json.RawMessage)
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		t.Error(err)
	}
	return data
}

func sendObject(t *testing.T, w http.ResponseWriter, data map[string]json.RawMessage) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		t.Error(fmt.Errorf("write fixture: %w", err))
	}
}

func TestDailyPoolUpdatesNetworkOption(t *testing.T) {
	var writes atomic.Int64
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		const setting = `{"id":61,"type":"DHCPv4ClientOption","code":6,"value":["192.0.2.53"],"serverScope":null}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, `{"count":1,"data":[{"id":60,"type":"IPv4Network","range":"192.0.2.0/24","configuration":{"id":1},"gateway":"192.0.2.254"}]}`)
		case "GET /api/v2/networks/60/ranges":
			send(t, w, `{"count":2,"data":[{"id":62,"type":"IPv4DHCPRange","range":"192.0.2.10 - 192.0.2.20"},{"id":63,"type":"IPv4DHCPRange","range":"192.0.2.30 - 192.0.2.40"}]}`)
		case "GET /api/v2/networks/60/deploymentOptions":
			send(t, w, `{"count":1,"data":[`+setting+`]}`)
		case "GET /api/v2/deploymentOptions/61":
			send(t, w, setting)
		case "PUT /api/v2/deploymentOptions/61":
			writes.Add(1)
			data := readObject(t, r)
			if string(data["value"]) != `["192.0.2.54","192.0.2.53"]` {
				t.Errorf("unexpected DNS preference order in %s", data)
			}
			send(t, w, `{"id":61,"type":"DHCPv4ClientOption","code":6,"value":["192.0.2.54","192.0.2.53"]}`)
		case "GET /api/v2/ranges/62":
			send(t, w, `{"id":62,"type":"IPv4DHCPRange","range":"192.0.2.10 - 192.0.2.20"}`)
		case "PUT /api/v2/ranges/62":
			writes.Add(1)
			data := readObject(t, r)
			if string(data["range"]) != `"192.0.2.10-192.0.2.24"` {
				t.Errorf("unexpected range: %s", data)
			}
			send(t, w, `{"id":62,"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.24"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, args := range [][]string{{"dhcp-pool", "192.0.2.0/24"}, {"dhcp-pool", "show", "192.0.2.0/24"}} {
		code, out, errs := invoke(t, path, args...)
		if code != 0 || writes.Load() != 0 || !strings.Contains(out, "192.0.2.10 - 192.0.2.20") ||
			!strings.Contains(out, "192.0.2.30 - 192.0.2.40") || !strings.Contains(out, "192.0.2.53") {
			t.Fatalf("show: exit %d, result %s, errors %s", code, out, errs)
		}
	}
	for _, args := range [][]string{{}, {"--dns", "192.0.2.53"}} {
		code, out, errs := invoke(t, path, append([]string{"dhcp-pool", "add", "192.0.2.0/24", "--no-deploy"}, args...)...)
		if code != 0 || writes.Load() != 0 || !strings.Contains(out, `"state":"unchanged"`) {
			t.Fatalf("unchanged: exit %d, result %s, errors %s", code, out, errs)
		}
	}
	code, _, errs := invoke(t, path, "dhcp-pool", "add", "192.0.2.0/24", "--gateway", "192.0.2.12", "--no-deploy")
	if code == 0 || writes.Load() != 0 || !strings.Contains(errs, "现有地址池") {
		t.Fatalf("gateway conflict: exit %d, writes %d, errors %s", code, writes.Load(), errs)
	}
	code, out, errs := invoke(t, path, "dhcp-pool", "update", "192.0.2.0/24", "--dns", "192.0.2.54,192.0.2.53", "--no-deploy")
	if code != 0 || writes.Load() != 1 || !strings.Contains(out, "update_dhcp_option") {
		t.Fatalf("update: exit %d, writes %d, result %s, errors %s", code, writes.Load(), out, errs)
	}
	code, out, errs = invoke(t, path, "dhcp-pool", "update", "192.0.2.0/24", "--start", "192.0.2.10",
		"--end", "192.0.2.20", "--range-id", "62", "--no-deploy")
	if code != 0 || writes.Load() != 1 || !strings.Contains(out, `"state":"unchanged"`) {
		t.Fatalf("unchanged range: exit %d, result %s, errors %s", code, out, errs)
	}
	resize := []string{"dhcp-pool", "update", "192.0.2.0/24", "--start", "192.0.2.10", "--end", "192.0.2.24", "--no-deploy"}
	code, _, errs = invoke(t, path, resize...)
	if code == 0 || writes.Load() != 1 || !strings.Contains(errs, "--range-id") {
		t.Fatalf("ambiguous range: exit %d, writes %d, errors %s", code, writes.Load(), errs)
	}
	code, out, errs = invoke(t, path, append(resize, "--range-id", "62")...)
	if code != 0 || writes.Load() != 2 || !strings.Contains(out, "update_range") {
		t.Fatalf("resize: exit %d, writes %d, result %s, errors %s", code, writes.Load(), out, errs)
	}
}

func TestDailyMACReturnsActiveAndHistoricalAddresses(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/configurations/1/macAddresses":
			if !strings.Contains(r.URL.Query().Get("filter"), "02-00-00-00-00-20") {
				t.Errorf("MAC was not normalized: %s", r.URL)
			}
			send(t, w, `{"count":1,"data":[{"id":9,"type":"MACAddress","address":"02-00-00-00-00-20"}]}`)
		case "GET /api/v2/macAddresses/9/addresses":
			send(t, w, `{"count":2,"data":[{"id":1,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED"},{"id":2,"type":"IPv4Address","address":"192.0.2.21","state":"DHCP_FREE"}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, errs := invoke(t, path, "ip", "0200.0000.0020")
	if code != 0 || !strings.Contains(out, "DHCP_RESERVED") || !strings.Contains(out, "DHCP_FREE") {
		t.Fatalf("lookup: exit %d, result %s, errors %s", code, out, errs)
	}
}

func TestDailyDNSAddsNewNameUnderForwardingZone(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/views/10/deploymentRoles", "GET /api/v2/zones/43/deploymentRoles":
			send(t, w, `{"count":1,"data":[{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}]}`)
		case "GET /api/v2/deploymentRoles/70/interfaces":
			send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface"}]}`)
		case "GET /api/v2/interfaces/101":
			send(t, w, `{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`)
		case "GET /api/v2/zones":
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
				send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","name":"example.test","absoluteName":"example.test","view":{"id":10}}]}`)
			} else {
				send(t, w, `{"count":0,"data":[]}`)
			}
		case "GET /api/v2/zones/43/resourceRecords":
			send(t, w, `{"count":1,"data":[{"id":55,"type":"GenericRecord","absoluteName":"old.example.test","recordType":"A","rdata":"192.0.2.2"}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	args := []string{"dns", "new.example.test", "192.0.2.1", "--dry-run", "--no-deploy"}
	code, out, errs := invoke(t, path, args...)
	if code != 0 || !strings.Contains(out, `"action":"create_zone"`) ||
		!strings.Contains(out, `"action":"create_record"`) || strings.Contains(out, "delete_zone") {
		t.Fatalf("new child: exit %d, result %s, errors %s", code, out, errs)
	}
	for _, protected := range []string{"example.test", "old.example.test"} {
		args[1] = protected
		code, out, errs := invoke(t, path, args...)
		if code != 2 || out != "" || !strings.Contains(errs, "已有") {
			t.Fatalf("existing %s: exit %d, result %s, errors %s", protected, code, out, errs)
		}
	}
}

func TestDailyDNSApexUsesAbsoluteName(t *testing.T) {
	var wrongOwner atomic.Bool
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			send(t, w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			send(t, w, `{"count":1,"data":[{"id":43,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}]}`)
		case "GET /api/v2/zones/43/deploymentRoles", "GET /api/v2/zones/43/resourceRecords", "GET /api/v2/addresses":
			send(t, w, `{"count":0,"data":[]}`)
		case "POST /api/v2/zones/43/resourceRecords":
			data := readObject(t, r)
			if r.Header.Get("x-bcn-same-as-zone") != "true" || data["name"] != nil || string(data["absoluteName"]) != `"app.example.test"` {
				t.Errorf("apex request: %s", data)
			}
			data["id"] = json.RawMessage("54")
			if wrongOwner.Load() {
				data["absoluteName"] = json.RawMessage(`"app.app.example.test"`)
			}
			sendObject(t, w, data)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	var out, errs bytes.Buffer
	args := []string{"--config", path, "dns", "app.example.test", "192.0.2.20", "--no-deploy"}
	code := cli.Run(t.Context(), args, &out, &errs)
	if code != 0 || out.String() != "app.example.test · 已写入 BAM\n  A  192.0.2.20\n" || errs.Len() != 0 {
		t.Fatalf("success: exit %d, stdout %q, stderr %q", code, &out, &errs)
	}
	wrongOwner.Store(true)
	out.Reset()
	errs.Reset()
	code = cli.Run(t.Context(), args, &out, &errs)
	if code != 1 || !strings.Contains(out.String(), "写入未完成") ||
		!strings.Contains(errs.String(), "app.app.example.test") || !strings.Contains(errs.String(), "54") {
		t.Fatalf("wrong owner: exit %d, stdout %q, stderr %q", code, &out, &errs)
	}
}

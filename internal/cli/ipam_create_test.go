package cli_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReservationConversionRechecksCurrentLease(t *testing.T) {
	const lease = `{"id":9,"type":"IPv4Address","name":"old","address":"192.0.2.15","state":"DHCP_LEASED","configuration":{"id":1},"macAddress":{"address":"02:00:00:00:00:01"},"retained":17}`
	for _, tc := range []struct {
		name    string
		current string
	}{
		{"client reassigned", strings.Replace(lease, "00:01", "00:02", 1)},
		{"configuration changed", strings.Replace(lease, `"id":1`, `"id":2`, 1)},
		{"network changed", strings.Replace(lease, `"id":9`, `"id":9,"_links":{"up":{"href":"/api/v2/networks/66"}}`, 1)},
		{"address reclaimed", strings.Replace(lease, "DHCP_LEASED", "GATEWAY", 1)},
		{"same client", lease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int64
			path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v2/networks":
					send(t, w, resourcePage(dhcpNetwork))
				case "GET /api/v2/addresses":
					send(t, w, resourcePage(lease))
				case "GET /api/v2/addresses/9":
					send(t, w, tc.current)
				case "PUT /api/v2/addresses/9":
					writes.Add(1)
					body := readObject(t, r)
					if string(body["name"]) != `"printer"` || string(body["retained"]) != "17" {
						t.Errorf("lost requested name or unrelated address data: %s", body)
					}
					sendObject(t, w, body)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			code, out, errs := invoke(t, path, "dhcp", "reservation", "add", "192.0.2.15",
				"--mac", "02:00:00:00:00:01", "--name", "printer", "--apply")
			if tc.current == lease {
				if code != 0 || writes.Load() != 1 {
					t.Fatalf("exit %d, writes %d, result %s, stderr %s", code, writes.Load(), out, errs)
				}
			} else if code == 0 || writes.Load() != 0 || !strings.Contains(out, `"state":"not_started"`) {
				t.Fatalf("exit %d, writes %d, result %s, stderr %s", code, writes.Load(), out, errs)
			}
		})
	}
}

func TestReservationCreationRequiresConsistentReceipt(t *testing.T) {
	const created = `{"id":64,"type":"IPv4Address","state":"DHCP_RESERVED","address":"192.0.2.40","macAddress":{"address":"02:00:00:00:00:40"}}`
	const post = "POST /networks/61/addresses"
	for _, tc := range []struct{ name, reply string }{
		{"different address", strings.Replace(created, "192.0.2.40", "192.0.2.41", 1)},
		{"different client", strings.Replace(created, "00:40", "00:41", 1)},
		{"different network", strings.Replace(created, `"id":64`, `"id":64,"_links":{"up":{"href":"/api/v2/networks/70"}}`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockDHCPTargets(t, map[string]string{post: tc.reply}, "")
			code, out, errs := invoke(t, path, "dhcp", "reservation", "add", "192.0.2.40", "--mac", "02:00:00:00:00:40", "--apply", "--deploy")
			if writes := writeCalls(calls()); code != 1 || !slices.Equal(writes, []string{post}) ||
				!strings.Contains(out, `"state":"unconfirmed"`) || !strings.Contains(out, `"id":64`) {
				t.Fatalf("exit %d, writes %v, result %s, stderr %s", code, writes, out, errs)
			}
		})
	}
}

func TestDHCPPoolStopsAfterMismatchedIPAMCreate(t *testing.T) {
	const networkPost = "POST /blocks/5/networks"
	const blockPost = "POST /configurations/1/blocks"
	for _, tc := range []struct {
		name   string
		route  string
		reply  string
		action string
		id     int64
	}{
		{"network range", networkPost, strings.Replace(dhcpNetwork, dhcpCIDR, "198.51.100.0/24", 1), "create_network", 61},
		{"network configuration", networkPost,
			strings.Replace(dhcpNetwork, `"configuration":{"id":1}`, `"configuration":{"id":2}`, 1), "create_network", 61},
		{"network parent", networkPost, strings.Replace(dhcpNetwork, "/api/v2/blocks/5", "/api/v2/blocks/4", 1), "create_network", 61},
		{"new root block parent without deployment", blockPost, dhcpBlock, "create_block", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := map[string]string{"GET /networks": resourcePage(), tc.route: tc.reply}
			args := []string{"dhcp-pool", "add", dhcpCIDR, "--apply", "--deploy"}
			if tc.route == blockPost {
				replies["GET /blocks"] = resourcePage()
				args = args[:len(args)-1]
			}
			path, requests := mockDHCPTargets(t, replies, "")
			code, out, errs := invoke(t, path, args...)
			if writes := writeCalls(requests()); !slices.Equal(writes, []string{tc.route}) {
				t.Errorf("writes after scope mismatch: got %v, want only %s", writes, tc.route)
			}
			var change struct {
				State string
				Steps []struct {
					Action, State string
					Result        struct{ ID int64 }
				}
			}
			if err := json.Unmarshal([]byte(out), &change); err != nil {
				t.Fatalf("decode change result: %v; stdout %s, stderr %s", err, out, errs)
			}
			if code != 1 || errs == "" || change.State != "unconfirmed" || len(change.Steps) < 2 {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
			first := change.Steps[0]
			if first.Action != tc.action || first.State != "unconfirmed" || first.Result.ID != tc.id {
				t.Errorf("first write: got %+v, want %s unconfirmed with returned ID %d", first, tc.action, tc.id)
			}
			for _, step := range change.Steps[1:] {
				if step.State != "not_started" {
					t.Errorf("dependent step %s has state %s", step.Action, step.State)
				}
			}
		})
	}
}

func TestDHCPPoolAcceptsEquivalentCreatedBlockRange(t *testing.T) {
	block := strings.NewReplacer(
		"192.0.0.0/16", "192.0.0.0-192.0.255.255",
		"/api/v2/blocks/4", "/api/v2/configurations/1",
	).Replace(dhcpBlock)
	path, requests := mockDHCPTargets(t, map[string]string{
		"GET /networks":                 resourcePage(),
		"GET /blocks":                   resourcePage(),
		"POST /configurations/1/blocks": block,
	}, "")
	code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--apply")
	var change struct{ State string }
	if code != 0 || json.Unmarshal([]byte(out), &change) != nil || change.State != "complete" {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
	}
	want := []string{
		"POST /configurations/1/blocks", "POST /blocks/5/networks",
		"POST /networks/61/deploymentOptions", "POST /networks/61/deploymentOptions", "POST /networks/61/ranges",
	}
	if writes := writeCalls(requests()); !slices.Equal(writes, want) {
		t.Errorf("writes after equivalent block range: got %v, want %v", writes, want)
	}
}

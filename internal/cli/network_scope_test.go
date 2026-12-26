package cli_test

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNetworkScopeRecheckedBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
	}{
		{"different ID", `"id":61`, `"id":82`},
		{"different type", "IPv4Network", "IPv6Network"},
		{"different configuration", `"id":1`, `"id":8`},
		{"missing configuration", `"configuration":{"id":1},`, ""},
		{"overlapping network", dhcpCIDR, "192.0.2.0/25"},
		{"missing range", `"range":"192.0.2.0/24",`, ""},
	} {
		for _, action := range []string{"update", "delete", "pool gateway"} {
			t.Run(tc.name+"/"+action, func(t *testing.T) {
				current := strings.Replace(dhcpNetwork, tc.from, tc.to, 1)
				path, calls := mockDHCPTargets(t, map[string]string{"GET /networks/61": current}, "")
				args := []string{"ipam", "network", action, dhcpCIDR, "--apply"}
				switch action {
				case "update":
					args = append(args, "--name", "office")
				case "delete":
					args = confirmed(t, path, args...)
				case "pool gateway":
					args = []string{"dhcp-pool", "update", dhcpCIDR, "--gateway", "192.0.2.1", "--apply"}
				}
				code, out, diag := invoke(t, path, args...)
				if code == 0 || !strings.Contains(out, `"state":"not_started"`) ||
					!slices.Contains(calls(), "GET /networks/61") || len(writeCalls(calls())) != 0 {
					t.Fatalf("exit %d, result %s, error %s, requests %v", code, out, diag, calls())
				}
			})
		}
	}
}

func TestNetworkUpdatePreservesCurrentDocument(t *testing.T) {
	const extra = `{"revision":9007199254740993,"metadata":null}`
	current := strings.Replace(dhcpNetwork, `"id":61`, `"id":61,"vendor":`+extra, 1)
	var reads, writes atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/networks":
			send(t, w, resourcePage(dhcpNetwork))
		case "GET /api/v2/networks/61":
			reads.Add(1)
			send(t, w, current)
		case "PUT /api/v2/networks/61":
			writes.Add(1)
			doc := readObject(t, r)
			if string(doc["vendor"]) != extra || string(doc["name"]) != `"office"` ||
				string(doc["gateway"]) != `"192.0.2.254"` || doc["_links"] != nil ||
				r.Header.Get("X-BCN-Change-Control-Comment") != "change-123" {
				t.Errorf("unexpected network update %q", doc)
			}
			sendObject(t, w, doc)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	code, out, diag := invoke(t, path, "ipam", "network", "update", dhcpCIDR, "--name", "office", "--comment", "change-123", "--apply")
	if code != 0 || reads.Load() != 1 || writes.Load() != 1 {
		t.Fatalf("exit %d, result %s, error %s, reads %d, writes %d", code, out, diag, reads.Load(), writes.Load())
	}
}

func TestNetworkScopeMismatchInReceiptStopsPoolChanges(t *testing.T) {
	receipt := strings.Replace(dhcpNetwork, dhcpCIDR, "192.0.2.0/25", 1)
	path, calls := mockDHCPTargets(t, map[string]string{"PUT /networks/61": receipt}, "")
	code, out, diag := invoke(t, path, "dhcp-pool", "update", dhcpCIDR, "--gateway", "192.0.2.1", "--apply")
	if code == 0 || !strings.Contains(out, `"state":"unconfirmed"`) || !slices.Equal(writeCalls(calls()), []string{"PUT /networks/61"}) {
		t.Fatalf("exit %d, result %s, error %s, requests %v", code, out, diag, calls())
	}
}

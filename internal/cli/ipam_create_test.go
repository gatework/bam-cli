package cli_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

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
			args := []string{"dhcp-pool", "add", dhcpCIDR}
			if tc.route == blockPost {
				replies["GET /blocks"] = resourcePage()
				args = append(args, "--no-deploy")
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
	code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--no-deploy")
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

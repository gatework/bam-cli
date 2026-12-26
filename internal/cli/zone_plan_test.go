package cli_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestForwardRoleOwnershipAndPartialWrites(t *testing.T) {
	const zone = `{"id":90,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}`
	role := func(id int, kind string, parent int) string {
		return fmt.Sprintf(`{"id":%d,"type":"DNSDeploymentRole","roleType":%q,"view":{"id":10},"configuration":{"id":1},"_links":{"up":{"href":"/api/v2/zones/%d"}}}`, id, kind, parent)
	}
	primary, secondary, forwarding := role(71, "PRIMARY", 90), role(72, "SECONDARY", 90), role(73, "FORWARDING", 90)
	intf := func(id int) string {
		return resourcePage(fmt.Sprintf(`{"id":%d,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`, id))
	}
	const remove = "DELETE /deploymentRoles/72"
	const update = "PUT /deploymentRoles/71"
	const create = "POST /zones/90/deploymentRoles"
	for _, tc := range []struct {
		name     string
		override map[string]string
		writes   []string
		state    string
	}{
		{"selected zone", nil, []string{remove, update, "POST /servers/200/deployments DNS"}, "submitted"},
		{"other zone in list", map[string]string{"GET /zones/90/deploymentRoles": resourcePage(primary, role(72, "SECONDARY", 99), forwarding)}, nil, ""},
		{"other configuration in list", map[string]string{"GET /zones/90/deploymentRoles": resourcePage(strings.Replace(primary, `"configuration":{"id":1}`, `"configuration":{"id":2}`, 1), secondary, forwarding)}, nil, ""},
		{"other view before delete", map[string]string{"GET /deploymentRoles/72": strings.Replace(secondary, `"view":{"id":10}`, `"view":{"id":11}`, 1)}, nil, "not_started"},
		{"other parent before update", map[string]string{"GET /deploymentRoles/71": role(71, "PRIMARY", 99)}, []string{remove}, "partial"},
		{"other parent after update", map[string]string{update: role(71, "PRIMARY", 99)}, []string{remove, update}, "partial"},
		{"wrong role after create", map[string]string{"GET /zones/90/deploymentRoles": resourcePage(), create: role(74, "SECONDARY", 90)}, []string{create}, "unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := map[string]string{
				"GET /zones": resourcePage(zone), "GET /zones/90/deploymentRoles": resourcePage(primary, secondary, forwarding),
				"GET /deploymentRoles/71/interfaces": intf(102), "GET /deploymentRoles/72/interfaces": intf(103),
				"GET /deploymentRoles/73/interfaces": intf(100), "GET /deploymentRoles/71": primary, "GET /deploymentRoles/72": secondary,
				remove: "", update: primary, create: role(74, "PRIMARY", 90),
			}
			maps.Copy(responses, tc.override)
			path, calls := mockDHCPTargets(t, responses, "")
			cfg, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			profiles := "dns:\n  forward_profiles: {local: {primary: 101}, global: {primary: 102, secondaries: [103]}}\n"
			if err := os.WriteFile(path, []byte(strings.Replace(string(cfg), "dns:\n", profiles, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"dns-forward", "app.example.test", "--view", "10", "--apply", "--deploy"}
			if tc.state != "" && tc.state != "unconfirmed" {
				args = confirmed(t, path, args...)
			}
			code, out, stderr := invoke(t, path, args...)
			writes := writeCalls(calls())
			var result struct{ State string }
			if (code == 0) != (tc.state == "submitted") || !slices.Equal(writes, tc.writes) ||
				tc.state != "" && (json.Unmarshal([]byte(out), &result) != nil || result.State != tc.state) {
				t.Errorf("exit %d, writes %v, result %s, stderr %s", code, writes, out, stderr)
			}
		})
	}
}

func TestZoneRenameReceipt(t *testing.T) {
	const zone = `{"id":90,"type":"Zone","name":"app.prod","absoluteName":"app.prod.example.test","view":{"id":10}}`
	for _, tc := range []struct {
		name, fqdn string
		success    bool
	}{
		{"same parent", "web.example.test", true},
		{"different parent", "web.other.test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renamed := fmt.Sprintf(`{"id":90,"type":"Zone","name":"web","absoluteName":%q,"view":{"id":10}}`, tc.fqdn)
			path, calls := mockDHCPTargets(t, map[string]string{
				"GET /zones": resourcePage(zone), "GET /zones/90": zone, "PUT /zones/90": renamed,
			}, "")
			code, out, stderr := invoke(t, path, "dns", "zone", "update", "app.prod.example.test", "--name", "web", "--apply", "--deploy")
			want := []string{"PUT /zones/90"}
			if tc.success {
				want = append(want, "POST /servers/200/deployments DNS")
			}
			if writes := writeCalls(calls()); (code == 0) != tc.success || !slices.Equal(writes, want) ||
				!tc.success && !strings.Contains(out, `"state":"unconfirmed"`) {
				t.Errorf("exit %d, writes %v, result %s, stderr %s", code, writes, out, stderr)
			}
		})
	}
}

func TestZoneMutationsRecheckViewAndName(t *testing.T) {
	const zone = `{"id":90,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}`
	for _, name := range []string{"app.example.test", "sibling.example.test"} {
		t.Run(name, func(t *testing.T) {
			current := strings.Replace(zone, "app.example.test", name, 1)
			if name == "app.example.test" {
				current = strings.Replace(current, `"view":{"id":10}`, `"view":{"id":11}`, 1)
			}
			path, calls := mockDHCPTargets(t, map[string]string{
				"GET /zones": resourcePage(zone), "GET /zones/90": current,
				"GET /zones/90/zones": resourcePage(), "GET /zones/90/deploymentRoles": resourcePage(),
				"GET /zones/90/resourceRecords": resourcePage(), "GET /zones/90/deploymentOptions": resourcePage(),
				"DELETE /zones/90": "", "PUT /zones/90": current,
			}, "")
			for _, action := range [][]string{{"delete", "app.example.test"}, {"update", "app.example.test", "--deployment-enabled=true"}} {
				args := append(append([]string{"dns", "zone"}, action...), "--apply")
				if action[0] == "delete" {
					args = confirmed(t, path, args...)
				}
				code, out, stderr := invoke(t, path, args...)
				if writes := writeCalls(calls()); code == 0 || len(writes) != 0 || !strings.Contains(out, `"state":"not_started"`) {
					t.Errorf("%v: exit %d, writes %v, result %s, stderr %s", action, code, writes, out, stderr)
				}
			}
		})
	}
}

func TestZoneDeletePreviewOnlyRemovesLocalOptions(t *testing.T) {
	const zone = `{"id":90,"type":"Zone","name":"app","absoluteName":"app.example.test","view":{"id":10}}`
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /zones": resourcePage(zone), "GET /zones/90/zones": resourcePage(),
		"GET /zones/90/resourceRecords": resourcePage(), "GET /zones/90/deploymentRoles": resourcePage(),
		"GET /zones/90/deploymentOptions": resourcePage(
			`{"id":80,"type":"DNSOption","name":"local-setting","_links":{"up":{"href":"/api/v2/zones/90"}}}`,
			`{"id":81,"type":"DNSOption","name":"inherited-setting","_links":{"up":{"href":"/api/v2/views/10"}}}`),
	}, "")
	code, out, stderr := invoke(t, path, "dns", "zone", "delete", "app.example.test", "--deploy")
	if writes := writeCalls(calls()); code != 0 || !strings.Contains(out, "local-setting") || strings.Contains(out, "inherited-setting") || len(writes) != 0 {
		t.Errorf("exit %d, writes %v, result %s, stderr %s", code, writes, out, stderr)
	}
}

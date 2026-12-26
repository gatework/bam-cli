package cli_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	poolServerInterface = `{"id":101,"type":"NetworkInterface","name":"eth0","managementAddress":"198.51.100.41","servicesIpv4Address":"198.51.100.42","server":{"id":201},"configuration":{"id":1}}`
	poolServerA         = `{"id":201,"type":"Server","profile":"DNS_DHCP_GEN4_2000","state":"ENABLED","connected":true,"name":"dhcp-a","configuration":{"id":1},"_embedded":{"interfaces":[` + poolServerInterface + `]}}`
	poolPeerInterface   = `{"id":106,"type":"NetworkInterface","name":"eth1","managementAddress":"198.51.100.51","servicesIpv4Address":"198.51.100.52","server":{"id":202},"configuration":{"id":1}}`
	poolServerB         = `{"id":202,"type":"Server","profile":"DNS_DHCP_GEN4_2000","state":"ENABLED","connected":true,"name":"dhcp-b","configuration":{"id":1},"_embedded":{"interfaces":[` + poolPeerInterface + `]}}`
	poolRolePost        = "POST /networks/61/deploymentRoles"
	poolServerDeploy    = "POST /servers/201/deployments"
)

func poolServerInventory() map[string]string {
	return map[string]string{
		"GET /configurations/1/servers": resourcePage(poolServerB, poolServerA),
		"GET /servers/201":              poolServerA,
		"GET /servers/201/interfaces":   resourcePage(poolServerInterface),
		"GET /interfaces/101":           poolServerInterface,
		"GET /servers/202":              poolServerB,
		"GET /servers/202/interfaces":   resourcePage(poolPeerInterface),
		"GET /interfaces/106":           poolPeerInterface,
	}
}

func TestPoolServerReusesTheAssignedInterfaceOnAMultihomedBDDS(t *testing.T) {
	second := strings.NewReplacer(`"id":101`, `"id":111`, "eth0", "eth1", "198.51.100.41", "198.51.100.71",
		"198.51.100.42", "198.51.100.72").Replace(poolServerInterface)
	device := strings.Replace(poolServerA, poolServerInterface, poolServerInterface+","+second, 1)
	for _, tc := range []struct {
		selector string
		code     int
	}{{"dhcp-a", 0}, {"201", 0}, {"198.51.100.42", 0}, {"198.51.100.72", 1}} {
		t.Run(tc.selector, func(t *testing.T) {
			reads := poolServerInventory()
			reads["GET /configurations/1/servers"] = resourcePage(device, poolServerB)
			path, calls := mockDHCPTargets(t, reads, "")
			code, out, errs := invokeHuman(t, path, "dhcp-pool", "update", dhcpCIDR, "--server", tc.selector, "--deploy")
			if code != tc.code || code == 1 && !strings.Contains(errs, "接口") || len(writeCalls(calls())) != 0 {
				t.Errorf("selector %s, exit %d, stdout %s, stderr %s", tc.selector, code, out, errs)
			}
		})
	}
}

func TestPoolServerPreviewNamesRoleAndInterface(t *testing.T) {
	reads := poolServerInventory()
	reads["GET /networks"] = resourcePage()
	reads["GET /blocks/4/deploymentRoles"] = resourcePage()
	for _, tc := range []struct {
		selector, serverName, interfaceName, interfaceID string
		serverID                                         int64
	}{
		{"dhcp-a", "dhcp-a", "eth0", "101", 201},
		{"198.51.100.51", "dhcp-b", "eth1", "106", 202},
		{"198.51.100.42", "dhcp-a", "eth0", "101", 201},
		{"202", "dhcp-b", "eth1", "106", 202},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			path, calls := mockDHCPTargets(t, reads, "")
			args := []string{"dhcp-pool", "add", dhcpCIDR, "--server", tc.selector, "--dns", "203.0.113.53", "--deploy"}
			code, out, errs := invokeHuman(t, path, args...)
			if code != 0 || errs != "" {
				t.Fatalf("preview exit %d, stdout %s, stderr %s", code, out, errs)
			}
			if !strings.Contains(out, "PRIMARY") || !strings.Contains(out, tc.serverName) ||
				(!strings.Contains(out, tc.interfaceName) && !strings.Contains(out, tc.interfaceID)) {
				t.Errorf("preview lacks the planned role, server or interface: %s", out)
			}
			code, out, errs = invoke(t, path, args...)
			var plan struct {
				State   string
				Servers []int64 `json:"deployment_servers"`
			}
			if code != 0 || json.Unmarshal([]byte(out), &plan) != nil || plan.State != "planned" || !slices.Equal(plan.Servers, []int64{tc.serverID}) {
				t.Errorf("JSON preview exit %d, stdout %s, stderr %s", code, out, errs)
			}
			if writes := writeCalls(calls()); len(writes) != 0 {
				t.Errorf("preview issued writes %v", writes)
			}
		})
	}
}

func TestPoolServerPreviewRejectsStaleInventory(t *testing.T) {
	reads := poolServerInventory()
	reads["GET /blocks/4/deploymentRoles"] = resourcePage()
	reads["GET /interfaces/101"] = strings.Replace(poolServerInterface, "198.51.100.42", "198.51.100.72", 1)
	path, calls := mockDHCPTargets(t, reads, "")
	code, out, errs := invokeHuman(t, path, "dhcp-pool", "update", dhcpCIDR, "--server", "198.51.100.42", "--deploy")
	if code != 1 || out != "" || !strings.Contains(errs, "接口") || len(writeCalls(calls())) != 0 {
		t.Fatalf("exit %d, requests %v, result %s, stderr %s", code, calls(), out, errs)
	}
}

func TestPoolServerCreatesPrimaryOnSelectedNetwork(t *testing.T) {
	newNetworkWrites := []string{"POST /blocks/5/networks", poolRolePost,
		"POST /networks/61/deploymentOptions", "POST /networks/61/deploymentOptions", "POST /networks/61/ranges"}
	for _, tc := range []struct {
		name, action string
		flags        []string
		want         []string
		state        string
	}{
		{"new network and pool", "add", []string{"--apply", "--deploy"}, slices.Concat(newNetworkWrites, []string{poolServerDeploy}), "submitted"},
		{"new network without deployment", "add", []string{"--apply"}, newNetworkWrites, "complete"},
		{"existing pool with only server specified", "update", []string{"--apply", "--deploy"}, []string{poolRolePost, poolServerDeploy}, "submitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockPoolRoleWrites(t, tc.action == "update", "", 0)
			args := append([]string{"dhcp-pool", tc.action, dhcpCIDR, "--server", "dhcp-a"}, tc.flags...)
			code, out, errs := invoke(t, path, args...)
			var result struct {
				State       string
				Deployments []dhcpDeploymentRow
			}
			if code != 0 || errs != "" || json.Unmarshal([]byte(out), &result) != nil || result.State != tc.state {
				t.Fatalf("apply exit %d, stdout %s, stderr %s", code, out, errs)
			}
			if got := writeCalls(calls()); !slices.Equal(got, tc.want) {
				t.Errorf("writes %v, want %v", got, tc.want)
			}
			if result.State == "submitted" {
				if len(result.Deployments) != 1 || result.Deployments[0].ServerID != 201 || result.Deployments[0].TaskID != 1201 {
					t.Errorf("deployment does not identify the selected server and submitted task: %+v", result.Deployments)
				}
			} else if len(result.Deployments) != 0 {
				t.Errorf("save-only reported deployments %+v", result.Deployments)
			}
		})
	}
}

func TestPoolServerKeepsEffectiveRole(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		flags, want []string
		interfaces  string
	}{
		{"role already in effect", "unchanged", nil, nil, ""},
		{"single server primary with an unmarked interface", "unchanged", nil, nil, resourcePage(poolServerInterface)},
		{"range change deploys to both peers", "submitted",
			[]string{"--start", "192.0.2.10", "--end", "192.0.2.23", "--apply", "--deploy"},
			[]string{"PUT /ranges/62", "POST /servers/201/deployments DHCPv4", "POST /servers/202/deployments DHCPv4"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := poolServerInventory()
			if tc.interfaces != "" {
				reads["GET /deploymentRoles/71/interfaces"] = tc.interfaces
			}
			path, calls := mockDHCPTargets(t, reads, "")
			args := append([]string{"dhcp-pool", "update", dhcpCIDR, "--server", "dhcp-a"}, tc.flags...)
			code, out, errs := invoke(t, path, args...)
			var change struct{ State string }
			if code != 0 || errs != "" || json.Unmarshal([]byte(out), &change) != nil || change.State != tc.state {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
			writes := writeCalls(calls())
			// Deployments to the two peers can be submitted in either order.
			if len(writes) > 1 {
				slices.Sort(writes[1:])
			}
			if !slices.Equal(writes, tc.want) {
				t.Errorf("writes %v, want %v", writes, tc.want)
			}
		})
	}
}

func TestPoolServerRejectsConflictingOrUnresolvedSelection(t *testing.T) {
	none := resourcePage(`{"id":72,"type":"DHCPDeploymentRole","roleType":"NONE","configuration":{"id":1}}`)
	const primary = `{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}`
	const secondary = `{"id":106,"type":"NetworkInterface","deploymentRoleInterfaceType":"SECONDARY"}`
	mixed := map[string]string{"GET /deploymentRoles/71/interfaces": resourcePage(primary, poolPeerInterface)}
	twoRoles := map[string]string{
		"GET /blocks/5/deploymentRoles":      resourcePage(dhcpPrimary, `{"id":72,"type":"DHCPDeploymentRole","roleType":"PRIMARY","configuration":{"id":1}}`),
		"GET /deploymentRoles/71/interfaces": resourcePage(primary),
		"GET /deploymentRoles/72/interfaces": resourcePage(`{"id":106,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}`),
	}
	for _, tc := range []struct {
		name, selector string
		overrides      map[string]string
	}{
		{"effective role is on another server", "dhcp-b", map[string]string{"GET /deploymentRoles/71/interfaces": resourcePage(primary)}},
		{"secondary cannot be selected as primary", "dhcp-b", map[string]string{"GET /deploymentRoles/71/interfaces": resourcePage(primary, secondary)}},
		{"unmarked interfaces on two servers", "dhcp-a", map[string]string{"GET /deploymentRoles/71/interfaces": resourcePage(poolServerInterface, poolPeerInterface)}},
		{"explicit primary with another unmarked server", "dhcp-a", mixed},
		{"unmarked peer with another explicit primary", "dhcp-b", mixed},
		{"first of two primary roles on the parent", "dhcp-a", twoRoles},
		{"second of two primary roles on the parent", "dhcp-b", twoRoles},
		{"local NONE stops binding", "dhcp-a", map[string]string{"GET /networks/61/deploymentRoles": none}},
		{"inherited NONE stops binding", "dhcp-a", map[string]string{"GET /blocks/5/deploymentRoles": none}},
		{"missing server", "does-not-exist", nil},
		{"assigned interface lost the selected IP", "198.51.100.42", map[string]string{
			"GET /interfaces/101": strings.Replace(poolServerInterface, "198.51.100.42", "198.51.100.72", 1),
		}},
		{"two inventory interfaces advertise the selected IP", "198.51.100.42", map[string]string{
			"GET /configurations/1/servers": resourcePage(strings.Replace(poolServerA, poolServerInterface,
				poolServerInterface+","+strings.Replace(poolServerInterface, `"id":101`, `"id":111`, 1), 1)),
		}},
		{"ambiguous server name", "dhcp-a", map[string]string{
			"GET /configurations/1/servers": resourcePage(poolServerA, strings.Replace(poolServerB, "dhcp-b", "dhcp-a", 1)),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := poolServerInventory()
			maps.Copy(reads, tc.overrides)
			path, calls := mockDHCPTargets(t, reads, "")
			args := []string{"dhcp-pool", "update", dhcpCIDR, "--server", tc.selector, "--start", "192.0.2.10", "--end", "192.0.2.23"}
			for _, flags := range [][]string{nil, {"--apply"}} {
				code, out, errs := invoke(t, path, slices.Concat(args, flags)...)
				if writes := writeCalls(calls()); code != 1 || errs == "" || len(writes) != 0 {
					t.Errorf("%v: exit %d, writes %v, stdout %s, stderr %s", flags, code, writes, out, errs)
				}
			}
		})
	}
}

func TestPoolServerPreflightRequiresPermissionToReadInventoryAndRoles(t *testing.T) {
	for _, route := range []string{"GET /configurations/1/servers", "GET /blocks/5/deploymentRoles"} {
		t.Run(route, func(t *testing.T) {
			path, calls := mockPoolRoleWrites(t, false, route, http.StatusForbidden)
			code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply")
			if got := calls(); code != 1 || errs == "" || !slices.Contains(got, route) || len(writeCalls(got)) != 0 {
				t.Errorf("exit %d, requests %v, stdout %s, stderr %s", code, got, out, errs)
			}
		})
	}
}

func TestPoolServerMissingRoleExplainsChoicesBeforeWriting(t *testing.T) {
	path, calls := mockDHCPTargets(t, map[string]string{
		"GET /networks":                 resourcePage(),
		"GET /blocks/4/deploymentRoles": resourcePage(),
	}, "")
	for _, flags := range [][]string{{"--apply", "--deploy"}, {"--deploy"}} {
		args := slices.Concat([]string{"dhcp-pool", "add", dhcpCIDR}, flags)
		code, out, errs := invokeHuman(t, path, args...)
		if writes := writeCalls(calls()); code != 1 || len(writes) != 0 {
			t.Fatalf("%v: exit %d, writes %v, stdout %s, stderr %s", flags, code, writes, out, errs)
		}
		for _, choice := range []string{"bam bdds", "--server", "--apply"} {
			if !strings.Contains(errs, choice) {
				t.Errorf("%v: missing %q in error %q", flags, choice, errs)
			}
		}
	}
}

func TestPoolServerRechecksRoleAfterNetworkCreation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		afterCreate map[string]string
		failRoute   string
		status      int
	}{
		{name: "new network gains a NONE role", afterCreate: map[string]string{
			"GET /networks/61/deploymentRoles": resourcePage(`{"id":72,"type":"DHCPDeploymentRole","roleType":"NONE","configuration":{"id":1}}`),
		}},
		{name: "ancestor gains a primary role on the other server", afterCreate: map[string]string{
			"GET /blocks/4/deploymentRoles":      resourcePage(dhcpPrimary),
			"GET /deploymentRoles/71/interfaces": resourcePage(poolPeerInterface),
		}},
		{name: "the selected interface moves to another BDDS", afterCreate: map[string]string{
			"GET /interfaces/101": strings.Replace(poolServerInterface, `"server":{"id":201}`, `"server":{"id":202}`, 1),
		}},
		{name: "BAM denies the role recheck", failRoute: "GET /networks/61/deploymentRoles", status: http.StatusForbidden},
		{name: "BAM defers the role recheck", failRoute: "GET /networks/61/deploymentRoles", status: http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockPoolRoleWrites(t, false, tc.failRoute, tc.status, tc.afterCreate)
			code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply", "--deploy")
			if writes := writeCalls(calls()); !slices.Equal(writes, []string{"POST /blocks/5/networks"}) {
				t.Errorf("writes after role change %v", writes)
			}
			var change struct {
				State string
				Steps []struct {
					State      string
					Result     struct{ ID int64 }
					WorkflowID int64 `json:"workflow_id"`
				}
				Deployments []dhcpDeploymentRow
			}
			if code != 1 || !strings.Contains(errs, "operation_failed") || json.Unmarshal([]byte(out), &change) != nil ||
				change.State != "partial" || len(change.Steps) < 2 || change.Steps[0].State != "complete" ||
				change.Steps[0].Result.ID != 61 || change.Steps[1].State != "not_started" || change.Steps[1].Result.ID != 0 ||
				change.Steps[1].WorkflowID != 0 || len(change.Deployments) != 0 {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
		})
	}
}

func TestPoolServerNotStartedRoleKeepsRecoveryOptions(t *testing.T) {
	path, calls := mockPoolRoleWrites(t, false, "GET /networks/61/deploymentRoles", http.StatusForbidden)
	code, out, errs := invokeHuman(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply", "--deploy")
	if code != 1 || !strings.Contains(out, "尚未提交") || !strings.Contains(out, "--gateway 192.0.2.254 --dns 10.250.101.243") ||
		!slices.Equal(writeCalls(calls()), []string{"POST /blocks/5/networks"}) {
		t.Fatalf("exit %d, requests %v, stdout %s, stderr %s", code, calls(), out, errs)
	}
}

func TestPoolServerMismatchedRoleResponseStopsDeployment(t *testing.T) {
	const role = `{"id":771,"type":"DHCPDeploymentRole","roleType":"PRIMARY","configuration":{"id":1},`
	for _, tc := range []struct{ name, response, storedInterfaces string }{
		{"wrong owner network", role + `"_links":{"up":{"href":"/api/v2/networks/67"}}}`, ""},
		{"another server owns the role interface", role + `"interfaces":[{"id":106,"type":"NetworkInterface","server":{"id":202}}]}`, ""},
		{"selected interface claims a different server", role + `"_embedded":{"interfaces":[{"id":101,"type":"NetworkInterface","server":{"id":202}}]}}`, ""},
		{"POST echoes the selected interface but BAM stored another", role + `"interfaces":[` + poolServerInterface + `]}`, resourcePage(poolPeerInterface)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := poolServerInventory()
			reads["GET /networks"] = resourcePage()
			reads["GET /blocks/4/deploymentRoles"] = resourcePage()
			reads[poolRolePost] = tc.response
			const readBack = "GET /deploymentRoles/771/interfaces"
			if tc.storedInterfaces != "" {
				reads[readBack] = tc.storedInterfaces
			}
			path, calls := mockDHCPTargets(t, reads, "")
			code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply", "--deploy")
			if tc.storedInterfaces != "" && !slices.Contains(calls(), readBack) {
				t.Errorf("stored role interfaces were not checked: %v", calls())
			}
			if got := writeCalls(calls()); !slices.Equal(got, []string{"POST /blocks/5/networks", poolRolePost}) {
				t.Errorf("writes after conflicting role response: %v", got)
			}
			var result struct {
				State string
				Steps []struct {
					State  string
					Result struct{ ID int64 }
				}
				Deployments []dhcpDeploymentRow
			}
			if code != 1 || errs == "" || json.Unmarshal([]byte(out), &result) != nil || result.State != "partial" || len(result.Steps) < 2 ||
				result.Steps[0].State != "complete" || result.Steps[0].Result.ID != 61 ||
				result.Steps[1].State != "unconfirmed" || result.Steps[1].Result.ID != 771 || len(result.Deployments) != 0 {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
			for _, step := range result.Steps[2:] {
				if step.State != "not_started" {
					t.Errorf("subsequent step state %q", step.State)
				}
			}
		})
	}
}

func TestPoolServerFailedRoleStopsPoolAndDeployment(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		status      int
		workflow    int64
	}{
		{"rejected role", "rejected", http.StatusForbidden, 0},
		{"role submitted for approval", "pending", http.StatusAccepted, 909},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockPoolRoleWrites(t, false, poolRolePost, tc.status)
			code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a", "--apply", "--deploy")
			var change struct {
				State string
				Steps []struct {
					State      string
					WorkflowID int64 `json:"workflow_id"`
				}
				Deployments []dhcpDeploymentRow
			}
			want := []string{"POST /blocks/5/networks", poolRolePost}
			if got := writeCalls(calls()); !slices.Equal(got, want) {
				t.Errorf("writes %v, want %v", got, want)
			}
			if code != 1 || errs == "" || json.Unmarshal([]byte(out), &change) != nil || change.State != "partial" ||
				len(change.Steps) < 2 || change.Steps[0].State != "complete" || change.Steps[1].State != tc.state ||
				change.Steps[1].WorkflowID != tc.workflow || len(change.Deployments) != 0 {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
		})
	}
}

// This BAM starts with a /16 block and no effective DHCP role. It checks the
// write bodies at the HTTP boundary and can reject a read or the role write.
func mockPoolRoleWrites(t *testing.T, existingNetwork bool, failRoute string, status int, afterNetworkCreate ...map[string]string) (string, func() []string) {
	t.Helper()
	replies := poolServerInventory()
	maps.Copy(replies, map[string]string{
		"GET /networks":                         resourcePage(),
		"GET /networks/61":                      dhcpNetwork,
		"GET /networks/61/ranges":               resourcePage(dhcpPool),
		"GET /networks/61/deploymentOptions":    resourcePage(),
		"GET /networks/61/deploymentRoles":      resourcePage(),
		"GET /blocks":                           resourcePage(dhcpBlock),
		"GET /blocks/5":                         dhcpBlock,
		"GET /blocks/4":                         dhcpAncestor,
		"GET /blocks/5/deploymentRoles":         resourcePage(),
		"GET /blocks/4/deploymentRoles":         resourcePage(),
		"GET /configurations/1":                 `{"id":1,"type":"Configuration"}`,
		"GET /configurations/1/deploymentRoles": resourcePage(),
		"POST /blocks/5/networks":               dhcpNetwork,
		"POST /networks/61/deploymentOptions":   `{"id":63,"type":"DHCPv4ClientOption"}`,
		"POST /networks/61/ranges":              `{"id":62,"type":"IPv4DHCPRange"}`,
		poolRolePost:                            dhcpPrimary,
		poolServerDeploy:                        `{"id":1201,"type":"FullDeployment","state":"QUEUED","service":"DHCPv4"}`,
	})
	if existingNetwork {
		replies["GET /networks"] = resourcePage(dhcpNetwork)
	}
	var mu sync.Mutex
	var calls []string
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v2")
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, route)
		switch route {
		case poolRolePost:
			var role struct {
				Type, RoleType string
				Interfaces     []struct {
					ID                                int64
					Type, DeploymentRoleInterfaceType string
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&role); err != nil || role.Type != "DHCPDeploymentRole" || role.RoleType != "PRIMARY" ||
				len(role.Interfaces) != 1 || role.Interfaces[0].ID != 101 || role.Interfaces[0].Type != "NetworkInterface" ||
				(role.Interfaces[0].DeploymentRoleInterfaceType != "" && role.Interfaces[0].DeploymentRoleInterfaceType != "PRIMARY") {
				t.Errorf("invalid new DHCP role: %+v (decode error %v)", role, err)
			}
		case poolServerDeploy:
			var deployment struct{ Type, Service string }
			if err := json.NewDecoder(r.Body).Decode(&deployment); err != nil || deployment.Service != "DHCPv4" || deployment.Type != "FullDeployment" {
				t.Errorf("invalid deployment: %+v (decode error %v)", deployment, err)
			}
		}
		if route == failRoute {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if status == http.StatusAccepted {
				send(t, w, `{"id":909,"type":"WorkflowRequest"}`)
			}
			return
		}
		if route == poolRolePost {
			replies["GET /networks/61/deploymentRoles"] = resourcePage(dhcpPrimary)
			replies["GET /deploymentRoles/71/interfaces"] = resourcePage(poolServerInterface)
		}
		if route == "POST /blocks/5/networks" {
			for _, changed := range afterNetworkCreate {
				maps.Copy(replies, changed)
			}
		}
		reply, ok := replies[route]
		if !ok {
			t.Errorf("unexpected request %s", route)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		send(t, w, reply)
	})
	return path, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

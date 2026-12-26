package cli_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	dhcpCIDR     = "192.0.2.0/24"
	dhcpNetwork  = `{"id":61,"type":"IPv4Network","range":"192.0.2.0/24","configuration":{"id":1},"gateway":"192.0.2.254","_links":{"up":{"href":"/api/v2/blocks/5"}}}`
	dhcpBlock    = `{"id":5,"type":"IPv4Block","range":"192.0.0.0/16","configuration":{"id":1},"_links":{"up":{"href":"/api/v2/blocks/4"}}}`
	dhcpAncestor = `{"id":4,"type":"IPv4Block","range":"192.0.0.0/8","configuration":{"id":1},"_links":{"up":{"href":"/api/v2/configurations/1"}}}`
	dhcpPrimary  = `{"id":71,"type":"DHCPDeploymentRole","roleType":"PRIMARY","configuration":{"id":1}}`
	dhcpPool     = `{"id":62,"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.20"}`
)

func resourcePage(resources ...string) string {
	return fmt.Sprintf(`{"count":%d,"data":[%s]}`, len(resources), strings.Join(resources, ","))
}

// The DNS view owns server 200. The network inherits DHCP servers 201 and 202
// from its grandparent block. Two of the DHCP interfaces belong to server 201.
func mockDHCPTargets(t *testing.T, overrides map[string]string, reject string) (string, func() []string) {
	t.Helper()
	responses := map[string]string{
		"GET /networks":                         resourcePage(dhcpNetwork),
		"GET /networks/61":                      dhcpNetwork,
		"GET /blocks":                           resourcePage(dhcpBlock),
		"GET /blocks/5":                         dhcpBlock,
		"GET /blocks/4":                         dhcpAncestor,
		"GET /configurations/1":                 `{"id":1,"type":"Configuration"}`,
		"GET /configurations/1/deploymentRoles": resourcePage(),
		"GET /networks/61/deploymentRoles":      resourcePage(),
		"GET /blocks/5/deploymentRoles":         resourcePage(),
		"GET /blocks/4/deploymentRoles":         resourcePage(dhcpPrimary),
		"GET /deploymentRoles/71/interfaces": resourcePage(
			`{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}`,
			`{"id":102,"type":"PublishedInterface","deploymentRoleInterfaceType":"SECONDARY"}`,
			`{"id":103,"type":"PublishedInterface","deploymentRoleInterfaceType":"PRIMARY"}`),
		"GET /interfaces/101":                 `{"id":101,"type":"NetworkInterface","server":{"id":201},"configuration":{"id":1}}`,
		"GET /interfaces/102":                 `{"id":102,"type":"PublishedInterface","server":{"id":202},"configuration":{"id":1}}`,
		"GET /interfaces/103":                 `{"id":103,"type":"PublishedInterface","server":{"id":201},"configuration":{"id":1}}`,
		"GET /servers/201":                    `{"id":201,"type":"Server","name":"dhcp-a","configuration":{"id":1}}`,
		"GET /servers/202":                    `{"id":202,"type":"Server","name":"dhcp-b","configuration":{"id":1}}`,
		"GET /views/10":                       `{"id":10,"type":"View","configuration":{"id":1}}`,
		"GET /views/10/deploymentRoles":       resourcePage(`{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}`),
		"GET /deploymentRoles/70/interfaces":  resourcePage(`{"id":100,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`),
		"GET /interfaces/100":                 `{"id":100,"type":"NetworkInterface","server":{"id":200},"configuration":{"id":1}}`,
		"GET /servers/200":                    `{"id":200,"type":"Server","name":"resolver","configuration":{"id":1}}`,
		"GET /networks/61/ranges":             resourcePage(dhcpPool),
		"GET /ranges/62":                      dhcpPool,
		"GET /networks/61/deploymentOptions":  resourcePage(),
		"GET /addresses":                      resourcePage(),
		"POST /configurations/1/blocks":       strings.Replace(dhcpBlock, "/api/v2/blocks/4", "/api/v2/configurations/1", 1),
		"POST /blocks/5/networks":             dhcpNetwork,
		"PUT /networks/61":                    dhcpNetwork,
		"DELETE /networks/61":                 "",
		"DELETE /ranges/62":                   "",
		"POST /networks/61/deploymentOptions": `{"id":63,"type":"DHCPv4ClientOption"}`,
		"POST /networks/61/addresses":         `{"id":64,"type":"IPv4Address","address":"192.0.2.40","state":"DHCP_RESERVED"}`,
	}
	maps.Copy(responses, overrides)
	var mu sync.Mutex
	var calls []string
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v2")
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && strings.HasSuffix(route, "/deployments") {
			var body struct{ Type, Service string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Type != "FullDeployment" {
				t.Errorf("deployment body %+v, error %v", body, err)
			}
			calls = append(calls, route+" "+body.Service)
			if route == reject {
				w.WriteHeader(http.StatusConflict)
				return
			}
			var server int
			if _, err := fmt.Sscanf(route, "POST /servers/%d/deployments", &server); err != nil {
				t.Errorf("deployment route %s: %v", route, err)
			}
			send(t, w, fmt.Sprintf(`{"id":%d,"type":"FullDeployment","state":"QUEUED","service":%q}`, server+1000, body.Service))
			return
		}
		if strings.HasPrefix(route, "GET /networks/61") && slices.Contains(calls, "DELETE /networks/61") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls = append(calls, route)
		response, ok := responses[route]
		if !ok && (route == "POST /networks/61/ranges" || route == "PUT /ranges/62") {
			result := readObject(t, r)
			result["id"] = json.RawMessage("62")
			sendObject(t, w, result)
			return
		}
		if !ok {
			t.Errorf("unexpected request %s", route)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if response == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		send(t, w, response)
	})
	return path, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

func writeCalls(calls []string) []string {
	return slices.DeleteFunc(slices.Clone(calls), func(call string) bool { return strings.HasPrefix(call, "GET ") })
}

func TestDHCPRangeAndGatewayPreflight(t *testing.T) {
	const routers = `{"id":65,"type":"DHCPv4ClientOption","serverScope":{"id":201},"code":3,"value":["192.0.2.30"]}`
	rawUpdate := []string{"dhcp", "range", "update", "62", "--network", dhcpCIDR, "--start", "192.0.2.11", "--end", "192.0.2.31"}
	for _, tc := range []struct {
		name   string
		args   []string
		pools  string
		wanted string
	}{
		{"server router survives local gateway change",
			[]string{"dhcp-pool", "update", dhcpCIDR, "--gateway", "192.0.2.253", "--start", "192.0.2.11", "--end", "192.0.2.31"},
			dhcpPool, "网关"},
		{"native range update keeps server router", rawUpdate, dhcpPool, "网关"},
		{"native range add keeps server router",
			[]string{"dhcp", "range", "add", dhcpCIDR, "--start", "192.0.2.25", "--end", "192.0.2.32"},
			dhcpPool, "网关"},
		{"native resize keeps exclusions", []string{
			"dhcp", "range", "update", "62", "--network", dhcpCIDR, "--start", "192.0.2.11", "--end", "192.0.2.20",
		},
			strings.Replace(dhcpPool, `"id":62`, `"id":62,"exclusionRanges":["192.0.2.10"]`, 1), "排除"},
		{"network gateway cannot occupy dynamic pool",
			[]string{"ipam", "network", "update", dhcpCIDR, "--gateway", "192.0.2.15"}, dhcpPool, "地址池"},
		{"foreign pool in child collection",
			[]string{"dhcp", "range", "delete", "62", "--network", dhcpCIDR},
			strings.Replace(dhcpPool, `"id":62`, `"id":62,"configuration":{"id":2}`, 1), "归属"},
		{"pool pointing to another network",
			[]string{"dhcp", "range", "delete", "62", "--network", dhcpCIDR},
			strings.Replace(dhcpPool, `"id":62`, `"id":62,"_links":{"up":{"href":"/api/v2/networks/66"}}`, 1), "归属"},
		{"equivalent named pool requires matching name",
			[]string{"dhcp", "range", "add", dhcpCIDR, "--start", "192.0.2.10", "--end", "192.0.2.20", "--name", "different"},
			strings.Replace(dhcpPool, "-", " - ", 1), "名称"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := map[string]string{
				"GET /networks/61/ranges":            resourcePage(tc.pools),
				"GET /networks/61/deploymentOptions": resourcePage(routers),
			}
			path, calls := mockDHCPTargets(t, reads, "")
			code, out, errs := invokeHuman(t, path, append(tc.args, "--apply")...)
			if writes := writeCalls(calls()); code == 0 || !strings.Contains(errs, tc.wanted) || len(writes) != 0 {
				t.Errorf("exit %d, writes %v, result %s, stderr %s", code, writes, out, errs)
			}
		})
	}
}

func TestDHCPRechecksGloballyAddressedItems(t *testing.T) {
	const otherNetwork = `"_links":{"up":{"href":"/api/v2/networks/66"}}`
	const reserved = `{"id":64,"type":"IPv4Address","state":"DHCP_RESERVED","configuration":{"id":1},"address":"192.0.2.40"}`
	binding := strings.Replace(reserved, `"id":64`, `"id":64,"macAddress":{"id":4,"address":"02:00:00:00:00:40"}`, 1)
	option := `{"id":64,"type":"DHCPv4ClientOption","code":6,"value":["192.0.2.53"]}`
	for _, tc := range []struct {
		name  string
		args  []string
		reads map[string]string
	}{
		{"reservation moved before delete", []string{"dhcp", "reservation", "delete", "192.0.2.40"}, map[string]string{
			"GET /networks/61/addresses": resourcePage(reserved),
			"GET /addresses/64":          strings.Replace(reserved, `"id":64`, `"id":64,`+otherNetwork, 1),
			"DELETE /addresses/64":       "",
		}},
		{"reservation IP changed before update", []string{"dhcp", "reservation", "update", "192.0.2.40", "--name", "workstation"}, map[string]string{
			"GET /networks/61/addresses": resourcePage(reserved),
			"GET /addresses/64":          strings.Replace(reserved, "192.0.2.40", "192.0.2.41", 1),
			"PUT /addresses/64":          reserved,
		}},
		{"same IP bound to another client before delete", []string{"dhcp", "reservation", "delete", "192.0.2.40"}, map[string]string{
			"GET /networks/61/addresses": resourcePage(binding),
			"GET /addresses/64":          strings.Replace(binding, "00:40", "00:41", 1),
			"DELETE /addresses/64":       "",
		}},
		{"range moved before deletion", []string{"dhcp", "range", "delete", "62", "--network", dhcpCIDR},
			map[string]string{"GET /ranges/62": strings.Replace(dhcpPool, `"id":62`, `"id":62,`+otherNetwork, 1)}},
		{"new exclusion before resize", []string{"dhcp-pool", "update", dhcpCIDR, "--start", "192.0.2.11", "--end", "192.0.2.20"},
			map[string]string{"GET /ranges/62": strings.Replace(dhcpPool, `"id":62`, `"id":62,"exclusionRanges":["192.0.2.10"]`, 1)}},
		{"option moved before update", []string{"dhcp-pool", "update", dhcpCIDR, "--dns", "192.0.2.54"},
			map[string]string{
				"GET /networks/61/deploymentOptions": resourcePage(option),
				"GET /deploymentOptions/64":          strings.Replace(option, `"id":64`, `"id":64,`+otherNetwork, 1),
				"PUT /deploymentOptions/64":          option,
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockDHCPTargets(t, tc.reads, "")
			args := append(slices.Clone(tc.args), "--apply")
			if slices.Contains(args, "delete") {
				args = confirmed(t, path, args...)
			}
			code, out, errs := invoke(t, path, args...)
			if writes := writeCalls(calls()); code != 1 || len(writes) != 0 || !strings.Contains(out, `"state":"not_started"`) {
				t.Errorf("exit %d, writes %v, result %s, stderr %s", code, writes, out, errs)
			}
		})
	}
}

type dhcpDeploymentRow struct {
	ServerID   int64  `json:"server_id"`
	TaskID     int64  `json:"task_id"`
	State      string `json:"state"`
	ServerName string `json:"server_name"`
}

func TestDHCPWritesUseEffectiveNetworkRoles(t *testing.T) {
	newNet := map[string]string{"GET /networks": resourcePage()}
	for _, tc := range []struct {
		name      string
		args      []string
		reads     map[string]string
		mutations []string
		reject    string
	}{
		{"pool on a new network", []string{"dhcp-pool", "add", dhcpCIDR}, newNet, []string{
			"POST /blocks/5/networks", "POST /networks/61/deploymentOptions", "POST /networks/61/deploymentOptions", "POST /networks/61/ranges",
		}, ""},
		{"pool update with one rejected deployment", []string{"dhcp-pool", "update", dhcpCIDR, "--start", "192.0.2.10", "--end", "192.0.2.23"},
			nil, []string{"PUT /ranges/62"}, "POST /servers/201/deployments"},
		{"range on a new network", []string{"dhcp", "range", "add", dhcpCIDR}, newNet, []string{"POST /blocks/5/networks", "POST /networks/61/ranges"}, ""},
		{"range delete", []string{"dhcp", "range", "delete", "62", "--network", dhcpCIDR}, nil, []string{"DELETE /ranges/62"}, ""},
		{"new network in a chosen block", []string{"ipam", "network", "add", dhcpCIDR, "--block-id", "5"}, newNet, []string{"POST /blocks/5/networks"}, ""},
		{"network update", []string{"ipam", "network", "update", dhcpCIDR, "--name", "office"}, nil, []string{"PUT /networks/61"}, ""},
		{"network delete", []string{"ipam", "network", "delete", dhcpCIDR}, nil, []string{"DELETE /networks/61"}, ""},
		{"reservation in an inherited scope", []string{"dhcp", "reservation", "add", "192.0.2.40", "--mac", "02:00:00:00:00:40"}, nil, []string{"POST /networks/61/addresses"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, requests := mockDHCPTargets(t, tc.reads, tc.reject)
			preview, out, errs := invoke(t, path, append(slices.Clone(tc.args), "--deploy")...)
			var plan struct {
				State   string
				Servers []int64 `json:"deployment_servers"`
			}
			if preview != 0 || json.Unmarshal([]byte(out), &plan) != nil || plan.State != "planned" {
				t.Fatalf("preview: exit %d, result %s, errors %s", preview, out, errs)
			}
			slices.Sort(plan.Servers)
			if !slices.Equal(plan.Servers, []int64{201, 202}) || len(writeCalls(requests())) != 0 {
				t.Errorf("preview: servers %v, requests %v", plan.Servers, requests())
			}

			args := append(slices.Clone(tc.args), "--apply", "--deploy")
			if slices.Contains(args, "delete") {
				args = confirmed(t, path, args...)
			}
			code, out, errs := invoke(t, path, args...)
			var change struct {
				State       string
				Deployments []dhcpDeploymentRow
			}
			wantCode, wantState := 0, "submitted"
			if tc.reject != "" {
				wantCode, wantState = 1, "partial"
			}
			if code != wantCode || json.Unmarshal([]byte(out), &change) != nil || change.State != wantState || len(change.Deployments) != 2 {
				t.Fatalf("apply: exit %d, result %s, errors %s", code, out, errs)
			}
			var submitted []int64
			for _, row := range change.Deployments {
				submitted = append(submitted, row.ServerID)
				if tc.reject != "" && row.ServerID == 201 {
					if row.State != "rejected" || row.TaskID != 0 {
						t.Errorf("rejected deployment %+v", row)
					}
				} else if row.State != "QUEUED" || row.TaskID != row.ServerID+1000 {
					t.Errorf("submitted deployment %+v", row)
				}
			}
			slices.Sort(submitted)
			if !slices.Equal(submitted, plan.Servers) {
				t.Errorf("preview servers %v, actual deployment servers %v", plan.Servers, submitted)
			}
			writes := writeCalls(requests())
			if len(writes) != len(tc.mutations)+2 {
				t.Fatalf("unexpected business writes or deployment count: %v", writes)
			}
			mutations, deployments := writes[:len(tc.mutations)], writes[len(tc.mutations):]
			slices.Sort(mutations)
			slices.Sort(tc.mutations)
			slices.Sort(deployments)
			if !slices.Equal(mutations, tc.mutations) || !slices.Equal(deployments, []string{"POST /servers/201/deployments DHCPv4", "POST /servers/202/deployments DHCPv4"}) {
				t.Errorf("business writes %v, deployments %v", mutations, deployments)
			}
		})
	}
}

func TestDHCPPreflightBlocksUnconfirmedTargets(t *testing.T) {
	removeRoles := map[string]string{"GET /blocks/4/deploymentRoles": resourcePage()}
	none := resourcePage(`{"id":71,"type":"DHCPDeploymentRole","roleType":"NONE","configuration":{"id":1}}`)
	broken := strings.Replace(dhcpNetwork, "/api/v2/blocks/5", "/api/v2/blocks/broken", 1)
	foreignServer := map[string]string{"GET /servers/202": `{"id":202,"type":"Server","configuration":{"id":2}}`}
	foreign := func(resource string) string {
		return strings.Replace(resource, `"configuration":{"id":1}`, `"configuration":{"id":2}`, 1)
	}
	update := []string{"ipam", "network", "update", dhcpCIDR, "--name", "office"}
	for _, tc := range []struct {
		name  string
		args  []string
		reads map[string]string
	}{
		{"no role", update, removeRoles},
		{"NONE at network stops inheritance", update, map[string]string{"GET /networks/61/deploymentRoles": none}},
		{"NONE at block stops inheritance", update, map[string]string{"GET /blocks/5/deploymentRoles": none}},
		{"local primary has no interfaces", update, map[string]string{
			"GET /networks/61/deploymentRoles":   resourcePage(strings.Replace(dhcpPrimary, `"id":71`, `"id":75`, 1)),
			"GET /deploymentRoles/75/interfaces": resourcePage(),
		}},
		{"foreign role", update, map[string]string{"GET /blocks/4/deploymentRoles": resourcePage(foreign(dhcpPrimary))}},
		{"foreign interface", update, map[string]string{"GET /interfaces/102": `{"id":102,"type":"PublishedInterface","server":{"id":202},"configuration":{"id":2}}`}},
		{"foreign server before network deletion", []string{"ipam", "network", "delete", dhcpCIDR}, foreignServer},
		{"foreign explicit server", []string{"deploy", "dhcp", "--server-id", "202"}, foreignServer},
		{"foreign parent", update, map[string]string{"GET /blocks/5": foreign(dhcpBlock)}},
		{"parent does not contain network", update, map[string]string{"GET /blocks/5": strings.Replace(dhcpBlock, "192.0.0.0/16", "198.51.0.0/16", 1)}},
		{"broken parent link", update, map[string]string{"GET /networks/61": broken, "GET /networks": resourcePage(broken)}},
		{"new network whose existing block has no effective role", []string{"dhcp-pool", "add", dhcpCIDR}, map[string]string{
			"GET /networks": resourcePage(), "GET /blocks/4/deploymentRoles": resourcePage()}},
		{"new network with a new block", []string{"dhcp-pool", "add", dhcpCIDR}, map[string]string{
			"GET /networks": resourcePage(), "GET /blocks": resourcePage()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, requests := mockDHCPTargets(t, tc.reads, "")
			preview := slices.Clone(tc.args)
			if preview[0] != "deploy" {
				preview = append(preview, "--deploy")
			}
			for _, args := range [][]string{preview, append(slices.Clone(preview), "--apply")} {
				code, out, errs := invoke(t, path, args...)
				if writes := writeCalls(requests()); code != 1 || errs == "" || len(writes) != 0 {
					t.Errorf("%v: exit %d, writes %v, result %s, errors %s", args, code, writes, out, errs)
				}
			}
		})
	}
}

func TestDHCPNoDeployBypassesRoleDiscovery(t *testing.T) {
	path, requests := mockDHCPTargets(t, map[string]string{"GET /networks": resourcePage(), "GET /blocks": resourcePage()}, "")
	code, out, errs := invoke(t, path, "dhcp-pool", "add", dhcpCIDR, "--apply")
	calls := requests()
	want := []string{"POST /configurations/1/blocks", "POST /blocks/5/networks", "POST /networks/61/deploymentOptions", "POST /networks/61/deploymentOptions", "POST /networks/61/ranges"}
	writes := writeCalls(calls)
	slices.Sort(want)
	slices.Sort(writes)
	if code != 0 || !slices.Equal(writes, want) || slices.ContainsFunc(calls, func(call string) bool {
		return strings.Contains(call, "/deploymentRoles") || strings.Contains(call, "/servers/")
	}) {
		t.Fatalf("exit %d, requests %v, result %s, errors %s", code, calls, out, errs)
	}
}

func TestDHCPRejectsInconsistentRoleEvidence(t *testing.T) {
	otherOwner := `{"id":71,"type":"DHCPDeploymentRole","roleType":"PRIMARY","configuration":{"id":1},"_links":{"up":{"href":"/api/v2/networks/67"}}}`
	for _, tc := range []struct {
		name    string
		reads   map[string]string
		reasons []string
	}{
		{
			name: "primary role has only a secondary interface",
			reads: map[string]string{
				"GET /networks/61/deploymentRoles":   resourcePage(dhcpPrimary),
				"GET /deploymentRoles/71/interfaces": resourcePage(`{"id":102,"type":"PublishedInterface","deploymentRoleInterfaceType":"SECONDARY"}`),
			},
			reasons: []string{"主节点", "主接口", "主服务器", "PRIMARY", "SECONDARY"},
		},
		{
			name: "primary and secondary interfaces belong to one server",
			reads: map[string]string{
				"GET /networks/61/deploymentRoles": resourcePage(dhcpPrimary),
				"GET /deploymentRoles/71/interfaces": resourcePage(
					`{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}`,
					`{"id":102,"type":"PublishedInterface","deploymentRoleInterfaceType":"SECONDARY"}`),
				"GET /interfaces/102": `{"id":102,"type":"PublishedInterface","server":{"id":201},"configuration":{"id":1}}`,
			},
			reasons: []string{"同一", "相同", "重叠", "兼任", "重复"},
		},
		{
			name: "unmarked interface with an explicit secondary",
			reads: map[string]string{
				"GET /networks/61/deploymentRoles": resourcePage(dhcpPrimary),
				"GET /deploymentRoles/71/interfaces": resourcePage(
					`{"id":101,"type":"NetworkInterface"}`,
					`{"id":102,"type":"PublishedInterface","deploymentRoleInterfaceType":"SECONDARY"}`),
			},
			reasons: []string{"显式", "明确", "PRIMARY", "主节点", "主接口", "未标"},
		},
		{
			name: "role interface type differs from the interface resource",
			reads: map[string]string{
				"GET /networks/61/deploymentRoles":   resourcePage(dhcpPrimary),
				"GET /deploymentRoles/71/interfaces": resourcePage(`{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}`),
				"GET /interfaces/101":                `{"id":101,"type":"PublishedInterface","server":{"id":201},"configuration":{"id":1}}`,
			},
			reasons: []string{"类型", "不一致", "不匹配", "NetworkInterface", "PublishedInterface"},
		},
		{
			name:    "ancestor contains network but not its immediate child block",
			reads:   map[string]string{"GET /blocks/4": strings.Replace(dhcpAncestor, "192.0.0.0/8", dhcpCIDR, 1)},
			reasons: []string{"包含", "覆盖", "范围"},
		},
		{
			name: "role links to another network in the same configuration",
			reads: map[string]string{
				"GET /networks/61/deploymentRoles": resourcePage(otherOwner),
				"GET /deploymentRoles/71":          otherOwner,
				"GET /networks/67":                 `{"id":67,"type":"IPv4Network","range":"192.0.3.0/24","configuration":{"id":1},"_links":{"up":{"href":"/api/v2/blocks/5"}}}`,
			},
			reasons: []string{"归属", "所属", "父", "指向", "链接", "不属于", "关联"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, requests := mockDHCPTargets(t, tc.reads, "")
			code, out, errs := invokeHuman(t, path, "ipam", "network", "update", dhcpCIDR, "--name", "office", "--apply", "--deploy")
			hasReason := slices.ContainsFunc(tc.reasons, func(word string) bool { return strings.Contains(errs, word) })
			if writes := writeCalls(requests()); code != 1 || len(writes) != 0 || !strings.Contains(errs, dhcpCIDR) || !hasReason {
				t.Fatalf("exit %d, writes %v, result %s, errors %s", code, writes, out, errs)
			}
		})
	}
}

func TestManualDeploymentTargets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		ids     []int64
		service string
	}{
		{"dhcp by network", []string{"deploy", "dhcp", "--network", dhcpCIDR}, []int64{201, 202}, "DHCPv4"},

		{"submit dhcp by server", []string{"deploy", "dhcp", "--server-id", "202", "--server-id", "202"}, []int64{202}, "DHCPv4"},
		{"dns uses the default view", []string{"deploy", "dns"}, []int64{200}, "DNS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, requests := mockDHCPTargets(t, nil, "")
			for _, preview := range []bool{true, false} {
				args, wantState := tc.args, "QUEUED"
				if preview {
					wantState = "planned"
				} else {
					args = append(slices.Clone(args), "--apply")
				}
				code, out, errs := invoke(t, path, args...)
				var rows []dhcpDeploymentRow
				if code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != len(tc.ids) {
					t.Errorf("%v: exit %d, result %s, errors %s", args, code, out, errs)
					continue
				}
				var ids []int64
				var wantWrites []string
				for _, row := range rows {
					ids = append(ids, row.ServerID)
					if row.ServerName == "" || row.State != wantState || preview && row.TaskID != 0 || !preview && row.TaskID != row.ServerID+1000 {
						t.Errorf("%v: unexpected deployment row %+v", args, row)
					}
					if !preview {
						wantWrites = append(wantWrites, fmt.Sprintf("POST /servers/%d/deployments %s", row.ServerID, tc.service))
					}
				}
				slices.Sort(ids)
				if !slices.Equal(ids, tc.ids) {
					t.Errorf("%v: server IDs %v, want %v", args, ids, tc.ids)
				}
				writes := writeCalls(requests())
				slices.Sort(writes)
				slices.Sort(wantWrites)
				if !slices.Equal(writes, wantWrites) {
					t.Errorf("%v: writes %v, want %v", args, writes, wantWrites)
				}
			}
		})
	}
}

func TestManualDHCPRejectsInvalidTargetSelection(t *testing.T) {
	for _, args := range [][]string{
		{"deploy", "dhcp"}, {"deploy", "dhcp"},
		{"deploy", "dhcp", "--network", "bad"},
		{"deploy", "dhcp", "--network", "2001:db8::/64"},
		{"deploy", "dhcp", "--server-id", "0"},
		{"deploy", "dhcp", "--server-id", "201", "--network", dhcpCIDR},
		{"deploy", "dns", "--network", dhcpCIDR},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			path, requests := mockDHCPTargets(t, nil, "")
			code, out, errs := invoke(t, path, args...)
			if calls := requests(); code != 2 || len(calls) != 0 {
				t.Fatalf("exit %d, requests %v, result %s, errors %s", code, calls, out, errs)
			}
		})
	}
}

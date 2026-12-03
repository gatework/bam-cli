package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const bddsServerPath = "/api/v2/configurations/1/servers"

func bddsFixture(t *testing.T, rows ...string) string {
	t.Helper()
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != bddsServerPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		send(t, w, fmt.Sprintf(`{"count":%d,"data":[%s]}`, len(rows), strings.Join(rows, ",")))
	})
	return path
}

func TestBDDSListsAppliancesAcrossPages(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != bddsServerPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fields := strings.Split(r.URL.Query().Get("fields"), ",")
		for _, field := range []string{"id", "type", "name", "profile", "configuration.id", "embed(interfaces)", "_embedded.interfaces"} {
			if !slices.Contains(fields, field) {
				t.Errorf("missing server field %q in %v", field, fields)
			}
		}
		if slices.Contains(fields, "embed(servers.interfaces)") {
			t.Errorf("unexpected summary projection %q", fields)
		}
		switch r.URL.Query().Get("offset") {
		case "0":
			send(t, w, `{"count":5,"data":[
				{"id":22,"type":"Server","name":"same","profile":"ADONIS_XMB","configuration":{"id":1}},
				{"id":50,"type":"Server","name":"bdds-looking-name","profile":"OTHER_DNS_SERVER","configuration":{"id":1}},
				{"id":51,"type":"Server","name":"external-cloud","profile":"CLOUD_DNS_SERVER","configuration":{"id":1}},
				{"id":52,"type":"Server","name":"external-f5","profile":"F5_SERVER","configuration":{"id":1}},
				{"id":53,"type":"UnsupportedServer","name":"wrong-type","profile":"LEGACY","configuration":{"id":1}}
			],"_links":{"next":{"href":"?offset=5"}}}`)
		case "5":
			send(t, w, `{"count":3,"data":[
				{"id":21,"type":"Server","name":"same","profile":"BLUECAT_CORE","configuration":{"id":1}},
				{"id":20,"type":"HAServer","name":"alpha","profile":"DNS_DHCP_SERVER","configuration":{"id":1},"password":"private-fixture",
				 "_embedded":{"interfaces":[
				   {"id":202,"type":"PublishedInterface","name":"public-if","server":{"id":20},"primaryAddress":"198.51.100.4","secondaryAddress":"2001:db8::4"},
				   {"id":201,"type":"NetworkInterface","name":"eth0","server":{"id":20},"managementAddress":"192.0.2.5","servicesIpv4Address":"0.0.0.0","servicesIpv6Address":"2001:db8::5","password":"private-fixture"}
				 ]}},
				{"id":54,"type":"Server","name":"looks-like-bdds","profile":"FUTURE_APPLIANCE","configuration":{"id":1}}
			]}`)
		default:
			t.Errorf("unexpected offset %s", r.URL.Query().Get("offset"))
			w.WriteHeader(http.StatusBadRequest)
		}
	})

	code, out, errs := invoke(t, path, "bdds")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
	}
	var devices []struct {
		ServerID   int64  `json:"server_id"`
		Type       string `json:"type"`
		Name       string `json:"name"`
		Interfaces []struct {
			ID           int64    `json:"interface_id"`
			ManagementIP string   `json:"management_ip"`
			ServiceIPs   []string `json:"service_ips"`
			PublishedIPs []string `json:"published_ips"`
		} `json:"interfaces"`
	}
	if err := json.Unmarshal([]byte(out), &devices); err != nil {
		t.Fatal(err)
	}
	if len(devices) != 3 || devices[0].ServerID != 20 || devices[0].Name != "alpha" || devices[0].Type != "HAServer" ||
		devices[1].ServerID != 21 || devices[2].ServerID != 22 {
		t.Fatalf("unexpected inventory or order %s", out)
	}
	ifaces := devices[0].Interfaces
	if len(ifaces) != 2 || ifaces[0].ID != 201 || ifaces[0].ManagementIP != "192.0.2.5" ||
		!slices.Equal(ifaces[0].ServiceIPs, []string{"2001:db8::5"}) || ifaces[1].ID != 202 || ifaces[1].ManagementIP != "" ||
		!slices.Equal(ifaces[1].PublishedIPs, []string{"198.51.100.4", "2001:db8::4"}) {
		t.Fatalf("incorrect interface addresses %s", out)
	}
	for _, omitted := range []string{"private-fixture", "password", "0.0.0.0", "public-if", "external-f5"} {
		if strings.Contains(out, omitted) {
			t.Errorf("summary exposed %q", omitted)
		}
	}
	code, out, errs = invokeHuman(t, path, "bdds")
	for _, want := range []string{"服务器名称", "管理 IP", "服务 / 发布 IP", "BAM 服务器 ID", "接口 ID", "xHA 逻辑", "192.0.2.5", "2001:db8::5", "198.51.100.4"} {
		if code != 0 || errs != "" || !strings.Contains(out, want) {
			t.Fatalf("missing %q, exit %d, stdout %s, stderr %s", want, code, out, errs)
		}
	}
}

func TestBDDSDetailShowsInterfacesAndMembersOfLogicalServer(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		fields := strings.Split(r.URL.Query().Get("fields"), ",")
		if r.Method != http.MethodGet || r.URL.Path != bddsServerPath {
			t.Errorf("unexpected detail request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, field := range []string{"embed(servers.interfaces)", "_embedded.servers.id", "_embedded.servers.type",
			"_embedded.servers.name", "_embedded.servers.configuration.id", "_embedded.servers._embedded.interfaces"} {
			if !slices.Contains(fields, field) {
				t.Errorf("missing xHA field %q in %v", field, fields)
			}
		}
		send(t, w, `{"count":1,"data":[{"id":30,"type":"HAServer","name":"example-ha","profile":"LEGACY","configuration":{"id":1},
			"_embedded":{"interfaces":[{"id":310,"type":"NetworkInterface","name":"logical-if","server":{"id":30},"servicesIpv4Address":"192.0.2.10"}],"servers":[
				{"id":32,"type":"Server","name":"node-b","configuration":{"id":1},"_embedded":{"interfaces":[]}},
				{"id":31,"type":"Server","name":"node-a","configuration":{"id":1},"managementPassword":"private-fixture","_embedded":{"interfaces":[
					{"id":311,"type":"NetworkInterface","name":"member-if","configuration":{"id":1},"server":{"id":31},"managementAddress":"192.0.2.11"}
				]}}
		]}}]}`)
	})
	code, out, errs := invoke(t, path, "bdds", "--detail")
	if code != 0 || errs != "" || strings.Contains(out, "private-fixture") {
		t.Fatalf("invalid detail result, exit %d, stderr %s", code, errs)
	}
	type iface struct {
		ID           int64  `json:"interface_id"`
		Name         string `json:"name"`
		ManagementIP string `json:"management_ip"`
	}
	type device struct {
		ID         int64    `json:"server_id"`
		Interfaces []iface  `json:"interfaces"`
		Members    []device `json:"members"`
	}
	var rows []device
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != 30 || len(rows[0].Interfaces) != 1 || rows[0].Interfaces[0].Name != "logical-if" ||
		len(rows[0].Members) != 2 || rows[0].Members[0].ID != 31 || rows[0].Members[1].ID != 32 ||
		!slices.Equal(rows[0].Members[0].Interfaces, []iface{{ID: 311, Name: "member-if", ManagementIP: "192.0.2.11"}}) {
		t.Fatalf("incorrect xHA hierarchy %s", out)
	}
	code, out, errs = invokeHuman(t, path, "bdds", "--detail")
	for _, want := range []string{"xHA 逻辑", "所属 xHA", "物理成员", "接口名称", "member-if", "node-b", "192.0.2.11"} {
		if code != 0 || errs != "" || !strings.Contains(out, want) {
			t.Fatalf("missing %q, exit %d, stdout %s, stderr %s", want, code, out, errs)
		}
	}
}

func TestBDDSRejectsConflictingOwnership(t *testing.T) {
	const parent = `{"id":30,"type":"HAServer","name":"cluster","profile":"BLUECAT_ENTERPRISE","configuration":{"id":1},`
	for _, tc := range []struct {
		name string
		row  string
	}{
		{"server in another configuration", `{"id":30,"type":"Server","profile":"BLUECAT_BRANCH_H","configuration":{"id":2}}`},
		{"server without configuration", `{"id":30,"type":"Server","profile":"BLUECAT_BRANCH_L"}`},
		{"interface without owner", parent + `"_embedded":{"interfaces":[{"id":1,"type":"NetworkInterface"}]}}`},
		{"logical interface owned by another server", parent + `"_embedded":{"interfaces":[{"id":1,"type":"NetworkInterface","server":{"id":31}}]}}`},
		{"member in another configuration", parent + `"_embedded":{"servers":[{"id":31,"type":"Server","configuration":{"id":2}}]}}`},
		{"member interface owned by logical server", parent + `"_embedded":{"servers":[{"id":31,"type":"Server","configuration":{"id":1},"_embedded":{"interfaces":[{"id":1,"type":"NetworkInterface","server":{"id":30}}]}}]}}`},
		{"interface in another configuration", parent + `"_embedded":{"interfaces":[{"id":1,"type":"PublishedInterface","configuration":{"id":2},"server":{"id":30}}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := bddsFixture(t, `{"id":20,"type":"Server","profile":"BLUECAT_BRANCH_L","configuration":{"id":1}}`, tc.row)
			code, out, errs := invoke(t, path, "bdds", "--detail")
			if code != 1 || out != "" || errs == "" {
				t.Fatalf("exit %d, stdout %s, stderr %s", code, out, errs)
			}
		})
	}
}

func TestBDDSRejectsAnInterfaceClaimedAcrossPages(t *testing.T) {
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != bddsServerPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if r.URL.Query().Get("offset") == "0" {
			send(t, w, `{"count":1,"data":[`+poolServerA+`],"_links":{"next":{"href":"?offset=1"}}}`)
			return
		}
		send(t, w, resourcePage(strings.Replace(poolServerB, `"id":106`, `"id":101`, 1)))
	})
	code, out, errs := invokeHuman(t, path, "bdds", "--detail")
	if code != 1 || out != "" || !strings.Contains(errs, "101") {
		t.Fatalf("exit %d, result %s, stderr %s", code, out, errs)
	}
}

func TestBDDSEmptyInventory(t *testing.T) {
	path := bddsFixture(t, `{"id":7,"type":"Server","name":"external","profile":"OTHER_DNS_SERVER","configuration":{"id":1}}`)
	code, out, errs := invoke(t, path, "bdds")
	if code != 0 || errs != "" || strings.TrimSpace(out) != "[]" {
		t.Fatalf("empty inventory: exit %d, stdout %s, stderr %s", code, out, errs)
	}
	code, out, errs = invokeHuman(t, path, "bdds")
	if code != 0 || errs != "" || !strings.Contains(out, "未找到 BDDS") {
		t.Fatalf("empty report: exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestBDDSDetailKeepsEmptyXHAMembers(t *testing.T) {
	path := bddsFixture(t, `{"id":10,"type":"HAServer","name":"branch","profile":"DNS_DHCP_SERVER","configuration":{"id":1},"_embedded":{"interfaces":[],"servers":[]}}`)
	code, out, errs := invoke(t, path, "bdds", "--detail")
	var rows []struct {
		Members []json.RawMessage `json:"members"`
	}
	if code != 0 || errs != "" || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || rows[0].Members == nil || len(rows[0].Members) != 0 {
		t.Fatalf("xHA member list: exit %d, stdout %s, stderr %s", code, out, errs)
	}
}

func TestBDDSTableKeepsRemoteNamesWithinTheirCell(t *testing.T) {
	path := bddsFixture(t, `{"id":7,"type":"Server","name":"west\tnode\nsecond","profile":"BLUECAT_CORE","configuration":{"id":1},
		"_embedded":{"interfaces":[{"id":71,"type":"NetworkInterface","name":"eth0\nsecond","server":{"id":7}}]}}`)
	code, out, errs := invokeHuman(t, path, "bdds", "--detail")
	if code != 0 || errs != "" || !strings.Contains(out, `west\tnode\nsecond`) || !strings.Contains(out, `eth0\nsecond`) {
		t.Fatalf("exit %d, stdout %q, stderr %s", code, out, errs)
	}
}

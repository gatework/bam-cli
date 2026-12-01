package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestDNSRecordPreviewGroupsFiveViews(t *testing.T) {
	path, reads := mockDNSScope(t, 1)
	args := []string{"dns", "app.example.test", "192.0.2.2", "--replace", "--dry-run", "--no-deploy"}
	code, data, errs := invoke(t, path, args...)
	var plan struct{ Steps []json.RawMessage }
	if err := json.Unmarshal([]byte(data), &plan); err != nil || code != 0 || len(plan.Steps) != 10 {
		t.Fatalf("expected ten JSON steps, exit %d, stderr %q, data %s", code, errs, data)
	}
	// Each view needs its own verification, two zone lookups, roles and records.
	const wantReads = 5 * 5
	if reads.requests.Load() != wantReads {
		t.Fatalf("JSON preview made %d requests, want %d", reads.requests.Load(), wantReads)
	}
	for _, detailed := range []bool{false, true} {
		reads.requests.Store(0)
		reads.viewReads.Store(0)
		if detailed {
			args = append(args, "--detail")
		}
		code, out, errs := invokeHuman(t, path, args...)
		if code != 0 || errs != "" || reads.writes.Load() != 0 || reads.requests.Load() != wantReads || reads.viewReads.Load() != 5 {
			t.Fatalf("detail=%v: exit %d, stderr %q, requests %d, view reads %d, writes %d",
				detailed, code, errs, reads.requests.Load(), reads.viewReads.Load(), reads.writes.Load())
		}
		if detailed {
			continue
		}
		for _, want := range []string{"app.example.test", "5 个视图", "192.0.2.1", "192.0.2.2"} {
			if strings.Count(out, want) != 1 {
				t.Fatalf("expected one occurrence of %q in summary\n%s", want, out)
			}
		}
		if !previewLineContains(out, "移除", "192.0.2.1") || !previewLineContains(out, "新增", "192.0.2.2") {
			t.Fatalf("incorrect address changes\n%s", out)
		}
	}
}

type previewDNSView struct {
	id         int
	name       string
	records    []string
	external   []string
	addresses  map[int][]string
	forwarding bool
}

func previewA(id int, value string, ttl int) string {
	return fmt.Sprintf(`{"id":%d,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":%q,"ttl":%d}`, id, value, ttl)
}

func mockRecordPreview(t *testing.T, views ...previewDNSView) string {
	t.Helper()
	resources := map[string]string{}
	var ids []string
	for _, view := range views {
		ids = append(ids, strconv.Itoa(view.id))
		viewPath := fmt.Sprintf("/api/v2/views/%d", view.id)
		zone := 100 + view.id
		external := 200 + view.id
		resources[viewPath] = fmt.Sprintf(`{"type":"View","id":%d,"name":%q,"configuration":{"id":1}}`, view.id, view.name)
		resources[viewPath+"/zones"] = resourcePage(fmt.Sprintf(`{"id":%d,"type":"ExternalHostsZone","view":{"id":%d}}`, external, view.id))
		resources[fmt.Sprintf("/api/v2/zones/%d/deploymentRoles", zone)] = resourcePage()
		resources[fmt.Sprintf("/api/v2/zones/%d/resourceRecords", zone)] = resourcePage(view.records...)
		resources[fmt.Sprintf("/api/v2/zones/%d/resourceRecords", external)] = resourcePage(view.external...)
		for record, addresses := range view.addresses {
			resources[fmt.Sprintf("/api/v2/resourceRecords/%d/addresses", record)] = resourcePage(addresses...)
		}
		if view.forwarding {
			role := resourcePage(`{"id":70,"type":"DNSDeploymentRole","roleType":"FORWARDING"}`)
			resources[viewPath+"/deploymentRoles"] = role
			resources[fmt.Sprintf("/api/v2/zones/%d/deploymentRoles", zone)] = role
			resources["/api/v2/deploymentRoles/70/interfaces"] = resourcePage(`{"id":101,"type":"NetworkInterface"}`)
			resources["/api/v2/interfaces/101"] = `{"id":101,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":200}}`
		}
	}
	path, endpoint := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if value, ok := resources[r.URL.Path]; ok {
				send(t, w, value)
				return
			}
			if r.URL.Path == "/api/v2/zones" {
				filter := r.URL.Query().Get("filter")
				for _, view := range views {
					if strings.Contains(filter, fmt.Sprintf("view.id:eq(%d)", view.id)) && strings.Contains(filter, `absoluteName:eq("example.test")`) {
						zone := fmt.Sprintf(`{"id":%d,"type":"Zone","name":"example","absoluteName":"example.test","view":{"id":%d}}`, 100+view.id, view.id)
						send(t, w, resourcePage(zone))
						return
					}
				}
				send(t, w, resourcePage())
				return
			}
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	})
	config := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: server.pem}\ndns: {default_view: 10, primary_interfaces: {10: 101}, view_groups: {production: [%s]}}\n", endpoint, strings.Join(ids, ", "))
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func dnsPreviewText(t *testing.T, path string, flags ...string) string {
	t.Helper()
	args := append([]string{"dns", "app.example.test", "--dry-run", "--no-deploy"}, flags...)
	code, out, errs := invokeHuman(t, path, args...)
	if code != 0 || errs != "" {
		t.Fatalf("preview %v: exit %d, stderr %s, stdout %s", flags, code, errs, out)
	}
	return out
}

func previewLineContains(out, label, value string) bool {
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, label) && strings.Contains(line, value) {
			return true
		}
	}
	return false
}

func TestDNSRecordPreviewSeparatesDifferentAddressSets(t *testing.T) {
	const newAddress = "192.0.2.89"
	path := mockRecordPreview(t,
		previewDNSView{id: 12, name: "Office", records: []string{previewA(9212, "192.0.2.21", 300)}},
		previewDNSView{id: 10, name: "Guest", records: []string{previewA(9210, "192.0.2.37", 300)}},
		previewDNSView{id: 11, records: []string{previewA(9211, "192.0.2.21", 300)}},
		previewDNSView{id: 13, name: "Lab", records: []string{previewA(9213, newAddress, 300)}},
	)
	out := dnsPreviewText(t, path, newAddress)
	firstGroup, _, hasGuest := strings.Cut(out, "Guest")
	if strings.Count(out, newAddress) != 2 || !hasGuest || !strings.Contains(firstGroup, "Office") ||
		!strings.Contains(firstGroup, "11") || !previewLineContains(out, "一致", "1 个视图") {
		t.Fatalf("expected two address groups in configured order and one unchanged view\n%s", out)
	}
	out = dnsPreviewText(t, path, newAddress, "--detail")
	views := []struct{ label, id, oldAddress string }{
		{"Office", "9212", "192.0.2.21"}, {"Guest", "9210", "192.0.2.37"},
		{"ID 11", "9211", "192.0.2.21"}, {"Lab", "9213", newAddress},
	}
	sections := strings.Split(out, "\n视图 ")
	if len(sections)-1 != len(views) {
		t.Fatalf("missing per-view detail\n%s", out)
	}
	for i, view := range views {
		heading, body, _ := strings.Cut(sections[i+1], "\n")
		current, planned, hasPlan := strings.Cut(body, "计划")
		if !strings.Contains(heading, view.label) || !hasPlan || !strings.Contains(current, view.id) || !strings.Contains(current, "当前") ||
			!strings.Contains(current, view.oldAddress) || !strings.Contains(planned, view.oldAddress) || !strings.Contains(planned, newAddress) {
			t.Fatalf("view %s missing, out of order, or incomplete in detail\n%s", view.label, out)
		}
	}
}

func TestDNSRecordPreviewShowsTTLOnlyChanges(t *testing.T) {
	path := mockRecordPreview(t, previewDNSView{id: 10, records: []string{
		previewA(7201, "192.0.2.41", 300), previewA(7202, "192.0.2.42", 450),
	}})
	out := dnsPreviewText(t, path, "192.0.2.41", "192.0.2.42", "--ttl", "900")
	for _, value := range []string{"TTL", "300", "450", "900"} {
		if !strings.Contains(out, value) {
			t.Fatalf("missing TTL evidence %q\n%s", value, out)
		}
	}
	for address, ttl := range map[string]string{"192.0.2.41": "300", "192.0.2.42": "450"} {
		if !regexp.MustCompile(regexp.QuoteMeta(address) + `[^0-9\n]*` + ttl + `\b`).MatchString(out) {
			t.Fatalf("missing source TTL %s for %s\n%s", ttl, address, out)
		}
	}
	if previewLineContains(out, "新增", "192.0.2.") || previewLineContains(out, "移除", "192.0.2.") {
		t.Fatalf("TTL-only change presented as an address change\n%s", out)
	}
}

func TestDNSRecordPreviewSeparatesInheritedTTLFromZero(t *testing.T) {
	const inherited = `{"id":7210,"type":"GenericRecord","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.65","ttl":null}`
	path := mockRecordPreview(t,
		previewDNSView{id: 12, name: "ZeroTTL", records: []string{previewA(7212, "192.0.2.65", 0)}},
		previewDNSView{id: 10, name: "InheritedTTL", records: []string{inherited}},
	)
	out := dnsPreviewText(t, path, "192.0.2.65", "--ttl", "900")
	zero, inheritedGroup, ok := strings.Cut(out, "InheritedTTL")
	if !ok || !strings.Contains(zero, "ZeroTTL") || !strings.Contains(zero, " 0 秒") || !strings.Contains(zero, "900") ||
		!strings.Contains(inheritedGroup, "继承") || !strings.Contains(inheritedGroup, "900") {
		t.Fatalf("zero and inherited source TTL must have separate changes\n%s", out)
	}
}

func TestDNSRecordPreviewHostReplacementPreservesAAAA(t *testing.T) {
	path := mockRecordPreview(t, previewDNSView{id: 10,
		records: []string{`{"id":7410,"type":"HostRecord","absoluteName":"app.example.test"}`},
		addresses: map[int][]string{7410: {
			`{"type":"IPv4Address","id":41,"address":"192.0.2.41"}`,
			`{"type":"IPv6Address","id":46,"address":"2001:db8::46"}`,
			`{"type":"IPv4Address","id":45,"address":"192.0.2.45"}`,
		}},
	})
	out := dnsPreviewText(t, path, "192.0.2.45", "--replace")
	if !previewLineContains(out, "移除", "192.0.2.41") || previewLineContains(out, "移除", "2001:db8::46") ||
		previewLineContains(out, "移除", "192.0.2.45") {
		t.Fatalf("only the dropped IPv4 address should be marked for removal\n%s", out)
	}
	detail := dnsPreviewText(t, path, "192.0.2.45", "--replace", "--detail")
	if !previewLineContains(detail, "保留", "2001:db8::46") || !strings.Contains(detail, "7410") {
		t.Fatalf("missing retained IPv6 association or Host ID in detail\n%s", detail)
	}
	code, data, errs := invoke(t, path, "dns", "app.example.test", "192.0.2.45", "--replace", "--no-deploy", "--dry-run")
	if code != 0 || errs != "" || !strings.Contains(data, "2001:db8::46") || !strings.Contains(data, "192.0.2.45") || strings.Contains(data, "192.0.2.41") {
		t.Fatalf("expected the full preserved host associations in the planned JSON step, got %s %s", data, errs)
	}
}

func TestDNSRecordPreviewShowsEnabledPTRWhenHostAssociationsChange(t *testing.T) {
	const removed, kept = "192.0.2.41", "192.0.2.45"
	host := previewDNSView{
		id: 10, name: "HostView", records: []string{`{"id":7410,"type":"HostRecord","absoluteName":"app.example.test","reverseRecord":true,"ttl":300}`},
		addresses: map[int][]string{7410: {
			`{"type":"IPv4Address","id":41,"address":"192.0.2.41"}`,
			`{"type":"IPv4Address","id":45,"address":"192.0.2.45"}`,
		}},
	}
	generic := previewDNSView{id: 12, name: "GenericView", records: []string{previewA(7512, removed, 300), previewA(7612, kept, 300)}}
	path := mockRecordPreview(t, host, generic)
	for _, args := range [][]string{{kept, "--replace"}, {kept, "--replace", "--detail"}} {
		out := dnsPreviewText(t, path, args...)
		hostSection, genericSection, hasGeneric := strings.Cut(out, "GenericView")
		if !hasGeneric || !strings.Contains(hostSection, "HostView") || !previewLineContains(hostSection, "PTR", "地址关联") ||
			strings.Contains(genericSection, "PTR") || !strings.Contains(genericSection, removed) {
			t.Fatalf("expected the PTR setting only on the Host view with changing associations\n%s", out)
		}
	}
	for _, flags := range [][]string{{removed, kept, "--replace"}, {removed, kept, "--ttl", "600"}} {
		if out := dnsPreviewText(t, path, flags...); strings.Contains(out, "PTR") {
			t.Fatalf("unchanged associations should not report a PTR impact\n%s", out)
		}
	}
}

func TestDNSRecordPreviewDistinguishesDuplicateCleanup(t *testing.T) {
	const value = "192.0.2.53"
	path := mockRecordPreview(t, previewDNSView{id: 10, records: []string{previewA(7401, value, 300), previewA(7402, value, 300)}})
	out := dnsPreviewText(t, path, value, "--replace")
	if !strings.Contains(out, "重复") || !strings.Contains(out, value) || !strings.Contains(out, "保留") || previewLineContains(out, "移除", value) {
		t.Fatalf("expected only the duplicate resource to be removed, with the value retained\n%s", out)
	}
	detail := dnsPreviewText(t, path, value, "--replace", "--detail")
	for _, id := range []string{"7401", "7402"} {
		if !strings.Contains(detail, id) {
			t.Fatalf("missing existing record ID %s\n%s", id, detail)
		}
	}
	out = dnsPreviewText(t, path, "192.0.2.75", "--replace")
	if !previewLineContains(out, "移除", value+"（2 条记录）") || !previewLineContains(out, "新增", "192.0.2.75") || strings.Contains(out, "保留") {
		t.Fatalf("replacing the address should remove both resource records\n%s", out)
	}
}

func TestDNSRecordPreviewExternalCNAME(t *testing.T) {
	const old = "old.external.test"
	const next = "origin.external.test"
	external := []string{`{"id":7600,"type":"ExternalHostRecord","absoluteName":"origin.external.test"}`}
	alias := func(id int, target string) []string {
		return []string{fmt.Sprintf(`{"id":%d,"type":"AliasRecord","absoluteName":"app.example.test","linkedRecord":{"id":7700,"absoluteName":%q}}`, id, target)}
	}
	path := mockRecordPreview(t,
		previewDNSView{id: 12, name: "Existing", records: alias(7512, old), external: external},
		previewDNSView{id: 11, name: "Office", records: alias(7511, "OLD.EXTERNAL.TEST."), external: external},
		previewDNSView{id: 10, name: "Create", records: alias(7510, old)},
	)
	out := dnsPreviewText(t, path, "--cname", next, "--external")
	before, after, ok := strings.Cut(out, "Create")
	if !ok || !strings.Contains(before, "Existing") || !strings.Contains(before, "Office") ||
		strings.Count(strings.ToLower(before), old) != 1 || strings.Count(before, next) != 1 ||
		!strings.Contains(after, old) || !strings.Contains(after, next) || strings.Contains(before, "外部 Host") || !strings.Contains(after, "外部 Host") {
		t.Fatalf("equivalent targets must be grouped, with external host creation attributed to its own view\n%s", out)
	}
}

func TestDNSRecordPreviewCNAMEWithOnlyLinkedID(t *testing.T) {
	path := mockRecordPreview(t, previewDNSView{id: 10,
		records:  []string{`{"id":7100,"type":"AliasRecord","absoluteName":"app.example.test","linkedRecord":{"id":7788}}`},
		external: []string{`{"id":7600,"type":"ExternalHostRecord","absoluteName":"origin.external.test"}`},
	})
	out := dnsPreviewText(t, path, "--cname", "origin.external.test", "--external")
	if !strings.Contains(out, "7788") || !strings.Contains(out, "origin.external.test") {
		t.Fatalf("expected the known old linked ID and new target\n%s", out)
	}
}

func TestDNSRecordPreviewRelinksSameTargetName(t *testing.T) {
	const target = "origin.external.test"
	view := func(id int, name string, oldID, nextID int) previewDNSView {
		return previewDNSView{id: id, name: name,
			records:  []string{fmt.Sprintf(`{"id":7100,"type":"AliasRecord","absoluteName":"app.example.test","linkedRecord":{"id":%d,"absoluteName":%q}}`, oldID, target)},
			external: []string{fmt.Sprintf(`{"id":%d,"type":"ExternalHostRecord","absoluteName":%q}`, nextID, target)},
		}
	}
	path := mockRecordPreview(t, view(10, "Office", 7788, 7600), view(12, "Guest", 7799, 7601))
	out := dnsPreviewText(t, path, "--cname", target, "--external")
	office, guest, hasGuest := strings.Cut(out, "Guest")
	if !hasGuest || !strings.Contains(office, "Office") || !previewLineContains(office, target, "7788 → 7600") || !previewLineContains(guest, target, "7799 → 7601") {
		t.Fatalf("re-linking the same name must identify the old and new target in each view\n%s", out)
	}
}

func TestDNSRecordPreviewShowsZoneAndRoleCreation(t *testing.T) {
	path := mockRecordPreview(t, previewDNSView{id: 10, name: "Office", forwarding: true})
	for _, flags := range [][]string{{"192.0.2.79"}, {"192.0.2.79", "--override"}} {
		out := dnsPreviewText(t, path, flags...)
		if !previewLineContains(out, "独立权威区域", "app.example.test") || !previewLineContains(out, "主角色", "101") ||
			!previewLineContains(out, "新增", "192.0.2.79") {
			t.Fatalf("%v: expected the new authority, primary role and address\n%s", flags, out)
		}
	}
}

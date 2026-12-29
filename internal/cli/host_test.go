package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/gatework/bam-cli/internal/workflow"
)

const hostAddr = `{"id":51,"type":"IPv4Address","address":"192.0.2.8","state":"STATIC","name":"node.example.test","configuration":{"id":1},"_links":{"up":{"href":"/api/v2/networks/50"}}}`
const hostNet = `{"id":50,"type":"IPv4Network","configuration":{"id":1},"range":"192.0.2.0/24","gateway":"192.0.2.1","_links":{"up":{"href":"/api/v2/configurations/1"}}}`

type hostFixture struct {
	twoServers, rejectSecond                                                 bool
	stopWait, driftAfterAllocation                                           bool
	networkDetail                                                            string
	masked, failedTask, duplicateNetwork                                     bool
	mu                                                                       sync.Mutex
	allocated, existing, linked, reverse, changedTTL, ambiguous, unknownRole bool
	records                                                                  map[int]bool
	reject, conflict, status                                                 int
	writes                                                                   []string
}

func (f *hostFixture) setup(t *testing.T) string {
	t.Helper()
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	t.Setenv("GATEWORK_CONFIG_HOME", t.TempDir())
	f.records = map[int]bool{}
	if f.existing {
		f.records[10] = true
	}
	path, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := strings.TrimPrefix(r.URL.Path, "/api/v2/")
		if r.Method == http.MethodGet {
			if f.stopWait && path == "deployments/88" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			send(t, w, f.read(t, path, r.URL.Query().Get("filter")))
			return
		}
		f.write(t, w, r, path)
	})
	return path
}

func hostZone(view int) string {
	return fmt.Sprintf(`{"id":%d,"type":"Zone","name":"example","absoluteName":"example.test","view":{"id":%d},"deploymentEnabled":true,"_links":{"up":{"href":"/api/v2/views/%d"}}}`, 100+view, view, view)
}

func (f *hostFixture) record(view int) string {
	ttl := 300
	if f.changedTTL && f.linked {
		ttl = 500
	}
	return fmt.Sprintf(`{"id":%d,"type":"HostRecord","absoluteName":"node.example.test","ttl":%d,"reverseRecord":%t,"view":{"id":%d},"_links":{"up":{"href":"/api/v2/zones/%d"}}}`, 200+view, ttl, f.reverse, view, 100+view)
}

func (f *hostFixture) read(t *testing.T, path, filter string) string {
	t.Helper()
	switch path {
	case "networks":
		if f.duplicateNetwork {
			return resourcePage(hostNet, strings.Replace(hostNet, "\"id\":50", "\"id\":51", 1))
		}
		return resourcePage(hostNet)
	case "networks/50":
		if f.networkDetail != "" && (!f.driftAfterAllocation || f.allocated) {
			return f.networkDetail
		}
		return hostNet
	case "networks/50/addresses":
		if f.allocated {
			return resourcePage(hostAddr)
		}
		return resourcePage()
	case "addresses/51/resourceRecords":
		if f.linked || !f.existing && f.records[10] {
			return resourcePage(f.record(10))
		}
		return resourcePage()
	case "zones":
		if !strings.Contains(filter, `absoluteName:eq("example.test")`) {
			return resourcePage()
		}
		_, v, _ := strings.Cut(filter, "view.id:eq(")
		v, _, _ = strings.Cut(v, ")")
		view, _ := strconv.Atoi(v)
		return resourcePage(hostZone(view))
	case "deploymentRoles/71/interfaces":
		if f.twoServers {
			return resourcePage(`{"id":81,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`,
				`{"id":82,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`)
		}
		return resourcePage(`{"id":81,"type":"NetworkInterface","deploymentRoleInterfaceType":"SERVICE"}`)
	case "interfaces/81":
		return `{"id":81,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":91}}`
	case "interfaces/82":
		return `{"id":82,"type":"NetworkInterface","configuration":{"id":1},"server":{"id":92}}`
	case "servers/91":
		return `{"id":91,"type":"Server","configuration":{"id":1}}`
	case "servers/92":
		return `{"id":92,"type":"Server","configuration":{"id":1}}`
	case "deployments/89":
		return `{"id":89,"type":"FullDeployment","service":"DNS","state":"COMPLETED"}`
	case "deployments/88":
		if f.failedTask {
			return `{"id":88,"type":"FullDeployment","service":"DNS","state":"FAILED"}`
		}
		return `{"id":88,"type":"FullDeployment","service":"DNS","state":"COMPLETED_WITH_WARNINGS"}`
	}
	parts := strings.Split(path, "/")
	id, _ := strconv.Atoi(parts[1])
	switch {
	case strings.HasSuffix(path, "/deploymentRoles"):
		if f.masked && path == "zones/114/deploymentRoles" {
			return resourcePage(`{"id":71,"type":"DNSDeploymentRole","roleType":"NONE"}`)
		}
		if f.unknownRole || parts[0] == "zones" {
			return resourcePage()
		}
		if parts[0] == "views" {
			return resourcePage(`{"id":71,"type":"DNSDeploymentRole","roleType":"PRIMARY"}`)
		}
		return resourcePage(`{"id":71,"type":"DNSDeploymentRole","roleType":"PRIMARY","view":{"id":10}}`)
	case parts[0] == "views":
		return fmt.Sprintf(`{"id":%d,"type":"View","configuration":{"id":1}}`, id)
	case parts[0] == "zones" && len(parts) == 2:
		return hostZone(id - 100)
	case parts[0] == "zones":
		v := id - 100
		if f.conflict == v {
			return resourcePage(`{"id":65,"type":"GenericRecord","absoluteName":"node.example.test","recordType":"AAAA","rdata":"2001:db8::8"}`)
		}
		if f.records[v] {
			return resourcePage(f.record(v))
		}
		return resourcePage()
	case parts[0] == "resourceRecords" && len(parts) == 2:
		return f.record(id - 200)
	case parts[0] == "resourceRecords":
		if !f.existing {
			return resourcePage(hostAddr)
		}
		links := []string{`{"id":52,"type":"IPv4Address","address":"192.0.2.9"}`, `{"id":53,"type":"IPv6Address","address":"2001:db8::1"}`}
		if f.linked || f.ambiguous {
			links = append(links, hostAddr)
		}
		return resourcePage(links...)
	}
	t.Errorf("unexpected GET %s", path)
	return resourcePage()
}

func (f *hostFixture) write(t *testing.T, w http.ResponseWriter, r *http.Request, path string) {
	t.Helper()
	f.writes = append(f.writes, path)
	if r.Method != http.MethodPost {
		t.Errorf("unexpected %s %s", r.Method, path)
	}
	var spec map[string]any
	if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
		t.Error(err)
	}
	switch path {
	case "networks/50/addresses":
		if spec["state"] != "STATIC" || spec["name"] != "node.example.test" || f.allocated {
			t.Errorf("unexpected allocation %v", spec)
		}
		f.allocated = true
		if f.status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.status)
			_, _ = w.Write([]byte(`{"id":90,"type":"WorkflowRequest"}`))
			return
		}
		send(t, w, hostAddr)
	case "addresses/51/resourceRecords":
		if spec["id"] != float64(210) || spec["type"] != "HostRecord" || len(spec) != 2 {
			t.Errorf("expected link, got %v", spec)
		}
		f.linked = true
		send(t, w, f.record(10))
	case "servers/91/deployments":
		if spec["service"] != "DNS" || spec["type"] != "FullDeployment" {
			t.Error(spec)
		}
		send(t, w, `{"id":88,"type":"FullDeployment","state":"QUEUED","service":"DNS"}`)
	case "servers/92/deployments":
		if f.rejectSecond {
			w.WriteHeader(http.StatusConflict)
			return
		}
		send(t, w, `{"id":89,"type":"FullDeployment","state":"QUEUED","service":"DNS"}`)
	default:
		var zone int
		if _, err := fmt.Sscanf(path, "zones/%d/resourceRecords", &zone); err != nil {
			t.Errorf("unexpected write %s", path)
		}
		if spec["reverseRecord"] != f.reverse || spec["type"] != "HostRecord" || r.Header.Get("x-bcn-auto-create-network") != "false" || !f.allocated {
			t.Errorf("unsafe creation %v", spec)
		}
		if f.reject == zone-100 {
			f.reject = 0
			w.WriteHeader(http.StatusConflict)
			return
		}
		f.records[zone-100] = true
		send(t, w, f.record(zone-100))
	}
}

func (f *hostFixture) check(t *testing.T, expected ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.writes, expected) {
		t.Fatalf("writes %v, want %v", f.writes, expected)
	}
}

func addHost(t *testing.T, path string, ok bool, args ...string) workflow.HostRun {
	t.Helper()
	return runHost(t, path, ok, append([]string{"host", "node.example.test"}, args...)...)
}

func runHost(t *testing.T, path string, ok bool, args ...string) workflow.HostRun {
	t.Helper()
	code, out, diag := invoke(t, path, args...)
	if (code == 0) != ok {
		t.Fatalf("%v: exit=%d %s %s", args, code, out, diag)
	}
	var run workflow.HostRun
	if out != "" {
		if err := json.Unmarshal([]byte(out), &run); err != nil {
			t.Fatal(err)
		}
	}
	return run
}

func TestHostAllViewsPreflightAndResume(t *testing.T) {
	f := hostFixture{reject: 11}
	path := f.setup(t)
	args := []string{"--view-group", "site", "192.0.2.0/24"}
	preview := addHost(t, path, true, args...)
	if len(preview.Records) != 5 || preview.ID != "" {
		t.Fatal(preview)
	}
	f.check(t)
	interrupted := addHost(t, path, false, append(args, "--apply")...)
	if interrupted.ID == "" || interrupted.Address.ID != 51 || interrupted.Records[1].Write.State != "rejected" {
		t.Fatal(interrupted)
	}
	addHost(t, path, false, append(args, "--apply")...)
	runHost(t, path, true, "host", "resume", interrupted.ID)
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "zones/111/resourceRecords")
	done := runHost(t, path, true, "host", "resume", interrupted.ID, "--apply")
	if !done.Verified || done.ID != interrupted.ID {
		t.Fatal(done)
	}
	addHost(t, path, true, append(args, "--apply")...)
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "zones/111/resourceRecords", "zones/111/resourceRecords", "zones/112/resourceRecords", "zones/113/resourceRecords", "zones/114/resourceRecords")
}

func TestHostRejectBeforeAllocation(t *testing.T) {
	for name, tc := range map[string]struct {
		fixture *hostFixture
		args    []string
	}{
		"ambiguous network":  {&hostFixture{duplicateNetwork: true}, []string{"192.0.2.8"}},
		"last view conflict": {&hostFixture{conflict: 14}, []string{"192.0.2.0/24", "--view-group", "site"}},
		"gateway":            {&hostFixture{}, []string{"192.0.2.1", "--view", "10"}},
		"ambiguous":          {&hostFixture{existing: true, ambiguous: true}, []string{"192.0.2.0/24", "--view", "10"}},
		"no authority":       {&hostFixture{unknownRole: true}, []string{"192.0.2.0/24", "--view", "10", "--deploy"}},
		"invalid network":    {&hostFixture{}, []string{"192.0.2.8/24"}},
		"wait alone":         {&hostFixture{}, []string{"192.0.2.0/24", "--view", "10", "--wait"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := tc.fixture.setup(t)
			addHost(t, path, false, append(tc.args, "--apply")...)
			tc.fixture.check(t)
		})
	}
}

func TestHostLinkVerifyAndDeploy(t *testing.T) {
	for _, changed := range []bool{false, true} {
		f := hostFixture{existing: true, reverse: true, changedTTL: changed}
		path := f.setup(t)
		args := []string{"192.0.2.8", "--view", "10", "--deploy"}
		preview := addHost(t, path, true, args...)
		if len(preview.Deployments) != 1 || !preview.Records[0].PTR || len(preview.Records[0].Original) != 2 {
			t.Fatal(preview)
		}
		f.check(t)
		r := addHost(t, path, !changed, append(args, "--apply", "--wait")...)
		if changed {
			f.check(t, "networks/50/addresses", "addresses/51/resourceRecords")
			continue
		}
		if !r.Verified || r.Deployments[0].State != "COMPLETED_WITH_WARNINGS" {
			t.Fatal(r)
		}
		runHost(t, path, true, "host", "resume", r.ID, "--apply", "--deploy", "--wait")
		f.check(t, "networks/50/addresses", "addresses/51/resourceRecords", "servers/91/deployments")
	}
}

func TestHostUnknownAllocationNeverReplayed(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusBadGateway} {
		f := hostFixture{status: status}
		path := f.setup(t)
		args := []string{"192.0.2.0/24", "--view", "10", "--apply"}
		r := addHost(t, path, false, args...)
		if r.ID == "" || status == http.StatusAccepted && r.Allocation.WorkflowID != 90 {
			t.Fatal(r)
		}
		runHost(t, path, false, "host", "resume", r.ID, "--apply")
		addHost(t, path, false, args...)
		f.check(t, "networks/50/addresses")
	}
}

func TestHostReconcileUnknownAllocation(t *testing.T) {
	f := hostFixture{status: http.StatusBadGateway}
	path := f.setup(t)
	first := addHost(t, path, false, "192.0.2.0/24", "--view", "10", "--apply")
	confirm := func(ip string, ok, apply bool) workflow.HostRun {
		t.Helper()
		args := []string{"host", "resume", first.ID, "--confirmed-ip", ip}
		if apply {
			args = append(args, "--apply")
		}
		return runHost(t, path, ok, args...)
	}
	const addr = "192.0.2.8"
	for _, invalid := range []string{"", "192.0.2.1", "192.0.2.7", "198.51.100.8"} {
		confirm(invalid, false, true)
	}
	f.mu.Lock()
	f.allocated = false
	f.mu.Unlock()
	confirm(addr, false, true)
	f.mu.Lock()
	f.allocated = true
	f.mu.Unlock()
	preview := confirm(addr, true, false)
	if preview.Address.ID != 51 || preview.Verified {
		t.Fatal(preview)
	}
	runHost(t, path, false, "host", "resume", first.ID, "--apply")
	f.check(t, "networks/50/addresses")
	done := confirm(addr, true, true)
	if !done.Verified || done.ID != first.ID || done.Address.ID != 51 || done.Request.IP.IsValid() {
		t.Fatal(done)
	}
	confirm(addr, false, true)
	runHost(t, path, true, "host", "resume", first.ID, "--apply")
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords")
}

func TestHostResumeBeforeFirstRecord(t *testing.T) {
	f := hostFixture{reject: 10, reverse: true}
	path := f.setup(t)
	run := addHost(t, path, false, "--view", "10", "192.0.2.0/24", "--apply", "--ptr")
	if run.ID == "" || run.Verified || run.Address.ID != 51 {
		t.Fatal(run)
	}
	blocked := addHost(t, path, false, "--view", "11", "192.0.2.0/24", "--apply")
	if blocked.ID != run.ID {
		t.Fatal("unfinished execution was lost")
	}
	runHost(t, path, false, "host", "resume", run.ID, "--environment", "another", "--apply")
	done := runHost(t, path, true, "host", "resume", run.ID, "--apply")
	if !done.Verified || !done.Records[0].PTR {
		t.Fatal(done)
	}
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "zones/110/resourceRecords")
}

func TestHostRoleInheritance(t *testing.T) {
	for _, masked := range []bool{true, false} {
		f := hostFixture{masked: masked}
		path := f.setup(t)
		got := addHost(t, path, !masked, "--view-group", "site", "192.0.2.0/24", "--apply", "--deploy")
		if masked {
			f.check(t)
			continue
		}
		if len(got.Deployments) != 1 || got.Deployments[0].TaskID != 88 {
			t.Fatal(got)
		}
		f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "zones/111/resourceRecords", "zones/112/resourceRecords", "zones/113/resourceRecords", "zones/114/resourceRecords", "servers/91/deployments")
	}
}

func TestHostFailedDeploymentCannotResumeAsSuccess(t *testing.T) {
	f := hostFixture{failedTask: true}
	path := f.setup(t)
	failed := addHost(t, path, false, "--view", "10", "192.0.2.0/24", "--apply", "--deploy", "--wait")
	if !failed.Verified || failed.Deployments[0].State != "FAILED" {
		t.Fatal(failed)
	}
	runHost(t, path, false, "host", "resume", failed.ID, "--apply", "--deploy", "--wait")
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "servers/91/deployments")
}

func TestHostRepeatDoesNotResubmitDeployment(t *testing.T) {
	f := hostFixture{}
	path := f.setup(t)
	const subnet = "192.0.2.0/24"
	first := addHost(t, path, true, subnet, "--apply", "--deploy")
	if first.ID == "" || len(first.Deployments) != 1 || first.Deployments[0].TaskID != 88 {
		t.Fatal(first)
	}
	for _, args := range [][]string{{subnet, "--deploy"}, {subnet, "--apply", "--deploy"}} {
		repeat := addHost(t, path, true, args...)
		if len(repeat.Deployments) != 0 || !repeat.Verified {
			t.Errorf("already verified record scheduled another deployment: %+v", repeat)
		}
	}
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "servers/91/deployments")
	runHost(t, path, true, "host", "resume", first.ID, "--apply", "--deploy", "--wait")
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "servers/91/deployments")
}

func TestHostResumeClearsInterruptedWait(t *testing.T) {
	f := hostFixture{stopWait: true}
	path := f.setup(t)
	first := addHost(t, path, false, "192.0.2.0/24", "--apply", "--deploy", "--wait")
	if len(first.Deployments) != 1 || first.Deployments[0].TaskID != 88 || !first.Deployments[0].WaitUnconfirmed {
		t.Fatal(first)
	}
	f.mu.Lock()
	f.stopWait = false
	f.mu.Unlock()
	done := runHost(t, path, true, "host", "resume", first.ID, "--apply", "--deploy", "--wait")
	saved := runHost(t, path, true, "host", "resume", first.ID)
	for _, run := range []workflow.HostRun{done, saved} {
		if len(run.Deployments) != 1 || run.Deployments[0].WaitUnconfirmed || run.Deployments[0].State != "COMPLETED_WITH_WARNINGS" {
			t.Errorf("stale task receipt: %+v", run)
		}
	}
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "servers/91/deployments")
}

func TestHostResumeRetainsPartialDeployment(t *testing.T) {
	f := hostFixture{twoServers: true, rejectSecond: true}
	path := f.setup(t)
	first := addHost(t, path, false, "192.0.2.0/24", "--apply", "--deploy")
	if !first.Verified || len(first.Deployments) != 2 || first.Deployments[0].TaskID != 88 || first.Deployments[1].State != "rejected" {
		t.Fatal(first)
	}
	setServers := func(two bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.rejectSecond, f.twoServers = false, two
	}
	setServers(false)
	runHost(t, path, false, "host", "resume", first.ID, "--apply", "--deploy", "--wait")
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "servers/91/deployments", "servers/92/deployments")
	setServers(true)
	done := runHost(t, path, true, "host", "resume", first.ID, "--apply", "--deploy", "--wait")
	if len(done.Deployments) != 2 || done.Deployments[0].State != "COMPLETED_WITH_WARNINGS" ||
		done.Deployments[1].TaskID != 89 || done.Deployments[1].State != "COMPLETED" {
		t.Fatal(done)
	}
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "servers/91/deployments", "servers/92/deployments", "servers/92/deployments")
}

func TestHostRechecksNetworkBeforeEachWrite(t *testing.T) {
	for _, tc := range []struct {
		name, network   string
		afterAllocation bool
	}{
		{"foreign configuration", strings.Replace(hostNet, `"id":1`, `"id":2`, 1), false},
		{"changed network", strings.Replace(hostNet, "192.0.2.0/24", "192.0.3.0/24", 1), false},
		{"new gateway", strings.Replace(hostNet, "192.0.2.1", "192.0.2.8", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := hostFixture{networkDetail: tc.network, driftAfterAllocation: tc.afterAllocation}
			path := f.setup(t)
			blocked := addHost(t, path, false, "192.0.2.0/24", "--apply")
			if tc.afterAllocation {
				f.check(t, "networks/50/addresses")
			} else {
				f.check(t)
			}
			f.mu.Lock()
			f.networkDetail = ""
			f.mu.Unlock()
			done := runHost(t, path, true, "host", "resume", blocked.ID, "--apply")
			if !done.Verified {
				t.Fatal(done)
			}
			f.check(t, "networks/50/addresses", "zones/110/resourceRecords")
		})
	}
}

func TestHostDefaultsResolveScopeBeforeWriting(t *testing.T) {
	f := hostFixture{}
	path := f.setup(t)
	for _, target := range []string{"192.0.2.8", "192.0.2.0/24"} {
		run := addHost(t, path, true, target)
		if run.Request.Network.String() != "192.0.2.0/24" || !slices.Equal(run.Request.Views, []int64{10}) ||
			run.Request.IP.IsValid() != (target == "192.0.2.8") || run.ID != "" {
			t.Fatalf("unexpected preview for %s: %+v", target, run)
		}
		f.check(t)
	}
}

func TestHostStatusLocalOnly(t *testing.T) {
	f := hostFixture{reject: 11}
	path := f.setup(t)
	run := addHost(t, path, false, "--view-group", "site", "192.0.2.0/24", "--apply")
	t.Setenv("BAM_BEARER_TOKEN", "")
	code, body, stderr := invoke(t, path, "host", "status", run.ID)
	var got struct {
		workflow.HostRun
		Next string `json:"review_state"`
	}
	if code != 0 || json.Unmarshal([]byte(body), &got) != nil || got.Next != "review_resume" || got.ID != run.ID || got.PlanDigest != run.PlanDigest || got.Verified || got.Address.ID != 51 || len(got.Records) != 5 || got.Records[1].Write.State != "rejected" || strings.Contains(body, "original") || strings.Contains(body, "scope") {
		t.Fatalf("local status %d %s %s", code, body, stderr)
	}
	for _, args := range [][]string{{run.ID, "--apply"}, {run.ID, "--environment", "other"}, {"../ledger"}} {
		if code, _, _ := invoke(t, path, append([]string{"host", "status"}, args...)...); code == 0 {
			t.Errorf("accepted %v", args)
		}
	}
	f.check(t, "networks/50/addresses", "zones/110/resourceRecords", "zones/111/resourceRecords")
}

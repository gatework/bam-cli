package cli_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam-cli/operator"
	"github.com/gatework/netops/v2/bootstrap"
	"github.com/gatework/netops/v2/device"
	"github.com/gatework/netops/v2/evidence"
	"github.com/gatework/netops/v2/store"
)

type stagedBAM struct {
	writes atomic.Int32
	race   atomic.Bool
	tag    atomic.Value
	name   atomic.Value
}

func (s *stagedBAM) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	doc := func() string {
		return fmt.Sprintf(`{"id":61,"type":"IPv4Network","range":"192.0.2.0/24","name":%q,"configuration":{"id":1}}`, s.name.Load())
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v2/configurations/1/servers":
		send(t, w, `{"count":1,"data":[{"id":200,"type":"Server","name":"bdds","profile":"BLUECAT_CORE","configuration":{"id":1},"_embedded":{"interfaces":[{"id":101,"type":"NetworkInterface","server":{"id":200},"managementAddress":"192.0.2.10"}]}}]}`)
	case "GET /api/v2/networks/61":
		tag := s.tag.Load().(string)
		if cond := r.Header.Get("If-Match"); cond != "" && cond != tag {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set("ETag", tag)
		send(t, w, doc())
	case "GET /api/v2/networks":
		send(t, w, `{"count":1,"data":[`+doc()+`]}`)
	case "GET /api/v2/networks/61/deploymentRoles":
		send(t, w, `{"count":1,"data":[{"id":70,"type":"DHCPDeploymentRole","configuration":{"id":1},"roleType":"PRIMARY"}]}`)
	case "GET /api/v2/deploymentRoles/70/interfaces":
		send(t, w, `{"count":1,"data":[{"id":101,"type":"NetworkInterface","deploymentRoleInterfaceType":"PRIMARY"}]}`)
	case "GET /api/v2/interfaces/101":
		send(t, w, `{"id":101,"type":"NetworkInterface","managementAddress":"192.0.2.10","configuration":{"id":1},"server":{"id":200}}`)
	case "GET /api/v2/servers/200":
		send(t, w, `{"id":200,"type":"Server","name":"bdds","configuration":{"id":1}}`)
	case "PUT /api/v2/networks/61":
		if s.race.Load() {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		var values struct{ Name string }
		if err := json.NewDecoder(r.Body).Decode(&values); err != nil || values.Name != "reviewed" || r.Header.Get("If-Match") != `"v1"` || r.Header.Get("Authorization") != "Bearer deployment-token" {
			t.Errorf("conditional PUT %v, %v", values, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.writes.Add(1)
		s.name.Store(values.Name)
		s.tag.Store(`"v2"`)
		send(t, w, doc())
	default:
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestStagedBAMConditionalSaveAndReadback(t *testing.T) {
	testStagedSave(t, false)
}

func TestStagedBAMPreservesReceiptOnReleaseFailure(t *testing.T) {
	testStagedSave(t, true)
}

func testStagedSave(t *testing.T, failRelease bool) {
	t.Helper()
	s := &stagedBAM{}
	s.name.Store("original")
	s.tag.Store(`"v1"`)
	t.Setenv("GATEWORK_LEASES_DIR", t.TempDir())
	leaseDir := (bootstrap.Env{Environ: bootstrap.Environ(os.Environ())}).SharedDir(bootstrap.LeaseArea)
	config, _ := mockBAM(t, func(w http.ResponseWriter, r *http.Request) {
		if failRelease && r.Method == http.MethodPut && !s.race.Load() {
			// Make the existing lease unreadable only after admitting the write.
			path := filepath.Join(leaseDir, "leases", store.Name("192.0.2.10")+".json")
			if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
				t.Errorf("invalidate test lease: %v", err)
			}
		}
		s.serve(t, w, r)
	})
	contents, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, append(contents, []byte("environment: lab\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BAM_CONFIG", config)
	root := t.TempDir()
	t.Setenv("GATEWORK_CONFIG_HOME", root)
	t.Setenv("GATEWORK_DATA_HOME", t.TempDir())
	env := filepath.Join(root, "environments")
	if err := os.MkdirAll(env, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(env, "lab.yml"), "inventory: inventory.yml\n")
	inventory := "devices:\n  - {id: bam, mgmt: 127.0.0.1, platform: bam}\n  - {id: bdds, mgmt: 192.0.2.10, platform: bdds}\n"
	write(filepath.Join(env, "inventory.yml"), inventory)
	write(filepath.Join(root, "deploy.env"), "BAM_BEARER_TOKEN=deployment-token\n")
	t.Setenv("GATEWORK_DEPLOY_ENV_FILE", filepath.Join(root, "deploy.env"))
	code, out, diag := invoke(t, config, "change", "--environment", "lab", "--plan", "--object", "ipam-network-name", "--object-id", "61", "--scope", "192.0.2.0/24", "--value", "reviewed")
	if code != 0 {
		t.Fatalf("plan failed: %s %s", out, diag)
	}
	var result struct{ Reference string }
	if err := json.Unmarshal([]byte(out), &result); err != nil || !evidence.Digest(result.Reference).Valid() {
		t.Fatalf("invalid plan %s, %v", out, err)
	}
	ref := result.Reference
	for _, op := range operator.Operations() {
		if op.ID != "bam.change.apply" {
			continue
		}
		review, execute := op.ManagedChangeForEnvironment("lab", "")
		body, targets, action, err := review(t.Context(), ref)
		if err != nil || len(targets) != 2 || action != "deploy" || !strings.Contains(body, "requires_operator") || !strings.Contains(body, "reviewed") {
			t.Fatalf("review %s, %v %v", body, targets, err)
		}
		raw, err := json.Marshal(struct {
			Review  string
			Targets []device.Device
			Action  string
		}{body, targets, action})
		if err != nil {
			t.Fatal(err)
		}
		hash := string(evidence.DigestOf(raw))
		write(filepath.Join(env, "inventory.yml"), strings.Replace(inventory, "id: bdds", "id: replacement", 1))
		if _, _, _, err := review(t.Context(), ref); err == nil {
			t.Fatal("BAM inventory address reassignment accepted")
		}
		write(filepath.Join(env, "inventory.yml"), inventory)

		if _, _, err := execute(t.Context(), ref, "alice", hash, func(string) error { return errors.New("audit unavailable") }); err == nil || s.writes.Load() != 0 {
			t.Fatal("save despite missing audit receipt")
		}
		s.race.Store(true)
		if _, _, err := execute(t.Context(), ref, "alice", hash, func(string) error { return nil }); err == nil || s.writes.Load() != 0 {
			t.Fatal("save despite precondition failure")
		}
		s.race.Store(false)
		var linked string
		id, state, err := execute(t.Context(), ref, "alice", hash, func(id string) error { linked = id; return nil })
		if id == "" || id != linked || s.writes.Load() != 1 {
			t.Fatalf("save %q %q %v writes %d", id, state, err, s.writes.Load())
		}
		if failRelease {
			if err == nil || state != "unconfirmed" {
				t.Fatalf("missing lease release failure: %q %v", state, err)
			}
			layout := bootstrap.Env{App: "bam", Environ: bootstrap.Environ(os.Environ())}
			receipt, err := os.ReadFile(filepath.Join(layout.ToolDir("lab"), "changes", "attempts", id, "object.json"))
			if err != nil || !strings.Contains(string(receipt), "object_verified") {
				t.Fatalf("lost verified receipt: %s %v", receipt, err)
			}
		} else if err != nil || state != "completed" {
			t.Fatalf("save %q %q %v", id, state, err)
		}
		code, out, diag = invoke(t, config, "change", "--environment", "lab", "--verify", id)
		if code != 0 || !strings.Contains(out, `"object":"verified"`) || !strings.Contains(out, `"service_deployment":"requires_operator"`) {
			t.Fatalf("verify %s %s", out, diag)
		}
		return
	}
	t.Fatal("missing BAM change provider")
}

func TestInvalidReviewReferenceBeforeConfiguration(t *testing.T) {
	t.Parallel()
	attempt := strings.Repeat("a", 32)
	for _, args := range [][]string{
		{"--show", attempt}, {"--verify", attempt + attempt}, {"--verify", strings.ToUpper(attempt)},
		{"--verify", attempt, "--view", "5"}, {"--show", attempt + attempt, "--scope", "future"},
	} {
		code, body, _ := invokeHuman(t, filepath.Join(t.TempDir(), "missing"), append([]string{"change", "--json"}, args...)...)
		var doc struct{ Status, Operation string }
		if code != 2 || json.Unmarshal([]byte(body), &doc) != nil || doc.Status != "invalid" || doc.Operation != "bam.change."+args[0][2:] {
			t.Fatalf("%v code=%d %s", args, code, body)
		}
	}
}

func TestMalformedActionsHaveNoSideEffects(t *testing.T) {
	var calls atomic.Int32
	path, _ := mockBAM(t, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(http.StatusBadRequest) })
	profile, data := t.TempDir(), t.TempDir()
	t.Setenv("GATEWORK_CONFIG_HOME", profile)
	t.Setenv("GATEWORK_DATA_HOME", data)
	root := filepath.Join(profile, "environments")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "lab.yml"), []byte("inventory: devices.yml\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "devices.yml"), []byte("devices: [{id: bam, mgmt: 127.0.0.1, platform: bam}]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	for _, args := range [][]string{
		{"--plan=false"}, {"--apply="}, {"--show="}, {"--verify="}, {"--verify", digest}, {"--show", digest, "--confirm", digest},
		{"--apply", digest}, {"--apply", digest, "--confirm", digest[:12]}, {"--apply", digest, "--confirm", strings.Repeat("b", 64)},
		{"--apply", digest[:12], "--confirm", digest[:12]}, {"plan"}, {"show", digest}, {"apply", digest, "--confirm", digest}, {"verify", digest[:32]},
	} {
		code, body, _ := invokeHuman(t, path, append([]string{"change", "--environment", "lab", "--json"}, args...)...)
		var doc struct {
			Status string
			Issues []struct{ Code string }
		}
		if code != 2 || json.Unmarshal([]byte(body), &doc) != nil || doc.Status != "invalid" || len(doc.Issues) != 1 || doc.Issues[0].Code != "invalid_arguments" {
			t.Fatalf("%v: %d %s", args, code, body)
		}
	}
	if files, err := os.ReadDir(data); err != nil || len(files) != 0 || calls.Load() != 0 {
		t.Fatalf("%d calls, %v files: %v", calls.Load(), files, err)
	}
}

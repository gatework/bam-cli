package main_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDNSProcessStdin(t *testing.T) {
	binary := buildFixtureBinary(t)
	t.Run("nested help before initialization", func(t *testing.T) {
		empty := t.TempDir()
		cmd := exec.CommandContext(t.Context(), binary, "dns", "zone", "list", "--help")
		cmd.Env = []string{"HOME=" + empty}
		if out, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(out, []byte("--view")) {
			t.Fatalf("help: %v, %s", err, out)
		}
		if entries, err := os.ReadDir(empty); err != nil || len(entries) > 0 {
			t.Fatalf("help changed home: %v, %v", entries, err)
		}
	})
	home, configDir := configLayout(t)
	token := rand.Text()
	var requests, writes atomic.Int32
	serveDNSFixture(t, configDir, token, &requests, &writes)
	const record = "app.example.test 192.0.2.8\n"

	run := func(t *testing.T, input string, want int, flags ...string) ([]byte, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		args := append([]string{"--no-input", "dns", "-f", "-"}, flags...)
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "BAM_BEARER_TOKEN=" + token}
		cmd.Stdin = strings.NewReader(input)
		var diag bytes.Buffer
		cmd.Stderr = &diag
		out, err := cmd.Output()
		if bytes.Contains(out, []byte(token)) || strings.Contains(diag.String(), token) {
			t.Fatal("credential appeared in process output")
		}
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Fatalf("process %v, want exit %d, stdout %s, stderr %s", err, want, out, diag.String())
		}
		return out, diag.String()
	}

	t.Run("invalid input", func(t *testing.T) {
		out, diag := run(t, record+"bad.example.test invalid-value\n", 2, "--json", "--apply")
		var result struct{ Status string }
		if json.Unmarshal(out, &result) != nil || result.Status != "invalid" || diag == "" || requests.Load() != 0 {
			t.Fatalf("invalid batch contacted BAM or mixed output streams: stdout %s, stderr %s", out, diag)
		}
	})
	for _, old := range []string{"--dry-run", "--no-deploy"} {
		t.Run(old, func(t *testing.T) {
			out, diag := run(t, record, 2, old)
			if len(out) != 0 || !strings.Contains(diag, "--apply") || requests.Load() != 0 {
				t.Fatalf("unexpected legacy flag handling: stdout %s, stderr %s", out, diag)
			}
		})
	}
	for _, tc := range []struct {
		state string
		flags []string
		want  int32
	}{
		{"planned", []string{"--json"}, 0},
		{"complete", []string{"--json", "--apply"}, 1},
	} {
		t.Run(tc.state, func(t *testing.T) {
			before := requests.Load()
			out, diag := run(t, record, 0, tc.flags...)
			var rows []struct{ Name, State string }
			decodeResult(t, out, "bam.dns", &rows)
			if len(rows) != 1 || rows[0].Name != "app.example.test" || rows[0].State != tc.state ||
				requests.Load() == before || writes.Load() != tc.want {
				t.Fatalf("writes %d, stdout %s, stderr %s", writes.Load(), out, diag)
			}
		})
	}
}

func serveDNSFixture(t *testing.T, home, token string, requests, writes *atomic.Int32) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/hal+json")
		const empty = `{"count":0,"data":[]}`
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/views/10":
			fmt.Fprint(w, `{"id":10,"type":"View","configuration":{"id":1}}`)
		case "GET /api/v2/zones":
			if strings.Contains(r.URL.Query().Get("filter"), `absoluteName:eq("example.test")`) {
				fmt.Fprint(w, `{"count":1,"data":[{"id":43,"type":"Zone","absoluteName":"example.test","view":{"id":10}}]}`)
				return
			}
			fmt.Fprint(w, empty)
		case "GET /api/v2/zones/43/resourceRecords", "GET /api/v2/zones/43/deploymentRoles", "GET /api/v2/addresses":
			fmt.Fprint(w, empty)
		case "POST /api/v2/zones/43/resourceRecords":
			writes.Add(1)
			var record struct{ Name, Type, RecordType, RData string }
			if json.NewDecoder(r.Body).Decode(&record) != nil || record.Name != "app" ||
				record.Type != "GenericRecord" || record.RecordType != "A" || record.RData != "192.0.2.8" {
				t.Error("unexpected A record")
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":44,"type":"GenericRecord","name":"app","absoluteName":"app.example.test","recordType":"A","rdata":"192.0.2.8"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(home, "ca.pem"), ca, 0o600); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("bam: {url: %s, configuration_id: 1, ca_file: ca.pem}\ndns: {default_view: 10}\n", server.URL)
	if err := os.WriteFile(filepath.Join(home, "bam.yml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

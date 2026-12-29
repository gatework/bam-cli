package main_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	fixture "github.com/gliderlabs/ssh"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestCacheProcessBoundsPTYAndContinues(t *testing.T) {
	t.Parallel()
	binary := buildFixtureBinary(t)
	signer := fixtureKey(t)
	stalled := make(chan struct{})
	first := cacheListener(t, signer, func(ctx fixture.Context, _ fixture.Pty) bool {
		close(stalled)
		<-ctx.Done()
		return false
	})
	second := cacheListener(t, signer, nil)
	home, config := cacheConfig(t, signer, first, second)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--config", config, "--json", "--quiet", "dns-flush", "--apply", "app.example.test")
	cmd.Env = []string{"HOME=" + home, "BAM_SSH_PASSWORD=fixture-auth"}
	output, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("cache exit %v, output %s", err, output)
	}
	select {
	case <-stalled:
	default:
		t.Fatal("first server never reached PTY setup")
	}
	var results []struct{ State, Reason string }
	decodeResult(t, output, "bam.dns-flush", &results)
	if len(results) != 2 || results[0].State != "unconfirmed" || results[0].Reason != "context deadline exceeded" || results[1].State != "flushed" {
		t.Fatalf("unexpected cache results: %+v", results)
	}
}

func decodeResult(t *testing.T, output []byte, operation string, rows any) {
	t.Helper()
	var document struct {
		Operation string
		Version   int `json:"result_version"`
		Schema    string
		Generated time.Time
		Result    json.RawMessage
	}
	if err := json.Unmarshal(output, &document); err != nil || document.Schema != "gatework.operation.v2" || document.Operation != operation || document.Version != 1 || document.Generated.IsZero() {
		t.Fatalf("invalid %s document %s: %v", operation, output, err)
	}
	if err := json.Unmarshal(document.Result, rows); err != nil {
		t.Fatal(err)
	}
}

func buildFixtureBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "bam")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", binary, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build bam: %v\n%s", err, out)
	}
	return binary
}

func fixtureKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func cacheListener(t *testing.T, signer ssh.Signer, pty fixture.PtyCallback) string {
	t.Helper()
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &fixture.Server{
		Handler:         serveCache,
		PtyCallback:     pty,
		PasswordHandler: func(_ fixture.Context, password string) bool { return password == "fixture-auth" },
	}
	server.AddHostKey(signer)
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	return listener.Addr().String()
}

func configLayout(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(home, ".gatework")
	dir := filepath.Join(root, "environments", "default", "config")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "gatework.yml"), []byte("layout_version: 4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return home, dir
}

func cacheConfig(t *testing.T, signer ssh.Signer, first, second string) (string, string) {
	t.Helper()
	home, dir := configLayout(t)
	hosts := knownhosts.Line([]string{knownhosts.Normalize(first), knownhosts.Normalize(second)}, signer.PublicKey()) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(hosts), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := fmt.Sprintf("cache_node_ssh:\n  username: test\n  known_hosts: known_hosts\n  host_timeout: 1s\n  hosts: [%q, %q]\n", first, second)
	path := filepath.Join(dir, "bam.yml")
	if err := os.WriteFile(path, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, path
}

func serveCache(session fixture.Session) {
	scanner := bufio.NewScanner(session)
	nonce := regexp.MustCompile(`BAMCLI ([a-f0-9]{32})`)
	for scanner.Scan() {
		line := scanner.Text()
		match := nonce.FindStringSubmatch(line)
		if len(match) != 2 {
			return
		}
		marker := "BAMCLI:" + match[1]
		switch {
		case strings.Contains(line, "diagnoseHA.sh"):
			if _, err := fmt.Fprintf(session, "%s:BEGIN\r\nxha state: active\r\n%s:EXIT:0\r\n", marker, marker); err != nil {
				return
			}
		case strings.Contains(line, "rndc flushname app.example.test."):
			_, _ = fmt.Fprintf(session, "%s:BEGIN\r\n%s:EXIT:0\r\n", marker, marker)
			return
		default:
			return
		}
	}
}

func TestCacheBatchContinuesAfterFlushFailure(t *testing.T) {
	t.Parallel()
	binary := buildFixtureBinary(t)
	signer := fixtureKey(t)
	first := cacheListener(t, signer, nil)
	second := cacheListener(t, signer, nil)
	home, config := cacheConfig(t, signer, first, second)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--config", config, "--json", "--quiet",
		"dns-flush", "--apply", "bad.example.test", "app.example.test", "--server", second)
	cmd.Env = []string{"HOME=" + home, "BAM_SSH_PASSWORD=fixture-auth"}
	output, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("cache batch exit %v, output %s", err, output)
	}
	var results []struct {
		Name, State string
		Result      []struct{ State string }
	}
	decodeResult(t, output, "bam.dns-flush", &results)
	if len(results) != 2 || results[0].Name != "bad.example.test" || results[0].State != "unconfirmed" ||
		results[1].Name != "app.example.test" || results[1].State != "complete" ||
		len(results[1].Result) != 1 || results[1].Result[0].State != "flushed" {
		t.Fatalf("unexpected cache batch results: %s", output)
	}
}

func TestCacheRefreshesKeysOnlyForConfiguredProxy(t *testing.T) {
	t.Parallel()
	binary := buildFixtureBinary(t)
	oldKey := fixtureKey(t)
	currentKey := fixtureKey(t)
	proxy := cacheListener(t, currentKey, nil)
	strict := cacheListener(t, currentKey, nil)
	home, config := cacheConfig(t, oldKey, proxy, strict)
	dir := filepath.Dir(config)
	shared := filepath.Join(dir, "known_hosts")
	original, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	dedicated := filepath.Join(dir, "bam-proxy.known_hosts")
	oldLine := knownhosts.Line([]string{knownhosts.Normalize(proxy)}, oldKey.PublicKey())
	if err := os.WriteFile(dedicated, []byte(oldLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	profile = fmt.Appendf(profile, "  proxy_hosts: [%q]\n  host_names:\n    %q: primary\n", proxy, proxy)
	// Inventory belongs to the parent process and can exceed a worker's input limit.
	for i := range 2048 {
		profile = fmt.Appendf(profile, "    cache-%04d.example.test: building-%04d\n", i, i)
	}
	if err := os.WriteFile(config, profile, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), binary, "--config", config, "--json", "--quiet", "dns-flush", "app.example.test")
	cmd.Env = []string{"HOME=" + home, "BAM_SSH_PASSWORD=fixture-auth"}
	output, err := cmd.Output()
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Fatalf("mixed result: %v, %s", err, output)
	}
	var rows []struct {
		State, Reason string
		HostName      string `json:"host_name"`
	}
	decodeResult(t, output, "bam.dns-flush", &rows)
	if len(rows) != 2 || rows[0].Reason != "ssh: changed_host_key" || rows[0].HostName != "primary" || rows[1].Reason != "ssh: changed_host_key" {
		t.Fatalf("unexpected results: %+v", rows)
	}
	if before, err := os.ReadFile(dedicated); err != nil || string(before) != oldLine+"\n" {
		t.Fatal("preview changed trusted keys")
	}
	apply := exec.CommandContext(t.Context(), binary, "--config", config, "--json", "--quiet", "dns-flush", "app.example.test", "--apply", "--server", proxy)
	apply.Env = cmd.Env
	if output, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply: %v %s", err, output)
	}
	current, err := os.ReadFile(dedicated)
	if err != nil {
		t.Fatal(err)
	}
	newLine := knownhosts.Line([]string{knownhosts.Normalize(proxy)}, currentKey.PublicKey())
	if strings.Contains(string(current), oldLine) || !strings.Contains(string(current), newLine) {
		t.Fatal("proxy key was not replaced")
	}
	unmodified, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	if string(unmodified) != string(original) {
		t.Fatal("regular trust store was modified")
	}
}

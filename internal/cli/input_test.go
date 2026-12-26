package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStdinValidationPrecedesConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ cmd, input, field string }{
		{"dns", "# header\napp.example.test 192.0.2.1\n\napp.example.test private-not-an-address\n", "file[4]"},
		{"dns-forward", "app.example.test\napi.example.test --apply", "file[2]"},
		{"dns-flush", "private-not-an-address\n", "file[1]"},
		{"batch", "tasks: []\n---\nprivate-not-an-address", ""},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			t.Parallel()
			var out, stderr bytes.Buffer
			args := []string{tc.cmd, "--json", "--apply", "--no-input", "-f", "-", "--config", filepath.Join(t.TempDir(), "missing.yml")}
			code := runWithInput(t.Context(), args, &out, &stderr, strings.NewReader(tc.input), false)
			var response struct {
				Status string
				Issues []struct{ Field string }
			}
			if err := json.Unmarshal(out.Bytes(), &response); err != nil || code != 2 || response.Status != "invalid" || len(response.Issues) == 0 || response.Issues[0].Field != tc.field ||
				strings.Contains(out.String()+stderr.String(), "private-not-an-address") {
				t.Fatalf("exit %d, %s %s", code, out.String(), stderr.String())
			}
		})
	}
}

func TestInputTimeoutCancelsPipe(t *testing.T) {
	t.Parallel()
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()
	// Bound a broken implementation too, so the test cannot hang in Read.
	stop := time.AfterFunc(4*time.Second, func() { writer.Close() })
	defer stop.Stop()
	var out, diag bytes.Buffer
	args := []string{"dns", "-f", "-", "--timeout", "75ms"}
	code := runWithInput(t.Context(), args, &out, &diag, input, false)
	if code != 1 || !strings.Contains(diag.String(), "超时") {
		t.Fatalf("exit %d, %s %s", code, out.String(), diag.String())
	}
	if _, err := input.Stat(); err != nil {
		t.Fatalf("closed caller's input: %v", err)
	}
}

func TestInvalidExecutionModeBeforeInput(t *testing.T) {
	t.Parallel()
	for _, flags := range [][]string{
		{"--wait"}, {"--apply", "--wait"}, {"--deploy", "--wait"}, {"--timeout", "0s"}, {"--environment="}, {"--config="}, {"--confirm", strings.Repeat("a", 64)},
	} {
		var out, diag bytes.Buffer
		args := append([]string{"dns", "-f", "-"}, flags...)
		code := runWithInput(t.Context(), args, &out, &diag, strings.NewReader("bad line\n"), false)
		want := strings.TrimSuffix(flags[0], "=")
		if len(flags) > 1 && flags[1] == "--wait" {
			want = "--wait"
		}
		if code != 2 || !strings.Contains(diag.String(), want) || strings.Contains(diag.String(), "第 1 行") {
			t.Errorf("%v: exit %d, %s %s", flags, code, out.String(), diag.String())
		}
	}
}

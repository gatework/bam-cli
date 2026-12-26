package cli_test

import (
	"encoding/json"
	"strings"
	"testing"
)

func confirmed(t *testing.T, path string, args ...string) []string {
	t.Helper()
	var preview []string
	for _, arg := range args {
		if arg != "--apply" && arg != "--wait" {
			preview = append(preview, arg)
		}
	}
	code, out, diag := invoke(t, path, preview...)
	var result struct {
		Digest string `json:"plan_digest"`
	}
	if strings.HasPrefix(out, "[") {
		var rows []struct {
			Digest string `json:"plan_digest"`
		}
		if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) == 0 {
			t.Fatal(out)
		}
		result.Digest = rows[0].Digest
	} else if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("invalid confirmation preview %s %s", out, diag)
	}
	if code != 0 || len(result.Digest) != 64 {
		t.Fatalf("confirmation preview failed: %d %s %s", code, out, diag)
	}
	return append(args, "--confirm", result.Digest)
}

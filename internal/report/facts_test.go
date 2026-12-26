package report

import (
	"strings"
	"testing"
)

func TestWriteFacts(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	raw := []byte(`[{"z":"one\ntwo","id":9007199254740993,"ips":[]}]`)
	if err := WriteFacts(&out, raw); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "  id 9007199254740993\n") || strings.Contains(got, "one\ntwo") || !strings.Contains(got, "无记录") {
		t.Fatalf("unexpected facts: %q", got)
	}
}

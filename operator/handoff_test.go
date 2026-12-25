package operator_test

import (
	"slices"
	"testing"

	bamop "github.com/gatework/bam-cli/operator"
	"github.com/gatework/netops/operator"
)

func TestHumanRoutesCarryInputsWithoutExecutingBAM(t *testing.T) {
	native, err := operator.NewRegistry(bamop.Operations())
	if err != nil {
		t.Fatal(err)
	}
	bound, err := operator.NewRegistry(bamop.OperationsForEnvironment("lab", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		args    map[string]any
		want    []string
		missing string
	}{
		{"bam.host.add", nil, nil, "domain"},
		{"bam.host.add", map[string]any{"domain": "node.example.test", "network": "192.0.2.0/24", "next": true, "view": int64(10)}, []string{"--network=192.0.2.0/24", "--next=true", "--view=10", "--", "node.example.test"}, ""},
		{"bam.host.resume", map[string]any{"execution-id": "00112233445566778899aabbccddeeff", "apply": true}, []string{"--apply=true", "--", "00112233445566778899aabbccddeeff"}, ""},
		{"bam.host.resume", map[string]any{"execution-id": "00112233445566778899aabbccddeeff", "confirmed-ip": "192.0.2.8"}, []string{"--confirmed-ip=192.0.2.8", "--", "00112233445566778899aabbccddeeff"}, ""},
		{"bam.ip-assign", nil, nil, "ip"},
		{"bam.ip-assign", map[string]any{"ip": "192.0.2.20", "mac": "02:00:00:00:00:08", "dry-run": true}, []string{"--dry-run=true", "--", "192.0.2.20", "02:00:00:00:00:08"}, ""},
		{"bam.deploy.submit", map[string]any{"service": "dns", "server-id": []int64{10, 11}}, []string{"--server-id=10", "--server-id=11", "--", "dns"}, ""},
		{"bam.flush", map[string]any{"domains": []string{"a.example", "b.example"}}, []string{"--", "a.example", "b.example"}, ""},
		{"bam.flush", map[string]any{"file": "records list.txt"}, []string{"--file=records list.txt"}, ""},
	} {
		for _, r := range []*operator.Registry{native, bound} {
			d, e := r.Call(t.Context(), tc.id, tc.args, nil)
			if e != nil || d["status"] != "requires_operator" {
				t.Fatalf("%s: %v %v", tc.id, d, e)
			}
			res, _ := d["result"].(map[string]any)
			argv, _ := res["cli"].([]string)
			if r == bound && !slices.Contains(argv, "lab") {
				t.Fatalf("lost environment: %v", argv)
			}
			if len(tc.want) > len(argv) || !slices.Equal(argv[len(argv)-len(tc.want):], tc.want) {
				t.Fatalf("bad handoff: %v", argv)
			}
			if tc.missing != "" {
				missing, _ := res["missing_inputs"].([]string)
				if !slices.Contains(missing, tc.missing) {
					t.Fatal(res)
				}
			}
		}
	}
}

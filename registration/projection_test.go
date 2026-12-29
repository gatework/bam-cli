package registration_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gatework/bam-cli/registration"
)

func TestEncodedProjectionPreservesIDsAndOmitsPrivateRecordDetails(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`[{"id":9007199254740993,"type":"GenericRecord","details":{"recordType":"TXT","rdata":"private"},"unknown":"private"},{"id":2,"type":"A","value":"192.0.2.5"}]`)
	got, err := registration.PublicQueryResult(raw)
	if err != nil || strings.Contains(string(got), "private") || !strings.Contains(string(got), "9007199254740993") || !strings.Contains(string(got), "192.0.2.5") {
		t.Fatalf("projected records %s, %v", got, err)
	}
	if _, err := registration.PublicQueryResult(json.RawMessage(`{} {}`)); err == nil {
		t.Fatal("accepted more than one query result")
	}
}

func TestPublicHostValuesRequireOnlyIPAddresses(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`[
		{"type":"Host","value":"192.0.2.11、2001:db8::7"},
		{"type":"Host","value":"192.0.2.12、private"},
		{"type":"AAAA","value":"fe80::1%private"}
	]`)
	got, err := registration.PublicQueryResult(raw)
	if err != nil || strings.Contains(string(got), "private") || !strings.Contains(string(got), "192.0.2.11、2001:db8::7") {
		t.Fatalf("projected host values %s, %v", got, err)
	}
}

func TestPublicProjectionRejectsOpaqueDataShapesAndLinks(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`[
		{"name":"public.example","type":"TXT","rdata":{"name":"private"},"value":987654},
		{"type":"CNAME","value":"https://example.test/private"},
		{"type":"A","value":"192.0.2.11","data":[{"id":987654,"type":"private"}]},
		{"name":"Bearer private","address":"fe80::1%private"},
		{"name":"https://example.test/private"}
	]`)
	got, err := registration.PublicQueryResult(raw)
	if err != nil || strings.Contains(string(got), "private") || strings.Contains(string(got), "987654") || !strings.Contains(string(got), "192.0.2.11") || !strings.Contains(string(got), "public.example") {
		t.Fatalf("public projection leaked opaque content: %s, %v", got, err)
	}
}

func TestPublicDeploymentTaskRetainsOnlyRecognizedProgress(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`[{"type":"FullDeployment","service":"DNS","percentComplete":82,"message":"private"},
		{"type":"QuickDeployment","service":"private","percentComplete":101},
		{"type":"GenericRecord","service":"DHCPv6","percentComplete":25}]`)
	got, err := registration.PublicQueryResult(raw)
	if err != nil || string(got) != `[{"percentComplete":82,"service":"DNS","type":"FullDeployment"},{"type":"QuickDeployment"},{"type":"GenericRecord"}]` {
		t.Fatalf("deployment projection %s: %v", got, err)
	}
}

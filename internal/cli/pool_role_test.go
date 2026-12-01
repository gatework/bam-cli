package cli_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestPoolRoleFailureExplainsHowToPreviewRemainingOptions(t *testing.T) {
	for _, tc := range []struct {
		name, route string
		status      int
		flags       []string
		want        string
	}{
		{"rejected", poolRolePost, http.StatusForbidden, nil, "--gateway 192.0.2.254 --dns 10.250.101.243 --dry-run"},
		{"awaiting approval", poolRolePost, http.StatusAccepted,
			[]string{"--gateway", "192.0.2.252", "--dns", "192.0.2.55,192.0.2.53"},
			"--gateway 192.0.2.252 --dns 192.0.2.55,192.0.2.53 --dry-run"},
		{"unconfirmed", "GET /deploymentRoles/71/interfaces", http.StatusForbidden, nil,
			"--gateway 192.0.2.254 --dns 10.250.101.243 --dry-run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, calls := mockPoolRoleWrites(t, false, tc.route, tc.status)
			args := slices.Concat([]string{"dhcp-pool", "add", dhcpCIDR, "--server", "dhcp-a"}, tc.flags)
			code, out, errs := invokeHuman(t, path, args...)
			if code != 1 || !strings.Contains(out, tc.want) || !strings.Contains(out, "审批") ||
				!slices.Equal(writeCalls(calls()), []string{"POST /blocks/5/networks", poolRolePost}) {
				t.Fatalf("exit %d, requests %v, stdout %s, stderr %s", code, calls(), out, errs)
			}
		})
	}
}

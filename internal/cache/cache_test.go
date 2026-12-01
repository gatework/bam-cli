package cache

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHAState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ output, want string }{
		{"xha state: active\r\n", "active"},
		{"xha status = no_resources", "no_resources"},
		{"xha: inactive", "inactive"},
		{"xha state: inactive\nxha state: active", ""},
		{"xha state: active\nxha state: rebooting", ""},
		{"banner: active\nxha state: activating", ""},
	} {
		t.Run(tc.output, func(t *testing.T) {
			t.Parallel()
			if got := haState(tc.output); got != tc.want {
				t.Fatalf("state %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionRequiresRndcExitStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		ha   string
		exit int
		dry  bool
		want string
	}{
		{"active", 0, false, "flushed"},
		{"no_resources", 3, false, "failed"},
		{"active", -1, false, "unconfirmed"},
		{"inactive", 0, false, "skipped"},
		{"unknown", 0, false, "failed"},
		{"active", 0, true, "planned"},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%s/%d/%t", tc.ha, tc.exit, tc.dry), func(t *testing.T) {
			t.Parallel()
			local, remote := net.Pipe()
			defer func() { _ = local.Close() }()
			done := make(chan int, 1)
			go func() { defer func() { _ = remote.Close() }(); done <- scriptPeer(remote, tc.ha, tc.exit) }()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			result := runSession(ctx, Request{Host: "cache.example.test", Name: "app.example.test", DryRun: tc.dry}, local)
			count := <-done
			if result.State != tc.want {
				t.Fatalf("got %#v, want %s", result, tc.want)
			}
			if want := 1; tc.want == "planned" || tc.ha == "inactive" || tc.ha == "unknown" {
				if count != want {
					t.Fatalf("received %d commands, want HA check only", count)
				}
			} else if count != 2 {
				t.Fatalf("received %d commands, want HA check and rndc", count)
			}
		})
	}
}

func scriptPeer(conn net.Conn, ha string, exit int) int {
	scanner := bufio.NewScanner(conn)
	nonce := regexp.MustCompile(`BAMCLI ([a-f0-9]{32})`)
	count := 0
	for scanner.Scan() {
		line := scanner.Text()
		match := nonce.FindStringSubmatch(line)
		if len(match) != 2 {
			return count
		}
		count++
		marker := "BAMCLI:" + match[1]
		if _, err := io.WriteString(conn, line+"\r\n"+marker+":BEGIN\r\n"); err != nil {
			return count
		}
		switch {
		case strings.Contains(line, "/usr/local/bluecat/diagnoseHA.sh"):
			if _, err := fmt.Fprintf(conn, "xha state: %s\r\n%s:EXIT:0\r\n", ha, marker); err != nil {
				return count
			}
		case strings.Contains(line, "rndc flushname app.example.test."):
			if exit >= 0 {
				_, _ = fmt.Fprintf(conn, "%s:EXIT:%d\r\n", marker, exit)
			}
			return count
		default:
			return count
		}
	}
	return count
}

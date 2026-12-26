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
	"testing/synctest"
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
		{"xha state: active\npeer xha status: standby (maintenance)", ""},
		{"xha status =\nxha state: active", ""},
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
		{"active\r\npeer xha status: standby (maintenance)", 0, false, "failed"},
		{"active", 0, true, "planned"},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("%s/%d/%t", tc.ha, tc.exit, tc.dry), func(t *testing.T) {
			t.Parallel()
			local, remote := net.Pipe()
			defer func() { _ = local.Close() }()
			done := make(chan int, 1)
			go func() { defer func() { _ = remote.Close() }(); done <- scriptPeer(remote, tc.ha, tc.exit, 0) }()
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			session, reason := commandSession(local)
			if session == nil {
				t.Fatal(reason)
			}
			result := runSession(ctx, Request{Host: "cache.example.test", Name: "app.example.test", Apply: !tc.dry}, session)
			_ = session.Close()
			count := <-done
			if result.State != tc.want {
				t.Fatalf("got %#v, want %s", result, tc.want)
			}
			if want := 1; tc.want == "planned" || tc.want == "skipped" || result.HA == "" {
				if count != want {
					t.Fatalf("received %d commands, want HA check only", count)
				}
			} else if count != 2 {
				t.Fatalf("received %d commands, want HA check and rndc", count)
			}
		})
	}
}

func TestSessionHonorsHostDeadline(t *testing.T) {
	t.Setenv("EXPECT_RECORD", "off")
	synctest.Test(t, func(t *testing.T) {
		local, remote := net.Pipe()
		session, reason := commandSession(local)
		if session == nil {
			t.Fatal(reason)
		}
		defer session.Close()
		go func() {
			defer remote.Close()
			scriptPeer(remote, "active", 0, 31*time.Second)
		}()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		result := runSession(ctx, Request{Host: "cache.example.test", Name: "app.example.test", Apply: false}, session)
		if result.State != "planned" {
			t.Fatalf("31-second HA check inside the one-minute host deadline returned %+v", result)
		}
	})
}

func TestWorkerResultKeepsConfirmedReceipt(t *testing.T) {
	t.Parallel()
	request := Request{Host: "cache.example.test", Apply: true}
	for _, tc := range []struct {
		output string
		want   string
	}{
		{`{"host":"cache.example.test","state":"flushed","ha":"active"}`, "flushed"},
		{`{"host":"cache.example.test","state":"skipped","ha":"standby"}`, "skipped"},
		{`{"state":"flushed","ha":"active"}`, "unconfirmed"},
		{`{"host":"cache.example.test","state":"flushed","ha":"standby"}`, "unconfirmed"},
		{`{"host":"cache.example.test","state":"planned","ha":"active"}`, "unconfirmed"},
		{`{"host":"cache.example.test","state":"flushed"`, "unconfirmed"},
	} {
		result := workerResult(request, []byte(tc.output), context.Canceled, context.DeadlineExceeded)
		if result.Host != request.Host || result.State != tc.want {
			t.Fatalf("receipt %s returned %+v", tc.output, result)
		}
	}
}

func TestWorkerAcceptsOneBoundedRequest(t *testing.T) {
	t.Parallel()
	// An empty username gives a local failure receipt without opening a connection.
	const request = `{"host":"cache.example.test","name":"app.example.test","host_timeout":1000000}`
	atLimit := request + strings.Repeat(" ", workerInputLimit-len(request))
	for _, tc := range []struct {
		name, input string
		want        int
	}{
		{"exact bound", atLimit, 0},
		{"second request", request + "\n" + request, 2},
		{"trailing junk", request + "!", 2},
		{"over bound", atLimit + " ", 2},
	} {
		var out strings.Builder
		if code := RunWorker(t.Context(), strings.NewReader(tc.input), &out); code != tc.want || (out.Len() == 0) != (code == 2) {
			t.Errorf("%s: code %d, stdout %q", tc.name, code, out.String())
		}
	}
}

func scriptPeer(conn net.Conn, ha string, exit int, delay time.Duration) int {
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
			time.Sleep(delay)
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

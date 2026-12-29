package cache

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gatework/expect"
	"github.com/gatework/net-connector/transport"
	sshtransport "github.com/gatework/net-connector/transport/ssh"
	"github.com/gatework/netops/v2/failure"
	"github.com/gatework/netops/v2/secret"
)

// WorkerArgument selects the internal per-host process entry point.
const WorkerArgument = "__bam_cache_worker"

const workerInputLimit = 64 << 10

// Request describes one bounded SSH operation.
type Request struct {
	Host         string        `json:"host"`
	Name         string        `json:"name"`
	Username     string        `json:"username"`
	IdentityFile string        `json:"identity_file,omitempty"`
	KnownHosts   string        `json:"known_hosts,omitempty"`
	HostTimeout  time.Duration `json:"host_timeout"`
	IsProxy      bool          `json:"is_proxy,omitempty"`
	Apply        bool          `json:"apply"`
}

// Result records the evidence observed on one cache server.
type Result struct {
	Host     string `json:"host"`
	HostName string `json:"host_name,omitempty"`
	State    string `json:"state"`
	HA       string `json:"ha,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

var hostname = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// Target parses a hostname or an IP address with an optional port.
func Target(raw string) (transport.Target, error) {
	var target transport.Target
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		host = raw
		port = "22"
	}
	target.Port, err = strconv.Atoi(port)
	if err != nil || target.Port < 1 || target.Port > 65535 || host == "" {
		return target, errors.New("SSH 服务器地址或端口无效")
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		target.Host = ip.String()
		return target, nil
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) > 253 {
		return target, errors.New("SSH 主机名无效")
	}
	for label := range strings.SplitSeq(host, ".") {
		if !hostname.MatchString(label) {
			return target, errors.New("SSH 主机名无效")
		}
	}
	target.Host = host
	return target, nil
}

// RunHost isolates SSH setup and command I/O in a deadline-bound child process.
func RunHost(ctx context.Context, request Request, password secret.Secret) Result {
	result := Result{Host: request.Host, State: "not_started"}
	exe, err := os.Executable()
	if err != nil {
		result.Reason = "could not resolve the bam executable"
		return result
	}
	input, err := json.Marshal(request)
	if err != nil {
		result.Reason = "could not encode worker input"
		return result
	}
	deadline, cancel := context.WithTimeout(ctx, request.HostTimeout)
	defer cancel()
	cmd := exec.CommandContext(deadline, exe, WorkerArgument)
	cmd.Stdin = bytes.NewReader(input)
	for _, key := range []string{"HOME", "BAM_SSH_PASSPHRASE"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "BAM_SSH_PASSWORD="+password.Reveal())
	output, err := cmd.Output()
	if cmd.Process == nil {
		result.Reason = "could not start SSH worker"
		if deadline.Err() != nil {
			result.Reason = deadline.Err().Error()
		}
		return result
	}
	return workerResult(request, output, err, deadline.Err())
}

func workerResult(request Request, output []byte, processErr, contextErr error) Result {
	// A worker can publish its receipt before cancellation interrupts cleanup.
	var result Result
	if json.Unmarshal(output, &result) == nil && result.matches(request) {
		return result
	}
	reason := "invalid SSH worker result"
	switch {
	case contextErr != nil:
		reason = contextErr.Error()
	case processErr != nil:
		reason = "SSH worker exited before returning a result"
	}
	return Result{Host: request.Host, State: "unconfirmed", Reason: reason}
}

func (r Result) matches(request Request) bool {
	if r.Host == "" || r.Host != request.Host {
		return false
	}
	switch r.State {
	case "flushed", "planned":
		eligible := r.HA == "active" || r.HA == "no_resources"
		return eligible && (r.State == "flushed") == request.Apply && r.Reason == ""
	case "skipped":
		return r.Reason == "" && (r.HA == "inactive" || r.HA == "standby" || r.HA == "passive")
	case "failed", "unconfirmed":
		return r.Reason != ""
	default:
		return false
	}
}

// RunWorker executes a single internal request from the parent process.
func RunWorker(ctx context.Context, in io.Reader, out io.Writer) int {
	input := &io.LimitedReader{R: in, N: workerInputLimit + 1}
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil || request.HostTimeout <= 0 {
		return 2
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) || input.N == 0 {
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, request.HostTimeout)
	defer cancel()
	session, reason := openSession(ctx, request)
	result := Result{Host: request.Host, State: "failed", Reason: reason}
	if session != nil {
		defer func() { _ = session.Close() }()
		result = runSession(ctx, request, session)
	}
	if err := json.NewEncoder(out).Encode(result); err != nil {
		return 1
	}
	return 0
}

// ValidateAuthentication checks local credentials before starting any SSH worker.
func ValidateAuthentication(username, identityFile string, password secret.Secret) error {
	if username == "" {
		return errors.New("请在 bam.yml 中设置 cache_node_ssh.username")
	}
	if identityFile == "" && password.Empty() {
		return errors.New("缺少 SSH 凭据，请设置 BAM_SSH_PASSWORD，或配置 cache_node_ssh.identity_file")
	}
	return nil
}

func openSession(ctx context.Context, r Request) (*expect.Session, string) {
	target, err := Target(r.Host)
	if err != nil || !safeName(r.Name) {
		return nil, "invalid host or DNS name"
	}
	auth := transport.Auth{
		Username:     r.Username,
		IdentityFile: r.IdentityFile,
		Password:     secret.New(os.Getenv("BAM_SSH_PASSWORD")),
		Passphrase:   secret.New(os.Getenv("BAM_SSH_PASSPHRASE")),
	}
	if err := ValidateAuthentication(r.Username, r.IdentityFile, auth.Password); err != nil {
		return nil, err.Error()
	}
	policy := sshtransport.Strict
	if r.IsProxy && r.Apply {
		policy = sshtransport.Replace
	}
	dialer, err := sshtransport.New(sshtransport.Options{
		KnownHosts: r.KnownHosts, HostKeys: policy, Timeout: r.HostTimeout, KeepAlive: -1,
	})
	if err != nil {
		return nil, "invalid SSH settings"
	}
	conn, err := dialer.Dial(ctx, target, auth, transport.Window{Width: 256})
	if err != nil {
		reason := "SSH connection or authentication failed"
		if e, ok := errors.AsType[*failure.Error](err); ok {
			reason = fmt.Sprintf("ssh: %s", e.Code)
			if e.Code == failure.CodeUnreachable && e.Op == "ssh: handshake" {
				reason = "ssh: handshake_failed"
			}
			if e.Code == failure.CodeHostKey {
				if detail := failure.Reason(err); detail == "unknown_host_key" || detail == "changed_host_key" {
					reason = "ssh: " + detail
				}
			}
		}
		return nil, reason
	}
	return commandSession(conn.Stream)
}

func commandSession(stream io.ReadWriteCloser) (*expect.Session, string) {
	session, err := expect.NewSession(stream,
		expect.WithBufferLimit(64<<10),
		expect.WithDefaultTimeout(expect.NoTimeout),
		expect.WithWriteTimeout(expect.NoTimeout),
	)
	if err != nil {
		_ = stream.Close()
		return nil, "could not open Expect session"
	}
	return session, ""
}

func runSession(ctx context.Context, r Request, session *expect.Session) Result {
	result := Result{Host: r.Host, State: "failed"}
	output, exit, err := runCommand(ctx, session, "/usr/local/bluecat/diagnoseHA.sh")
	if err != nil || exit != 0 {
		result.Reason = "HA check failed or did not return an exit status"
		return result
	}
	result.HA = haState(output)
	switch result.HA {
	case "active", "no_resources":
		if !r.Apply {
			result.State = "planned"
			return result
		}
	case "inactive", "standby", "passive":
		result.State = "skipped"
		return result
	default:
		result.Reason = "unknown or conflicting xHA state"
		return result
	}
	_, exit, err = runCommand(ctx, session, "rndc flushname "+r.Name+".")
	switch {
	case err != nil:
		result.State, result.Reason = "unconfirmed", "missing rndc exit status"
	case exit != 0:
		result.Reason = fmt.Sprintf("rndc exited with status %d", exit)
	default:
		result.State = "flushed"
	}
	return result
}

func safeName(name string) bool {
	if len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if !hostname.MatchString(label) {
			return false
		}
	}
	return true
}

var xha = regexp.MustCompile(`(?i)^\s*(?:[^\s:]+\s+)?xha(?:[ _-]+(?:state|status))?\s*[:=]`)

func haState(output string) string {
	state := ""
	for line := range strings.SplitSeq(output, "\n") {
		field := xha.FindStringIndex(line)
		if field == nil {
			continue
		}
		match := strings.ToLower(strings.TrimSpace(line[field[1]:]))
		switch match {
		case "active", "no_resources", "standby", "inactive", "passive":
		default:
			return ""
		}
		if state != "" && state != match {
			return ""
		}
		state = match
	}
	return state
}

func runCommand(ctx context.Context, session *expect.Session, command string) (string, int, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", 0, err
	}
	nonce := fmt.Sprintf("%x", random)
	// The exact markers are assembled by printf, so a terminal echo cannot match.
	begin := "BAMCLI:" + nonce + ":BEGIN"
	end := "BAMCLI:" + nonce + ":EXIT:"
	line := fmt.Sprintf("printf '\\n%%s:%%s:BEGIN\\n' BAMCLI %s; %s; printf '\\n%%s:%%s:EXIT:%%d\\n' BAMCLI %s \"$?\"", nonce, command, nonce)
	if _, err := session.SendLine(ctx, line); err != nil {
		return "", 0, err
	}
	if _, err := session.Expect(ctx, []expect.Case{{Pattern: expect.MustCompile("(?m)^" + begin + `\r?\n`)}}); err != nil {
		return "", 0, err
	}
	pattern, err := expect.Compile("(?m)^" + end + `([0-9]{1,3})\r?\n`)
	if err != nil {
		return "", 0, err
	}
	result, err := session.Expect(ctx, []expect.Case{{Pattern: pattern}}, expect.WithOutputLimit(64<<10))
	if err != nil {
		return "", 0, err
	}
	status := strings.TrimSpace(strings.TrimPrefix(result.Match, end))
	code, err := strconv.Atoi(status)
	return result.Before, code, err
}

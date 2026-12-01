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

	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/expect"
	"github.com/gatework/net-connector/transport"
	sshtransport "github.com/gatework/net-connector/transport/ssh"
	"github.com/gatework/netops/failure"
	"github.com/gatework/netops/secret"
)

// WorkerArgument selects the internal per-host process entry point.
const WorkerArgument = "__bam_cache_worker"

// Request describes one bounded SSH operation.
type Request struct {
	Host   string     `json:"host"`
	Name   string     `json:"name"`
	SSH    config.SSH `json:"ssh"`
	DryRun bool       `json:"dry_run"`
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
	result := Result{Host: request.Host, State: "unconfirmed"}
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
	deadline, cancel := context.WithTimeout(ctx, request.SSH.HostTimeout)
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
	if deadline.Err() != nil {
		result.Reason = deadline.Err().Error()
		return result
	}
	if err != nil {
		result.Reason = "SSH worker exited before returning a result"
		return result
	}
	if err := json.Unmarshal(output, &result); err != nil || result.Host != request.Host || result.State == "" {
		return Result{Host: request.Host, State: "unconfirmed", Reason: "invalid SSH worker result"}
	}
	return result
}

// RunWorker executes a single internal request from the parent process.
func RunWorker(ctx context.Context, in io.Reader, out io.Writer) int {
	decoder := json.NewDecoder(io.LimitReader(in, 64<<10))
	decoder.DisallowUnknownFields()
	var request Request
	if err := decoder.Decode(&request); err != nil || request.SSH.HostTimeout <= 0 {
		return 2
	}
	if err := json.NewEncoder(out).Encode(execute(ctx, request)); err != nil {
		return 1
	}
	return 0
}

// ValidateAuthentication checks local credentials before starting any SSH worker.
func ValidateAuthentication(settings config.SSH, password secret.Secret) error {
	_, err := sshAuthentication(settings, password)
	return err
}

func sshAuthentication(settings config.SSH, password secret.Secret) (transport.Auth, error) {
	auth := transport.Auth{
		Username:     settings.Username,
		IdentityFile: settings.IdentityFile,
		Password:     password,
		Passphrase:   secret.New(os.Getenv("BAM_SSH_PASSPHRASE")),
	}
	if auth.Username == "" {
		return auth, errors.New("请在 bam.yml 中设置 ssh.username")
	}
	if auth.IdentityFile == "" && auth.Password.Empty() {
		return auth, errors.New("缺少 SSH 凭据，请设置 BAM_SSH_PASSWORD，或配置 ssh.identity_file 或 ssh.password")
	}
	return auth, nil
}

func execute(ctx context.Context, r Request) Result {
	result := Result{Host: r.Host, State: "failed"}
	target, err := Target(r.Host)
	if err != nil || !safeName(r.Name) {
		result.Reason = "invalid host or DNS name"
		return result
	}
	auth, err := sshAuthentication(r.SSH, secret.New(os.Getenv("BAM_SSH_PASSWORD")))
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	options, err := sshOptions(r.SSH, target)
	if err != nil {
		result.Reason = "invalid SSH settings"
		return result
	}
	dialer, err := sshtransport.New(options)
	if err != nil {
		result.Reason = "invalid SSH settings"
		return result
	}
	stream, err := dialer.Dial(ctx, target, auth, transport.Window{Width: 256})
	if err != nil {
		result.Reason = "SSH connection or authentication failed"
		if e, ok := errors.AsType[*failure.Error](err); ok {
			result.Reason = fmt.Sprintf("ssh: %s", e.Code)
			if e.Code == failure.CodeUnreachable && e.Op == "ssh: handshake" {
				result.Reason = "ssh: handshake_failed"
			}
			if e.Code == failure.CodeHostKey {
				if reason := failure.Reason(err); reason == "unknown_host_key" || reason == "changed_host_key" {
					result.Reason = "ssh: " + reason
				}
			}
		}
		return result
	}
	return runSession(ctx, r, stream)
}

func sshOptions(settings config.SSH, target transport.Target) (sshtransport.Options, error) {
	options := sshtransport.Options{KnownHosts: settings.KnownHosts, HostKeys: sshtransport.Strict, Timeout: settings.HostTimeout, KeepAlive: -1}
	for _, host := range settings.ProxyHosts {
		proxy, err := Target(host)
		if err != nil {
			return options, err
		}
		if proxy.Address(22) == target.Address(22) {
			options.HostKeys = sshtransport.Replace
			options.KnownHosts = settings.ProxyKnownHosts
		}
	}
	return options, nil
}

func runSession(ctx context.Context, r Request, stream io.ReadWriteCloser) Result {
	result := Result{Host: r.Host, State: "failed"}
	session, err := expect.NewSession(stream, expect.WithBufferLimit(64<<10))
	if err != nil {
		_ = stream.Close()
		result.Reason = "could not open Expect session"
		return result
	}
	defer func() { _ = session.Close() }()
	output, exit, err := runCommand(ctx, session, "/usr/local/bluecat/diagnoseHA.sh")
	if err != nil || exit != 0 {
		result.Reason = "HA check failed or did not return an exit status"
		return result
	}
	result.HA = haState(output)
	switch result.HA {
	case "active", "no_resources":
		if r.DryRun {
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

var xha = regexp.MustCompile(`(?i)^\s*(?:[^\s:]+\s+)?xha(?:[ _-]+(?:state|status))?\s*[:=]\s*([^[:space:]]+)\s*$`)

func haState(output string) string {
	state := ""
	for line := range strings.SplitSeq(output, "\n") {
		fields := xha.FindStringSubmatch(line)
		if len(fields) == 0 {
			continue
		}
		match := strings.ToLower(fields[1])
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

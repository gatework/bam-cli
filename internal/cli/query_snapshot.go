package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"strconv"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/netops/bootstrap"
	ncli "github.com/gatework/netops/cli"
	"github.com/gatework/netops/operator"
	"github.com/gatework/netops/store/environment"
	"github.com/gatework/netops/term"
)

// The same scope of external API reads is available under the normal CLI and
// linked operator routes. Mutations, interactive waits and file imports retain
// their own domain handlers.
func bindSavedQueries(root *cobra.Command, o *options) {
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		path := strings.ReplaceAll(c.CommandPath(), " ", ".")
		switch path {
		case "bam", "bam.dns.lookup", "bam.dhcp-pool", "bam.dhcp-pool.show", "bam.bdds", "bam.deploy.status",
			"bam.dns.zone.list", "bam.dns.zone.get", "bam.dns.record.list", "bam.dns.record.get", "bam.dns.blacklist.list", "bam.dns.blacklist.get", "bam.dns.forward.get", "bam.dns.override.get",
			"bam.ipam.network.get", "bam.ipam.network.list", "bam.ipam.address.list", "bam.dhcp.range.get", "bam.dhcp.range.list", "bam.dhcp.reservation.get", "bam.dhcp.reservation.list":
			run := c.RunE
			c.RunE = func(cmd *cobra.Command, args []string) error {
				if path == "bam" && (len(args) == 0 || isIPv4(args[0]) || o.example) {
					return run(cmd, args)
				}
				return o.savedQuery(cmd, args, run)
			}
		}
		for _, child := range c.Commands() {
			walk(child)
		}
	}
	walk(root)
}

func isIPv4(s string) bool { ip, err := netip.ParseAddr(s); return err == nil && ip.Is4() }

func queryDatabase(cmd *cobra.Command) (string, string, error) {
	home, _ := os.UserHomeDir()
	layout := bootstrap.Env{App: "bam", Home: home, Environ: bootstrap.Environ(os.Environ())}
	explicit, _ := cmd.Flags().GetString("environment")
	name, _, _, err := layout.SuiteProfile(cmd.Context(), explicit, "")
	if err != nil {
		return "", "", err
	}
	return layout.DataRoot(), name, nil
}

func scopeFingerprint(value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("bam: fingerprint: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (o *options) queryScope(cmd *cobra.Command, args []string) (registration.QueryScope, error) {
	settings, _, err := load(cmd, o)
	if err != nil {
		return registration.QueryScope{}, err
	}
	u, err := url.Parse(settings.BAM.URL)
	if err != nil {
		return registration.QueryScope{}, invalid("BAM 服务地址无效")
	}
	op := strings.ReplaceAll(cmd.CommandPath(), " ", ".")
	if op == "bam" {
		op = "bam.lookup"
	}
	selected := map[string]string{}
	for _, name := range []string{"view", "view-group", "policy-id", "zone", "network", "mac", "detail", "client-matches"} {
		if f := cmd.Flag(name); f != nil {
			value := strings.TrimSpace(f.Value.String())
			if name == "zone" || name == "mac" {
				value = strings.ToLower(value)
			}
			selected[name] = value
		}
	}
	normalized := slices.Clone(args)
	for i, arg := range normalized {
		normalized[i] = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(arg), "."))
	}
	query, err := scopeFingerprint(struct {
		Args  []string
		Flags map[string]string
	}{normalized, selected})
	if err != nil {
		return registration.QueryScope{}, err
	}
	view, err := scopeFingerprint(struct {
		Path string
		DNS  any
	}{u.EscapedPath(), settings.DNS})
	return registration.QueryScope{Server: u.Scheme + "://" + u.Host, ConfigurationID: settings.BAM.ConfigurationID, ViewDigest: view, Operation: op, QueryDigest: query}, err
}

func (o *options) savedQuery(cmd *cobra.Command, args []string, run commandFunc) error {
	root, name, err := queryDatabase(cmd)
	if err != nil {
		return err
	}
	path, err := environment.Path(root, name)
	if err != nil {
		return err
	}
	q, err := o.queryScope(cmd, args)
	if err != nil {
		return err
	}
	live, _ := cmd.Flags().GetBool("live")
	if live {
		return o.refreshQuery(cmd, args, run, path, name, q)
	}
	shot, err := registration.ReadQuery(cmd.Context(), path, q)
	if errors.Is(err, registration.ErrNoSnapshot) && o.json {
		action, e := refreshAction(cmd, args, name, q.Operation+".refresh")
		if e != nil {
			return e
		}
		return errors.Join(err, ncli.WriteCommandResult(cmd, nil, map[string]any{"source": "unavailable", "reason": "not_collected", "next_action": action}))
	}
	if err != nil {
		return err
	}
	if o.json {
		return ncli.WriteCommandResult(cmd, shot.Data, map[string]any{"source": "stored", "snapshot_id": shot.ID, "server": q.Server, "configuration_id": q.ConfigurationID, "observed_at": shot.At})
	}
	if err := term.Printf(cmd.OutOrStdout(), "%s · %s · %s\n", q.Operation, q.Server, shot.At.Format(time.RFC3339)); err != nil {
		return err
	}
	return writeFacts(cmd.OutOrStdout(), shot.Data)
}

func (o *options) refreshQuery(cmd *cobra.Command, args []string, run commandFunc, path, name string, q registration.QueryScope) error {
	var value any
	previous := o.observe
	o.observe = func(v any) { value = v }
	defer func() { o.observe = previous }()
	stdout := cmd.OutOrStdout()
	if o.json {
		cmd.SetOut(io.Discard)
	}
	err := run(cmd, args)
	if o.json {
		cmd.SetOut(stdout)
	}
	if err != nil {
		if value != nil && o.json {
			if o.public {
				safe, e := registration.PublicQueryResult(value)
				if e != nil {
					return errors.Join(err, e)
				}
				value = safe
			}
			err = errors.Join(err, ncli.WriteCommandResult(cmd, value, map[string]any{"source": "partial"}))
		}
		return err
	}
	if value == nil {
		return errors.New("BAM 查询未返回可保存的结构化结果")
	}
	shot, err := registration.SaveQuery(cmd.Context(), path, name, q, value)
	if err != nil {
		return err
	}
	if !o.json {
		return nil
	}
	if o.public {
		value = shot.Data
	}
	return ncli.WriteCommandResult(cmd, value, map[string]any{"source": "collected", "snapshot_id": shot.ID, "server": q.Server, "configuration_id": q.ConfigurationID, "observed_at": shot.At})
}

func writeFacts(w io.Writer, raw json.RawMessage) error {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("bam: read public fields: %w", err)
	}
	return writeFact(w, "", v)
}

func writeFact(w io.Writer, indent string, v any) error {
	switch x := v.(type) {
	case []any:
		if len(x) == 0 {
			return term.Printf(w, "%s无记录\n", indent)
		}
		for _, item := range x {
			if err := writeFact(w, indent+"  ", item); err != nil {
				return err
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if err := term.Printf(w, "%s%s ", indent, k); err != nil {
				return err
			}
			if err := writeFact(w, indent+"  ", x[k]); err != nil {
				return err
			}
		}
	default:
		return term.Printf(w, "%s\n", term.SingleLine(fmt.Sprint(v)))
	}
	return nil
}

func refreshAction(cmd *cobra.Command, args []string, environment, id string) (map[string]any, error) {
	for _, route := range QueryRoutes() {
		if route.Effect != "collect" || strings.TrimSuffix("bam."+route.Path, ".")+"."+route.Action != id {
			continue
		}
		target := cmd
		if id == "bam.ip.refresh" { // Both native address commands share one refresh action.
			target, _, _ = cmd.Root().Find([]string{"ip"})
		}
		op, err := operator.BindRoute(target, RunOperation, route)
		if err != nil {
			return nil, err
		}
		in := map[string]any{"environment": environment}
		keys := strings.Fields(route.Operands)

		remaining := args
		for _, k := range keys {
			if len(remaining) == 0 {
				return nil, operator.ErrArguments
			}
			in[k], remaining = remaining[0], remaining[1:]
		}
		if route.Tail != "" && len(remaining) > 0 {
			in[route.Tail] = remaining
		}
		for k := range strings.FieldsSeq(route.Flags) {
			f := cmd.Flag(k)
			if !f.Changed {
				continue
			}
			switch f.Value.Type() {
			case "bool":
				in[k], err = strconv.ParseBool(f.Value.String())
			case "int", "int64":
				in[k], err = strconv.ParseInt(f.Value.String(), 10, 64)
			default:
				in[k] = f.Value.String()
			}
			if err != nil {
				return nil, err
			}
		}
		return operator.NextAction(op, in)
	}
	return nil, operator.ErrNotFound
}

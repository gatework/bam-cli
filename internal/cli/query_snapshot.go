package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/internal/config"
	"github.com/gatework/bam-cli/internal/report"
	"github.com/gatework/bam-cli/registration"
	ncli "github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/operator"
	"github.com/gatework/netops/v2/term"
)

// Install --offline only where the CLI can satisfy a read without a session.
// The dual-purpose dns command enters the read path only after validation.
func bindSavedQueries(root *cobra.Command, o *options) {
	bind := func(path string) *cobra.Command {
		cmd, rest, err := root.Find(strings.Split(path, "."))
		if err != nil || len(rest) > 0 {
			panic("bam: invalid query declaration: " + path)
		}
		cmd.Flags().BoolVar(&o.offline, "offline", false, "只读本地已保存的查询，不连接 BAM")
		return cmd
	}
	bind("ip")
	bind("ipam.address.get")
	bind("dns")
	for _, route := range snapshotRoutes() {
		cmd := bind(route.Path)
		run := cmd.RunE
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			return o.savedQuery(cmd, args, run, route)
		}
	}
}

// The short DNS query and explicit lookup share a result shape and cache key.
func (o *options) directDNS(cmd *cobra.Command, args []string, run commandFunc) error {
	ncli.SetResultSchema(cmd, "bam.dns.lookup.v1")
	return o.savedQuery(cmd, args, run, dnsLookupRoute())
}

func scopeFingerprint(value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("bam: fingerprint: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (o *options) queryScope(cmd *cobra.Command, args []string, route operator.Route) (registration.QueryScope, error) {
	settings, _, err := load(cmd, o)
	if err != nil {
		return registration.QueryScope{}, err
	}
	selected := map[string]string{}
	for name := range strings.FieldsSeq(route.Flags) {
		if f := cmd.Flag(name); f != nil {
			// View group names are exact configuration keys, including whitespace.
			value := f.Value.String()
			if name == "zone" || name == "mac" {
				value = strings.ToLower(value)
			}
			selected[name] = value
		}
	}
	return savedScope(settings, args, route.Path, selected)
}

// savedScope is also the offline inspection key. Do not broaden a single-view
// request to an arbitrary saved lookup of the same name.
func savedScope(settings config.Settings, args []string, path string, selected map[string]string) (registration.QueryScope, error) {
	u, err := url.Parse(settings.BAM.URL)
	if err != nil {
		return registration.QueryScope{}, invalid("BAM 服务地址无效")
	}
	normalized := slices.Clone(args)
	for i, arg := range normalized {
		normalized[i] = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(arg), "."))
	}
	// Older keys trimmed group names. Include the actual view IDs so
	// those potentially ambiguous snapshots cannot match a named group.
	query, err := scopeFingerprint(struct {
		Args    []string
		Flags   map[string]string
		ViewIDs []int64 `json:",omitempty"`
	}{normalized, selected, settings.DNS.ViewGroups[selected["view-group"]]})
	if err != nil {
		return registration.QueryScope{}, err
	}
	view, err := scopeFingerprint(struct {
		Path string
		DNS  config.DNS
	}{u.EscapedPath(), settings.DNS})
	return registration.QueryScope{
		Server:          u.Scheme + "://" + u.Host,
		ConfigurationID: settings.BAM.ConfigurationID,
		ViewDigest:      view,
		Operation:       "bam." + path,
		QueryDigest:     query,
	}, err
}

func (o *options) savedQuery(cmd *cobra.Command, args []string, run commandFunc, route operator.Route) error {
	path, name, err := o.queryDatabase(cmd)
	if err != nil {
		return err
	}
	q, err := o.queryScope(cmd, args, route)
	if err != nil {
		return err
	}
	if !o.offline {
		return o.refreshQuery(cmd, args, run, path, name, q)
	}
	reader := registration.Reader{Path: path, Environment: name}
	shot, err := reader.ReadQuery(cmd.Context(), q)
	if errors.Is(err, registration.ErrNoSnapshot) && o.json {
		action, e := refreshAction(cmd, args, name, route)
		if e != nil {
			return e
		}
		return errors.Join(err, ncli.WriteCommandResult(cmd, nil, map[string]any{"source": "unavailable", "reason": "not_collected", "next_action": action}))
	}
	if err != nil {
		return err
	}
	if o.json {
		return ncli.WriteCommandResult(cmd, shot.Data, queryEvidence("stored", q, shot))
	}
	if err := term.Printf(cmd.OutOrStdout(), "%s · %s · %s\n", q.Operation, q.Server, shot.At.Format(time.RFC3339)); err != nil {
		return err
	}
	return report.WriteFacts(cmd.OutOrStdout(), shot.Data)
}

func queryEvidence(source string, scope registration.QueryScope, shot registration.QuerySnapshot) map[string]any {
	return map[string]any{
		"source":           source,
		"snapshot_id":      shot.ID,
		"server":           scope.Server,
		"configuration_id": scope.ConfigurationID,
		"observed_at":      shot.At,
	}
}

// A live query owns one immutable JSON result until its session closes.
// Only a complete read is eligible for publication.
type queryObservation struct {
	data json.RawMessage
}

func (q *queryObservation) record(value any) error {
	if q == nil {
		return nil
	}
	if q.data != nil {
		return errors.New("BAM 查询返回了多份结果")
	}
	// Match netops/cli.WriteResult for empty lists before encoding the
	// snapshot. Raw JSON and binary values keep their own null semantics.
	v := reflect.ValueOf(value)
	if v.Kind() == reflect.Slice && v.IsNil() && v.Type().Elem().Kind() != reflect.Uint8 {
		q.data = json.RawMessage("[]")
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("bam: encode observation: %w", err)
	}
	q.data = data
	return nil
}

func (o *options) refreshQuery(cmd *cobra.Command, args []string, run commandFunc, path, name string, q registration.QueryScope) (resultErr error) {
	var snapshotID string
	if q.Operation == "bam.dns.lookup" {
		st, attempt, err := startLookup(cmd.Context(), name, q)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, attempt.finish(cmd.Context(), st, snapshotID)) }()
	}
	var observation queryObservation
	o.observation = &observation
	defer func() { o.observation = nil }()
	err := run(cmd, args)
	value := observation.data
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
	snapshotID = shot.ID
	if !o.json {
		return nil
	}
	if o.public {
		value = shot.Data
	}
	return ncli.WriteCommandResult(cmd, value, queryEvidence("collected", q, shot))
}

func refreshAction(cmd *cobra.Command, args []string, environment string, route operator.Route) (map[string]any, error) {
	// Native shorthand and IPAM address get share the canonical refresh routes.
	target, rest, err := cmd.Root().Find(strings.Split(route.Path, "."))
	if err != nil || len(rest) != 0 {
		return nil, operator.ErrNotFound
	}
	op, err := operator.BindRoute(target, RunOperation, refreshRoute(route))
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
	if len(remaining) > 0 {
		if route.Tail == "" {
			return nil, operator.ErrArguments
		}
		in[route.Tail] = remaining
	}
	for k := range strings.FieldsSeq(route.Flags) {
		f := cmd.Flag(k)
		if f == nil {
			return nil, operator.ErrArguments
		}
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

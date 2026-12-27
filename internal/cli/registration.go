package cli

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam-cli/registration"
	"github.com/gatework/bam/ipam"
	ncli "github.com/gatework/netops/v2/cli"
	"github.com/gatework/netops/v2/term"
)

type addressTarget struct {
	ip  netip.Addr
	mac ipam.MAC
}

func (target addressTarget) subject() string {
	if target.ip.IsValid() {
		return target.ip.String()
	}
	return canonicalMAC(target.mac)
}

func canonicalMAC(mac ipam.MAC) string {
	return strings.ToLower(strings.ReplaceAll(mac.String(), "-", ":"))
}

func (o *options) registeredAddress(cmd *cobra.Command, args []string) error {
	var target addressTarget
	var err error
	if target.ip, err = ipv4(args[0]); err != nil {
		target.mac, err = parseMAC(args[0])
		if err != nil {
			return ncli.WithIssue(invalid("请输入有效的 IPv4 或 MAC 地址"), "target", "invalid_value")
		}
	}
	path, name, err := o.queryDatabase(cmd)
	if err != nil {
		return err
	}
	if !o.offline {
		return o.refreshAddress(cmd, target, path, name)
	}
	subject := target.subject()
	reader := registration.Reader{Path: path, Environment: name}
	lookups, err := reader.Read(cmd.Context(), subject)
	if errors.Is(err, registration.ErrNoEvidence) && o.json {
		action, e := refreshAction(cmd, []string{subject}, name, addressRoute())
		if e != nil {
			return e
		}
		docErr := ncli.WriteCommandResult(cmd, []registration.Lookup{}, map[string]any{"source": "unavailable", "reason": "not_collected", "next_action": action})
		return errors.Join(err, docErr)
	}
	if err != nil {
		return err
	}
	if o.json {
		return ncli.WriteCommandResult(cmd, lookups, map[string]string{"source": "stored"})
	}
	for _, l := range lookups {
		if err = term.Printf(cmd.OutOrStdout(), "%s · BAM %s · %s\n", subject, term.SingleLine(l.Server), l.ObservedAt.Format(time.RFC3339)); err != nil {
			return err
		}
		if len(l.Addresses) == 0 {
			if _, err = fmt.Fprintln(cmd.OutOrStdout(), "未找到分配记录"); err != nil {
				return err
			}
		}
		for _, r := range l.Addresses {
			if err = term.Printf(cmd.OutOrStdout(), "  %s  %s  %s  %s\n", term.SingleLine(r.Address), term.SingleLine(r.MAC), term.SingleLine(r.Name), term.SingleLine(r.State)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (o *options) refreshAddress(cmd *cobra.Command, target addressTarget, path, environment string) error {
	settings, _, err := load(cmd, o)
	if err != nil {
		return err
	}
	server, err := url.Parse(settings.BAM.URL)
	if err != nil {
		return invalid("BAM 服务地址无效")
	}
	lookup := registration.Lookup{
		Server:          server.Scheme + "://" + server.Host,
		Subject:         target.subject(),
		ConfigurationID: settings.BAM.ConfigurationID,
		Addresses:       []registration.Address{},
	}
	ctx := cmd.Context()
	var current addressLookup
	var addresses []ipam.Address
	err = withSession(cmd, settings, func(api *session) error {
		if target.ip.IsValid() {
			var e error
			current, e = api.lookupAddress(ctx, target.ip)
			if e != nil {
				return e
			}
			lookup.Network = current.Network.Range
			if current.Address != nil {
				addresses = []ipam.Address{*current.Address}
			}
			return nil
		}
		var e error
		addresses, e = api.addressesForMAC(ctx, target.mac)
		return e
	})
	if err != nil {
		return err
	}
	for _, a := range addresses {
		mac := canonicalMAC(target.mac)
		if a.MACAddress != nil && a.MACAddress.Address.IsValid() {
			mac = canonicalMAC(a.MACAddress.Address)
		}
		lookup.Addresses = append(lookup.Addresses, registration.Address{
			Address: a.Address.String(), MAC: mac, Name: a.Name, State: string(a.State),
		})
	}
	lookup.ObservedAt = time.Now().UTC()
	lookup, err = registration.Save(ctx, path, environment, lookup)
	if err != nil {
		return err
	}
	if o.json {
		return ncli.WriteCommandResult(cmd, []registration.Lookup{lookup}, map[string]string{"source": "collected"})
	}
	if target.ip.IsValid() {
		current.Detail = o.detail
		return writeAddressLookup(cmd.OutOrStdout(), current)
	}
	return writeAddresses(cmd.OutOrStdout(), addresses)
}

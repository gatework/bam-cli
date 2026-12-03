package cli

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gatework/bam/ipam"
	ncli "github.com/gatework/netops/cli"
	"github.com/gatework/netops/store/environment"
	"github.com/gatework/netops/term"

	"github.com/gatework/bam-cli/registration"
)

func (o *options) registeredAddress(cmd *cobra.Command, args []string) error {
	var subject string
	if a, err := ipv4(args[0]); err == nil {
		subject = a.String()
	} else {
		mac, e := parseMAC(args[0])
		if e != nil {
			return ncli.WithIssue(invalid("请输入有效的 IPv4 或 MAC 地址"), "target", "invalid_value")
		}
		subject = strings.ToLower(strings.ReplaceAll(mac.String(), "-", ":"))
	}
	root, name, err := queryDatabase(cmd)
	if err != nil {
		return err
	}
	path, err := environment.Path(root, name)
	if err != nil {
		return err
	}
	live, _ := cmd.Flags().GetBool("live")
	if live {
		return o.refreshAddress(cmd, subject, path, name)
	}
	lookups, err := registration.Read(cmd.Context(), path, subject)
	if errors.Is(err, registration.ErrNoEvidence) && o.json {
		action, e := refreshAction(cmd, []string{subject}, name, "bam.ip.refresh")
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

func (o *options) refreshAddress(cmd *cobra.Command, subject, path, environment string) error {
	var captured any
	c := *o
	c.capture = func(v any) { captured = v }
	l := registration.Lookup{Subject: subject, Addresses: []registration.Address{}}
	err := o.operation(func(cmd *cobra.Command, args []string, api *session) error {
		server, e := url.Parse(api.settings.BAM.URL)
		if e != nil {
			return invalid("BAM 服务地址无效")
		}
		l.Server = server.Scheme + "://" + server.Host
		l.ConfigurationID = api.settings.BAM.ConfigurationID
		if _, e = ipv4(subject); e == nil {
			return c.getIPAddress(cmd, args, api)
		}
		return c.getMACAddresses(cmd, api, subject)
	})(cmd, []string{subject})
	if err != nil {
		return err
	}
	var addresses []ipam.Address
	var lookupMAC string
	switch data := captured.(type) {
	case addressLookup:
		l.Network = data.Network.Range
		if data.Address != nil {
			addresses = []ipam.Address{*data.Address}
		}
	case []ipam.Address:
		addresses = data
		lookupMAC = subject
	default:
		return errors.New("BAM 地址登记响应无效")
	}
	for _, a := range addresses {
		mac := lookupMAC
		if a.MACAddress != nil {
			mac = strings.ToLower(strings.ReplaceAll(a.MACAddress.Address.String(), "-", ":"))
		}
		l.Addresses = append(l.Addresses, registration.Address{Address: a.Address.String(), MAC: mac, Name: a.Name, State: string(a.State)})
	}
	l.ObservedAt = time.Now().UTC()
	l, err = registration.Save(cmd.Context(), path, environment, l)
	if err != nil {
		return err
	}
	if o.json {
		return ncli.WriteCommandResult(cmd, []registration.Lookup{l}, map[string]string{"source": "collected"})
	}
	return emit(cmd, o, captured)
}

package registration

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"strings"
)

// Validate the observation as a whole. A missing link can represent an old
// lease, but an explicit mismatch cannot be published as a successful lookup.
// Callers own the address slice so redaction does not modify input from the SDK.
func (l *Lookup) validateAndRedact() error {
	if !validServer(l.Server) || l.ConfigurationID <= 0 || l.ObservedAt.IsZero() {
		return errors.New("bam: incomplete observation identity")
	}
	subject, err := netip.ParseAddr(l.Subject)
	var mac net.HardwareAddr
	if err != nil {
		mac, err = net.ParseMAC(l.Subject)
		if err != nil || len(mac) != 6 {
			return errors.New("bam: invalid registration subject")
		}
	} else if subject.Zone() != "" {
		return errors.New("bam: invalid registration subject")
	}
	var network netip.Prefix
	if l.Network != "" {
		network, err = netip.ParsePrefix(l.Network)
		if err != nil || network.Masked() != network || subject.IsValid() && !network.Contains(subject) {
			return errors.New("bam: invalid registration network")
		}
	}
	for i := range l.Addresses {
		a := &l.Addresses[i]
		ip, err := netip.ParseAddr(a.Address)
		if err != nil || ip.Zone() != "" || subject.IsValid() && ip != subject || network.IsValid() && !network.Contains(ip) {
			return errors.New("bam: address outside requested registration")
		}
		if a.MAC != "" {
			link, err := net.ParseMAC(a.MAC)
			if err != nil || len(link) != 6 || mac != nil && !bytes.Equal(mac, link) {
				return errors.New("bam: MAC outside requested registration")
			}
		}
		a.redactLabels()
	}
	return nil
}

func (a *Address) redactLabels() {
	if sensitiveLabel(a.Name) || strings.ContainsAny(a.Name, "\x00\r\n") {
		a.Name = ""
	}
	if !label.MatchString(a.State) || sensitiveLabel(a.State) {
		a.State = ""
	}
}

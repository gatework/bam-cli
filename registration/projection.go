package registration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/gatework/bam/deployment"
)

var label = regexp.MustCompile(`^[[:alnum:]_*][[:alnum:]._:/ *+-]{0,252}$`)

// PublicQueryResult projects supported resource properties. Opaque TXT data, notes,
// HTTP links, token-bearing record types and unrecognized attributes are omitted.
func PublicQueryResult(v any) (json.RawMessage, error) {
	raw, encoded := v.(json.RawMessage)
	if !encoded || raw == nil {
		data, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("bam: encode query: %w", err)
		}
		raw = data
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("bam: decode query: %w", err)
	}
	if len(bytes.Trim(raw[dec.InputOffset():], " \t\r\n")) > 0 {
		return nil, errors.New("bam: trailing data after query")
	}
	switch doc.(type) {
	case []any, map[string]any:
	default:
		return nil, errors.New("bam: expected a query object or list")
	}
	data, err := json.Marshal(projectValue(doc, "", ""))
	if err != nil {
		return nil, fmt.Errorf("bam: encode snapshot: %w", err)
	}
	return data, nil
}

func projectValue(v any, field, rr string) any {
	switch field {
	case "rdata", "data", "value", "values":
		return publicRecordData(v, rr)
	}
	switch val := v.(type) {
	case []any:
		out := make([]any, 0, len(val))
		for _, child := range val {
			if item := projectValue(child, field, rr); item != nil {
				out = append(out, item)
			}
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for _, name := range []string{"recordType", "record_type", "type"} {
			if typ, ok := val[name].(string); ok && typ != "" {
				rr = strings.ToUpper(typ)
				break
			}
		}
		projectDeployment(out, val)
		for k, item := range val {
			key := strings.ToLower(strings.ReplaceAll(k, "_", ""))
			if publicField(key) {
				if value := projectValue(item, key, rr); value != nil {
					out[k] = value
				}
			}
		}
		return out
	case string:
		return publicLabel(val)
	case json.Number, bool:
		return val
	}
	return nil
}

// Keep service and progress available offline without publishing arbitrary
// service names, messages, or deployment-shaped fields of other resources.
func projectDeployment(out, val map[string]any) {
	kind, _ := val["type"].(string)
	switch deployment.Kind(kind) {
	case deployment.KindFull, deployment.KindDifferential, deployment.KindQuick, deployment.KindValidation, deployment.KindSelective:
	default:
		return
	}
	value, _ := val["service"].(string)
	switch service := deployment.Service(value); service {
	case deployment.DNS, deployment.DHCPv4, deployment.DHCPv6, deployment.TFTP:
		out["service"] = service
	}
	if pct, ok := val["percentComplete"].(json.Number); ok {
		if n, err := pct.Int64(); err == nil && n >= 0 && n <= 100 {
			out["percentComplete"] = n
		}
	}
}

// Never descend into an opaque payload as though it were a resource.
// In particular, nested objects and numbers cannot bypass the RR allowlist.
func publicRecordData(value any, rr string) any {
	switch val := value.(type) {
	case string:
		if safe := publicRecordText(val, rr); safe != "" {
			return safe
		}
	case []any:
		out := make([]string, 0, len(val))
		for _, elem := range val {
			text, ok := elem.(string)
			if !ok {
				return nil
			}
			safe := publicRecordText(text, rr)
			if safe == "" {
				return nil
			}
			out = append(out, safe)
		}
		return out
	}
	return nil
}

func publicRecordText(val, rr string) string {
	switch rr {
	case "HOSTRECORD", "HOST":
		// A domain summary can contain more than one host address.
		ips := strings.Split(val, "、")
		for i, text := range ips {
			ip, err := netip.ParseAddr(text)
			if err != nil || ip.Zone() != "" {
				return ""
			}
			ips[i] = ip.String()
		}
		return strings.Join(ips, "、")
	case "A", "AAAA":
		ip, err := netip.ParseAddr(val)
		if err == nil && ip.Zone() == "" && !ip.Is4In6() && ip.Is4() == (rr == "A") {
			return ip.String()
		}
	case "CNAME", "NS", "PTR", "ALIASRECORD":
		if !strings.ContainsAny(val, "/: ") && label.MatchString(val) {
			return val
		}
	}
	return ""
}

func publicLabel(val string) any {
	if ip, err := netip.ParseAddr(val); err == nil {
		if ip.Zone() != "" {
			return nil
		}
		return ip.String()
	}
	if prefix, err := netip.ParsePrefix(val); err == nil {
		return prefix.String()
	}
	if label.MatchString(val) && !sensitiveLabel(val) {
		return val
	}
	return nil
}

func sensitiveLabel(val string) bool {
	text := strings.ToLower(strings.TrimSpace(val))
	return strings.Contains(text, "://") || strings.HasPrefix(text, "//") ||
		strings.HasPrefix(text, "authorization:") || strings.HasPrefix(text, "bearer ") || strings.HasPrefix(text, "basic ")
}

func publicField(key string) bool {
	switch key {
	case "id", "name", "type", "state", "status", "address", "addresses", "mac", "macaddress",
		"range", "ranges", "start", "end", "startaddress", "endaddress", "gateway", "network",
		"networkcidr", "configuration", "configurationid", "resource", "records", "details", "forwarders",
		"absolutename", "fqdn", "recordtype", "rdata", "data", "value", "values", "ttl", "zone",
		"zoneid", "view", "viewid", "viewname", "viewgroup", "enabled", "servers", "serverid",
		"members", "interfaces", "interfaceid", "managementip", "serviceips", "publishedips", "deploymentstatus",
		"options", "optiontype", "assigned", "unassigned", "usage", "total", "count", "taskid",
		"configurationtype", "priority", "roles", "role", "roletype", "profile", "kind", "source",
		"forwardingoptions", "disableforchildzones", "zonedeploymentdisabled", "readonly", "optionid",
		"clientmatches", "entries", "parent", "interfaceref", "deploymentenabled", "primary", "secondaries":
		return true
	default:
		return false
	}
}

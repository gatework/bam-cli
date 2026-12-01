package cli

import (
	"github.com/gatework/bam/deployment"
	"github.com/gatework/bam/dns"
)

type forwardMetadata struct {
	views      map[int64]dns.View
	interfaces map[int64]deployment.Interface
	resolvers  []deployment.Interface
	targets    []deploymentTarget
}

func newForwardMetadata() *forwardMetadata {
	return &forwardMetadata{views: make(map[int64]dns.View), interfaces: make(map[int64]deployment.Interface)}
}

func (m *forwardMetadata) label(id int64) string {
	return (domainLookup{ViewName: m.views[id].Name, ViewID: id}).viewLabel()
}

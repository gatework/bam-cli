package cli

import (
	"context"
	"fmt"

	"github.com/gatework/bam"
	"github.com/gatework/bam-cli/internal/workflow"
	"github.com/gatework/bam/ipam"
)

// A global ID does not establish that the network still belongs to the
// configuration and CIDR selected during preflight.
func (api *session) checkNetworkScope(current, expected ipam.Network) error {
	config := api.settings.BAM.ConfigurationID
	if current.ID <= 0 || current.ID != expected.ID || current.Type != "IPv4Network" ||
		config <= 0 || current.Configuration.ID != config || current.Range != expected.Range {
		return fmt.Errorf("网段 ID %d 的类型、配置或范围与所选网段 %s 不符，请重新预览", expected.ID, expected.Range)
	}
	return nil
}

func (api *session) updateNetwork(ctx context.Context, network ipam.Network, changes ipam.NetworkChanges, opts ...bam.WriteOption) (ipam.Network, error) {
	networks := bam.NewCollection[ipam.Network](api.client, "networks")
	result, err := updateDHCPItem(ctx, networks, network.ID, func(doc bam.Document) error {
		var current ipam.Network
		if err := doc.Decode(&current); err != nil {
			return err
		}
		if err := api.checkNetworkScope(current, network); err != nil {
			return err
		}
		return changes.Apply(doc)
	}, opts...)
	if err != nil {
		return result, err
	}
	if err := api.checkNetworkScope(result, network); err != nil {
		return result, workflow.VerificationError{Err: err}
	}
	return result, nil
}

func (api *session) deleteNetwork(ctx context.Context, network ipam.Network, opts ...bam.WriteOption) error {
	networks := bam.NewCollection[ipam.Network](api.client, "networks")
	ctx = networks.BindSession(ctx)
	current, err := networks.Get(ctx, network.ID)
	if err == nil {
		err = api.checkNetworkScope(current, network)
	}
	if err != nil {
		return workflow.VerificationError{BeforeWrite: true, Err: err}
	}
	return networks.Delete(ctx, network.ID, opts...)
}

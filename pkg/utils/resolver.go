package utils

import (
	"github.com/openmcp-project/controller-utils/pkg/clusters"
	"github.com/openmcp-project/extensibility-utils/pkg/discovery"

	"github.com/openmcp-project/service-provider-crossplane/api/v1alpha1"
)

const defaultBaseComponent = "releasechannel"

// NewResolver creates a new discover resolver and apllies the default base component name
func NewResolver(pc *v1alpha1.ProviderConfig, cluster *clusters.Cluster, providerName, providerNamespace string) (discovery.Resolver, error) {
	baseComponent := defaultBaseComponent
	if pc.Spec.BaseComponent != "" {
		baseComponent = pc.Spec.BaseComponent
	}
	return discovery.NewResolver(discovery.Config{
		Namespace:        providerNamespace,
		ServiceProvider:  providerName,
		BaseComponent:    baseComponent,
		DiscoveryConfigs: pc.DiscoveryConfigs(),
	}, cluster)
}

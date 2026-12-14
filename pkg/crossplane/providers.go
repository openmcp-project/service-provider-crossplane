package crossplane

import (
	crossplanev1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/openmcp-project/service-provider-crossplane/api/v1alpha1"
)

// ProviderPrefix is the identifying prefix added to the provider name.
const ProviderPrefix = "provider/"

// EmptyFromConfig converts a CrossplaneProviderConfig to a Crossplane Provider resource.
func EmptyFromConfig(c v1alpha1.CrossplaneProviderConfig) (*crossplanev1.Provider, types.NamespacedName) {
	return &crossplanev1.Provider{}, types.NamespacedName{
		Name: ProviderNameForProviderConfig(&c),
	}
}

// ProviderNameForProviderConfig returns the name of a Provider crossplane manifest for a ProviderConfig.
func ProviderNameForProviderConfig(p *v1alpha1.CrossplaneProviderConfig) string {
	return p.Name
}

// ResolverKeyForProvider returns the name of a crossplane provider with an identifying prefix.
func ResolverKeyForProvider(p *v1alpha1.CrossplaneProviderConfig) string {
	return ProviderPrefix + p.Name
}

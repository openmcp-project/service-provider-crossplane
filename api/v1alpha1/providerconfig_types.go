/*
Copyright 2025.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	discoveryconfig "github.com/openmcp-project/extensibility-utils/pkg/discovery/api"
	commonapi "github.com/openmcp-project/openmcp-operator/api/common"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// These constants define the ID for each discovery.
const (
	DiscoveryIDCrossplane = "crossplane"
	DiscoveryIDProviders  = "providers"
	DiscoveryIDFunctions  = "functions"
)

// ProviderSettings defines settings for individual providers.
type ProviderSettings struct {
	// Name is the name of the Crossplane provider.
	// +required
	Name string `json:"name"`
	// InitialPollInterval is the initial poll interval for the provider that will be set in the deploymentruntimeconfig.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Format=duration
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="initialPollInterval must be at least 1m"
	InitialPollInterval *metav1.Duration `json:"initialPollInterval,omitempty"`
}

// Providers defines the configuration how providers are discovered as well as individual settings for particular providers.
type Providers struct {
	// DiscoveryConfig configures how component, resources and its selectable versions are resolved for Crossplane provider images.
	discoveryconfig.DiscoveryConfig `json:",inline"`
	// Settings holds potential settings options for individual providers.
	Settings []ProviderSettings `json:"settings,omitempty"`
}

// ProviderConfigSpec defines the desired state of ProviderConfig.
type ProviderConfigSpec struct {
	// Crossplane configures how component, resources and its selectable versions are resolved for the Crossplane core helm chart.
	// +kubebuilder:validation:Optional
	Crossplane discoveryconfig.DiscoveryConfig `json:"crossplane,omitempty"`

	// Providers configures how component, resources and its selectable versions are resolved for Crossplane provider images.
	// +kubebuilder:validation:Optional
	Providers Providers `json:"providers,omitempty"`

	// Functions configures how component, resources and its selectable versions are resolved for the Crossplane function images.
	// +kubebuilder:validation:Optional
	Functions discoveryconfig.DiscoveryConfig `json:"functions,omitempty"`

	// BaseComponent is the name of base component which aggregates the discoverable crossplane/provider/function versions.
	// Defaults to releasechannel when empty.
	// +kubebuilder:validation:Optional
	BaseComponent string `json:"releasechannel,omitempty"`

	// Overrides the repository of the deployed images (crossplane, providers, functions).
	// Any path given on the repositoryOverride will be preserved and only the image name and tag/digest will be appended.
	// e.g. default = xpkg.crossplane.io/crossplane/crossplane:v1.0.0; repositoryOverride = myorg.io/mymirror -> myorg.io/mymirror/crossplane:v1.0.0
	// +kubebuilder:validation:Optional
	RepositoryOverride string `json:"repositoryOverride,omitempty"`

	// CABundleRef is a reference to a config map containing certificate bundle.
	// It will be installed on the ManagedControlPlane and configured for Crossplane runtime and providers.
	// +kubebuilder:validation:Optional
	CABundleRef *corev1.ConfigMapKeySelector `json:"caBundleRef,omitempty"`
}

// ProviderConfigStatus defines the observed state of ProviderConfig.
type ProviderConfigStatus struct {
	commonapi.Status `json:",inline"`
}

// ProviderConfig is the Schema for the providerconfigs API
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:metadata:labels="openmcp.cloud/cluster=platform"
type ProviderConfig struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty,omitzero"`

	// spec defines the desired state of ProviderConfig
	// +required
	Spec ProviderConfigSpec `json:"spec"`

	// status defines the observed state of ProviderConfig
	// +optional
	Status ProviderConfigStatus `json:"status,omitempty,omitzero"`
}

// +kubebuilder:object:root=true

// ProviderConfigList contains a list of ProviderConfig
type ProviderConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ProviderConfig `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(GroupVersion, &ProviderConfig{}, &ProviderConfigList{})
		return nil
	})
}

// DiscoveryConfigs returns the DiscoveryConfig for each component type
func (p *ProviderConfig) DiscoveryConfigs() map[string]discoveryconfig.DiscoveryConfig {
	return map[string]discoveryconfig.DiscoveryConfig{DiscoveryIDCrossplane: p.Spec.Crossplane, DiscoveryIDProviders: p.Spec.Providers.DiscoveryConfig, DiscoveryIDFunctions: p.Spec.Functions}

}

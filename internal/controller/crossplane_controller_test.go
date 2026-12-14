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

package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	crossplanev1beta1 "github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/openmcp-project/control-plane-operator/api/v1beta1"
	"github.com/openmcp-project/control-plane-operator/pkg/juggler"
	"github.com/openmcp-project/control-plane-operator/pkg/utils/rcontext"
	"github.com/openmcp-project/controller-utils/pkg/clusters"
	"github.com/openmcp-project/controller-utils/pkg/controller/smartrequeue"
	errutils "github.com/openmcp-project/controller-utils/pkg/errors"
	"github.com/openmcp-project/extensibility-utils/pkg/discovery"
	openmcpconsts "github.com/openmcp-project/openmcp-operator/api/constants"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ocmv1alpha1 "ocm.software/open-component-model/bindings/go/kubernetes/controller/api/v1alpha1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openmcp-project/service-provider-crossplane/api/v1alpha1"
	"github.com/openmcp-project/service-provider-crossplane/internal/scheme"
	"github.com/openmcp-project/service-provider-crossplane/pkg/component"
	"github.com/openmcp-project/service-provider-crossplane/pkg/crossplane"
)

type accessKey struct{ discID, label, version string }
type versionsKey struct{ discID, label string }

type fakeResolver struct {
	accessURLs map[accessKey]string
	accessErrs map[accessKey]error
	versions   map[versionsKey][]string
}

func labelOf(opts ...discovery.ResolveOption) string {
	var o discovery.ResolveOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o.ComponentMatchLabelValue
}

func (f *fakeResolver) AccessURL(_ context.Context, discID string, _ discovery.ResourceIdentifier, version string, opts ...discovery.ResolveOption) (string, error) {
	key := accessKey{discID, labelOf(opts...), version}
	err, ok := f.accessErrs[key]
	if ok {
		return "", err
	}
	url, ok := f.accessURLs[key]
	if ok {
		return url, nil
	}
	return "", discovery.ErrComponentNotFound
}

func (f *fakeResolver) ListComponentVersions(_ context.Context, discID string, opts ...discovery.ResolveOption) ([]string, error) {
	return f.versions[versionsKey{discID, labelOf(opts...)}], nil
}

func (f *fakeResolver) Apply(context.Context) (bool, error)                          { return false, nil }
func (f *fakeResolver) Delete(context.Context) (bool, error)                         { return false, nil }
func (f *fakeResolver) Credentials(context.Context) (*corev1.SecretReference, error) { return nil, nil }

func wantDefaultDRC(enabled bool, ca *crossplanev1beta1.DeploymentTemplate) *component.DeploymentRuntimeConfig {
	return &component.DeploymentRuntimeConfig{
		Enabled: enabled,
		Name:    "default",
		Config:  &crossplanev1beta1.DeploymentRuntimeConfigSpec{DeploymentTemplate: ca},
	}
}

func wantNamedDRC(name *string, enabled bool, ca *crossplanev1beta1.DeploymentTemplate) *component.DeploymentRuntimeConfig {
	return &component.DeploymentRuntimeConfig{
		Enabled: enabled,
		Name:    *name,
		Config: &crossplanev1beta1.DeploymentRuntimeConfigSpec{
			DeploymentTemplate:     ca,
			ServiceAccountTemplate: &crossplanev1beta1.ServiceAccountTemplate{Metadata: &crossplanev1beta1.ObjectMeta{Name: name}},
		},
	}
}

func wantSecretComp(name, podNS string, enabled bool) *component.Secret {
	return &component.Secret{
		Source:  client.ObjectKey{Name: name, Namespace: podNS},
		Target:  client.ObjectKey{Name: name, Namespace: component.CrossplaneNamespace},
		Enabled: enabled,
	}
}

func wantPlatformSecretComp(name, prefixedName, podNS, tenantNS string, enabled bool) *component.PlatformSecret {
	return &component.PlatformSecret{
		Source:  client.ObjectKey{Name: name, Namespace: podNS},
		Target:  client.ObjectKey{Name: prefixedName, Namespace: tenantNS},
		Enabled: enabled,
	}
}

func Test_buildComponents(t *testing.T) {
	p1 := "provider-1"
	p2 := "provider-2"
	f1 := "function-1"
	const (
		podNS    = "pod-namespace"
		tenantNS = "tenant-namespace"
	)
	prefixed := func(name string) string { return secretNamePrefix + name }

	specProvider := v1alpha1.CrossplaneSpec{
		Version:   "v1.0.0",
		Providers: []*v1alpha1.CrossplaneProviderConfig{{Name: "provider-1", Version: "v1.0.0"}},
	}
	specCombined := v1alpha1.CrossplaneSpec{
		Version:   "v1.0.0",
		Providers: []*v1alpha1.CrossplaneProviderConfig{{Name: "provider-1", Version: "v1.0.0"}, {Name: "provider-2", Version: "v1.0.0"}},
		Functions: []*v1alpha1.CrossplaneFunctionConfig{{Name: "function-1", Version: "v2.0.0"}},
	}

	caKey := "ca.crt"
	caTemplate := crossplane.GetDeploymentTemplateForCABundleRef(&corev1.ConfigMapKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: crossplane.CABundleConfigMapName},
		Key:                  caKey,
	})

	tests := []struct {
		name    string
		credRef *corev1.SecretReference
		spec    v1alpha1.CrossplaneSpec
		pc      *v1alpha1.ProviderConfig
		enabled bool
		want    []juggler.Component
	}{
		{
			name:    "provider, no pull secret",
			credRef: nil,
			spec:    specProvider,
			pc:      &v1alpha1.ProviderConfig{},
			enabled: true,
			want: []juggler.Component{
				&component.Crossplane{Enabled: true, Config: &specProvider},
				wantDefaultDRC(true, nil),
				wantNamedDRC(&p1, true, nil),
				&component.CrossplaneProvider{Enabled: true, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-1", Version: "v1.0.0"}},
			},
		},
		{
			name:    "empty-name pull secret behaves like no secret",
			credRef: &corev1.SecretReference{Name: ""},
			spec:    specProvider,
			pc:      &v1alpha1.ProviderConfig{},
			enabled: true,
			want: []juggler.Component{
				&component.Crossplane{Enabled: true, Config: &specProvider},
				wantDefaultDRC(true, nil),
				wantNamedDRC(&p1, true, nil),
				&component.CrossplaneProvider{Enabled: true, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-1", Version: "v1.0.0"}},
			},
		},
		{
			name:    "providers and functions with a pull secret produces Secret + PlatformSecret and wires secret names",
			credRef: &corev1.SecretReference{Name: "pull-secret", Namespace: podNS},
			spec:    specCombined,
			pc:      &v1alpha1.ProviderConfig{},
			enabled: true,
			want: []juggler.Component{
				&component.Crossplane{
					Enabled:              true,
					Config:               &specCombined,
					ChartPullSecretName:  prefixed("pull-secret"),
					ImagePullSecretNames: []string{"pull-secret"},
				},
				wantSecretComp("pull-secret", podNS, true),
				wantPlatformSecretComp("pull-secret", prefixed("pull-secret"), podNS, tenantNS, true),
				wantDefaultDRC(true, nil),
				wantNamedDRC(&p1, true, nil),
				&component.CrossplaneProvider{Enabled: true, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-1", Version: "v1.0.0"}, PullSecrets: []corev1.LocalObjectReference{{Name: "pull-secret"}}},
				wantNamedDRC(&p2, true, nil),
				&component.CrossplaneProvider{Enabled: true, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-2", Version: "v1.0.0"}, PullSecrets: []corev1.LocalObjectReference{{Name: "pull-secret"}}},
				wantNamedDRC(&f1, true, nil),
				&component.CrossplaneFunction{Enabled: true, Config: &v1alpha1.CrossplaneFunctionConfig{Name: "function-1", Version: "v2.0.0"}, PullSecrets: []corev1.LocalObjectReference{{Name: "pull-secret"}}},
			},
		},
		{
			name:    "disabled for deletion builds the same components with Enabled=false",
			credRef: &corev1.SecretReference{Name: "pull-secret", Namespace: podNS},
			spec:    specProvider,
			pc:      &v1alpha1.ProviderConfig{},
			enabled: false,
			want: []juggler.Component{
				&component.Crossplane{
					Enabled:              false,
					Config:               &specProvider,
					ChartPullSecretName:  prefixed("pull-secret"),
					ImagePullSecretNames: []string{"pull-secret"},
				},
				wantSecretComp("pull-secret", podNS, false),
				wantPlatformSecretComp("pull-secret", prefixed("pull-secret"), podNS, tenantNS, false),
				wantDefaultDRC(false, nil),
				wantNamedDRC(&p1, false, nil),
				&component.CrossplaneProvider{Enabled: false, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-1", Version: "v1.0.0"}, PullSecrets: []corev1.LocalObjectReference{{Name: "pull-secret"}}},
			},
		},
		{
			name:    "repositoryOverride is passed through to the Crossplane component",
			credRef: nil,
			spec:    specProvider,
			pc:      &v1alpha1.ProviderConfig{Spec: v1alpha1.ProviderConfigSpec{RepositoryOverride: "my-registry.io/mirror"}},
			enabled: true,
			want: []juggler.Component{
				&component.Crossplane{Enabled: true, Config: &specProvider, RepositoryOverride: "my-registry.io/mirror"},
				wantDefaultDRC(true, nil),
				wantNamedDRC(&p1, true, nil),
				&component.CrossplaneProvider{Enabled: true, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-1", Version: "v1.0.0"}},
			},
		},
		{
			name:    "custom CA bundle adds a ConfigMap and injects the CA template into every DRC",
			credRef: nil,
			spec:    specProvider,
			pc: &v1alpha1.ProviderConfig{Spec: v1alpha1.ProviderConfigSpec{
				CABundleRef: &corev1.ConfigMapKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: "my-ca-bundle"},
					Key:                  caKey,
				},
			}},
			enabled: true,
			want: []juggler.Component{
				&component.Crossplane{
					Enabled: true,
					Config:  &specProvider,
					CABundleRef: &corev1.ConfigMapKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: "my-ca-bundle"},
						Key:                  caKey,
					},
				},
				&component.ConfigMap{
					Source:  client.ObjectKey{Name: "my-ca-bundle", Namespace: podNS},
					Target:  client.ObjectKey{Name: crossplane.CABundleConfigMapName, Namespace: component.CrossplaneNamespace},
					Enabled: true,
				},
				wantDefaultDRC(true, caTemplate),
				wantNamedDRC(&p1, true, caTemplate),
				&component.CrossplaneProvider{Enabled: true, Config: &v1alpha1.CrossplaneProviderConfig{Name: "provider-1", Version: "v1.0.0"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := rcontext.WithTenantNamespace(context.Background(), tenantNS)
			xp := &v1alpha1.Crossplane{Spec: tt.spec}
			got, err := buildComponents(ctx, tt.credRef, nil, xp, tt.pc, podNS, tt.enabled)
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func Test_GetResolverFunc(t *testing.T) {
	err := errors.New("registry unreachable")
	resolver := &fakeResolver{
		accessURLs: map[accessKey]string{
			{"crossplane", "", "v1.0.0"}:            "oci://charts.example.com/crossplane:v1.0.0",
			{"providers", "provider-aws", "v0.1.0"}: "ghcr.io/crossplane/provider-aws:v0.1.0",
			{"functions", "function-pnt", "v0.8.0"}: "ghcr.io/crossplane/function-pnt:v0.8.0",
			{"providers", "shared-comp", "v0.1.0"}:  "ghcr.io/crossplane/shared-comp-provider:v0.1.0",
			{"functions", "shared-comp", "v0.9.0"}:  "ghcr.io/crossplane/shared-comp-function:v0.9.0",
		},
		accessErrs: map[accessKey]error{
			{"crossplane", "", "error-version"}:       err,
			{"providers", "provider-error", "v1.0.0"}: err,
			{"functions", "function-error", "v1.0.0"}: err,
		},
		versions: map[versionsKey][]string{
			{"crossplane", ""}:            {"v1.0.0"},
			{"providers", "provider-aws"}: {"v0.1.0"},
			{"functions", "function-pnt"}: {"v0.8.0"},
			{"providers", "shared-comp"}:  {"v0.1.0"},
			{"functions", "shared-comp"}:  {"v0.9.0"},
		},
	}

	tests := []struct {
		name               string
		repositoryOverride string
		componentName      string
		version            string
		wantErr            bool
		wantUserInputErr   bool // on error: true => classified as invalid user input; false => hard/system error
		wantErrContains    []string
		wantOCIURL         string
		wantDockerRef      string
	}{
		{
			name:          "valid crossplane chart version",
			componentName: component.CrossplaneRelease,
			version:       "v1.0.0",
			wantOCIURL:    "oci://charts.example.com/crossplane:v1.0.0",
		},
		{
			name:             "unsupported crossplane version is a user error",
			componentName:    component.CrossplaneRelease,
			version:          "v9.9.9",
			wantErr:          true,
			wantUserInputErr: true,
			wantErrContains:  []string{"v1.0.0"},
		},
		{
			name:             "crossplane chart resolver error is not a user error",
			componentName:    component.CrossplaneRelease,
			version:          "error-version",
			wantErr:          true,
			wantUserInputErr: false,
		},
		{
			name:          "valid provider image",
			componentName: crossplane.ProviderPrefix + "provider-aws",
			version:       "v0.1.0",
			wantDockerRef: "ghcr.io/crossplane/provider-aws:v0.1.0",
		},
		{
			name:               "provider image with repository override",
			repositoryOverride: "my-registry.io/mirror",
			componentName:      crossplane.ProviderPrefix + "provider-aws",
			version:            "v0.1.0",
			wantDockerRef:      "my-registry.io/mirror/provider-aws:v0.1.0",
		},
		{
			name:             "unsupported provider version is a user error",
			componentName:    crossplane.ProviderPrefix + "provider-aws",
			version:          "v9.9.9",
			wantErr:          true,
			wantUserInputErr: true,
			wantErrContains:  []string{"v0.1.0"},
		},
		{
			name:             "provider version miss does not fall through to functions",
			componentName:    crossplane.ProviderPrefix + "shared-comp",
			version:          "v0.9.0",
			wantErr:          true,
			wantUserInputErr: true,
			wantErrContains:  []string{"v0.1.0"},
		},
		{
			name:             "provider resolver error is not a user error",
			componentName:    crossplane.ProviderPrefix + "provider-error",
			version:          "v1.0.0",
			wantErr:          true,
			wantUserInputErr: false,
		},
		{
			name:          "valid function image",
			componentName: crossplane.FunctionPrefix + "function-pnt",
			version:       "v0.8.0",
			wantDockerRef: "ghcr.io/crossplane/function-pnt:v0.8.0",
		},
		{
			name:             "function resolver error is not a user error",
			componentName:    crossplane.FunctionPrefix + "function-error",
			version:          "v1.0.0",
			wantErr:          true,
			wantUserInputErr: false,
		},
		{
			name:             "unknown component is a system error",
			componentName:    "does-not-exist",
			version:          "v1.0.0",
			wantErr:          true,
			wantUserInputErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &CrossplaneReconciler{}
			resolve := r.GetResolverFunc(context.Background(), resolver, tt.repositoryOverride)
			comp, err := resolve(tt.componentName, tt.version)
			if tt.wantErr {
				require.Error(t, err)
				assert.Equal(t, v1beta1.ComponentVersion{}, comp, "no component should be returned on error")
				if tt.wantUserInputErr {
					assert.Nil(t, errutils.IgnoreInvalidUserInput(err), "should be classified as invalid user input")
				} else {
					assert.NotNil(t, errutils.IgnoreInvalidUserInput(err), "hard resolver error must not be classified as invalid user input")
				}
				for _, s := range tt.wantErrContains {
					assert.Contains(t, err.Error(), s)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantOCIURL, comp.OCIURL)
			assert.Equal(t, tt.wantDockerRef, comp.DockerRef)
			assert.Equal(t, tt.version, comp.Version)
		})
	}
}

func Test_overrideRepository(t *testing.T) {
	tests := []struct {
		name     string
		imageURL string
		override string
		want     string
	}{
		{name: "empty override returns url unchanged", imageURL: "ghcr.io/crossplane/provider-aws:v1.2.3", override: "", want: "ghcr.io/crossplane/provider-aws:v1.2.3"},
		{name: "tag preserved, image name kept", imageURL: "ghcr.io/crossplane/provider-aws:v1.2.3", override: "my-registry.io/mirror", want: "my-registry.io/mirror/provider-aws:v1.2.3"},
		{name: "digest preserved", imageURL: "ghcr.io/crossplane/provider-aws@sha256:abc", override: "my-registry.io/mirror", want: "my-registry.io/mirror/provider-aws@sha256:abc"},
		{name: "tag and digest both preserved", imageURL: "ghcr.io/crossplane/provider-aws:v1.2.3@sha256:abc", override: "my-registry.io/mirror", want: "my-registry.io/mirror/provider-aws:v1.2.3@sha256:abc"},
		{name: "trailing slash on override does not double", imageURL: "ghcr.io/crossplane/provider-aws:v1.2.3", override: "my-registry.io/mirror/", want: "my-registry.io/mirror/provider-aws:v1.2.3"},
		{name: "image without registry path", imageURL: "nginx:1.19.0", override: "my-registry.io/mirror", want: "my-registry.io/mirror/nginx:1.19.0"},
		{name: "registry with port is not mistaken for a tag", imageURL: "registry.io:5000/crossplane/provider-aws:v1.2.3", override: "my-registry.io/mirror", want: "my-registry.io/mirror/provider-aws:v1.2.3"},
		{name: "registry override with port", imageURL: "ghcr.io/crossplane/provider-aws:v1.2.3", override: "my-registry.io:5000/mirror", want: "my-registry.io:5000/mirror/provider-aws:v1.2.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := overrideRepository(tt.imageURL, tt.override)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func Test_mapSecretToRequests(t *testing.T) {
	const (
		providerName   = "sp-crossplane"
		providerNS     = "openmcp-system"
		pullSecretName = "creds"
	)

	providerConfig := &v1alpha1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: providerName}}
	instances := []client.Object{
		&v1alpha1.Crossplane{ObjectMeta: metav1.ObjectMeta{Name: "xp-1", Namespace: "ns-1"}},
		&v1alpha1.Crossplane{ObjectMeta: metav1.ObjectMeta{Name: "xp-2", Namespace: "ns-2"}},
	}

	baseComponent := &ocmv1alpha1.Component{
		ObjectMeta: metav1.ObjectMeta{Name: "releasechannel", Namespace: providerNS},
		Status: ocmv1alpha1.ComponentStatus{
			EffectiveOCMConfig: []ocmv1alpha1.OCMConfiguration{
				{NamespacedObjectKindReference: ocmv1alpha1.NamespacedObjectKindReference{Kind: "Secret", Name: pullSecretName}},
			},
		},
	}
	pullSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: providerNS},
		Type:       corev1.SecretTypeDockerConfigJson,
	}

	baseComponentNoSecret := &ocmv1alpha1.Component{
		ObjectMeta: metav1.ObjectMeta{Name: "releasechannel", Namespace: providerNS},
	}
	resolving := []client.Object{providerConfig, baseComponent, pullSecret}

	tests := []struct {
		name                string
		platformObjects     []client.Object
		crossplaneInstances []client.Object
		secret              *corev1.Secret
		wantRequests        []ctrl.Request
	}{
		{
			name:                "matching pull secret enqueues all Crossplane instances",
			platformObjects:     resolving,
			crossplaneInstances: instances,
			secret:              &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: providerNS}},
			wantRequests: []ctrl.Request{
				{NamespacedName: client.ObjectKey{Name: "xp-1", Namespace: "ns-1"}},
				{NamespacedName: client.ObjectKey{Name: "xp-2", Namespace: "ns-2"}},
			},
		},
		{
			name:                "unrelated secret in the namespace is ignored",
			platformObjects:     resolving,
			crossplaneInstances: instances,
			secret:              &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "some-other-secret", Namespace: providerNS}},
			wantRequests:        nil,
		},
		{
			name:                "matching secret name but different namespace is ignored",
			platformObjects:     resolving,
			crossplaneInstances: instances,
			secret:              &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: "other-ns"}},
			wantRequests:        nil,
		},
		{
			name:                "matching pull secret with no Crossplane instances results in no requeue",
			platformObjects:     resolving,
			crossplaneInstances: nil,
			secret:              &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: providerNS}},
			wantRequests:        []ctrl.Request{},
		},
		{
			name:                "no resolvable credentials results in no requeue",
			platformObjects:     []client.Object{providerConfig, baseComponentNoSecret},
			crossplaneInstances: instances,
			secret:              &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: providerNS}},
			wantRequests:        nil,
		},
		{
			name:                "missing ProviderConfig results in no requeue",
			platformObjects:     nil,
			crossplaneInstances: instances,
			secret:              &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: pullSecretName, Namespace: providerNS}},
			wantRequests:        nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			platformClient := fake.NewClientBuilder().
				WithScheme(scheme.Platform).
				WithObjects(tt.platformObjects...).
				Build()
			onboardingClient := fake.NewClientBuilder().
				WithScheme(scheme.Onboarding).
				WithObjects(tt.crossplaneInstances...).
				Build()

			r := &CrossplaneReconciler{
				PlatformCluster:   clusters.NewTestClusterFromClient("platform", platformClient),
				OnboardingCluster: clusters.NewTestClusterFromClient("onboarding", onboardingClient),
				ProviderName:      providerName,
				ProviderNamespace: providerNS,
			}

			got := r.mapSecretToRequests(context.Background(), tt.secret)
			assert.ElementsMatch(t, tt.wantRequests, got)
		})
	}
}

func Test_prefixSecretName(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{"short name", "privateregcred"},
		{"long name truncated", strings.Repeat("a", 60)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := prefixSecretName(tt.input)
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(got, secretNamePrefix))
			assert.LessOrEqual(t, len(got), 63)
		})
	}
}

func Test_handleOperationAnnotation(t *testing.T) {
	tests := []struct {
		name            string
		annotations     map[string]string
		wantSkip        bool
		wantAnnotations map[string]string
	}{
		{
			name:            "no operation annotation continues reconciliation",
			annotations:     nil,
			wantSkip:        false,
			wantAnnotations: nil,
		},
		{
			name:            "ignore annotation skips reconciliation and is kept",
			annotations:     map[string]string{openmcpconsts.OperationAnnotation: openmcpconsts.OperationAnnotationValueIgnore},
			wantSkip:        true,
			wantAnnotations: map[string]string{openmcpconsts.OperationAnnotation: openmcpconsts.OperationAnnotationValueIgnore},
		},
		{
			name:            "reconcile annotation is removed and reconciliation continues",
			annotations:     map[string]string{openmcpconsts.OperationAnnotation: openmcpconsts.OperationAnnotationValueReconcile},
			wantSkip:        false,
			wantAnnotations: map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			xp := &v1alpha1.Crossplane{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "crossplane",
					Namespace:   "crossplane-ns",
					Annotations: tt.annotations,
				},
			}

			onboardingClient := fake.NewClientBuilder().
				WithScheme(scheme.Onboarding).
				WithObjects(xp).
				Build()

			r := &CrossplaneReconciler{
				OnboardingCluster: clusters.NewTestClusterFromClient("onboarding", onboardingClient),
			}

			skip, err := r.handleOperationAnnotation(context.Background(), xp)
			require.NoError(t, err)
			assert.Equal(t, tt.wantSkip, skip)

			got := &v1alpha1.Crossplane{}
			require.NoError(t, onboardingClient.Get(context.Background(), client.ObjectKeyFromObject(xp), got))
			assert.Len(t, got.GetAnnotations(), len(tt.wantAnnotations))
			for k, v := range tt.wantAnnotations {
				assert.Equal(t, v, got.GetAnnotations()[k])
			}
		})
	}
}

func Test_Reconcile_ignoreAnnotationSurfacesInStatus(t *testing.T) {
	xp := &v1alpha1.Crossplane{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "crossplane",
			Namespace:   "crossplane-ns",
			Annotations: map[string]string{openmcpconsts.OperationAnnotation: openmcpconsts.OperationAnnotationValueIgnore},
		},
	}

	onboardingClient := fake.NewClientBuilder().
		WithScheme(scheme.Onboarding).
		WithObjects(xp).
		WithStatusSubresource(&v1alpha1.Crossplane{}).
		Build()

	r := &CrossplaneReconciler{
		OnboardingCluster: clusters.NewTestClusterFromClient("onboarding", onboardingClient),
		RequeueStore:      smartrequeue.NewStore(1, 1, 1),
	}

	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(xp)})
	require.NoError(t, err)
	assert.Zero(t, res.RequeueAfter)

	got := &v1alpha1.Crossplane{}
	require.NoError(t, onboardingClient.Get(context.Background(), client.ObjectKeyFromObject(xp), got))

	assert.Equal(t, openmcpconsts.OperationAnnotationValueIgnore, got.GetAnnotations()[openmcpconsts.OperationAnnotation])

	cond := apimeta.FindStatusCondition(got.Status.Conditions, ConditionTypeReconciled)
	require.NotNil(t, cond, "expected a %q condition to be set", ConditionTypeReconciled)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, ReasonReconciliationIgnored, cond.Reason)
}

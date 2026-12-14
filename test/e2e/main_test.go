package e2e

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"k8s.io/klog/v2"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"

	discoverytesting "github.com/openmcp-project/openmcp-testing/pkg/discovery"
	"github.com/openmcp-project/openmcp-testing/pkg/providers"
	"github.com/openmcp-project/openmcp-testing/pkg/setup"
	"github.com/openmcp-project/openmcp-testing/pkg/setup/extensions"
	"github.com/openmcp-project/openmcp-testing/pkg/setup/extensions/fluxcd"
)

var testenv env.Environment

func TestMain(m *testing.M) {
	initLogging()
	version := mustVersion()
	openmcp := setup.OpenMCPSetup{
		Namespace: "openmcp-system",
		Operator: setup.OpenMCPOperatorSetup{
			Name:         "openmcp-operator",
			Image:        "ghcr.io/openmcp-project/images/openmcp-operator:v1.4.2",
			Environment:  "debug",
			PlatformName: "platform",
		},
		ClusterProviders: []providers.ClusterProviderSetup{
			{
				Name:  "kind",
				Image: "ghcr.io/openmcp-project/images/cluster-provider-kind:v0.7.1",
			},
		},
		ServiceProviders: []providers.ServiceProviderSetup{
			{
				Name:               "crossplane",
				Image:              fmt.Sprintf("ghcr.io/openmcp-project/images/service-provider-crossplane:%s", version),
				LoadImageToCluster: true,
			},
		},
		Discovery: []discoverytesting.DiscoverySetup{
			{
				Provider: "crossplane",
				Discoveries: map[string]discoverytesting.DiscoveryEntry{
					"crossplane": {
						Components: []discoverytesting.ComponentInput{{
							Version:        "v1.20.5",
							ChartAccessURL: "ghcr.io/openmcp-project/service-provider-crossplane/e2e/crossplane:1.20.5",
						}},
					},
					"providers": {
						Components: []discoverytesting.ComponentInput{
							{
								Name:           "provider-btp",
								Version:        "v1.9.0",
								ImageAccessURL: "ghcr.io/sap/crossplane-provider-btp/crossplane/provider-btp:v1.9.0",
							},
						},
					},
					"functions": {
						Components: []discoverytesting.ComponentInput{
							{
								Name:           "function-patch-and-transform",
								Version:        "v0.8.0",
								ImageAccessURL: "xpkg.upbound.io/crossplane-contrib/function-patch-and-transform:v0.8.0",
							},
						},
					},
				},
			},
		},
		Extensions: []extensions.Extension{
			&fluxcd.FluxCD{},
		},
	}
	testenv = env.NewWithConfig(envconf.New().WithNamespace(openmcp.Namespace))
	openmcp.Bootstrap(testenv)
	os.Exit(testenv.Run(m))
}

func mustVersion() string {
	cmd := exec.Command("../../hack/common/get-version.sh")
	version, err := cmd.Output()
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(version))
}

func initLogging() {
	klog.InitFlags(nil)
	if err := flag.Set("v", "2"); err != nil {
		panic(err)
	}
	flag.Parse()
}

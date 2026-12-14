[![REUSE status](https://api.reuse.software/badge/github.com/openmcp-project/service-provider-crossplane)](https://api.reuse.software/info/github.com/openmcp-project/service-provider-crossplane)

# service-provider-crossplane

Service provider Crossplane manages the lifecycle of Crossplane instances, Crossplane providers and Crossplane functions in a `ControlPlane`.

## Quality Criteria

[![Quality: Incubating](https://img.shields.io/badge/Quality-Incubating-3d9970?style=flat-square&labelColor=555)](https://open-control-plane.io/developers/serviceprovider/quality-criteria)

| Criterion                         | Status  | Notes                                                                                                                                                                                                                                                                       |
| --------------------------------- | :----:  | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Deletion behaviour                |   ⚠️    | A finalizer ensures the Service Provider managed resources like Flux' `OCIRepository` and `HelmRelease` are cleaned-up. But there is no behaviour that ensures deletion is blocked if custom resources (aka Crossplane `ManagedResources`) in a `ControlPlane` still exist. |
| Status reporting & error messages |   ✅    |                                                                                                                                                                                                                                                                             |
| Operation annotations              |   ✅    |                                                                                                                                                                                                                                                                             |
| API stability policy              |   ✅    |                                                                                                                                                                                                                                                                             |
| Custom CA support                 |   ✅    |                                                                                                                                                                                                                                                                             |
| Release artifacts (image + OCM)   |   ✅    |                                                                                                                                                                                                                                                                             |
| Testing                           |   ✅    |                                                                                                                                                                                                                                                                             |
| Ownership and maintenance docs    |   ✅    |                                                                                                                                                                                                                                                                             |

See the [OpenControlPlane Quality Criteria](https://open-control-plane.io/developers/serviceprovider/quality-criteria) for definitions.

## 🏗️ Installation of the Service Provider Crossplane

### Local Development
To run the service-provider-crossplane locally, you need to first bootstrap an OpenControlPlane environment by using [openmcp-operator](https://github.com/openmcp-project/openmcp-operator) and [cluster-provider-kind](https://github.com/openmcp-project/cluster-provider-kind). A comprehensive guide will follow soon.

For current testing reasons, the service-provider-crossplane needs to run in the cluster. To run the latest version of your changes in your local environment, you need to run:

```bash
task build:img:build
```

This will build the image of the service-provider-crossplane locally and puts it into your local Docker registry.

```bash
docker images ghcr.io/openmcp-project/images/service-provider-crossplane
```

You can then apply the `ServiceProvider` resource to your openMCP Platform cluster:

```yaml
apiVersion: openmcp.cloud/v1alpha1
kind: ServiceProvider
metadata:
  name: crossplane
spec:
  image: ghcr.io/openmcp-project/images/service-provider-crossplane:... # latest local docker image build
```

### OpenControlPlane Landscape
When you already have an OpenControlPlane environment set up, you can deploy the service-provider-crossplane by applying the following manifest:

```yaml
apiVersion: openmcp.cloud/v1alpha1
kind: ServiceProvider
metadata:
  name: crossplane
spec:
  image: ghcr.io/openmcp-project/images/service-provider-crossplane:<latest-version> # latest upstream version
```

## 📖 Usage

### Configure a `ProviderConfig`
A `ProviderConfig` configures how the service provider **discovers** the installable Crossplane core, providers and functions and their selectable versions from an OCM release channel.

The `ProviderConfig` is stored in the Platform cluster and therefore in the responsibility realm of the platform owner.
The name of the `ProviderConfig` must match the `--provider-name` argument that is passed to the service provider crossplane operator.

```yaml
apiVersion: crossplane.services.open-control-plane.io/v1alpha1
kind: ProviderConfig
metadata:
  name: crossplane
spec:
  # Optional: Base OCM component aggregating the discoverable versions. Defaults to "releasechannel".
  releasechannel: releasechannel

  # Optional: override the registry images are pulled from (see below).
  repositoryOverride: myorg.io/mymirror

  # Discovery config per component type. All optional and when omitted, components are selected via the default label conventions.
  crossplane: {}
  functions: {}
  providers:
    # All fields below are optional. Unset fields fall back to the default conventions described in
    # "Authoring components for the discovery". Both crossplane and functions accept the same discovery fields
    # (selectorConfig, componentMatchLabelKey, resourceConfig) but settings exists only for providers.

    # Overrides which OCM components (and resources) are pulled into the providers discovery.
    selectorConfig:
      # Replaces the default selector `crossplane.services.open-control-plane.io/componentType: providers`.
      componentSelector:
        matchLabels:              # components must carry all of these (string-valued) labels
          example.org/kind: crossplane-provider
        matchIdentity:            # components whose identity contains all of these key/value pairs
          name: example.org/providers/provider-kubernetes
        expression: ""            # CEL expression evaluated per component, must return a boolean
      # Restricts which resources of the selected components are included. No default (all resources are included).
      resourceSelector:
        matchLabels:
          example.org/arch: multi-arch

    # Label key used to pick the specific provider by the name used in the Crossplane resource.
    # Replaces the default key `crossplane.services.open-control-plane.io/component`.
    componentMatchLabelKey: example.org/provider-name

    # How the deployed resource is found within a component, keyed by resource identifier
    # (`image` for providers and functions, `helmChart` for crossplane).
    # Without an entry, the resource is matched by its type (`image`). Set exactly one of name / resourceType / label.
    resourceConfig:
      image:
        name: provider-image      # match the resource by its name
        # resourceType: ociImage  # ...or by its type
        # label:                  # ...or by a label key/value pair
        #   key: example.org/role
        #   value: runtime

    # Per-provider settings, matched by the provider name used in the Crossplane resource.
    settings:
      - name: provider-kubernetes
        # Initial poll interval set on the provider's DeploymentRuntimeConfig when it's created. Minimum 1m.
        initialPollInterval: 10m
```

### Authoring components for the discovery
If you leave the discovery configs empty (as above), publish your OCM components to match the default conventions below.

Create **one OCM component version per selectable version** 

**Crossplane** — for each core version, create a component that:
- carries the label `crossplane.services.open-control-plane.io/componentType: crossplane`
- contains a resource of type `helmChart` (its access URL is the chart that gets deployed)

**Providers** — for each provider version, create a component that:
- carries the labels:
  - `crossplane.services.open-control-plane.io/componentType: providers`
  - `crossplane.services.open-control-plane.io/component: <name>` (the value must equal the `name` used in the `Crossplane` resource e.g. `provider-kubernetes`)
- contains a resource of type `image` — its access URL is the provider package that gets deployed

**Functions** — for each function version, create a component that:
- carries the labels:
  - `crossplane.services.open-control-plane.io/componentType: functions`
  - `crossplane.services.open-control-plane.io/component: <name>` (the value must equal the `name` used in the `Crossplane` resource e.g. `function-patch-and-transform`)
- contains a resource of type `image` (its access URL is the function package that gets deployed)

To change any of these conventions set `selectorConfig`, `componentMatchLabelKey` and `resourceConfig` on the respective discovery as documented in the external OpenControlPlane Discoverable Components docs (TODO).

#### `repositoryOverride`
`repositoryOverride` redirects the registry that the deployed **images** (Crossplane core, providers, functions) are pulled from — useful for private mirrors or air-gapped setups. Any path on the override is preserved; only the image name and tag/digest are appended:

> default `xpkg.crossplane.io/crossplane/crossplane:v1.0.0` + override `myorg.io/mymirror` → `myorg.io/mymirror/crossplane:v1.0.0`

### Install a Crossplane instance

```yaml
apiVersion: crossplane.services.open-control-plane.io/v1alpha1
kind: Crossplane
metadata:
  name: crossplane-sample
  namespace: default
spec:
  version: v1.20.0 # version discovered from the release channel
  providers:
    - name: provider-kubernetes
      version: v0.16.0 # version discovered from the release channel
  functions:
    - name: function-patch-and-transform
      version: v0.8.0 # version discovered from the release channel
```

### Skip reconciliation of a managed resource

To temporarily take manual control of a resource managed by this Service Provider, add the annotation
`open-control-plane.io/operation: "ignore"` to that resource.

While the annotation is present, the reconciler leaves the resource untouched. That means neither desired-state changes
nor nor drift from the expected state will be applied granting manual control over the resource so manual changes are preserved.
Removing the annotation lets normal reconciliation resume on the next cycle.

The annotation is honored for the object-based components managed by the Service Provider:

- `Provider`
- `Function`
- `DeploymentRuntimeConfig`
- Copied `Secret` and `ConfigMap` resources

The Crossplane instance itself is reconciled via Flux and is not affected by this annotation.

```bash
# Pause reconciliation of a provider
kubectl annotate provider provider-btp open-control-plane.io/operation=ignore
```

## 📚 Documentation
Extensive documentation for the service-provider-crossplane can be found in the [docs](./docs) folder.

- [Custom CA Bundle Configuration](./docs/configuration/custom-ca.md) - How to configure custom Certificate Authority bundles for Crossplane instances and providers
- [Poll Interval Configuration](./docs/configuration/poll-interval.md) - How to set the initial poll interval for individual providers

### Command line options
To get help for available command line options, run:

```bash
go run cmd/service-provider-crossplane/main.go help
```

Service Providers have two main commands: `run` and `init`.
`init` is used to initialize the service provider (e.g. install CRDs at Onboarding API).
`run` is used to start the service provider controller manager.

You can get help for each command individually for what command line arguments you can pass in, e.g.:
```bash
go run cmd/service-provider-crossplane/main.go init --help
```

```bash
go run cmd/service-provider-crossplane/main.go run --help
```

## 🧑‍💻 Development

### Building the binary locally

To build the binary locally, you can use the following command:

```bash
task build
```

### Build the image locally

To build the image locally, you can use the following command:

```bash
task build:img:build
```

### Run unit tests locally

To run the unit tests locally, you can use the following command:

```bash
task test
```

### Generating the CRDs, DeepCopy functions etc.
To generate the CRDs, DeepCopy functions, and other boilerplate code, you can use the following command:

```bash
task generate
```

### Validate the generated code and formatting
To validate the generated code and formatting, you can use the following command:

```bash
task validate
```

## ❤️ Support, Feedback, Contributing

This project is open to feature requests/suggestions, bug reports etc. via [GitHub issues](https://github.com/openmcp-project/service-provider-crossplane/issues). Contribution and feedback are encouraged and always welcome. For more information about how to contribute, the project structure, as well as additional contribution information, see our [Contribution Guidelines](https://github.com/openmcp-project/.github/blob/main/CONTRIBUTING.md).

## 🤝 Code of Conduct

We as members, contributors, and leaders pledge to make participation in our community a harassment-free experience for everyone. By participating in this project, you agree to abide by its [Code of Conduct](https://github.com/openmcp-project/.github/blob/main/CODE_OF_CONDUCT.md) at all times.

## 📋 Licensing

"Crossplane" is a registered trademark of the Linux Foundation.

Copyright OpenControlPlane contributors. Please see our [LICENSE](LICENSE) for copyright and license information. Detailed information including third-party components and their licensing/copyright information is available [via the REUSE tool](https://api.reuse.software/info/github.com/openmcp-project/service-provider-crossplane).

---

<p align="center">
  <a href="https://apeirora.eu/content/projects/">
    <img alt="BMWK-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="300"/>
  </a>
</p>

<p align="center">
  OpenControlPlane is part of <a href="https://apeirora.eu/content/projects/">ApeiroRA</a>, an EU Important Project of Common European Interest (IPCEI-CIS).
</p>

<p align="center">
  Copyright Linux Foundation Europe. For web site terms of use, trademark policy and other project policies please see <a href="https://linuxfoundation.eu/en/policies">https://linuxfoundation.eu/en/policies</a>.
</p>

---
myst:
  html_meta:
    description: Documentation for Concierge, an opinionated utility for provisioning charm development and testing machines with Juju, LXD, Kubernetes, and the craft tools.
---

# Concierge

Concierge is an opinionated utility for provisioning charm development and testing machines. It installs the "craft" tools and providers you need, bootstraps a Juju controller onto each provider, and installs supporting packages from the Snap Store or the Ubuntu archive.

Concierge is fully declarative: a single `concierge prepare` command takes a machine from a fresh install to a ready environment, and `concierge restore` reverses it.

## In this documentation

````{domain} Concierge
```{slice} CLI
{doc}`Overview <explanation/what-is-concierge>` slice
{doc}`Install and run <how-to/set-up-a-machine>`
{doc}`Command reference <reference/commands>`
{doc}`Configuration <reference/configuration>`
{doc}`Environment variables <reference/environment-variables>`
```

```{slice} Machine definitions
{doc}`Write a custom config <how-to/write-a-custom-config>`
{doc}`Provide cloud credentials <how-to/provide-credentials>`
{doc}`Presets <reference/presets>`
```

```{slice} Security
{doc}`Overview <explanation/security>` slice
```
````

## How this documentation is organized

This documentation uses the [Diátaxis documentation structure](https://diataxis.fr/).

- {doc}`How-to guides <how-to/index>`
- {doc}`Reference <reference/index>`
- {doc}`Explanation <explanation/index>`

## Releases

[Read the release notes](https://github.com/canonical/concierge/releases)

Concierge releases are tracked in GitHub. To get notified when there's a new release, watch the [Concierge repository](https://github.com/canonical/concierge).

Concierge is [available from the Snap Store](https://snapcraft.io/concierge).

## Project and community

Concierge is a member of the Ubuntu family and released under the [Apache 2.0 licence](https://github.com/canonical/concierge/blob/main/LICENSE).

- [Report a bug or request a feature](https://github.com/canonical/concierge/issues)
- [Contribute](https://github.com/canonical/concierge/blob/main/CONTRIBUTING.md)
- [Report a security issue](project:./explanation/security.md)

```{toctree}
:hidden:
:maxdepth: 1

how-to/index
reference/index
explanation/index
```

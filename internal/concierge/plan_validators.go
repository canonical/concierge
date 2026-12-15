package concierge

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/canonical/concierge/internal/packages"
	"github.com/canonical/concierge/internal/providers"
)

// planValidators is a list of planValidators used to verify a plan
var planValidators = []func(p *Plan) error{
	validateSingleLocalKubernetesInstance,
	validateControllerNames,
	validateMetalLBIPRange,
	validateK8sCIDRs,
	validateRepositories,
}

// validateSingleLocalKubernetesInstance ensures the plan won't try and install multiple
// local Kubernetes providers, which would conflict.
func validateSingleLocalKubernetesInstance(plan *Plan) error {
	providerNames := []string{}

	for _, p := range plan.Providers {
		providerNames = append(providerNames, p.Name())
	}

	if slices.Contains(providerNames, "microk8s") && slices.Contains(providerNames, "k8s") {
		return fmt.Errorf("cannot configure multiple local kubernetes providers")
	}

	return nil
}

// validControllerName matches the controller names that Juju accepts.
var validControllerName = regexp.MustCompile(`^[a-z0-9]+[a-z0-9-]*$`)

// validateControllerNames ensures that each provider to be bootstrapped has a
// controller name that Juju accepts, and that no two providers share one.
func validateControllerNames(plan *Plan) error {
	// Controller names only matter when Juju is bootstrapped. When Juju is
	// disabled the providers are never bootstrapped (NewPlan only warns), so
	// an otherwise-unused controller name must not fail the plan.
	if plan.config.Juju.Disable {
		return nil
	}

	seen := map[string]string{}

	for _, p := range plan.Providers {
		if !p.Bootstrap() {
			continue
		}

		name := p.ControllerName()
		if !validControllerName.MatchString(name) {
			return fmt.Errorf("invalid controller name %q for provider %q", name, p.Name())
		}

		if other, ok := seen[name]; ok {
			return fmt.Errorf("providers %q and %q cannot share the controller name %q", other, p.Name(), name)
		}
		seen[name] = p.Name()
	}

	return nil
}

// validateMetalLBIPRange checks the MetalLB range before anything is installed.
// The metallb addon rejects a bad range too, but only after the earlier
// addons are enabled, and concierge retries it for five minutes first.
func validateMetalLBIPRange(plan *Plan) error {
	if !slices.ContainsFunc(plan.Providers, func(p providers.Provider) bool { return p.Name() == "microk8s" }) {
		return nil
	}

	var ipRanges []string
	if r := cmp.Or(plan.config.Overrides.MetalLBIPRange, plan.config.Providers.MicroK8s.MetalLBIPRange); r != "" {
		ipRanges = append(ipRanges, r)
	}
	// A range in the addons list ("metallb:<range>") is used as is unless the
	// override replaces it, so it's only worth checking without an override.
	if plan.config.Overrides.MetalLBIPRange == "" {
		for _, addon := range plan.config.Providers.MicroK8s.Addons {
			if r, ok := strings.CutPrefix(addon, "metallb:"); ok {
				ipRanges = append(ipRanges, r)
			}
		}
	}

	// Accept what the addon accepts: a comma-separated list of ranges and CIDRs.
	for _, ipRange := range ipRanges {
		for item := range strings.SplitSeq(ipRange, ",") {
			if !validMetalLBIPRangeItem(item) {
				return fmt.Errorf("invalid MetalLB IP range %q: %q is not a range (<start>-<end>) or a CIDR", ipRange, item)
			}
		}
	}

	return nil
}

// validMetalLBIPRangeItem reports whether s is a CIDR, or a range of two
// addresses of the same family in ascending order.
func validMetalLBIPRangeItem(s string) bool {
	if _, err := netip.ParsePrefix(s); err == nil {
		return true
	}

	start, end, ok := strings.Cut(s, "-")
	if !ok {
		return false
	}
	startAddr, err := netip.ParseAddr(start)
	if err != nil {
		return false
	}
	endAddr, err := netip.ParseAddr(end)
	if err != nil {
		return false
	}
	return startAddr.Is4() == endAddr.Is4() && startAddr.Compare(endAddr) <= 0
}

// validateK8sCIDRs checks the k8s pod and service CIDRs before anything is
// installed. `k8s bootstrap` rejects bad values too, but only after the snap is
// installed, and concierge retries bootstrap for five minutes first.
func validateK8sCIDRs(plan *Plan) error {
	if !slices.ContainsFunc(plan.Providers, func(p providers.Provider) bool { return p.Name() == "k8s" }) {
		return nil
	}

	k8sConfig := plan.config.Providers.K8s
	podPrefixes, err := parseClusterCIDR("pod-cidr", k8sConfig.PodCIDR)
	if err != nil {
		return err
	}
	servicePrefixes, err := parseClusterCIDR("service-cidr", k8sConfig.ServiceCIDR)
	if err != nil {
		return err
	}

	for _, pod := range podPrefixes {
		for _, service := range servicePrefixes {
			if pod.Overlaps(service) {
				return fmt.Errorf("k8s pod-cidr %q and service-cidr %q overlap", pod, service)
			}
		}
	}

	return nil
}

// parseClusterCIDR parses a k8s pod or service CIDR: a single CIDR, or an IPv4
// and an IPv6 CIDR separated by a comma for dual-stack. An empty value means
// k8s's default, and gives no prefixes.
func parseClusterCIDR(name, value string) ([]netip.Prefix, error) {
	if value == "" {
		return nil, nil
	}

	var prefixes []netip.Prefix
	for item := range strings.SplitSeq(value, ",") {
		prefix, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("invalid k8s %s %q: %q is not a CIDR", name, value, item)
		}
		prefixes = append(prefixes, prefix)
	}

	if len(prefixes) > 2 || (len(prefixes) == 2 && prefixes[0].Addr().Is4() == prefixes[1].Addr().Is4()) {
		return nil, fmt.Errorf("invalid k8s %s %q: expected one CIDR, or an IPv4 and an IPv6 CIDR separated by a comma", name, value)
	}

	return prefixes, nil
}

// validateRepositories checks the configured apt repositories before anything is
// installed, since the repository handler runs alongside the snap handler.
func validateRepositories(plan *Plan) error {
	for _, name := range slices.Sorted(maps.Keys(plan.config.Host.Repositories)) {
		if err := packages.ValidateRepository(name, plan.config.Host.Repositories[name]); err != nil {
			return err
		}
	}
	return nil
}

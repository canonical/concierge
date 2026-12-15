package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"

	"github.com/canonical/concierge/internal/system"
)

// k8sPodCIDRCandidates are the pod CIDRs concierge considers when none is
// configured, in order of preference. The first is k8s's own default; the
// others are used only if it overlaps a network the host is on (for example,
// GitHub-hosted runners are on a network inside 10.1.0.0/16).
var k8sPodCIDRCandidates = []string{"10.1.0.0/16", "10.100.0.0/16", "10.200.0.0/16", "172.30.0.0/16"}

// k8sServiceCIDRCandidates are the service CIDRs concierge considers when
// none is configured, in order of preference. The first is k8s's own default.
var k8sServiceCIDRCandidates = []string{"10.152.183.0/24", "10.152.184.0/24", "10.202.0.0/24", "172.31.0.0/24"}

// minHostRouteBits is the shortest prefix length of a host route that
// concierge avoids. Shorter routes, such as the default route and the
// 0.0.0.0/1 and 128.0.0.0/1 pair that some VPNs add, cover everything, so
// they say nothing about which networks the host is on.
const minHostRouteBits = 8

// clusterCIDRs returns the pod and service CIDRs to bootstrap K8s with. A
// configured value is used as is. An unconfigured one is left empty, so that
// k8s uses its default, unless the default overlaps a network the host has a
// route to: pods or services given addresses in that range can't reach that
// network. In that case the first candidate that overlaps neither the host's
// routes nor the other range is used instead.
func (k *K8s) clusterCIDRs() (podCIDR, serviceCIDR string) {
	podCIDR, serviceCIDR = k.PodCIDR, k.ServiceCIDR

	routes, err := k.hostIPv4Routes()
	if err != nil {
		// Carry on without routes, so that an unset range still avoids the
		// other one.
		slog.Warn("Failed to read the host's routes; not checking the K8s pod and service CIDRs against them", "error", err)
		routes = nil
	}

	warnIfOverlapsRoutes("pod-cidr", podCIDR, routes)
	warnIfOverlapsRoutes("service-cidr", serviceCIDR, routes)

	if podCIDR == "" {
		other := parseCIDRList(serviceCIDR, k8sServiceCIDRCandidates[0])
		podCIDR = chooseCIDR("pod-cidr", "service-cidr", k8sPodCIDRCandidates, routes, other)
	}
	if serviceCIDR == "" {
		other := parseCIDRList(podCIDR, k8sPodCIDRCandidates[0])
		serviceCIDR = chooseCIDR("service-cidr", "pod-cidr", k8sServiceCIDRCandidates, routes, other)
	}

	return podCIDR, serviceCIDR
}

// chooseCIDR returns "" if the first (default) candidate overlaps neither
// the host's routes nor the other range, so that k8s uses its default.
// Otherwise it returns the first candidate that overlaps neither, or "" with a
// warning if none fit.
func chooseCIDR(name, otherName string, candidates []string, routes, other []netip.Prefix) string {
	for i, candidate := range candidates {
		prefix := netip.MustParsePrefix(candidate)
		if overlapsAny(prefix, routes) || overlapsAny(prefix, other) {
			continue
		}
		if i == 0 {
			return ""
		}
		defaultPrefix := netip.MustParsePrefix(candidates[0])
		if route := firstOverlap(defaultPrefix, routes); route.IsValid() {
			slog.Info("The default K8s "+name+" overlaps a network the host is on, so using another range; set "+name+" to choose one",
				"default", defaultPrefix, "route", route, name, candidate)
		} else {
			slog.Info("The default K8s "+name+" overlaps the "+otherName+", so using another range; set "+name+" to choose one",
				"default", defaultPrefix, otherName, firstOverlap(defaultPrefix, other), name, candidate)
		}
		return candidate
	}

	slog.Warn("The default K8s "+name+" overlaps a network the host is on or the "+otherName+", and so do all the alternatives concierge tries; set "+name+" to choose a free range",
		"default", candidates[0])
	return ""
}

// warnIfOverlapsRoutes warns if a configured CIDR overlaps one of the host's
// routes. The configured value is still used.
func warnIfOverlapsRoutes(name, value string, routes []netip.Prefix) {
	for _, prefix := range parseCIDRList(value, "") {
		if route := firstOverlap(prefix, routes); route.IsValid() {
			slog.Warn("The configured K8s "+name+" overlaps a network the host is on, so pods may not be able to reach it",
				name, prefix, "route", route)
		}
	}
}

// hostIPv4Routes returns the destinations of the host's IPv4 routes, in all
// routing tables, leaving out very broad routes such as the default route.
func (k *K8s) hostIPv4Routes() ([]netip.Prefix, error) {
	cmd := system.NewCommand("ip", []string{"-json", "-4", "route", "show", "table", "all"})
	cmd.ReadOnly = true
	output, err := k.system.Run(cmd)
	if err != nil {
		return nil, err
	}
	return parseIPRoutes(output)
}

// parseIPRoutes parses the output of `ip -json route show`. Each route's
// destination is "default", an address, or a CIDR.
func parseIPRoutes(output []byte) ([]netip.Prefix, error) {
	if len(strings.TrimSpace(string(output))) == 0 {
		return nil, nil
	}

	var entries []struct {
		Dst string `json:"dst"`
	}
	if err := json.Unmarshal(output, &entries); err != nil {
		return nil, fmt.Errorf("failed to parse routes: %w", err)
	}

	var routes []netip.Prefix
	for _, entry := range entries {
		prefix, err := netip.ParsePrefix(entry.Dst)
		if err != nil {
			addr, err := netip.ParseAddr(entry.Dst)
			if err != nil {
				// "default", or something else that isn't a destination.
				continue
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		if prefix.Bits() < minHostRouteBits {
			continue
		}
		routes = append(routes, prefix.Masked())
	}
	return routes, nil
}

// checkServiceCIDRFamily returns an error if the first configured service CIDR
// isn't the same IP version as the address k8s will give the node.
// kube-apiserver refuses to start in that case, which otherwise only shows up
// once bootstrap has been retried for five minutes. It depends on the host, so
// it isn't a plan validator: those also run on restore, which a change to the
// host's network shouldn't block.
func (k *K8s) checkServiceCIDRFamily() error {
	prefixes := parseCIDRList(k.ServiceCIDR, "")
	if len(prefixes) == 0 || !k.needsBootstrap() {
		return nil
	}

	addr, err := k.hostAddress()
	if err != nil {
		slog.Warn("Failed to read the host's address; not checking the K8s service-cidr against it", "error", err)
		return nil
	}

	if prefixes[0].Addr().Is4() != addr.Is4() {
		family := ipFamily(addr)
		return fmt.Errorf("k8s service-cidr %q must start with an %s CIDR, because the machine's address (%s) is %s", k.ServiceCIDR, family, addr, family)
	}
	return nil
}

// ipFamily returns the name of addr's IP version.
func ipFamily(addr netip.Addr) string {
	if addr.Is4() {
		return "IPv4"
	}
	return "IPv6"
}

// hostAddress returns the address that `k8s bootstrap` gives the node by
// default: the first global unicast address on any of the host's interfaces.
func (k *K8s) hostAddress() (netip.Addr, error) {
	cmd := system.NewCommand("ip", []string{"-json", "address", "show"})
	cmd.ReadOnly = true
	output, err := k.system.Run(cmd)
	if err != nil {
		return netip.Addr{}, err
	}
	return parseHostAddress(output)
}

// parseHostAddress returns the first global unicast address in the output of
// `ip -json address show`. Private addresses count as global unicast; loopback
// and link-local ones don't.
func parseHostAddress(output []byte) (netip.Addr, error) {
	var interfaces []struct {
		AddrInfo []struct {
			Local string `json:"local"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(output, &interfaces); err != nil {
		return netip.Addr{}, fmt.Errorf("failed to parse addresses: %w", err)
	}

	for _, iface := range interfaces {
		for _, info := range iface.AddrInfo {
			if addr, err := netip.ParseAddr(info.Local); err == nil && addr.IsGlobalUnicast() {
				return addr, nil
			}
		}
	}
	return netip.Addr{}, errors.New("no global unicast address found")
}

// parseCIDRList parses a comma-separated list of CIDRs, or fallback if value
// is empty. Items that don't parse are skipped: the plan validators have
// already rejected them.
func parseCIDRList(value, fallback string) []netip.Prefix {
	if value == "" {
		value = fallback
	}
	if value == "" {
		return nil
	}
	var prefixes []netip.Prefix
	for item := range strings.SplitSeq(value, ",") {
		if prefix, err := netip.ParsePrefix(item); err == nil {
			prefixes = append(prefixes, prefix)
		}
	}
	return prefixes
}

// firstOverlap returns the first of prefixes that overlaps p, or the zero
// Prefix if none do.
func firstOverlap(p netip.Prefix, prefixes []netip.Prefix) netip.Prefix {
	for _, other := range prefixes {
		if p.Overlaps(other) {
			return other
		}
	}
	return netip.Prefix{}
}

// overlapsAny reports whether p overlaps any of prefixes.
func overlapsAny(p netip.Prefix, prefixes []netip.Prefix) bool {
	return firstOverlap(p, prefixes).IsValid()
}

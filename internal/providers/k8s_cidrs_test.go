package providers

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/canonical/concierge/internal/config"
	"github.com/canonical/concierge/internal/system"
)

const ipRouteCommand = "ip -json -4 route show table all"

// routesJSON builds `ip -json route` output with the given destinations.
func routesJSON(dsts ...string) []byte {
	entries := make([]string, len(dsts))
	for i, dst := range dsts {
		entries[i] = fmt.Sprintf(`{"dst":%q,"dev":"eth0","flags":[]}`, dst)
	}
	return []byte("[" + strings.Join(entries, ",") + "]")
}

func TestParseIPRoutes(t *testing.T) {
	// Trimmed from a real machine: the default route, a /32 in another
	// table, a connected subnet, a local address, and a VPN's split default.
	output := []byte(`[
		{"dst":"default","gateway":"10.1.0.1","dev":"eth0","protocol":"dhcp","prefsrc":"10.1.0.4","metric":100,"flags":[]},
		{"dst":"100.100.100.100","dev":"tailscale0","table":"52","flags":[]},
		{"dst":"10.1.0.0/16","dev":"eth0","protocol":"kernel","scope":"link","prefsrc":"10.1.0.4","flags":[]},
		{"type":"local","dst":"10.1.0.4","dev":"eth0","table":"local","protocol":"kernel","scope":"host","prefsrc":"10.1.0.4","flags":[]},
		{"dst":"0.0.0.0/1","dev":"wg0","flags":[]},
		{"dst":"10.205.224.7/24","dev":"lxdbr0","flags":[]}
	]`)

	routes, err := parseIPRoutes(output)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, route := range routes {
		got = append(got, route.String())
	}
	want := []string{"100.100.100.100/32", "10.1.0.0/16", "10.1.0.4/32", "10.205.224.0/24"}
	if !slices.Equal(want, got) {
		t.Fatalf("expected %v, got %v", want, got)
	}

	if routes, err := parseIPRoutes(nil); err != nil || routes != nil {
		t.Fatalf("expected no routes and no error for empty output, got %v, %v", routes, err)
	}
	if _, err := parseIPRoutes([]byte("not json")); err == nil {
		t.Fatal("expected an error for output that isn't JSON")
	}
}

func TestK8sClusterCIDRs(t *testing.T) {
	tests := []struct {
		name        string
		routes      []string
		podCIDR     string
		serviceCIDR string
		wantPod     string
		wantService string
		wantLog     string
	}{
		{
			name:   "no overlap keeps k8s's defaults",
			routes: []string{"default", "192.168.1.0/24", "10.205.224.0/24"},
		},
		{
			name:    "GitHub-hosted runner network moves the pod range",
			routes:  []string{"default", "10.1.0.0/16", "10.1.0.4"},
			wantPod: "10.100.0.0/16",
			wantLog: "The default K8s pod-cidr overlaps a network the host is on",
		},
		{
			name:    "a smaller overlapping network moves the pod range too",
			routes:  []string{"10.1.42.0/24"},
			wantPod: "10.100.0.0/16",
		},
		{
			name:    "skips alternatives that also overlap",
			routes:  []string{"10.0.0.0/9"},
			wantPod: "10.200.0.0/16",
		},
		{
			name:        "service range moves when it overlaps",
			routes:      []string{"10.152.0.0/16"},
			wantService: "10.202.0.0/24",
		},
		{
			name:    "all alternatives overlapping falls back to k8s's default",
			routes:  []string{"10.0.0.0/8", "172.16.0.0/12"},
			wantLog: "so do all the alternatives concierge tries",
		},
		{
			name:        "configured values are kept even when they overlap",
			routes:      []string{"10.100.0.0/16"},
			podCIDR:     "10.100.0.0/16",
			serviceCIDR: "10.152.185.0/24",
			wantPod:     "10.100.0.0/16",
			wantService: "10.152.185.0/24",
			wantLog:     "The configured K8s pod-cidr overlaps a network the host is on",
		},
		{
			name:        "a configured service range that overlaps is warned about too",
			routes:      []string{"10.152.185.0/24"},
			serviceCIDR: "10.152.185.0/24",
			wantService: "10.152.185.0/24",
			wantLog:     "The configured K8s service-cidr overlaps a network the host is on",
		},
		{
			name:        "an alternative service range avoids a configured pod range",
			routes:      []string{"10.152.183.0/24"},
			podCIDR:     "10.152.184.0/24",
			wantPod:     "10.152.184.0/24",
			wantService: "10.202.0.0/24",
		},
		{
			name:        "an alternative pod range avoids a configured service range",
			routes:      []string{"10.1.0.0/16"},
			serviceCIDR: "10.100.0.0/24",
			wantPod:     "10.200.0.0/16",
			wantService: "10.100.0.0/24",
			wantLog:     "The default K8s pod-cidr overlaps a network the host is on",
		},
		{
			name:        "the pod range moves off a configured service range without blaming the host",
			routes:      []string{"192.168.1.0/24"},
			serviceCIDR: "10.1.0.0/24",
			wantPod:     "10.100.0.0/16",
			wantService: "10.1.0.0/24",
			wantLog:     "The default K8s pod-cidr overlaps the service-cidr",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Providers.K8s.PodCIDR = tc.podCIDR
			cfg.Providers.K8s.ServiceCIDR = tc.serviceCIDR

			sys := system.NewMockSystem()
			sys.MockCommandReturn(ipRouteCommand, routesJSON(tc.routes...), nil)
			logs := captureLogs(t)

			pod, service := NewK8s(sys, cfg).clusterCIDRs()
			if pod != tc.wantPod || service != tc.wantService {
				t.Fatalf("expected pod %q, service %q; got pod %q, service %q", tc.wantPod, tc.wantService, pod, service)
			}
			if !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("expected logs to contain %q, got:\n%s", tc.wantLog, logs)
			}
		})
	}
}

func TestK8sClusterCIDRsRouteLookupFails(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.ServiceCIDR = "10.152.185.0/24"

	sys := system.NewMockSystem()
	sys.MockCommandReturn(ipRouteCommand, nil, fmt.Errorf("ip: command not found"))
	logs := captureLogs(t)

	pod, service := NewK8s(sys, cfg).clusterCIDRs()
	if pod != "" || service != "10.152.185.0/24" {
		t.Fatalf("expected the configured values unchanged, got pod %q, service %q", pod, service)
	}
	if !strings.Contains(logs.String(), "Failed to read the host's routes") {
		t.Fatalf("expected a warning, got logs:\n%s", logs)
	}
}

func TestK8sClusterCIDRsRouteLookupFailsStillAvoidsTheOtherRange(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.ServiceCIDR = "10.1.0.0/24"

	sys := system.NewMockSystem()
	sys.MockCommandReturn(ipRouteCommand, nil, fmt.Errorf("ip: command not found"))
	captureLogs(t)

	pod, service := NewK8s(sys, cfg).clusterCIDRs()
	if pod != "10.100.0.0/16" || service != "10.1.0.0/24" {
		t.Fatalf("expected pod %q, service %q; got pod %q, service %q", "10.100.0.0/16", "10.1.0.0/24", pod, service)
	}
}

func TestK8sPrepareMovesOverlappingPodCIDR(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = defaultK8sChannel

	sys := system.NewMockSystem()
	sys.MockCommandReturn("which iptables", []byte("/usr/sbin/iptables"), nil)
	sys.MockCommandReturn("k8s status", []byte("Error: The node is not part of a Kubernetes cluster."), fmt.Errorf("command error"))
	sys.MockCommandReturn(ipRouteCommand, routesJSON("default", "10.1.0.0/16"), nil)

	if err := NewK8s(sys, cfg).Prepare(); err != nil {
		t.Fatal(err)
	}

	bootstrap := "k8s bootstrap --file " + k8sBootstrapConfigPath
	if !slices.Contains(sys.ExecutedCommands, bootstrap) {
		t.Fatalf("expected %q to run, got: %v", bootstrap, sys.ExecutedCommands)
	}
	if got := sys.CreatedFiles[k8sBootstrapConfigPath]; !strings.Contains(got, "pod-cidr: 10.100.0.0/16\n") || strings.Contains(got, "service-cidr") {
		t.Fatalf("expected only the pod CIDR in the bootstrap config, got:\n%s", got)
	}
}

const ipAddressCommand = "ip -json address show"

// Trimmed `ip -json address show` output. The loopback and link-local
// addresses come first, to check that they're skipped.
const (
	ipv4HostAddresses = `[
		{"ifname":"lo","addr_info":[{"family":"inet","local":"127.0.0.1"},{"family":"inet6","local":"::1"}]},
		{"ifname":"eth1","addr_info":[]},
		{"ifname":"eth0","addr_info":[{"family":"inet","local":"10.0.0.5"},{"family":"inet6","local":"2001:db8::5"}]}
	]`
	ipv6HostAddresses = `[
		{"ifname":"lo","addr_info":[{"family":"inet","local":"127.0.0.1"},{"family":"inet6","local":"::1"}]},
		{"ifname":"eth0","addr_info":[{"family":"inet6","local":"fe80::5"},{"family":"inet6","local":"2001:db8::5"}]}
	]`
)

func TestK8sCheckServiceCIDRFamily(t *testing.T) {
	tests := []struct {
		name        string
		serviceCIDR string
		addresses   string
		wantErr     string
	}{
		{name: "IPv4 on an IPv4 host", serviceCIDR: "10.152.184.0/24", addresses: ipv4HostAddresses},
		{name: "IPv4 first on an IPv4 host", serviceCIDR: "10.152.184.0/24,fd98::/108", addresses: ipv4HostAddresses},
		{name: "IPv6 on an IPv6 host", serviceCIDR: "fd98::/108", addresses: ipv6HostAddresses},
		{name: "IPv6 first on an IPv6 host", serviceCIDR: "fd98::/108,10.152.184.0/24", addresses: ipv6HostAddresses},
		{
			name:        "IPv6 on an IPv4 host",
			serviceCIDR: "fd98::/108",
			addresses:   ipv4HostAddresses,
			wantErr:     `k8s service-cidr "fd98::/108" must start with an IPv4 CIDR, because the machine's address (10.0.0.5) is IPv4`,
		},
		{
			name:        "IPv6 first on an IPv4 host",
			serviceCIDR: "fd98::/108,10.152.184.0/24",
			addresses:   ipv4HostAddresses,
			wantErr:     `k8s service-cidr "fd98::/108,10.152.184.0/24" must start with an IPv4 CIDR, because the machine's address (10.0.0.5) is IPv4`,
		},
		{
			name:        "IPv4 on an IPv6 host",
			serviceCIDR: "10.152.184.0/24",
			addresses:   ipv6HostAddresses,
			wantErr:     `k8s service-cidr "10.152.184.0/24" must start with an IPv6 CIDR, because the machine's address (2001:db8::5) is IPv6`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Providers.K8s.ServiceCIDR = tc.serviceCIDR
			sys := system.NewMockSystem()
			sys.MockCommandReturn("k8s status", nil, system.ErrNotInstalled)
			sys.MockCommandReturn(ipAddressCommand, []byte(tc.addresses), nil)

			got := ""
			if err := NewK8s(sys, cfg).checkServiceCIDRFamily(); err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Fatalf("expected error %q, got %q", tc.wantErr, got)
			}
		})
	}
}

func TestK8sCheckServiceCIDRFamilyAddressUnknown(t *testing.T) {
	tests := []struct {
		name   string
		output string
		err    error
	}{
		{name: "command fails", err: fmt.Errorf("ip failed")},
		{name: "not JSON", output: "not json"},
		{name: "only loopback", output: `[{"ifname":"lo","addr_info":[{"family":"inet","local":"127.0.0.1"}]}]`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Providers.K8s.ServiceCIDR = "fd98::/108"
			sys := system.NewMockSystem()
			sys.MockCommandReturn("k8s status", nil, system.ErrNotInstalled)
			sys.MockCommandReturn(ipAddressCommand, []byte(tc.output), tc.err)
			logs := captureLogs(t)

			if err := NewK8s(sys, cfg).checkServiceCIDRFamily(); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.Contains(logs.String(), "Failed to read the host's address") {
				t.Fatalf("expected a warning, got logs:\n%s", logs)
			}
		})
	}
}

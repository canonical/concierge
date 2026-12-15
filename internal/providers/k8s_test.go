package providers

import (
	"errors"
	"fmt"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/canonical/concierge/internal/config"
	"github.com/canonical/concierge/internal/system"
)

var defaultFeatureConfig = map[string]map[string]string{
	"load-balancer": {
		"l2-mode": "true",
		"cidrs":   "10.43.45.1/32",
	},
	"local-storage": {},
	"network":       {},
}

func TestNewK8s(t *testing.T) {
	type test struct {
		config         *config.Config
		expected       *K8s
		snapChannel    string
		defaultChannel string
	}

	noOverrides := &config.Config{}

	channelInConfig := &config.Config{}
	channelInConfig.Providers.K8s.Channel = "1.32/candidate"

	overrides := &config.Config{}
	overrides.Overrides.K8sChannel = "1.32/edge"
	overrides.Providers.K8s.Features = defaultFeatureConfig

	system := system.NewMockSystem()

	tests := []test{
		{
			config:         noOverrides,
			expected:       &K8s{Channel: defaultK8sChannel, system: system},
			snapChannel:    "",
			defaultChannel: defaultK8sChannel,
		},
		{
			config:         channelInConfig,
			expected:       &K8s{Channel: "1.32/candidate", system: system},
			snapChannel:    "1.32/candidate",
			defaultChannel: "",
		},
		{
			config:         overrides,
			expected:       &K8s{Channel: "1.32/edge", Features: defaultFeatureConfig, system: system},
			snapChannel:    "1.32/edge",
			defaultChannel: "",
		},
	}

	for _, tc := range tests {
		ck8s := NewK8s(system, tc.config)

		// Check the constructed snaps are correct
		if ck8s.snaps[0].Channel != tc.snapChannel {
			t.Fatalf("expected: %v, got: %v", tc.snapChannel, ck8s.snaps[0].Channel)
		}
		if ck8s.snaps[0].DefaultChannel != tc.defaultChannel {
			t.Fatalf("expected: %v, got: %v", tc.defaultChannel, ck8s.snaps[0].DefaultChannel)
		}

		// Remove fields that can't be compared with DeepEqual
		ck8s.snaps = nil
		ck8s.debs = nil
		if !reflect.DeepEqual(tc.expected, ck8s) {
			t.Fatalf("expected: %v, got: %v", tc.expected, ck8s)
		}
	}
}

func TestK8sPrepareCommands(t *testing.T) {
	config := &config.Config{}
	config.Providers.K8s.Channel = ""
	config.Providers.K8s.Features = defaultFeatureConfig

	expectedCommands := []string{
		"which iptables",
		"DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get -y update",
		"DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=a apt-get -y install -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold iptables",
		"dpkg-query --show '--showformat=${Version}\\n' iptables",
		fmt.Sprintf("snap install k8s --channel %s", defaultK8sChannel),
		"snap install kubectl --channel stable",
		"iptables -P FORWARD ACCEPT",
		"systemctl is-active containerd.service",
		"ip -json -4 route show table all",
		"k8s bootstrap",
		"k8s status --wait-ready --timeout 270s",
		"k8s set load-balancer.l2-mode=true",
		"k8s status",
		"k8s set load-balancer.cidrs=10.43.45.1/32",
		"k8s enable load-balancer",
		"k8s enable local-storage",
		"k8s enable network",
		"k8s kubectl config view --raw",
	}

	expectedFiles := map[string]string{
		path.Join(os.TempDir(), ".kube", "config"): "",
	}

	system := system.NewMockSystem()
	system.MockCommandReturn("k8s status", []byte("Error: The node is not part of a Kubernetes cluster."), fmt.Errorf("command error"))
	system.MockCommandReturn("which iptables", nil, fmt.Errorf("not found"))

	ck8s := NewK8s(system, config)
	if err := ck8s.Prepare(); err != nil {
		t.Fatal(err)
	}

	slices.Sort(expectedCommands)
	slices.Sort(system.ExecutedCommands)

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}

	if !reflect.DeepEqual(expectedFiles, system.CreatedFiles) {
		t.Fatalf("expected: %v, got: %v", expectedFiles, system.CreatedFiles)
	}
}

func TestK8sPrepareCommandsAlreadyBootstrappedIptablesInstalled(t *testing.T) {
	config := &config.Config{}
	config.Providers.K8s.Channel = ""
	config.Providers.K8s.Features = defaultFeatureConfig

	expectedCommands := []string{
		"which iptables",
		fmt.Sprintf("snap install k8s --channel %s", defaultK8sChannel),
		"snap install kubectl --channel stable",
		"iptables -P FORWARD ACCEPT",
		"k8s status",
		"k8s status --wait-ready --timeout 270s",
		"k8s set load-balancer.l2-mode=true",
		"k8s set load-balancer.cidrs=10.43.45.1/32",
		"k8s enable load-balancer",
		"k8s enable local-storage",
		"k8s enable network",
		"k8s kubectl config view --raw",
	}

	expectedFiles := map[string]string{
		path.Join(os.TempDir(), ".kube", "config"): "",
	}

	system := system.NewMockSystem()
	ck8s := NewK8s(system, config)
	if err := ck8s.Prepare(); err != nil {
		t.Fatal(err)
	}

	slices.Sort(expectedCommands)
	slices.Sort(system.ExecutedCommands)

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}

	if !reflect.DeepEqual(expectedFiles, system.CreatedFiles) {
		t.Fatalf("expected: %v, got: %v", expectedFiles, system.CreatedFiles)
	}
}

func TestK8sRestore(t *testing.T) {
	config := &config.Config{}
	config.Providers.K8s.Channel = ""
	config.Providers.K8s.Features = defaultFeatureConfig

	system := system.NewMockSystem()
	// Mock that containerd service does not exist (typical case after k8s-only install)
	system.MockCommandReturn("systemctl list-unit-files containerd.service", []byte("0 unit files listed."), nil)

	ck8s := NewK8s(system, config)
	if err := ck8s.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedRemovedPaths := []string{path.Join(os.TempDir(), ".kube"), k8sBootstrapConfigPath}

	if !slices.Equal(expectedRemovedPaths, system.RemovedPaths) {
		t.Fatalf("expected: %v, got: %v", expectedRemovedPaths, system.RemovedPaths)
	}

	expectedCommands := []string{
		"snap remove k8s --purge",
		"snap remove kubectl --purge",
		"systemctl list-unit-files containerd.service",
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestK8sRestoreWithContainerdService(t *testing.T) {
	config := &config.Config{}
	config.Providers.K8s.Channel = ""
	config.Providers.K8s.Features = defaultFeatureConfig

	system := system.NewMockSystem()
	// Mock that containerd service exists on the system
	system.MockCommandReturn("systemctl list-unit-files containerd.service", []byte("containerd.service enabled"), nil)
	system.MockCommandReturn("systemctl start containerd.service", []byte(""), nil)

	ck8s := NewK8s(system, config)
	if err := ck8s.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedRemovedPaths := []string{path.Join(os.TempDir(), ".kube"), k8sBootstrapConfigPath}

	if !slices.Equal(expectedRemovedPaths, system.RemovedPaths) {
		t.Fatalf("expected: %v, got: %v", expectedRemovedPaths, system.RemovedPaths)
	}

	expectedCommands := []string{
		"snap remove k8s --purge",
		"snap remove kubectl --purge",
		"systemctl list-unit-files containerd.service",
		"systemctl start containerd.service",
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestRestoreContainerdServiceExists tests that containerd service is started during restore
func TestRestoreContainerdServiceExists(t *testing.T) {
	config := &config.Config{}
	system := system.NewMockSystem()

	// Mock that containerd service exists
	system.MockCommandReturn("systemctl list-unit-files containerd.service", []byte("containerd.service enabled"), nil)
	system.MockCommandReturn("systemctl start containerd.service", []byte(""), nil)

	ck8s := NewK8s(system, config)
	ck8s.restoreContainerd()

	expectedCommands := []string{
		"systemctl list-unit-files containerd.service",
		"systemctl start containerd.service",
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestRestoreContainerdServiceNotExists tests that we skip restoration when service doesn't exist
func TestRestoreContainerdServiceNotExists(t *testing.T) {
	config := &config.Config{}
	system := system.NewMockSystem()

	// Mock that containerd service does not exist
	system.MockCommandReturn("systemctl list-unit-files containerd.service", []byte("0 unit files listed."), nil)

	ck8s := NewK8s(system, config)
	ck8s.restoreContainerd()

	expectedCommands := []string{
		"systemctl list-unit-files containerd.service",
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestK8sImageRegistryConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = defaultK8sChannel
	cfg.Providers.K8s.ImageRegistry.URL = "https://mirror.example.com"

	sys := system.NewMockSystem()
	ck8s := NewK8s(sys, cfg)

	// Check that ImageRegistry was set correctly
	if ck8s.ImageRegistry.URL != "https://mirror.example.com" {
		t.Fatalf("expected ImageRegistry URL to be 'https://mirror.example.com', got: %v", ck8s.ImageRegistry.URL)
	}
}

func TestK8sPrepareWithImageRegistry(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = defaultK8sChannel
	cfg.Providers.K8s.Features = map[string]map[string]string{}
	cfg.Providers.K8s.ImageRegistry.URL = "https://mirror.example.com"

	sys := system.NewMockSystem()
	sys.MockCommandReturn("which iptables", []byte("/usr/sbin/iptables"), nil)
	ck8s := NewK8s(sys, cfg)
	if err := ck8s.Prepare(); err != nil {
		t.Fatal(err)
	}

	kubeConfigPath := path.Join(sys.User().HomeDir, ".kube", "config")
	kubeDir := path.Join(sys.User().HomeDir, ".kube")
	expectedFiles := map[string]string{
		kubeConfigPath: "",
		"/etc/containerd/hosts.d/docker.io/hosts.toml": "server = \"https://mirror.example.com\"\n\n[host.\"https://mirror.example.com\"]\ncapabilities = [\"pull\", \"resolve\"]\n",
	}

	expectedDirs := []string{
		"/etc/containerd/hosts.d/docker.io",
		kubeDir,
	}

	if !reflect.DeepEqual(expectedFiles, sys.CreatedFiles) {
		t.Fatalf("expected files: %v, got: %v", expectedFiles, sys.CreatedFiles)
	}

	if !slices.Equal(expectedDirs, sys.CreatedDirectories) {
		t.Fatalf("expected directories: %v, got: %v", expectedDirs, sys.CreatedDirectories)
	}
}

func TestK8sRestoreWithImageRegistry(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = ""
	cfg.Providers.K8s.Features = defaultFeatureConfig
	cfg.Providers.K8s.ImageRegistry.URL = "https://mirror.example.com"
	cfg.Providers.K8s.ImageRegistry.Username = "user"
	cfg.Providers.K8s.ImageRegistry.Password = "pass"

	sys := system.NewMockSystem()
	// Mock that containerd service does not exist (typical case after k8s-only install)
	sys.MockCommandReturn("systemctl list-unit-files containerd.service", []byte("0 unit files listed."), nil)

	ck8s := NewK8s(sys, cfg)
	if err := ck8s.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedRemovedPaths := []string{
		path.Join(os.TempDir(), ".kube"),
		"/etc/containerd/hosts.d/docker.io",
		k8sBootstrapConfigPath,
	}

	if !slices.Equal(expectedRemovedPaths, sys.RemovedPaths) {
		t.Fatalf("expected: %v, got: %v", expectedRemovedPaths, sys.RemovedPaths)
	}
}

func TestK8sRestoreWithoutImageRegistryLeavesHostsDirAlone(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = ""
	cfg.Providers.K8s.Features = defaultFeatureConfig
	// No ImageRegistry.URL set — configureImageRegistry never ran, so
	// Restore must not touch /etc/containerd/hosts.d/*.

	sys := system.NewMockSystem()
	sys.MockCommandReturn("systemctl list-unit-files containerd.service", []byte("0 unit files listed."), nil)

	ck8s := NewK8s(sys, cfg)
	if err := ck8s.Restore(); err != nil {
		t.Fatal(err)
	}

	for _, p := range sys.RemovedPaths {
		if strings.Contains(p, "/etc/containerd/hosts.d") {
			t.Fatalf("expected /etc/containerd/hosts.d to be untouched, but %q was removed", p)
		}
	}
}

func TestK8sBuildHostsToml(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = defaultK8sChannel
	cfg.Providers.K8s.ImageRegistry.URL = "https://mirror.example.com"

	sys := system.NewMockSystem()
	ck8s := NewK8s(sys, cfg)

	hostsToml := ck8s.buildHostsToml()

	expectedContent := `server = "https://mirror.example.com"

[host."https://mirror.example.com"]
capabilities = ["pull", "resolve"]
`

	if hostsToml != expectedContent {
		t.Fatalf("expected:\n%v\ngot:\n%v", expectedContent, hostsToml)
	}
}

func TestK8sBuildHostsTomlWithAuth(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = defaultK8sChannel
	cfg.Providers.K8s.ImageRegistry.URL = "https://mirror.example.com"
	cfg.Providers.K8s.ImageRegistry.Username = "testuser"
	cfg.Providers.K8s.ImageRegistry.Password = "testpass"

	sys := system.NewMockSystem()
	ck8s := NewK8s(sys, cfg)

	hostsToml := ck8s.buildHostsToml()

	// Check that the auth header is present (base64 of "testuser:testpass")
	expectedAuth := "dGVzdHVzZXI6dGVzdHBhc3M=" // base64("testuser:testpass")
	if !strings.Contains(hostsToml, expectedAuth) {
		t.Fatalf("expected hosts.toml to contain base64-encoded credentials, got: %v", hostsToml)
	}

	if !strings.Contains(hostsToml, "Authorization = [\"Basic") {
		t.Fatalf("expected hosts.toml to contain authorization header, got: %v", hostsToml)
	}
}

func TestK8sBootstrapErrorPortsInUse(t *testing.T) {
	output := []byte("Bootstrap config verification failed: pre-init checks failed for node: " +
		"Encountered error(s) while verifying port availability for Kubernetes services: " +
		"port 2379 (needed by: etcd) is already in use\nport 2380 (needed by: etcd-peer) is already in use")

	err := bootstrapError(output, fmt.Errorf("exit status 1"))
	if err == nil {
		t.Fatal("expected an error")
	}

	for _, want := range []string{
		"2379 (needed by etcd)",
		"2380 (needed by etcd-peer)",
		"ss -lntp",
		"separately installed etcd",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected error to mention %q, got: %s", want, err)
		}
	}
}

// TestK8sBootstrapErrorNamesTheServiceNotTheSquatter checks the wording for a
// port whose K8s service is not what is holding it, which is every case except
// the one in the bug report. The snap says which service wants the port; it has
// no idea what has it, so neither can we.
func TestK8sBootstrapErrorNamesTheServiceNotTheSquatter(t *testing.T) {
	output := []byte("Bootstrap config verification failed: pre-init checks failed for node: " +
		"Encountered error(s) while verifying port availability for Kubernetes services: " +
		"port 6443 (needed by: kube-apiserver) is already in use")

	err := bootstrapError(output, fmt.Errorf("exit status 1"))
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "6443 (needed by kube-apiserver)") {
		t.Fatalf("expected the service to be named as needing the port, got: %s", err)
	}
	// The etcd advice is for the ports a separate etcd takes; on 6443 it would
	// send the reader after something irrelevant.
	if strings.Contains(err.Error(), "separately installed etcd") {
		t.Fatalf("did not expect the etcd hint for a non-etcd port, got: %s", err)
	}
}

func TestK8sBootstrapErrorKeepsTheCause(t *testing.T) {
	original := fmt.Errorf("exit status 1")
	output := []byte("port 2379 (needed by: etcd) is already in use")

	if err := bootstrapError(output, original); !errors.Is(err, original) {
		t.Fatalf("expected the original error to be wrapped, got: %v", err)
	}
}

func TestK8sBootstrapErrorUnrecognisedOutput(t *testing.T) {
	original := fmt.Errorf("exit status 1")

	err := bootstrapError([]byte("something else went wrong"), original)
	if !errors.Is(err, original) {
		t.Fatalf("expected the original error to be returned, got: %v", err)
	}
}

func TestK8sPrepareKeepsInstalledChannel(t *testing.T) {
	config := &config.Config{}
	config.Providers.K8s.Features = defaultFeatureConfig

	system := system.NewMockSystem()
	system.MockSnapStoreLookup("k8s", "1.33-classic/stable", true, true)
	system.MockCommandReturn("which iptables", nil, nil)

	ck8s := NewK8s(system, config)
	if err := ck8s.Prepare(); err != nil {
		t.Fatal(err)
	}

	if !slices.Contains(system.ExecutedCommands, "snap refresh k8s --classic") {
		t.Fatalf("expected k8s to be refreshed on its tracking channel, got: %v", system.ExecutedCommands)
	}
}

func TestK8sInstallSkipSnapRefresh(t *testing.T) {
	config := &config.Config{}
	config.Providers.K8s.Channel = "1.32-classic/stable"
	config.Overrides.SkipSnapRefresh = true

	system := system.NewMockSystem()
	system.MockSnapStoreLookup("k8s", "1.32-classic/stable", true, true)
	system.MockSnapStoreLookup("kubectl", "latest/stable", true, true)
	system.StoreLookups = nil // ignore lookups made while setting up

	k8s := NewK8s(system, config)
	if err := k8s.install(); err != nil {
		t.Fatal(err)
	}

	// Both snaps are already on the requested channel, so neither is refreshed or looked up.
	for _, cmd := range system.ExecutedCommands {
		if strings.HasPrefix(cmd, "snap ") {
			t.Fatalf("expected no snap commands, got: %v", system.ExecutedCommands)
		}
	}
	if len(system.StoreLookups) != 0 {
		t.Fatalf("expected no snap store lookups, got: %v", system.StoreLookups)
	}
}

func TestK8sPrepareWithCIDRs(t *testing.T) {
	tests := []struct {
		name        string
		podCIDR     string
		serviceCIDR string
		registries  []config.RegistryConfig
		want        string
	}{
		{
			name:    "pod CIDR only",
			podCIDR: "10.100.0.0/16",
			want: `cluster-config:
    dns:
        enabled: true
    gateway:
        enabled: true
    local-storage:
        enabled: true
    network:
        enabled: true
pod-cidr: 10.100.0.0/16
`,
		},
		{
			name:        "both CIDRs and registry credentials",
			podCIDR:     "10.100.0.0/16,fd01::/108",
			serviceCIDR: "10.152.184.0/24",
			registries:  requesterRegistries,
			want: k8sRequesterBootstrapConfig + `pod-cidr: 10.100.0.0/16,fd01::/108
service-cidr: 10.152.184.0/24
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Providers.K8s.Channel = defaultK8sChannel
			cfg.Providers.K8s.PodCIDR = tc.podCIDR
			cfg.Providers.K8s.ServiceCIDR = tc.serviceCIDR
			cfg.Providers.K8s.ImageRegistries = tc.registries

			sys := system.NewMockSystem()
			sys.MockCommandReturn("which iptables", []byte("/usr/sbin/iptables"), nil)
			sys.MockCommandReturn("k8s status", []byte("Error: The node is not part of a Kubernetes cluster."), fmt.Errorf("command error"))

			ck8s := NewK8s(sys, cfg)
			if err := ck8s.Prepare(); err != nil {
				t.Fatal(err)
			}

			if got := sys.CreatedFiles[k8sBootstrapConfigPath]; got != tc.want {
				t.Fatalf("expected bootstrap config:\n%s\ngot:\n%s", tc.want, got)
			}

			bootstrap := "k8s bootstrap --file " + k8sBootstrapConfigPath
			if !slices.Contains(sys.ExecutedCommands, bootstrap) {
				t.Fatalf("expected %q to run, got: %v", bootstrap, sys.ExecutedCommands)
			}

			if !slices.Contains(sys.RemovedPaths, k8sBootstrapConfigPath) {
				t.Fatalf("expected the bootstrap config to be removed, got: %v", sys.RemovedPaths)
			}
		})
	}
}

func TestK8sPrepareWithCIDRsAlreadyBootstrapped(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.K8s.Channel = defaultK8sChannel
	cfg.Providers.K8s.PodCIDR = "10.100.0.0/16"

	sys := system.NewMockSystem()
	sys.MockCommandReturn("which iptables", []byte("/usr/sbin/iptables"), nil)
	logs := captureLogs(t)

	ck8s := NewK8s(sys, cfg)
	if err := ck8s.Prepare(); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(logs.String(), "pod-cidr and service-cidr are only applied at bootstrap") {
		t.Fatalf("expected a warning that the CIDRs weren't applied, got logs:\n%s", logs)
	}
	for _, cmd := range sys.ExecutedCommands {
		if strings.HasPrefix(cmd, "k8s bootstrap") {
			t.Fatalf("expected no bootstrap, got: %v", sys.ExecutedCommands)
		}
	}
	if _, ok := sys.CreatedFiles[k8sBootstrapConfigPath]; ok {
		t.Fatal("expected no bootstrap config for an existing cluster")
	}
}

func TestK8sPrepareServiceCIDRFamilyMismatch(t *testing.T) {
	tests := []struct {
		name         string
		bootstrapped bool
	}{
		{name: "new cluster fails before anything is installed", bootstrapped: false},
		{name: "existing cluster is left alone", bootstrapped: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Providers.K8s.ServiceCIDR = "fd98::/108"

			sys := system.NewMockSystem()
			sys.MockCommandReturn("which iptables", []byte("/usr/sbin/iptables"), nil)
			sys.MockCommandReturn(ipAddressCommand, []byte(ipv4HostAddresses), nil)
			if !tc.bootstrapped {
				sys.MockCommandReturn("k8s status", nil, system.ErrNotInstalled)
			}

			err := NewK8s(sys, cfg).Prepare()
			if tc.bootstrapped {
				if err != nil {
					t.Fatalf("unexpected error for an existing cluster: %v", err)
				}
				return
			}

			if err == nil {
				t.Fatal("expected an error")
			}
			want := []string{"k8s status", ipAddressCommand}
			if !slices.Equal(want, sys.ExecutedCommands) {
				t.Fatalf("expected only %v to run, got: %v", want, sys.ExecutedCommands)
			}
		})
	}
}

package concierge

import (
	"testing"

	"github.com/canonical/concierge/internal/config"
	"github.com/canonical/concierge/internal/system"
)

func TestSingleK8sValidator(t *testing.T) {
	system := system.NewMockSystem()

	twoK8s := &config.Config{}
	twoK8s.Providers.K8s.Enable = true
	twoK8s.Providers.MicroK8s.Enable = true

	plan := NewPlan(twoK8s, system)
	err := plan.validate()
	if err == nil {
		t.Fatalf("should not allow enabling two local kubernetes providers")
	}

	justK8s := &config.Config{}
	justK8s.Providers.K8s.Enable = true
	plan = NewPlan(justK8s, system)
	err = plan.validate()
	if err != nil {
		t.Fatalf("single kubernetes provider should be permitted")
	}

	justMicroK8s := &config.Config{}
	justMicroK8s.Providers.MicroK8s.Enable = true
	plan = NewPlan(justMicroK8s, system)
	err = plan.validate()
	if err != nil {
		t.Fatalf("single kubernetes provider should be permitted")
	}

}

func TestControllerNameValidator(t *testing.T) {
	system := system.NewMockSystem()

	tests := []struct {
		lxdName     string
		k8sName     string
		bootstrap   bool
		disableJuju bool
		valid       bool
	}{
		{"", "", true, false, true},
		{"dev", "prod-mirror", true, false, true},
		{"shared", "shared", true, false, false},
		{"Dev", "", true, false, false},
		{"-dev", "", true, false, false},
		{"my controller", "", true, false, false},
		{"shared", "shared", false, false, true},
		// An invalid name must not fail the plan when Juju is disabled, as
		// nothing is bootstrapped (the controller name is never used).
		{"Dev_Mirror", "", true, true, true},
	}

	for _, tc := range tests {
		cfg := &config.Config{}
		cfg.Providers.LXD.Enable = true
		cfg.Providers.LXD.Bootstrap = tc.bootstrap
		cfg.Providers.LXD.ControllerName = tc.lxdName
		cfg.Providers.K8s.Enable = true
		cfg.Providers.K8s.Bootstrap = tc.bootstrap
		cfg.Providers.K8s.ControllerName = tc.k8sName
		cfg.Overrides.DisableJuju = tc.disableJuju

		err := NewPlan(cfg, system).validate()
		if tc.valid && err != nil {
			t.Errorf("names %q and %q (bootstrap %v, disableJuju %v): unexpected error: %v", tc.lxdName, tc.k8sName, tc.bootstrap, tc.disableJuju, err)
		} else if !tc.valid && err == nil {
			t.Errorf("names %q and %q (bootstrap %v, disableJuju %v): expected an error", tc.lxdName, tc.k8sName, tc.bootstrap, tc.disableJuju)
		}
	}
}

func TestMetalLBIPRangeValidator(t *testing.T) {
	system := system.NewMockSystem()

	tests := []struct {
		configured string
		override   string
		addons     []string
		valid      bool
	}{
		{"", "", nil, true},
		{"10.64.140.43-10.64.140.49", "", nil, true},
		{"192.168.1.0/28", "", nil, true},
		{"10.64.140.43-10.64.140.49,192.168.1.0/28", "", nil, true},
		{"fd00::10-fd00::20", "", nil, true},
		{"fd00::/120", "", nil, true},
		{"10.64.140.43", "", nil, false},
		{"10.64.140.49-10.64.140.43", "", nil, false},
		{"10.64.140.43-fd00::20", "", nil, false},
		{"10.64.140.43-10.64.140.300", "", nil, false},
		{"10.64.140.43-10.64.140.49,", "", nil, false},
		{"auto", "", nil, false},
		// The override is what gets used, so it's what gets checked.
		{"auto", "10.0.0.1-10.0.0.9", nil, true},
		{"10.0.0.1-10.0.0.9", "auto", nil, false},
		// A range in the addons list is checked too, unless the override
		// replaces it.
		{"", "", []string{"metallb:10.0.0.1-10.0.0.9"}, true},
		{"", "", []string{"metallb:auto"}, false},
		{"", "10.0.0.1-10.0.0.9", []string{"metallb:auto"}, true},
		{"", "", []string{"metallb"}, true},
	}

	for _, tc := range tests {
		cfg := &config.Config{}
		cfg.Providers.MicroK8s.Enable = true
		cfg.Providers.MicroK8s.MetalLBIPRange = tc.configured
		cfg.Overrides.MetalLBIPRange = tc.override
		cfg.Providers.MicroK8s.Addons = tc.addons

		err := NewPlan(cfg, system).validate()
		if tc.valid && err != nil {
			t.Errorf("range %q (override %q, addons %q): unexpected error: %v", tc.configured, tc.override, tc.addons, err)
		} else if !tc.valid && err == nil {
			t.Errorf("range %q (override %q, addons %q): expected an error", tc.configured, tc.override, tc.addons)
		}
	}
}

func TestMetalLBIPRangeValidatorIgnoredWithoutMicroK8s(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Overrides.MetalLBIPRange = "not a range"

	if err := NewPlan(cfg, system.NewMockSystem()).validate(); err != nil {
		t.Fatalf("unexpected error without MicroK8s: %v", err)
	}
}

func TestK8sCIDRValidator(t *testing.T) {
	system := system.NewMockSystem()

	tests := []struct {
		podCIDR     string
		serviceCIDR string
		valid       bool
	}{
		{"", "", true},
		{"10.100.0.0/16", "", true},
		{"", "10.152.184.0/24", true},
		{"10.100.0.0/16", "10.152.183.0/24", true},
		// Dual-stack: one IPv4 and one IPv6 CIDR, in either order.
		{"10.100.0.0/16,fd01::/108", "10.152.183.0/24,fd98::/108", true},
		{"fd01::/108,10.100.0.0/16", "", true},
		{"10.100.0.0", "", false},
		{"10.100.0.0/33", "", false},
		{"", "not a cidr", false},
		{"10.100.0.0/16,", "", false},
		{"10.100.0.0/16,10.101.0.0/16", "", false},
		{"10.100.0.0/16,fd01::/108,10.101.0.0/16", "", false},
		// The pod and service ranges can't overlap.
		{"10.0.0.0/8", "10.152.183.0/24", false},
		{"10.100.0.0/16,fd01::/64", "10.152.183.0/24,fd01::/108", false},
	}

	for _, tc := range tests {
		cfg := &config.Config{}
		cfg.Providers.K8s.Enable = true
		cfg.Providers.K8s.PodCIDR = tc.podCIDR
		cfg.Providers.K8s.ServiceCIDR = tc.serviceCIDR

		err := NewPlan(cfg, system).validate()
		if tc.valid && err != nil {
			t.Errorf("pod-cidr %q, service-cidr %q: unexpected error: %v", tc.podCIDR, tc.serviceCIDR, err)
		} else if !tc.valid && err == nil {
			t.Errorf("pod-cidr %q, service-cidr %q: expected an error", tc.podCIDR, tc.serviceCIDR)
		}
	}
}

func TestK8sCIDRValidatorIgnoredWithoutK8s(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.K8s.PodCIDR = "not a cidr"

	if err := NewPlan(cfg, system.NewMockSystem()).validate(); err != nil {
		t.Fatalf("unexpected error without K8s: %v", err)
	}
}

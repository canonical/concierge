package juju

import (
	"fmt"
	"os"
	"path"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/canonical/concierge/internal/config"
	"github.com/canonical/concierge/internal/providers"
	"github.com/canonical/concierge/internal/system"
	"gopkg.in/yaml.v3"
)

var fakeGoogleCreds = []byte(`auth-type: oauth2
client-email: juju-gce-1-sa@concierge.iam.gserviceaccount.com
client-id: "12345678912345"
private-key: |
  -----BEGIN PRIVATE KEY-----
  deadbeef
  -----END PRIVATE KEY-----
project-id: concierge
`)

func setupHandlerWithPreset(preset string) (*system.MockSystem, *JujuHandler, error) {
	var err error
	var cfg *config.Config
	var provider providers.Provider

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-microk8s",
		[]byte("ERROR controller concierge-microk8s not found"),
		fmt.Errorf("Test error"),
	)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-k8s",
		[]byte("ERROR controller concierge-k8s not found"),
		fmt.Errorf("Test error"),
	)

	cfg, err = config.Preset(preset)
	if err != nil {
		return nil, nil, err
	}

	switch preset {
	case "machine":
		provider = providers.NewLXD(system, cfg)
	case "microk8s":
		provider = providers.NewMicroK8s(system, cfg)
	case "k8s":
		provider = providers.NewK8s(system, cfg)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	return system, handler, nil
}

// googleUUID is the UUID that the mocked Google controllers report.
const googleUUID = "6a1b2c3d-0000-4000-8000-000000000001"

// showControllerJSON returns `juju show-controller --format json` output for a
// controller on the given cloud with the given UUID.
func showControllerJSON(name, cloud, uuid string) []byte {
	return fmt.Appendf(nil, `{%q:{"details":{"cloud":%q,"uuid":%q}}}`, name, cloud, uuid)
}

func setupHandlerWithGoogleProvider() (*system.MockSystem, *JujuHandler, error) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	// Record that concierge bootstrapped this controller, so restore destroys it.
	cfg.BootstrappedControllers = map[string]config.BootstrappedController{
		"concierge-google": {Cloud: "google", UUID: googleUUID},
	}

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)
	// An existing concierge-google controller is found on the google cloud, so
	// prepare skips the bootstrap (the show-controller calls both succeed).
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-google --format json",
		showControllerJSON("concierge-google", "google", googleUUID),
		nil,
	)

	provider := providers.NewProvider("google", system, cfg)

	err := provider.Prepare()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to prepare google provider: %w", err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	return system, handler, nil
}

func TestJujuHandlerCommandsPresets(t *testing.T) {
	type test struct {
		preset           string
		expectedCommands []string
		expectedDirs     []string
	}

	tests := []test{
		{
			preset: "machine",
			expectedCommands: []string{
				"snap install juju",
				"sudo -u test-user juju version",
				"sudo -u test-user juju show-controller concierge-lxd",
				"sudo -u test-user -g lxd juju bootstrap localhost concierge-lxd --verbose --model-default automatically-retry-hooks=false --model-default test-mode=true",
				"sudo -u test-user juju show-controller concierge-lxd --format json",
				"sudo -u test-user juju add-model -c concierge-lxd testing",
				fmt.Sprintf("sudo -u test-user juju set-model-constraints -m concierge-lxd:testing arch=%s", goArchToJujuArch(runtime.GOARCH)),
			},
			expectedDirs: []string{path.Join(os.TempDir(), ".local/share/juju")},
		},
		{
			preset: "microk8s",
			expectedCommands: []string{
				"snap install juju",
				"sudo -u test-user juju version",
				"sudo -u test-user juju show-controller concierge-microk8s",
				"sudo -u test-user -g snap_microk8s juju bootstrap microk8s concierge-microk8s --verbose --model-default automatically-retry-hooks=false --model-default test-mode=true --config bootstrap-timeout=1800",
				"sudo -u test-user juju show-controller concierge-microk8s --format json",
				"sudo -u test-user juju add-model -c concierge-microk8s testing",
				fmt.Sprintf("sudo -u test-user juju set-model-constraints -m concierge-microk8s:testing arch=%s", goArchToJujuArch(runtime.GOARCH)),
			},
			expectedDirs: []string{path.Join(os.TempDir(), ".local/share/juju")},
		},
		{
			preset: "k8s",
			expectedCommands: []string{
				"snap install juju",
				"sudo -u test-user juju version",
				"sudo -u test-user juju show-controller concierge-k8s",
				"sudo -u test-user juju bootstrap k8s concierge-k8s --verbose --model-default automatically-retry-hooks=false --model-default test-mode=true --bootstrap-constraints root-disk=2G --config bootstrap-timeout=1800",
				"sudo -u test-user juju show-controller concierge-k8s --format json",
				"sudo -u test-user juju add-model -c concierge-k8s testing",
				fmt.Sprintf("sudo -u test-user juju set-model-constraints -m concierge-k8s:testing arch=%s", goArchToJujuArch(runtime.GOARCH)),
			},
			expectedDirs: []string{path.Join(os.TempDir(), ".local/share/juju")},
		},
	}

	for _, tc := range tests {
		system, handler, err := setupHandlerWithPreset(tc.preset)
		if err != nil {
			t.Fatal(err.Error())
		}

		err = handler.Prepare()
		if err != nil {
			t.Fatal(err.Error())
		}

		if !slices.Equal(tc.expectedCommands, system.ExecutedCommands) {
			t.Fatalf("expected: %v, got: %v", tc.expectedCommands, system.ExecutedCommands)
		}
		if !slices.Equal(tc.expectedDirs, system.CreatedDirectories) {
			t.Fatalf("expected: %v, got: %v", tc.expectedDirs, system.CreatedDirectories)
		}
		if len(system.CreatedFiles) > 0 {
			t.Fatalf("expected no files to be created, got: %v", system.CreatedFiles)
		}
	}
}

// mockProvider is a minimal Provider implementation for testing credential merging.
type mockProvider struct {
	name           string
	cloudName      string
	controllerName string
	credentials    map[string]any
}

func (m *mockProvider) Prepare() error                          { return nil }
func (m *mockProvider) Restore() error                          { return nil }
func (m *mockProvider) Name() string                            { return m.name }
func (m *mockProvider) Bootstrap() bool                         { return false }
func (m *mockProvider) CloudName() string                       { return m.cloudName }
func (m *mockProvider) GroupName() string                       { return "" }
func (m *mockProvider) Credentials() map[string]any             { return m.credentials }
func (m *mockProvider) ModelDefaults() map[string]string        { return nil }
func (m *mockProvider) BootstrapConstraints() map[string]string { return nil }
func (m *mockProvider) ControllerName() string {
	if m.controllerName != "" {
		return m.controllerName
	}
	return "concierge-" + m.name
}

func TestJujuHandlerWithCredentialedProvider(t *testing.T) {
	expectedCredsFileContent := []byte(`credentials:
    google:
        concierge:
            auth-type: oauth2
            client-email: juju-gce-1-sa@concierge.iam.gserviceaccount.com
            client-id: "12345678912345"
            private-key: |
                -----BEGIN PRIVATE KEY-----
                deadbeef
                -----END PRIVATE KEY-----
            project-id: concierge
`)

	system, handler, err := setupHandlerWithGoogleProvider()
	if err != nil {
		t.Fatal(err.Error())
	}

	err = handler.Prepare()
	if err != nil {
		t.Fatal(err.Error())
	}

	expectedFiles := map[string]string{path.Join(os.TempDir(), ".local", "share", "juju", "credentials.yaml"): string(expectedCredsFileContent)}

	if !reflect.DeepEqual(expectedFiles, system.CreatedFiles) {
		t.Fatalf("expected: %v, got: %v", expectedFiles, system.CreatedFiles)
	}
}

func TestJujuHandlerMergesMultipleCredentialedProviders(t *testing.T) {
	cfg := &config.Config{}

	sys := system.NewMockSystem()

	providerA := &mockProvider{
		name:      "cloud-a",
		cloudName: "cloud-a",
		credentials: map[string]any{
			"auth-type": "userpass",
			"username":  "alice",
			"password":  "secret-a",
		},
	}
	providerB := &mockProvider{
		name:      "cloud-b",
		cloudName: "cloud-b",
		credentials: map[string]any{
			"auth-type": "userpass",
			"username":  "bob",
			"password":  "secret-b",
		},
	}

	handler := NewJujuHandler(cfg, sys, []providers.Provider{providerA, providerB})

	err := handler.Prepare()
	if err != nil {
		t.Fatal(err.Error())
	}

	credsFile := path.Join(os.TempDir(), ".local", "share", "juju", "credentials.yaml")
	content, ok := sys.CreatedFiles[credsFile]
	if !ok {
		t.Fatal("credentials.yaml was not created")
	}

	// Parse the written YAML and verify both clouds are present.
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatalf("failed to parse credentials.yaml: %v", err)
	}

	credMap, ok := parsed["credentials"].(map[string]any)
	if !ok {
		t.Fatal("missing or invalid top-level 'credentials' key")
	}

	if len(credMap) != 2 {
		t.Fatalf("expected 2 clouds in credentials, got %d: %v", len(credMap), credMap)
	}

	for _, cloud := range []string{"cloud-a", "cloud-b"} {
		entry, ok := credMap[cloud]
		if !ok {
			t.Fatalf("credentials for %q missing — merge overwrote earlier entries", cloud)
		}
		cloudMap, ok := entry.(map[string]any)
		if !ok {
			t.Fatalf("credentials for %q is not a map", cloud)
		}
		if _, ok := cloudMap["concierge"]; !ok {
			t.Fatalf("credentials for %q missing 'concierge' key", cloud)
		}
	}
}

func TestJujuRestoreNoKillController(t *testing.T) {
	system, handler, err := setupHandlerWithPreset("machine")
	if err != nil {
		t.Fatal(err.Error())
	}

	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedRemovedPaths := []string{path.Join(os.TempDir(), ".local", "share", "juju")}
	expectedCommands := []string{"snap remove juju --purge"}

	if !slices.Equal(expectedRemovedPaths, system.RemovedPaths) {
		t.Fatalf("expected: %v, got: %v", expectedRemovedPaths, system.RemovedPaths)
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestJujuRestoreKillController(t *testing.T) {
	system, handler, err := setupHandlerWithGoogleProvider()
	if err != nil {
		t.Fatal(err.Error())
	}

	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedRemovedPaths := []string{path.Join(os.TempDir(), ".local", "share", "juju")}
	expectedCommands := []string{
		"sudo -u test-user juju show-controller concierge-google",
		"sudo -u test-user juju show-controller concierge-google --format json",
		"sudo -u test-user juju kill-controller --verbose --no-prompt concierge-google",
		"snap remove juju --purge",
	}

	if !slices.Equal(expectedRemovedPaths, system.RemovedPaths) {
		t.Fatalf("expected: %v, got: %v", expectedRemovedPaths, system.RemovedPaths)
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestJujuHandlerWithControllerName(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true
	cfg.Providers.LXD.ControllerName = "dev-mirror"

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller dev-mirror",
		[]byte("ERROR controller dev-mirror not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err != nil {
		t.Fatal(err.Error())
	}

	expectedCommands := []string{
		"snap install juju",
		"sudo -u test-user juju version",
		"sudo -u test-user juju show-controller dev-mirror",
		"sudo -u test-user -g lxd juju bootstrap localhost dev-mirror --verbose",
		"sudo -u test-user juju show-controller dev-mirror --format json",
		"sudo -u test-user juju add-model -c dev-mirror testing",
		fmt.Sprintf("sudo -u test-user juju set-model-constraints -m dev-mirror:testing arch=%s", goArchToJujuArch(runtime.GOARCH)),
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestJujuRestoreKillNamedController(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	cfg.Providers.Google.ControllerName = "gce-dev"
	cfg.BootstrappedControllers = map[string]config.BootstrappedController{
		"gce-dev": {Cloud: "google", UUID: googleUUID},
	}

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller gce-dev --format json",
		showControllerJSON("gce-dev", "google", googleUUID),
		nil,
	)

	provider := providers.NewProvider("google", system, cfg)
	if err := provider.Prepare(); err != nil {
		t.Fatal(err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedCommands := []string{
		"sudo -u test-user juju show-controller gce-dev",
		"sudo -u test-user juju show-controller gce-dev --format json",
		"sudo -u test-user juju kill-controller --verbose --no-prompt gce-dev",
		"snap remove juju --purge",
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuPrepareDoesNotRecordNonBootstrappedProvider ensures a provider with
// bootstrap: false is never recorded, so restore (which only acts on the
// record) can't destroy a controller on its behalf, even one sharing its name.
func TestJujuPrepareDoesNotRecordNonBootstrappedProvider(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = false
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	cfg.Providers.Google.ControllerName = "dev-mirror"

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)

	provider := providers.NewProvider("google", system, cfg)
	if err := provider.Prepare(); err != nil {
		t.Fatal(err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Prepare(); err != nil {
		t.Fatal(err)
	}

	if len(cfg.BootstrappedControllers) != 0 {
		t.Fatalf("expected nothing recorded for a non-bootstrapped provider, got: %v", cfg.BootstrappedControllers)
	}
	for _, c := range system.ExecutedCommands {
		if strings.Contains(c, "juju bootstrap") || strings.Contains(c, "show-controller") || strings.Contains(c, "juju version") {
			t.Fatalf("expected no bootstrap for a non-bootstrapped provider, commands: %v", system.ExecutedCommands)
		}
	}
}

// TestJujuCreatesClientSSHKeyBeforeBootstrapping ensures that one Juju command
// has finished, so that the client's SSH key pair exists, before the providers
// are bootstrapped in parallel.
func TestJujuCreatesClientSSHKeyBeforeBootstrapping(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true
	cfg.Providers.K8s.Enable = true
	cfg.Providers.K8s.Bootstrap = true

	system := system.NewMockSystem()
	for _, name := range []string{"concierge-lxd", "concierge-k8s"} {
		system.MockCommandReturn(
			"sudo -u test-user juju show-controller "+name,
			[]byte("ERROR controller "+name+" not found"),
			fmt.Errorf("Test error"),
		)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{
		providers.NewLXD(system, cfg),
		providers.NewK8s(system, cfg),
	})
	if err := handler.Prepare(); err != nil {
		t.Fatal(err)
	}

	var jujuCommands []string
	for _, c := range system.ExecutedCommands {
		if strings.Contains(c, " juju ") {
			jujuCommands = append(jujuCommands, c)
		}
	}

	const version = "sudo -u test-user juju version"
	if len(jujuCommands) == 0 || jujuCommands[0] != version {
		t.Fatalf("expected '%s' before any other juju command, got: %v", version, jujuCommands)
	}
	if slices.Contains(jujuCommands[1:], version) {
		t.Fatalf("expected '%s' to run once, got: %v", version, jujuCommands)
	}
	for _, name := range []string{"concierge-lxd", "concierge-k8s"} {
		if !slices.ContainsFunc(jujuCommands, func(c string) bool {
			return strings.Contains(c, "juju bootstrap") && strings.Contains(c, name)
		}) {
			t.Fatalf("expected a bootstrap of '%s', got: %v", name, jujuCommands)
		}
	}
}

// TestJujuDoesNotBootstrapWithoutClientSSHKey ensures no provider is
// bootstrapped when the command that creates the client's SSH key pair fails.
func TestJujuDoesNotBootstrapWithoutClientSSHKey(t *testing.T) {
	system, handler, err := setupHandlerWithPreset("machine")
	if err != nil {
		t.Fatal(err)
	}
	system.MockCommandReturn("sudo -u test-user juju version", nil, fmt.Errorf("Test error"))

	err = handler.Prepare()
	if err == nil || !strings.Contains(err.Error(), "client SSH key") {
		t.Fatalf("expected an error about the client SSH key, got: %v", err)
	}
	for _, c := range system.ExecutedCommands {
		if strings.Contains(c, "juju bootstrap") || strings.Contains(c, "show-controller") {
			t.Fatalf("expected no bootstrap, commands: %v", system.ExecutedCommands)
		}
	}
}

// TestJujuDryRunCreatesClientSSHKeyFirst ensures a dry run, which runs the
// read-only show-controller checks for real, runs `juju version` before them.
func TestJujuDryRunCreatesClientSSHKeyFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs an executable juju on PATH")
	}
	dir := t.TempDir()
	if err := os.WriteFile(path.Join(dir, "juju"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	cfg := &config.Config{DryRun: true}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true
	cfg.Providers.K8s.Enable = true
	cfg.Providers.K8s.Bootstrap = true

	mock := system.NewMockSystem()
	for _, name := range []string{"concierge-lxd", "concierge-k8s"} {
		mock.MockCommandReturn(
			"sudo -u test-user juju show-controller "+name,
			[]byte("ERROR controller "+name+" not found"),
			fmt.Errorf("Test error"),
		)
	}
	dryRun := system.NewDryRunWorker(mock)
	handler := NewJujuHandler(cfg, dryRun, []providers.Provider{
		providers.NewLXD(dryRun, cfg),
		providers.NewK8s(dryRun, cfg),
	})
	if err := handler.bootstrap(); err != nil {
		t.Fatal(err)
	}

	const version = "sudo -u test-user juju version"
	if len(mock.ExecutedCommands) == 0 || mock.ExecutedCommands[0] != version {
		t.Fatalf("expected '%s' to run before the show-controller checks, got: %v", version, mock.ExecutedCommands)
	}
}

// TestJujuDryRunWithoutJuju ensures a dry run on a machine without Juju
// doesn't fail on the command that creates the client's SSH key pair.
func TestJujuDryRunWithoutJuju(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	cfg := &config.Config{DryRun: true}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	dryRun := system.NewDryRunWorker(system.NewMockSystem())
	handler := NewJujuHandler(cfg, dryRun, []providers.Provider{providers.NewLXD(dryRun, cfg)})
	if err := handler.bootstrap(); err != nil {
		t.Fatal(err)
	}
}

// TestJujuBootstrapExistingControllerWrongCloud ensures prepare fails, rather
// than silently skipping the bootstrap, when a controller with the configured
// name already exists but is on a different cloud than the provider.
func TestJujuBootstrapExistingControllerWrongCloud(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	// A controller named concierge-lxd already exists...
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("concierge-lxd:\n  current-model: controller"),
		nil,
	)
	// ...but it is on microk8s, not LXD's localhost cloud.
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd --format json",
		[]byte(`{"concierge-lxd":{"details":{"cloud":"microk8s"}}}`),
		nil,
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	err := handler.Prepare()
	if err == nil {
		t.Fatal("expected an error when the existing controller is on a different cloud")
	}
	if !strings.Contains(err.Error(), "is on cloud") {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, c := range system.ExecutedCommands {
		if strings.Contains(c, "juju bootstrap") {
			t.Fatalf("bootstrap should not run against a mismatched cloud, commands: %v", system.ExecutedCommands)
		}
	}
}

// TestJujuBootstrapExistingControllerSameCloud ensures prepare skips the
// bootstrap, without error, when the existing controller is on the provider's
// cloud.
func TestJujuBootstrapExistingControllerSameCloud(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("concierge-lxd:\n  current-model: controller"),
		nil,
	)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd --format json",
		[]byte(`{"concierge-lxd":{"details":{"cloud":"localhost"}}}`),
		nil,
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err != nil {
		t.Fatal(err)
	}

	expectedCommands := []string{
		"snap install juju",
		"sudo -u test-user juju version",
		"sudo -u test-user juju show-controller concierge-lxd",
		"sudo -u test-user juju show-controller concierge-lxd --format json",
	}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuRestoreSkipsUnrecordedController ensures restore does not destroy a
// controller that concierge did not record bootstrapping, even when the
// provider is bootstrapped and credentialed. This is the case where prepare
// found a pre-existing controller (the user's) and skipped the bootstrap.
func TestJujuRestoreSkipsUnrecordedController(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	cfg.Providers.Google.ControllerName = "prod"
	// No BootstrappedControllers recorded: concierge never bootstrapped it.

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)

	provider := providers.NewProvider("google", system, cfg)
	if err := provider.Prepare(); err != nil {
		t.Fatal(err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	// The controller is left in place: no show-controller or kill-controller.
	expectedCommands := []string{"snap remove juju --purge"}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuRestoreKillsUnrecordedDefaultController ensures restore still
// destroys a default-named controller on a cloud that isn't local when it is
// missing from the record, as happens when it was bootstrapped by a version of
// concierge from before the record existed.
func TestJujuRestoreKillsUnrecordedDefaultController(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true
	// No BootstrappedControllers: the runtime config predates the record.

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-google --format json",
		showControllerJSON("concierge-google", "google", googleUUID), nil,
	)

	google := providers.NewProvider("google", system, cfg)
	if err := google.Prepare(); err != nil {
		t.Fatal(err)
	}
	lxd := providers.NewLXD(system, cfg)

	handler := NewJujuHandler(cfg, system, []providers.Provider{google, lxd})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	// The LXD controller is on a local cloud, so it is never contacted.
	expectedCommands := []string{
		"sudo -u test-user juju show-controller concierge-google",
		"sudo -u test-user juju show-controller concierge-google --format json",
		"sudo -u test-user juju kill-controller --verbose --no-prompt concierge-google",
		"snap remove juju --purge",
	}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuRestoreUnrecordedDefaultControllerChecksCloud ensures the fallback
// for an unrecorded default-named controller still leaves it in place when it
// is on a different cloud to the provider's.
func TestJujuRestoreUnrecordedDefaultControllerChecksCloud(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-google --format json",
		showControllerJSON("concierge-google", "aws", googleUUID), nil,
	)

	provider := providers.NewProvider("google", system, cfg)
	if err := provider.Prepare(); err != nil {
		t.Fatal(err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedCommands := []string{
		"sudo -u test-user juju show-controller concierge-google",
		"sudo -u test-user juju show-controller concierge-google --format json",
		"snap remove juju --purge",
	}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuRestoreKillsRenamedController ensures restore destroys a controller
// recorded by an earlier prepare whose name is no longer used by any configured
// provider (the controller-name was changed between prepares).
func TestJujuRestoreKillsRenamedController(t *testing.T) {
	const oldUUID = "6a1b2c3d-0000-4000-8000-000000000002"

	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	cfg.Providers.Google.ControllerName = "gce-dev"
	// The current controller plus one from an earlier prepare under the old
	// default name, carried forward into the runtime config.
	cfg.BootstrappedControllers = map[string]config.BootstrappedController{
		"gce-dev":          {Cloud: "google", UUID: googleUUID},
		"concierge-google": {Cloud: "google", UUID: oldUUID},
	}

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller gce-dev --format json",
		showControllerJSON("gce-dev", "google", googleUUID), nil,
	)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-google --format json",
		showControllerJSON("concierge-google", "google", oldUUID), nil,
	)

	provider := providers.NewProvider("google", system, cfg)
	if err := provider.Prepare(); err != nil {
		t.Fatal(err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedCommands := []string{
		"sudo -u test-user juju show-controller concierge-google",
		"sudo -u test-user juju show-controller concierge-google --format json",
		"sudo -u test-user juju kill-controller --verbose --no-prompt concierge-google",
		"sudo -u test-user juju show-controller gce-dev",
		"sudo -u test-user juju show-controller gce-dev --format json",
		"sudo -u test-user juju kill-controller --verbose --no-prompt gce-dev",
		"snap remove juju --purge",
	}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuRestoreSkipsLocalCloudControllers ensures restore never contacts a
// recorded controller on a local cloud. Restoring the provider has already
// removed it, so contacting it would only hang until the connection times out.
func TestJujuRestoreSkipsLocalCloudControllers(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true
	cfg.Providers.LXD.ControllerName = "dev-mirror"
	// A rename on LXD: the old default controller and the new one are both
	// recorded, along with controllers on the other local clouds.
	cfg.BootstrappedControllers = map[string]config.BootstrappedController{
		"concierge-lxd":      {Cloud: "localhost", UUID: googleUUID},
		"dev-mirror":         {Cloud: "localhost", UUID: googleUUID},
		"concierge-microk8s": {Cloud: "microk8s", UUID: googleUUID},
		"concierge-k8s":      {Cloud: "k8s", UUID: googleUUID},
	}

	system := system.NewMockSystem()
	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedCommands := []string{"snap remove juju --purge"}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuRestoreSkipsReusedControllerName ensures restore leaves a controller
// alone when its name was recorded by concierge but now belongs to a different
// controller (the UUID no longer matches).
func TestJujuRestoreSkipsReusedControllerName(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.Google.Enable = true
	cfg.Providers.Google.Bootstrap = true
	cfg.Providers.Google.CredentialsFile = "google.yaml"
	cfg.Providers.Google.ControllerName = "gce-dev"
	cfg.BootstrappedControllers = map[string]config.BootstrappedController{
		"gce-dev": {Cloud: "google", UUID: googleUUID},
	}

	system := system.NewMockSystem()
	system.MockFile("google.yaml", fakeGoogleCreds)
	// A gce-dev controller exists, but it isn't the one concierge recorded.
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller gce-dev --format json",
		showControllerJSON("gce-dev", "google", "6a1b2c3d-0000-4000-8000-0000000000ff"), nil,
	)

	provider := providers.NewProvider("google", system, cfg)
	if err := provider.Prepare(); err != nil {
		t.Fatal(err)
	}

	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})
	if err := handler.Restore(); err != nil {
		t.Fatal(err)
	}

	expectedCommands := []string{
		"sudo -u test-user juju show-controller gce-dev",
		"sudo -u test-user juju show-controller gce-dev --format json",
		"snap remove juju --purge",
	}
	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

// TestJujuBootstrapRecordsController ensures a controller concierge bootstraps
// is recorded with its cloud and UUID, so a later restore can destroy it.
func TestJujuBootstrapRecordsController(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd --format json",
		showControllerJSON("concierge-lxd", "localhost", googleUUID), nil,
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err != nil {
		t.Fatal(err.Error())
	}

	want := config.BootstrappedController{Cloud: "localhost", UUID: googleUUID}
	if got := cfg.BootstrappedControllers["concierge-lxd"]; got != want {
		t.Fatalf("expected concierge-lxd recorded as %+v, got: %v", want, cfg.BootstrappedControllers)
	}
}

// TestJujuBootstrapDryRunDoesNotRecord ensures a dry run doesn't look up the
// controller it only pretended to bootstrap, which would log a spurious warning.
func TestJujuBootstrapDryRunDoesNotRecord(t *testing.T) {
	cfg := &config.Config{DryRun: true}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err != nil {
		t.Fatal(err.Error())
	}

	if slices.Contains(system.ExecutedCommands, "sudo -u test-user juju show-controller concierge-lxd --format json") {
		t.Fatalf("expected no controller details lookup in dry-run, got: %v", system.ExecutedCommands)
	}
	if cfg.BootstrappedControllers != nil {
		t.Fatalf("expected nothing recorded in dry-run, got: %v", cfg.BootstrappedControllers)
	}
}

// TestJujuBootstrapRecordsBeforeLaterStepsFail ensures the controller is
// recorded as soon as the bootstrap succeeds, so restore still destroys it
// when adding the model afterwards fails.
func TestJujuBootstrapRecordsBeforeLaterStepsFail(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd --format json",
		showControllerJSON("concierge-lxd", "localhost", googleUUID), nil,
	)
	system.MockCommandReturn(
		"sudo -u test-user juju add-model -c concierge-lxd testing",
		[]byte("ERROR add-model failed"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err == nil {
		t.Fatal("expected prepare to fail when add-model fails")
	}

	want := config.BootstrappedController{Cloud: "localhost", UUID: googleUUID}
	if got := cfg.BootstrappedControllers["concierge-lxd"]; got != want {
		t.Fatalf("expected concierge-lxd recorded as %+v despite the failure, got: %v", want, cfg.BootstrappedControllers)
	}
}

func TestJujuHandlerWithAgentVersion(t *testing.T) {
	cfg := &config.Config{}
	cfg.Juju.AgentVersion = "3.6.2"
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	cfg.Juju.ModelDefaults = map[string]string{
		"test-mode":                 "true",
		"automatically-retry-hooks": "false",
	}

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	err := handler.Prepare()
	if err != nil {
		t.Fatal(err.Error())
	}

	expectedCommands := []string{
		"snap install juju",
		"sudo -u test-user juju version",
		"sudo -u test-user juju show-controller concierge-lxd",
		"sudo -u test-user -g lxd juju bootstrap localhost concierge-lxd --verbose --agent-version 3.6.2 --model-default automatically-retry-hooks=false --model-default test-mode=true",
		"sudo -u test-user juju show-controller concierge-lxd --format json",
		"sudo -u test-user juju add-model -c concierge-lxd testing",
		fmt.Sprintf("sudo -u test-user juju set-model-constraints -m concierge-lxd:testing arch=%s", goArchToJujuArch(runtime.GOARCH)),
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestJujuHandlerWithExtraBootstrapArgs(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	cfg.Juju.ModelDefaults = map[string]string{
		"test-mode":                 "true",
		"automatically-retry-hooks": "false",
	}
	cfg.Juju.ExtraBootstrapArgs = "--config idle-connection-timeout=90s"

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	err := handler.Prepare()
	if err != nil {
		t.Fatal(err.Error())
	}

	expectedCommands := []string{
		"snap install juju",
		"sudo -u test-user juju version",
		"sudo -u test-user juju show-controller concierge-lxd",
		"sudo -u test-user -g lxd juju bootstrap localhost concierge-lxd --verbose --model-default automatically-retry-hooks=false --model-default test-mode=true --config idle-connection-timeout=90s",
		"sudo -u test-user juju show-controller concierge-lxd --format json",
		"sudo -u test-user juju add-model -c concierge-lxd testing",
		fmt.Sprintf("sudo -u test-user juju set-model-constraints -m concierge-lxd:testing arch=%s", goArchToJujuArch(runtime.GOARCH)),
	}

	if !slices.Equal(expectedCommands, system.ExecutedCommands) {
		t.Fatalf("expected: %v, got: %v", expectedCommands, system.ExecutedCommands)
	}
}

func TestJujuHandlerWithInvalidExtraBootstrapArgs(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true
	cfg.Juju.ExtraBootstrapArgs = `--config "unclosed`

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	err := handler.Prepare()
	if err == nil {
		t.Fatal("expected error for invalid extra-bootstrap-args")
	}
	if !strings.Contains(err.Error(), "failed to parse extra-bootstrap-args") {
		t.Fatalf("expected parse error, got: %v", err)
	}
}

func TestJujuHandlerWithRevision(t *testing.T) {
	cfg := &config.Config{}
	cfg.Juju.Channel = "3.6/stable"
	cfg.Juju.Revision = "12345"
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err != nil {
		t.Fatal(err.Error())
	}

	expected := "snap install juju --channel 3.6/stable --revision 12345"
	if !slices.Contains(system.ExecutedCommands, expected) {
		t.Fatalf("expected command %q in executed commands: %v", expected, system.ExecutedCommands)
	}
}

func TestJujuHandlerRevisionOverridesEnv(t *testing.T) {
	cfg := &config.Config{}
	cfg.Juju.Channel = "3.6/stable"
	cfg.Juju.Revision = "12345"
	cfg.Overrides.JujuRevision = "67890"
	cfg.Providers.LXD.Enable = true
	cfg.Providers.LXD.Bootstrap = true

	system := system.NewMockSystem()
	system.MockCommandReturn(
		"sudo -u test-user juju show-controller concierge-lxd",
		[]byte("ERROR controller concierge-lxd not found"),
		fmt.Errorf("Test error"),
	)

	provider := providers.NewLXD(system, cfg)
	handler := NewJujuHandler(cfg, system, []providers.Provider{provider})

	if err := handler.Prepare(); err != nil {
		t.Fatal(err.Error())
	}

	expected := "snap install juju --channel 3.6/stable --revision 67890"
	if !slices.Contains(system.ExecutedCommands, expected) {
		t.Fatalf("expected command %q in executed commands: %v", expected, system.ExecutedCommands)
	}
}

func TestGoArchToJujuArch(t *testing.T) {
	tests := []struct {
		goarch   string
		expected string
	}{
		{"amd64", "amd64"},
		{"arm64", "arm64"},
		{"ppc64le", "ppc64el"}, // Go uses ppc64le, Juju/Debian use ppc64el
		{"s390x", "s390x"},
		{"riscv64", "riscv64"},
		{"arm", "arm"},
		{"386", "386"},
	}

	for _, tc := range tests {
		result := goArchToJujuArch(tc.goarch)
		if result != tc.expected {
			t.Errorf("goArchToJujuArch(%s) = %s, expected %s", tc.goarch, result, tc.expected)
		}
	}
}

func TestJujuInstallSkipSnapRefresh(t *testing.T) {
	cfg := &config.Config{}
	cfg.Juju.Channel = "3.6/stable"
	cfg.Overrides.SkipSnapRefresh = true

	system := system.NewMockSystem()
	system.MockSnapStoreLookup("juju", "3.6/stable", false, true)
	system.StoreLookups = nil // ignore lookups made while setting up

	handler := NewJujuHandler(cfg, system, nil)
	if err := handler.install(); err != nil {
		t.Fatal(err)
	}

	// Juju is already on the requested channel, so it isn't refreshed or looked up.
	if len(system.ExecutedCommands) != 0 {
		t.Fatalf("expected no commands, got: %v", system.ExecutedCommands)
	}
	if len(system.StoreLookups) != 0 {
		t.Fatalf("expected no snap store lookups, got: %v", system.StoreLookups)
	}
}

package juju

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/canonical/concierge/internal/config"
	"github.com/canonical/concierge/internal/packages"
	"github.com/canonical/concierge/internal/providers"
	"github.com/canonical/concierge/internal/securitylog"
	"github.com/canonical/concierge/internal/system"
	"github.com/canonical/x-go/strutil/shlex"
	"github.com/sethvargo/go-retry"
	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"
)

// NewJujuHandler constructs a new JujuHandler instance.
func NewJujuHandler(config *config.Config, r system.Worker, providers []providers.Provider) *JujuHandler {
	var channel string
	if config.Overrides.JujuChannel != "" {
		channel = config.Overrides.JujuChannel
	} else {
		channel = config.Juju.Channel
	}

	var revision string
	if config.Overrides.JujuRevision != "" {
		revision = config.Overrides.JujuRevision
	} else {
		revision = config.Juju.Revision
	}

	return &JujuHandler{
		channel:              channel,
		revision:             revision,
		agentVersion:         config.Juju.AgentVersion,
		bootstrapConstraints: config.Juju.BootstrapConstraints,
		modelDefaults:        config.Juju.ModelDefaults,
		extraBootstrapArgs:   config.Juju.ExtraBootstrapArgs,
		providers:            providers,
		system:               r,
		snaps:                []*system.Snap{{Name: "juju", Channel: channel, Revision: revision}},
		skipSnapRefresh:      config.Overrides.SkipSnapRefresh,
		config:               config,
	}
}

// JujuHandler represents a Juju installation on the system.
type JujuHandler struct {
	channel              string
	revision             string
	agentVersion         string
	bootstrapConstraints map[string]string
	modelDefaults        map[string]string
	extraBootstrapArgs   string
	providers            []providers.Provider
	system               system.Worker
	snaps                []*system.Snap
	skipSnapRefresh      bool

	// config is held so that controllers concierge bootstraps can be recorded
	// in the runtime configuration, and read back during restore. controllersMu
	// guards writes to config.BootstrappedControllers, which happen
	// concurrently as providers are bootstrapped in parallel.
	config        *config.Config
	controllersMu sync.Mutex
}

// Prepare bootstraps Juju on the configured providers.
func (j *JujuHandler) Prepare() error {
	err := j.install()
	if err != nil {
		return fmt.Errorf("failed to install Juju: %w", err)
	}

	dir := path.Join(".local", "share", "juju")

	err = system.MkHomeSubdirectory(j.system, dir)
	if err != nil {
		return fmt.Errorf("failed to create directory '%s': %w", dir, err)
	}

	err = j.writeCredentials()
	if err != nil {
		return fmt.Errorf("failed to write juju credentials file: %w", err)
	}

	err = j.bootstrap()
	if err != nil {
		return fmt.Errorf("failed to bootstrap Juju controller: %w", err)
	}

	return nil
}

// Restore uninstalls Juju from the system.
func (j *JujuHandler) Restore() error {
	// Destroy the controllers that concierge recorded bootstrapping. The record
	// includes controllers from earlier prepares under a different name, and
	// never includes a controller that concierge found already running. Sorted
	// so that restore destroys them in a predictable order.
	controllers := j.controllersToDestroy()
	for _, name := range slices.Sorted(maps.Keys(controllers)) {
		if err := j.destroyController(name, controllers[name]); err != nil {
			return err
		}
	}

	err := j.system.RemovePath(path.Join(j.system.User().HomeDir, ".local", "share", "juju"))
	if err != nil {
		return fmt.Errorf("failed to remove '.local/share/juju' subdirectory from user's home directory: %w", err)
	}

	snapHandler := packages.NewSnapHandler(j.system, j.snaps, false)

	err = snapHandler.Restore()
	if err != nil {
		return err
	}

	slog.Info("Restored Juju")

	return nil
}

// install ensures that Juju is installed.
func (j *JujuHandler) install() error {
	snapHandler := packages.NewSnapHandler(j.system, j.snaps, j.skipSnapRefresh)

	err := snapHandler.Prepare()
	if err != nil {
		return err
	}

	return nil
}

// writeCredentials iterates over any provided cloud credentials and authors Juju's
// credentials.yaml
func (j *JujuHandler) writeCredentials() error {
	credMap := map[string]any{}
	credentials := map[string]any{"credentials": credMap}
	addedCredentials := false

	// Iterate over the providers
	for _, p := range j.providers {
		// If the provider doesn't specify any credentials, move on to the next.
		if p.Credentials() == nil {
			continue
		}

		// Set the credentials for the provider, under the credential name "concierge".
		credMap[p.CloudName()] = map[string]any{
			"concierge": p.Credentials(),
		}
		addedCredentials = true
	}

	// Don't write the file if there are no credentials to add
	if !addedCredentials {
		return nil
	}

	// Marshall the credentials map and write it to the credentials.yaml file.
	content, err := yaml.Marshal(credentials)
	if err != nil {
		return fmt.Errorf("failed to marshal juju credentials to yaml: %w", err)
	}

	credentialsPath := path.Join(".local", "share", "juju", "credentials.yaml")
	err = system.WriteHomeDirFile(j.system, credentialsPath, content)
	if err != nil {
		return fmt.Errorf("failed to write credentials.yaml: %w", err)
	}

	// Record that cloud credentials were written. The credential contents are
	// deliberately not included in the event.
	securitylog.Emit(securitylog.EventAuthzAdmin, securitylog.UserID()+",write_credentials",
		"wrote Juju cloud credentials file",
		"path", path.Join(j.system.User().HomeDir, credentialsPath), "clouds", len(credMap))

	return nil
}

// bootstrap iterates over the set of configured providers, and bootstraps each of
// them in parallel with a unique controller name.
func (j *JujuHandler) bootstrap() error {
	if slices.ContainsFunc(j.providers, providers.Provider.Bootstrap) {
		if err := j.createClientSSHKey(); err != nil {
			return err
		}
	}

	var eg errgroup.Group

	for _, provider := range j.providers {
		eg.Go(func() error { return j.bootstrapProvider(provider) })
	}

	if err := eg.Wait(); err != nil {
		return err
	}

	return nil
}

// createClientSSHKey makes Juju create the client's SSH key pair, if there
// isn't one yet. Any Juju command creates the pair when it is missing, and two
// Juju 4 commands that do so at the same time can leave a private key that
// doesn't match the public key, which breaks bootstrapping on machine clouds.
func (j *JujuHandler) createClientSSHKey() error {
	cmd := system.NewCommandAs(j.system.User().Username, "", "juju", []string{"version"})
	// A dry run still runs the read-only show-controller checks in parallel,
	// which can create the pair too, so it must run this first as well.
	cmd.ReadOnly = true
	if _, err := j.system.Run(cmd); err != nil {
		if errors.Is(err, system.ErrNotInstalled) {
			return nil
		}
		return fmt.Errorf("failed to run 'juju version' to create the client SSH key: %w", err)
	}
	return nil
}

// bootstrapProvider bootstraps one specific provider.
func (j *JujuHandler) bootstrapProvider(provider providers.Provider) error {
	if !provider.Bootstrap() {
		return nil
	}

	controllerName := provider.ControllerName()

	bootstrapped, err := j.checkBootstrapped(controllerName)
	if err != nil {
		return fmt.Errorf("error checking bootstrap status for provider '%s'", provider.Name())
	}

	if bootstrapped {
		// A controller with this name already exists. Confirm it is on the
		// cloud this provider expects before skipping the bootstrap: with a
		// user-chosen name, the existing controller could belong to a
		// different cloud (or to the user), in which case skipping would
		// leave this provider with no controller and no error.
		details, err := j.controllerDetails(controllerName)
		if err != nil {
			return fmt.Errorf("failed to read details of existing controller '%s': %w", controllerName, err)
		}
		if details.Cloud != provider.CloudName() {
			return fmt.Errorf(
				"existing controller '%s' is on cloud '%s', but provider '%s' uses cloud '%s'; set a different controller-name",
				controllerName, details.Cloud, provider.Name(), provider.CloudName(),
			)
		}

		slog.Info("Previous Juju controller found", "provider", provider.Name(), "controller", controllerName)
		return nil
	}

	slog.Info("Bootstrapping Juju", "provider", provider.Name(), "controller", controllerName)

	bootstrapArgs := []string{
		"bootstrap",
		provider.CloudName(),
		controllerName,
		"--verbose",
	}

	// Add agent version if specified.
	if j.agentVersion != "" {
		bootstrapArgs = append(bootstrapArgs, "--agent-version", j.agentVersion)
	}

	// Combine the global and provider-local model-defaults and bootstrap-constraints.
	modelDefaults := config.MergeMaps(j.modelDefaults, provider.ModelDefaults())
	bootstrapConstraints := config.MergeMaps(j.bootstrapConstraints, provider.BootstrapConstraints())

	// Iterate over the model-defaults and append them to the bootstrapArgs
	for _, k := range sortedKeys(modelDefaults) {
		bootstrapArgs = append(bootstrapArgs, "--model-default", fmt.Sprintf("%s=%s", k, modelDefaults[k]))
	}

	// Iterate over the bootstrap-constraints and append them to the bootstrapArgs
	for _, k := range sortedKeys(bootstrapConstraints) {
		bootstrapArgs = append(bootstrapArgs, "--bootstrap-constraints", fmt.Sprintf("%s=%s", k, bootstrapConstraints[k]))
	}

	if len(j.extraBootstrapArgs) > 0 {
		extraArgs, err := shlex.Split(j.extraBootstrapArgs)
		if err != nil {
			return fmt.Errorf("failed to parse extra-bootstrap-args: %w", err)
		}
		bootstrapArgs = append(bootstrapArgs, extraArgs...)
	}

	user := j.system.User().Username

	cmd := system.NewCommandAs(user, provider.GroupName(), "juju", bootstrapArgs)
	// `juju bootstrap` can take 10+ minutes per attempt to fail on a slow
	// runner (controller pod takes time to expose its API), so a 5-minute
	// retry budget elapses inside the first attempt and we never retry.
	// Use a 30-minute budget so a transient failure gets a real second go.
	_, err = system.RunWithRetries(j.system, cmd, 30*time.Minute)
	if err != nil {
		return err
	}

	// Record the controller as soon as it exists, so that restore still
	// destroys it if one of the steps below fails.
	j.recordBootstrappedController(controllerName, provider.CloudName())

	cmd = system.NewCommandAs(user, "", "juju", []string{"add-model", "-c", controllerName, "testing"})
	_, err = j.system.Run(cmd)
	if err != nil {
		return err
	}

	// Set the architecture constraint for the testing model to match the runtime architecture.
	modelName := fmt.Sprintf("%s:testing", controllerName)
	cmd = system.NewCommandAs(user, "", "juju", []string{"set-model-constraints", "-m", modelName, fmt.Sprintf("arch=%s", goArchToJujuArch(runtime.GOARCH))})
	_, err = j.system.Run(cmd)
	if err != nil {
		return err
	}

	slog.Info("Bootstrapped Juju", "provider", provider.Name(), "controller", controllerName)
	return nil
}

// recordBootstrappedController records that concierge bootstrapped the named
// controller on the given cloud, so that restore destroys it (and only it). It
// also records the controller's UUID, which restore checks before destroying it.
func (j *JujuHandler) recordBootstrappedController(controllerName, cloud string) {
	// In dry-run mode nothing was bootstrapped and the runtime config is not
	// written, so there is no controller to read the UUID of or to record.
	if j.config.DryRun {
		return
	}

	record := config.BootstrappedController{Cloud: cloud}

	details, err := j.controllerDetails(controllerName)
	if err != nil {
		slog.Warn("Could not read the UUID of the new controller; restore will identify it by name and cloud",
			"controller", controllerName, "error", err)
	} else {
		record.UUID = details.UUID
	}

	j.controllersMu.Lock()
	defer j.controllersMu.Unlock()

	if j.config.BootstrappedControllers == nil {
		j.config.BootstrappedControllers = map[string]config.BootstrappedController{}
	}
	j.config.BootstrappedControllers[controllerName] = record
}

// controllersToDestroy returns the recorded controllers, plus the default-named
// controller of each bootstrapped provider on a cloud that isn't local, when it
// is missing from the record. Versions of concierge before the record existed
// destroyed those controllers on restore, so this keeps a controller that one
// of them bootstrapped from being left running (and, on a paid cloud, costing
// money) after concierge is upgraded between prepare and restore. It has no
// UUID, so destroyController only checks its cloud.
func (j *JujuHandler) controllersToDestroy() map[string]config.BootstrappedController {
	controllers := maps.Clone(j.config.BootstrappedControllers)
	if controllers == nil {
		controllers = map[string]config.BootstrappedController{}
	}

	for _, p := range j.providers {
		name := providers.DefaultControllerName(p.Name())
		if !p.Bootstrap() || p.ControllerName() != name || providers.IsLocalCloud(p.CloudName()) {
			continue
		}
		if _, ok := controllers[name]; ok {
			continue
		}

		slog.Debug("Including unrecorded controller with the default name", "controller", name, "cloud", p.CloudName())
		controllers[name] = config.BootstrappedController{Cloud: p.CloudName()}
	}

	return controllers
}

// destroyController runs kill-controller for a controller that concierge
// recorded bootstrapping, provided it is still that controller.
func (j *JujuHandler) destroyController(controllerName string, record config.BootstrappedController) error {
	// Controllers on local clouds run on this machine, and restoring their
	// provider (which happens before Juju is restored) has already removed
	// them. Contacting one would only wait for a connection that can't succeed.
	if providers.IsLocalCloud(record.Cloud) {
		slog.Debug("Skipping controller on a local cloud", "controller", controllerName, "cloud", record.Cloud)
		return nil
	}

	bootstrapped, err := j.checkBootstrapped(controllerName)
	if err != nil {
		return fmt.Errorf("error checking bootstrap status for controller '%s'", controllerName)
	}

	if !bootstrapped {
		slog.Info("No Juju controller found", "controller", controllerName, "cloud", record.Cloud)
		return nil
	}

	// The name may have been reused, since concierge recorded it, for a
	// controller that concierge didn't create. Leave that one alone.
	details, err := j.controllerDetails(controllerName)
	if err != nil {
		return fmt.Errorf("failed to read details of controller '%s': %w", controllerName, err)
	}
	if details.Cloud != record.Cloud || (record.UUID != "" && details.UUID != record.UUID) {
		slog.Warn("Controller is not the one concierge bootstrapped, leaving in place",
			"controller", controllerName, "cloud", details.Cloud, "uuid", details.UUID)
		return nil
	}

	slog.Info("Destroying Juju controller", "controller", controllerName, "cloud", record.Cloud)

	killArgs := []string{"kill-controller", "--verbose", "--no-prompt", controllerName}

	cmd := system.NewCommandAs(j.system.User().Username, "", "juju", killArgs)
	if _, err := j.system.Run(cmd); err != nil {
		return fmt.Errorf("failed to destroy controller: '%s': %w", controllerName, err)
	}

	slog.Info("Destroyed Juju controller", "controller", controllerName, "cloud", record.Cloud)
	return nil
}

// controllerDetails holds the parts of `juju show-controller` output that
// concierge uses.
type controllerDetails struct {
	Cloud string `json:"cloud"`
	UUID  string `json:"uuid"`
}

// controllerDetails returns the cloud and UUID of an existing controller, read
// from `juju show-controller`.
func (j *JujuHandler) controllerDetails(controllerName string) (controllerDetails, error) {
	user := j.system.User().Username
	cmd := system.NewCommandAs(user, "", "juju", []string{"show-controller", controllerName, "--format", "json"})
	cmd.ReadOnly = true

	output, err := j.system.Run(cmd)
	if err != nil {
		return controllerDetails{}, err
	}

	// `juju show-controller` is keyed by controller name, with the cloud and
	// UUID under its details.
	var controllers map[string]struct {
		Details controllerDetails `json:"details"`
	}
	if err := json.Unmarshal(output, &controllers); err != nil {
		return controllerDetails{}, fmt.Errorf("failed to parse controller details: %w", err)
	}

	controller, ok := controllers[controllerName]
	if !ok {
		return controllerDetails{}, fmt.Errorf("controller '%s' missing from show-controller output", controllerName)
	}

	return controller.Details, nil
}

// checkBootstrapped checks whether concierge has already been bootstrapped on a given provider.
func (j *JujuHandler) checkBootstrapped(controllerName string) (bool, error) {
	user := j.system.User().Username
	cmd := system.NewCommandAs(user, "", "juju", []string{"show-controller", controllerName})
	cmd.ReadOnly = true
	cmd.ExpectedError = `controller \S+ not found`

	// Configure a back-off for retrying the assessment of controller status.
	backoff := retry.WithMaxRetries(10, retry.NewExponential(1*time.Second))

	// Run a function, with retries/backoff, to assess whether the controller exists.
	// This retry works around an issue where a given controller may not respond, causing the
	// tool to conclude that the controller doesn't exist, rather than the controller simply
	// not responding.
	return retry.DoValue(context.Background(), backoff, func(ctx context.Context) (bool, error) {
		output, err := j.system.Run(cmd)
		if err != nil {
			// If juju is not installed, the controller can't be bootstrapped.
			if errors.Is(err, system.ErrNotInstalled) {
				return false, nil
			}
			// If the error contains "controller <name> not found", it's not actually an error,
			// so don't retry the check. It's important to not check just for "not found", as
			// some intermittent errors include phrases like "pod not found", for example:
			//
			// ERROR opening API connection: ... unable to upgrade connection: pod not found ...
			controllerNotFound := "controller " + controllerName + " not found"
			if strings.Contains(string(output), controllerNotFound) {
				return false, nil
			}
			// Otherwise, retry the check for a bootstrapped controller.
			return false, retry.RetryableError(err)
		}

		return true, nil
	})
}

// sortedKeys gets an alphabetically sorted list of keys from a map.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// goArchToJujuArch translates Go's runtime.GOARCH architecture names to
// Juju/Debian architecture names. This is necessary because some architectures
// have different naming conventions between Go and Debian/Ubuntu/Juju.
func goArchToJujuArch(goarch string) string {
	switch goarch {
	case "ppc64le":
		// Go uses "ppc64le" but Juju and Debian/Ubuntu use "ppc64el"
		return "ppc64el"
	default:
		// Most architectures match directly: amd64, arm64, s390x, riscv64, etc.
		return goarch
	}
}

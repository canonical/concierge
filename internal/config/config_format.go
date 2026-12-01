package config

// Config represents concierge's configuration format.
type Config struct {
	Juju      jujuConfig     `yaml:"juju"`
	Providers providerConfig `yaml:"providers"`
	Host      hostConfig     `yaml:"host"`

	// The following are added at runtime according to CLI flags
	Overrides ConfigOverrides `yaml:"overrides"`
	Status    Status          `yaml:"status"`
	Verbose   bool            `yaml:"-"`
	Trace     bool            `yaml:"-"`
	DryRun    bool            `yaml:"-"`

	// BootstrappedControllers records the controllers that concierge has
	// bootstrapped, so that restore only destroys controllers concierge
	// created rather than ones that happened to already exist. It is recorded
	// during prepare and read back during restore. The key is the controller
	// name.
	BootstrappedControllers map[string]BootstrappedController `yaml:"bootstrapped-controllers,omitempty"`
}

// BootstrappedController records a Juju controller that concierge bootstrapped.
type BootstrappedController struct {
	// Cloud is the cloud the controller was bootstrapped on.
	Cloud string `yaml:"cloud"`
	// UUID is the controller's UUID. Restore checks it before destroying a
	// controller, in case the name has since been reused for a controller
	// that concierge didn't create. It is empty if it couldn't be read after
	// the bootstrap.
	UUID string `yaml:"uuid,omitempty"`
}

// Status represents the status of concierge on a given machine.
type Status int

const (
	Provisioning Status = iota
	Succeeded
	Failed
)

// String returns a string representation of a given concierge status.
func (s Status) String() string {
	return [...]string{"provisioning", "succeeded", "failed"}[s]
}

// jujuConfig represents the configuration for juju, including the desired version,
// and defaults/constraints for the bootstrap process.
type jujuConfig struct {
	// Optionally disable the installation of Juju
	Disable bool `yaml:"disable"`
	// The Snap Store channel from which to install Juju
	Channel string `yaml:"channel"`
	// The Snap Store revision from which to install Juju. If both Channel and
	// Revision are specified, snap will use the revision and the channel is
	// only used for tracking after install.
	Revision string `yaml:"revision"`
	// The Juju agent version to use during bootstrap
	AgentVersion string `yaml:"agent-version"`
	// The set of model-defaults to be passed to Juju during bootstrap
	ModelDefaults map[string]string `yaml:"model-defaults"`
	// The set of bootstrap constraints to be passed to Juju
	BootstrapConstraints map[string]string `yaml:"bootstrap-constraints"`
	// Additional arbitrary arguments to be appended to the bootstrap command
	ExtraBootstrapArgs string `yaml:"extra-bootstrap-args"`
}

// providerConfig represents the set of providers to be configured and bootstrapped.
type providerConfig struct {
	K8s      k8sConfig      `yaml:"k8s"`
	LXD      lxdConfig      `yaml:"lxd"`
	Google   googleConfig   `yaml:"google"`
	MicroK8s microk8sConfig `yaml:"microk8s"`
}

// lxdConfig represents how LXD should be configured on the host.
type lxdConfig struct {
	Enable               bool              `yaml:"enable"`
	Bootstrap            bool              `yaml:"bootstrap"`
	ControllerName       string            `yaml:"controller-name"`
	Channel              string            `yaml:"channel"`
	ModelDefaults        map[string]string `yaml:"model-defaults"`
	BootstrapConstraints map[string]string `yaml:"bootstrap-constraints"`
}

// googleConfig represents how Juju should be configured for Google Cloud use.
type googleConfig struct {
	Enable               bool              `yaml:"enable"`
	Bootstrap            bool              `yaml:"bootstrap"`
	ControllerName       string            `yaml:"controller-name"`
	CredentialsFile      string            `yaml:"credentials-file"`
	ModelDefaults        map[string]string `yaml:"model-defaults"`
	BootstrapConstraints map[string]string `yaml:"bootstrap-constraints"`
}

// ImageRegistryConfig represents configuration for an image registry mirror.
type ImageRegistryConfig struct {
	URL      string `yaml:"url"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// RegistryConfig describes how containerd should pull images from one
// registry: through a mirror, with pull credentials, or both.
type RegistryConfig struct {
	// Registry is the registry hostname that images are referenced by, such
	// as "docker.io" or "ghcr.io". Required.
	Registry string `yaml:"registry"`
	// Mirror is an optional endpoint URL to pull the registry's images
	// through, such as "https://mirror.example.com".
	Mirror string `yaml:"mirror,omitempty"`
	// Username and Password are optional pull credentials. They are used for
	// the mirror if one is set, otherwise for the registry itself.
	Username string `yaml:"username,omitempty"`
	Password string `yaml:"password,omitempty"`
}

// microk8sConfig represents how MicroK8s should be configured on the host.
type microk8sConfig struct {
	Enable         bool     `yaml:"enable"`
	Bootstrap      bool     `yaml:"bootstrap"`
	ControllerName string   `yaml:"controller-name"`
	Channel        string   `yaml:"channel"`
	Addons         []string `yaml:"addons"`
	// MetalLBIPRange is the IP range advertised by the MetalLB addon when it
	// is enabled without an explicit range (that is, the addons list contains
	// a bare "metallb" entry): "<start>-<end>", a CIDR, or a comma-separated
	// list of either. When empty, the example range from MicroK8s' own
	// metallb prompt is used.
	MetalLBIPRange       string              `yaml:"metallb-ip-range"`
	ImageRegistry        ImageRegistryConfig `yaml:"image-registry"`
	ImageRegistries      []RegistryConfig    `yaml:"image-registries"`
	ModelDefaults        map[string]string   `yaml:"model-defaults"`
	BootstrapConstraints map[string]string   `yaml:"bootstrap-constraints"`
}

// k8sConfig represents how K8s should be configured on the host.
type k8sConfig struct {
	Enable         bool                         `yaml:"enable"`
	Bootstrap      bool                         `yaml:"bootstrap"`
	ControllerName string                       `yaml:"controller-name"`
	Channel        string                       `yaml:"channel"`
	Features       map[string]map[string]string `yaml:"features"`
	// PodCIDR and ServiceCIDR are passed to `k8s bootstrap`, which is the
	// only time they can be set. Each is a CIDR, or an IPv4 and an IPv6 CIDR
	// separated by a comma for dual-stack. When empty, k8s's defaults are
	// used.
	PodCIDR              string              `yaml:"pod-cidr"`
	ServiceCIDR          string              `yaml:"service-cidr"`
	ImageRegistry        ImageRegistryConfig `yaml:"image-registry"`
	ImageRegistries      []RegistryConfig    `yaml:"image-registries"`
	ModelDefaults        map[string]string   `yaml:"model-defaults"`
	BootstrapConstraints map[string]string   `yaml:"bootstrap-constraints"`
}

// SnapConfig represents the configuration for a specific snap to be installed.
type SnapConfig struct {
	// Channel is the channel from which to install the snap. If omitted, the default behaviour is decided by snapd.
	Channel string `yaml:"channel"`
	// Connections is a list of snap connections to form.
	Connections []string `yaml:"connections"`
}

// RepositoryConfig represents a third-party apt repository to add to the host.
type RepositoryConfig struct {
	// PPA is a Launchpad PPA in the form "user/name". It cannot be combined with the other fields.
	PPA string `yaml:"ppa,omitempty"`
	// URL is the base URL of the repository.
	URL string `yaml:"url,omitempty"`
	// Key is an HTTPS URL to the repository's ASCII-armored signing key.
	Key string `yaml:"key,omitempty"`
	// Suite is the repository suite. If omitted, the host's release codename is used.
	Suite string `yaml:"suite,omitempty"`
	// Components is the list of repository components to enable.
	Components []string `yaml:"components,omitempty"`
}

// hostConfig is a top-level field containing addition configuration for the host being
// configured.
type hostConfig struct {
	// Repositories is a map of third-party apt repositories to add before
	// installing Packages, keyed by name.
	Repositories map[string]RepositoryConfig `yaml:"repositories"`
	// Packages is a of apt packages to be installed from the archive
	Packages []string `yaml:"packages"`
	// Snaps is a map of snaps to be installed.
	Snaps map[string]SnapConfig `yaml:"snaps"`
}

package builds

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	EnvConfig   = "LOCO_BUILD_CONFIG"
	minBuildTTL = 2 * time.Minute
)

var (
	errNoConfig    = errors.New("the build settings are missing; the loco-worker chart sets them")
	errNoNamespace = errors.New("namespace is required")
	errNoImages    = errors.New("builderImage, buildkitImage and railpackImage are required")
	// BuildKit pulls the Railpack frontend by this reference, so only a digest keeps it equal to the prepare step's image.
	errRailpackDigest = errors.New("railpackImage.tag must pin a digest")
	errNoTimeout      = errors.New("timeout must be positive")
	errNoDownload     = errors.New("downloadTimeout must be positive")
	errNoSizeLimits   = errors.New(
		"maxSourceSize, maxContextSize, maxContextFiles and maxImageSize must be positive",
	)
	errWorkspaceTooSmall = errors.New("storage.workspace must be at least maxContextSize")
	errOutTooSmall       = errors.New("storage.out must be at least maxImageSize")
	errNoStorage         = errors.New("storage.cache, storage.buildkit and storage.prepare must be positive")
	errEgressPort        = errors.New("port must be between 1 and 65535")
	errEgressDuplicate   = errors.New("duplicate entry")
)

type Image struct {
	Repository string            `json:"repository"`
	Tag        string            `json:"tag"`
	PullPolicy corev1.PullPolicy `json:"pullPolicy"`
}

func (i Image) Reference() string {
	if i.Tag == "" {
		return i.Repository
	}
	return i.Repository + ":" + i.Tag
}

type PrivateEgress struct {
	CIDR string `json:"cidr"`
	Port int32  `json:"port"`
}

type Resources struct {
	Fetch   corev1.ResourceRequirements `json:"fetch"`
	Prepare corev1.ResourceRequirements `json:"prepare"`
	Build   corev1.ResourceRequirements `json:"build"`
	Push    corev1.ResourceRequirements `json:"push"`
}

type Storage struct {
	Workspace resource.Quantity `json:"workspace"`
	Cache     resource.Quantity `json:"cache"`
	Out       resource.Quantity `json:"out"`
	Buildkit  resource.Quantity `json:"buildkit"`
	// Prepare is the Railpack step's writable home, where it installs mise.
	Prepare resource.Quantity `json:"prepare"`
}

type Config struct {
	Namespace               string              `json:"namespace"`
	PushSecretName          string              `json:"pushSecretName"`
	BuilderImage            Image               `json:"builderImage"`
	BuildkitImage           Image               `json:"buildkitImage"`
	RailpackImage           Image               `json:"railpackImage"`
	Timeout                 metav1.Duration     `json:"timeout"`
	TTLAfterFinished        metav1.Duration     `json:"ttlAfterFinished"`
	DownloadTimeout         metav1.Duration     `json:"downloadTimeout"`
	MaxSourceSize           resource.Quantity   `json:"maxSourceSize"`
	MaxContextSize          resource.Quantity   `json:"maxContextSize"`
	MaxContextFiles         int                 `json:"maxContextFiles"`
	MaxImageSize            resource.Quantity   `json:"maxImageSize"`
	InsecureRegistry        bool                `json:"insecureRegistry"`
	BuildkitdConfig         string              `json:"buildkitdConfig"`
	PrivateEgress           []PrivateEgress     `json:"privateEgress"`
	SeccompLocalhostProfile string              `json:"seccompLocalhostProfile"`
	RuntimeClassName        string              `json:"runtimeClassName"`
	NodeSelector            map[string]string   `json:"nodeSelector"`
	Tolerations             []corev1.Toleration `json:"tolerations"`
	Resources               Resources           `json:"resources"`
	Storage                 Storage             `json:"storage"`
}

func ParseConfig(raw string) (Config, error) {
	if raw == "" {
		return Config{}, fmt.Errorf("%s: %w", EnvConfig, errNoConfig)
	}
	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", EnvConfig, err)
	}
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("invalid %s: %w", EnvConfig, err)
	}
	return cfg, nil
}

func (c *Config) validate() error {
	if c.Namespace == "" {
		return errNoNamespace
	}
	for _, image := range []Image{c.BuilderImage, c.BuildkitImage, c.RailpackImage} {
		if image.Repository == "" {
			return errNoImages
		}
	}
	if !strings.Contains(c.RailpackImage.Tag, "@sha256:") {
		return errRailpackDigest
	}
	if c.Timeout.Duration <= 0 {
		return errNoTimeout
	}
	if c.DownloadTimeout.Duration <= 0 {
		return errNoDownload
	}
	if c.TTLAfterFinished.Duration < minBuildTTL {
		return fmt.Errorf("ttlAfterFinished must be at least %s so build logs can be collected", minBuildTTL)
	}
	sizes := []resource.Quantity{c.MaxSourceSize, c.MaxContextSize, c.MaxImageSize}
	for _, size := range sizes {
		if size.Sign() <= 0 {
			return errNoSizeLimits
		}
	}
	if c.MaxContextFiles <= 0 {
		return errNoSizeLimits
	}
	if c.Storage.Workspace.Cmp(c.MaxContextSize) < 0 {
		return errWorkspaceTooSmall
	}
	if c.Storage.Out.Cmp(c.MaxImageSize) < 0 {
		return errOutTooSmall
	}
	for _, size := range []resource.Quantity{c.Storage.Cache, c.Storage.Buildkit, c.Storage.Prepare} {
		if size.Sign() <= 0 {
			return errNoStorage
		}
	}
	return c.validatePrivateEgress()
}

func (c *Config) validatePrivateEgress() error {
	seen := make(map[PrivateEgress]bool, len(c.PrivateEgress))
	for i, entry := range c.PrivateEgress {
		if _, err := netip.ParsePrefix(entry.CIDR); err != nil {
			return fmt.Errorf("privateEgress[%d].cidr: %w", i, err)
		}
		if entry.Port < 1 || entry.Port > math.MaxUint16 {
			return fmt.Errorf("privateEgress[%d]: %w", i, errEgressPort)
		}
		if seen[entry] {
			return fmt.Errorf("privateEgress[%d]: %w", i, errEgressDuplicate)
		}
		seen[entry] = true
	}
	return nil
}

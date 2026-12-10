// Package config loads the user's k8scmdr settings from
// $XDG_CONFIG_HOME/k8scmdr/config.yaml (default ~/.config/k8scmdr/config.yaml).
// Environment variables override the file.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"
)

// Config is the user's settings.
type Config struct {
	// State is where cluster records and Terraform state live.
	State StateConfig `json:"state"`
	// AWSProfile is the shared-config profile for AWS calls and Terraform.
	// Empty means the SDK default chain (AWS_PROFILE and so on).
	AWSProfile string `json:"awsProfile,omitempty"`
	// Tags go on every AWS resource k8scmdr creates, under each Cluster's
	// spec.aws.tags. Values may use ${owner} and ${cluster}. Put your
	// organisation's mandatory tags here.
	Tags map[string]string `json:"tags,omitempty"`
	// RequiredTags must be set, by Tags or spec.aws.tags, before k8scmdr
	// creates anything. Use it to mirror a tagging policy or SCP.
	RequiredTags []string `json:"requiredTags,omitempty"`
	// ACME configures the Let's Encrypt wildcard certificate each cluster
	// gets once its DNS zone exists in Route53.
	ACME ACMEConfig `json:"acme,omitempty"`
	// Catalogues are where Projects are found: local directories or git
	// URLs (with an optional #ref), each holding projects/<name>/project.yaml.
	// Earlier entries win.
	Catalogues []string `json:"catalogues,omitempty"`
}

// ACMEConfig is the Let's Encrypt account.
type ACMEConfig struct {
	// Email for the ACME account. Optional.
	Email string `json:"email,omitempty"`
	// Staging uses Let's Encrypt's staging CA: untrusted certificates, but
	// no rate limits. Use it while testing.
	Staging bool `json:"staging,omitempty"`
}

// StateConfig is the S3 bucket that holds every cluster's records.
type StateConfig struct {
	Bucket string `json:"bucket"`
	Region string `json:"region"`
}

// Dir is k8scmdr's config directory.
func Dir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "k8scmdr"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "k8scmdr"), nil
}

// CacheDir is where Terraform working directories live.
func CacheDir() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "k8scmdr"), nil
}

// Load reads the config file, if any, and applies environment overrides:
// K8SCMDR_STATE_BUCKET, K8SCMDR_STATE_REGION and K8SCMDR_AWS_PROFILE.
func Load() (*Config, error) {
	var c Config
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "config.yaml")
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := yaml.UnmarshalStrict(data, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if v := os.Getenv("K8SCMDR_STATE_BUCKET"); v != "" {
		c.State.Bucket = v
	}
	if v := os.Getenv("K8SCMDR_STATE_REGION"); v != "" {
		c.State.Region = v
	}
	if v := os.Getenv("K8SCMDR_AWS_PROFILE"); v != "" {
		c.AWSProfile = v
	}
	return &c, nil
}

// RequireState returns an error explaining how to configure state, if unset.
func (c *Config) RequireState() error {
	if c.State.Bucket != "" && c.State.Region != "" {
		return nil
	}
	dir, _ := Dir()
	return fmt.Errorf("no state bucket configured. Create %s with:\n\n"+
		"  state:\n    bucket: <s3 bucket for k8scmdr state>\n    region: <its region>\n"+
		"  awsProfile: <optional AWS profile>\n"+
		"  tags: {}          # optional tags for every AWS resource, e.g. owner: ${owner}\n"+
		"  requiredTags: []  # optional keys that must be set, e.g. for an SCP\n\n"+
		"or set K8SCMDR_STATE_BUCKET and K8SCMDR_STATE_REGION", filepath.Join(dir, "config.yaml"))
}

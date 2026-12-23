package config

import (
	"fmt"
	"os"
	"path"
	"reflect"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// Default timeouts
	defaultPBSBootTimeout   = 10 * time.Minute
	defaultServiceWaitTime  = 30 * time.Second
	defaultShutdownTimeout  = 2 * time.Minute
	defaultBackupJobTimeout = 2 * time.Hour

	// defaultPBSTaskTimeout bounds how long the maintenance workflows wait for a
	// PBS prune or garbage-collection task. The first GC on a datastore that has
	// never been pruned can take hours on spinning disks.
	defaultPBSTaskTimeout = 4 * time.Hour

	// defaultPBSSyncTimeout bounds how long the offsite-sync workflow waits for the
	// PBS sync job.
	defaultPBSSyncTimeout = 3 * time.Hour

	// defaultPBSVerifyTimeout bounds how long the pbs-verify workflow waits for the
	// PBS verify job. Verifying reads every chunk of the snapshots it checks, which
	// takes hours for large ones on spinning disks.
	defaultPBSVerifyTimeout = 6 * time.Hour

	// Default backup settings
	defaultMaxAge        = 24 * time.Hour      // 24 hours default
	defaultMaxStoppedAge = 30 * 24 * time.Hour // 30 days default
	defaultBackupMode    = "snapshot"          // default backup mode
	defaultCompress      = "1"                 // default compression enabled (1 = gzip)

	// Default monitoring settings
	defaultMetricsPrefix = "pbs_automation"
	defaultJobName       = "goback"

	// Default logging settings
	defaultLogLevel  = "info"
	defaultLogFormat = "json"
	defaultLogOutput = "stdout"
)

// Config represents the complete application configuration
type Config struct {
	PBS        PBSConfig        `yaml:"pbs"`
	Proxmox    ProxmoxConfig    `yaml:"proxmox"`
	Compute    ComputeConfig    `yaml:"compute"`
	Files      FilesConfig      `yaml:"files"`
	Monitoring MonitoringConfig `yaml:"monitoring"`
	Logging    LoggingConfig    `yaml:"logging"`
}

// IPMIConfig holds IPMI connection settings
type IPMIConfig struct {
	Host     string `yaml:"host"`
	Username string `yaml:"username"`
	Password string `yaml:"password" sensitive:"true"`
}

// PBSConfig holds Proxmox Backup Server settings
type PBSConfig struct {
	// Host is the address of the Proxmox Backup Server
	Host string `yaml:"host"`

	// IPMI holds BMC connection settings for the PBS server
	IPMI IPMIConfig `yaml:"ipmi"`

	// BootTimeout is the maximum time to wait for the PBS server to become available after boot
	BootTimeout time.Duration `yaml:"boot_timeout"`

	// ServiceWaitTime is the additional time to wait for PBS services to stabilize after ping succeeds
	ServiceWaitTime time.Duration `yaml:"service_wait_time"`

	// ShutdownTimeout is the maximum time to wait for graceful shutdown
	ShutdownTimeout time.Duration `yaml:"shutdown_timeout"`

	// The remaining fields configure datastore maintenance (pruning old snapshots
	// and garbage-collecting the chunks they referenced), driven through the PBS
	// API by the pbs-maintenance workflow. They are
	// optional; those workflows fail with a clear error when a field they need is
	// missing.

	// Token is a PBS API token in "user@realm!tokenname:secret" form. It needs
	// Datastore.Modify on the datastore (both to run the prune job and to start GC),
	// and Datastore.Verify to run the verify job.
	Token string `yaml:"token" sensitive:"true"`

	// PruneJob is the ID of the PBS prune job to run. Keep the job disabled in PBS
	// so its scheduler never starts it; goback runs it at the right point in the
	// backup run instead (a manual run ignores the disable flag).
	PruneJob string `yaml:"prune_job"`

	// Datastore is the PBS datastore to garbage-collect.
	Datastore string `yaml:"datastore"`

	// TaskTimeout is the maximum time to wait for a prune or GC task to finish.
	// The task itself keeps running on PBS when the wait gives up.
	TaskTimeout time.Duration `yaml:"task_timeout"`

	// VerifyJob is the ID of the PBS verify job the pbs-verify workflow runs. Leave
	// the job without a schedule in PBS so only goback starts it.
	VerifyJob string `yaml:"verify_job"`

	// VerifyTimeout is the maximum time to wait for the verify job to finish. The task
	// itself keeps running on PBS when the wait gives up.
	VerifyTimeout time.Duration `yaml:"verify_timeout"`

	// SyncJob is the ID of the PBS sync job the offsite-sync workflow runs. Leave
	// the job without a schedule in PBS so only goback starts it.
	SyncJob string `yaml:"sync_job"`

	// SyncTimeout is the maximum time to wait for the sync job to finish. The task
	// itself keeps running on PBS when the wait gives up.
	SyncTimeout time.Duration `yaml:"sync_timeout"`

	// OffsitePruneJob is the ID of the PBS prune job for the off-site datastore, run by
	// the offsite-maintenance workflow. Keep it disabled in PBS, like PruneJob.
	OffsitePruneJob string `yaml:"offsite_prune_job"`

	// OffsiteDatastore is the PBS datastore that holds the off-site copy, which the
	// offsite-maintenance workflow garbage-collects.
	OffsiteDatastore string `yaml:"offsite_datastore"`
}

// ProxmoxConfig holds Proxmox API connection settings
type ProxmoxConfig struct {
	Host          string        `yaml:"host"`
	Token         string        `yaml:"token" sensitive:"true"`
	Storage       string        `yaml:"storage"`
	BackupTimeout time.Duration `yaml:"backup_timeout"`
}

// ComputeConfig defines backup behavior settings for VMs and LXCs
type ComputeConfig struct {
	MaxBackupAge time.Duration `yaml:"max_backup_age"`
	// MaxStoppedBackupAge is how often to back up a guest that stays stopped. Keep
	// it well within the reach of the Proxmox task logs, which show whether the
	// guest was started in the meantime.
	MaxStoppedBackupAge time.Duration `yaml:"max_stopped_backup_age"`
	Mode                string        `yaml:"mode"`     // backup mode: snapshot, suspend, stop
	Compress            string        `yaml:"compress"` // compression: "0", "1", "gzip", "lzo", "zstd"
}

// FilesConfig defines a single SSH backup job for file-based backups
type FilesConfig struct {
	Host           string   `yaml:"host"`
	User           string   `yaml:"user"`
	PrivateKeyPath string   `yaml:"private_key_path"`
	Token          string   `yaml:"token" sensitive:"true"`
	Target         string   `yaml:"target"`
	Sources        []string `yaml:"sources"`
	// ChangeDetectionMode is passed to proxmox-backup-client as
	// --change-detection-mode: "legacy", "data" or "metadata". Empty leaves the
	// flag out, so the client uses its own default.
	ChangeDetectionMode string `yaml:"change_detection_mode"`
	// KeyFile is the path, on Host, of the encryption key for the backups. Goback
	// only passes the path on and never reads the key. Empty leaves encryption to
	// the client's own defaults.
	KeyFile string `yaml:"keyfile"`
}

// MonitoringConfig holds metrics and monitoring settings
type MonitoringConfig struct {
	VictoriaMetricsURL string `yaml:"victoriametrics_url"`
	MetricsPrefix      string `yaml:"metrics_prefix"`
	JobName            string `yaml:"jobname"`
}

// LoggingConfig defines logging behavior settings
type LoggingConfig struct {
	Level     string `yaml:"level"`
	Format    string `yaml:"format"`
	Output    string `yaml:"output"`
	AddSource bool   `yaml:"add_source"`
}

// Validate performs basic validation on the configuration
func (c *Config) Validate() error {
	// PBS validation
	if c.PBS.IPMI.Host == "" {
		return fmt.Errorf("PBS IPMI host is required")
	}
	if c.PBS.IPMI.Username == "" {
		return fmt.Errorf("PBS IPMI username is required")
	}
	if c.PBS.IPMI.Password == "" {
		return fmt.Errorf("PBS IPMI password is required")
	}
	if c.PBS.Host == "" {
		return fmt.Errorf("PBS host is required")
	}
	if c.PBS.BootTimeout <= 0 {
		return fmt.Errorf("PBS boot timeout must be positive")
	}
	if c.PBS.ShutdownTimeout <= 0 {
		return fmt.Errorf("PBS shutdown timeout must be positive")
	}
	if c.PBS.PruneJob != "" || c.PBS.Datastore != "" || c.PBS.VerifyJob != "" || c.PBS.SyncJob != "" ||
		c.PBS.OffsitePruneJob != "" || c.PBS.OffsiteDatastore != "" {
		if c.PBS.Token == "" {
			return fmt.Errorf("PBS token is required when prune_job, datastore, verify_job, sync_job, offsite_prune_job or offsite_datastore is set")
		}
	}
	if c.PBS.VerifyTimeout < 0 {
		return fmt.Errorf("PBS verify_timeout must be positive, got %v", c.PBS.VerifyTimeout)
	}
	if c.PBS.SyncTimeout < 0 {
		return fmt.Errorf("PBS sync_timeout must be positive, got %v", c.PBS.SyncTimeout)
	}
	if c.PBS.TaskTimeout <= 0 {
		return fmt.Errorf("PBS task timeout must be positive")
	}

	// Proxmox validation
	if c.Proxmox.Host == "" {
		return fmt.Errorf("Proxmox host is required")
	}
	if c.Proxmox.Storage == "" {
		return fmt.Errorf("Proxmox storage is required")
	}
	if c.Proxmox.BackupTimeout <= 0 {
		return fmt.Errorf("proxmox backup timeout must be positive")
	}

	// Monitoring validation
	if c.Monitoring.VictoriaMetricsURL == "" {
		return fmt.Errorf("VictoriaMetrics URL is required")
	}

	// Files validation (if files backup is configured)
	switch c.Files.ChangeDetectionMode {
	case "", "legacy", "data", "metadata":
	default:
		return fmt.Errorf("files change_detection_mode must be legacy, data or metadata, got %q", c.Files.ChangeDetectionMode)
	}
	// The key is on the remote host, so only the form of the path can be checked.
	if k := c.Files.KeyFile; k != "" && (!path.IsAbs(k) || strings.ContainsAny(k, "'\n")) {
		return fmt.Errorf("files keyfile must be an absolute path without quotes or newlines, got %q", k)
	}
	if c.Files.Host != "" {
		if c.Files.User == "" {
			return fmt.Errorf("files user is required when host is set")
		}
		if c.Files.PrivateKeyPath == "" {
			return fmt.Errorf("files private_key_path is required when host is set")
		}
		if c.Files.Token == "" {
			return fmt.Errorf("files token is required when host is set")
		}
		if c.Files.Target == "" {
			return fmt.Errorf("files target is required when host is set")
		}
		if len(c.Files.Sources) == 0 {
			return fmt.Errorf("files sources cannot be empty when host is set")
		}

		// Validate SSH private key file exists and is readable
		if _, err := os.Stat(c.Files.PrivateKeyPath); err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("files private key file not found: %s", c.Files.PrivateKeyPath)
			}
			return fmt.Errorf("files private key file not accessible: %s (%w)", c.Files.PrivateKeyPath, err)
		}
	}

	// Compute validation
	if c.Compute.MaxBackupAge < 0 {
		return fmt.Errorf("compute max_backup_age cannot be negative")
	}
	if c.Compute.MaxStoppedBackupAge < 0 {
		return fmt.Errorf("compute max_stopped_backup_age cannot be negative")
	}

	// Validate compute mode if specified
	if c.Compute.Mode != "" {
		validModes := []string{"snapshot", "suspend", "stop"}
		found := false
		for _, mode := range validModes {
			if c.Compute.Mode == mode {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("compute mode must be one of: %v", validModes)
		}
	}

	// Validate compute compression if specified
	if c.Compute.Compress != "" {
		validCompress := []string{"0", "1", "gzip", "lzo", "zstd"}
		found := false
		for _, comp := range validCompress {
			if c.Compute.Compress == comp {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("compute compress must be one of: %v", validCompress)
		}
	}

	return nil
}

// SetDefaults sets reasonable default values for optional fields
func (c *Config) SetDefaults() {
	if c.PBS.BootTimeout == 0 {
		c.PBS.BootTimeout = defaultPBSBootTimeout
	}
	if c.PBS.ServiceWaitTime == 0 {
		c.PBS.ServiceWaitTime = defaultServiceWaitTime
	}
	if c.PBS.ShutdownTimeout == 0 {
		c.PBS.ShutdownTimeout = defaultShutdownTimeout
	}
	if c.PBS.TaskTimeout == 0 {
		c.PBS.TaskTimeout = defaultPBSTaskTimeout
	}
	if c.PBS.VerifyTimeout == 0 {
		c.PBS.VerifyTimeout = defaultPBSVerifyTimeout
	}
	if c.PBS.SyncTimeout == 0 {
		c.PBS.SyncTimeout = defaultPBSSyncTimeout
	}
	if c.Proxmox.BackupTimeout == 0 {
		c.Proxmox.BackupTimeout = defaultBackupJobTimeout
	}
	if c.Monitoring.MetricsPrefix == "" {
		c.Monitoring.MetricsPrefix = defaultMetricsPrefix
	}
	if c.Monitoring.JobName == "" {
		c.Monitoring.JobName = defaultJobName
	}
	if c.Compute.MaxBackupAge == 0 {
		c.Compute.MaxBackupAge = defaultMaxAge
	}
	if c.Compute.MaxStoppedBackupAge == 0 {
		c.Compute.MaxStoppedBackupAge = defaultMaxStoppedAge
	}
	if c.Compute.Mode == "" {
		c.Compute.Mode = defaultBackupMode
	}
	if c.Compute.Compress == "" {
		c.Compute.Compress = defaultCompress
	}
	// Set logging defaults
	if c.Logging.Level == "" {
		c.Logging.Level = defaultLogLevel
	}
	if c.Logging.Format == "" {
		c.Logging.Format = defaultLogFormat
	}
	if c.Logging.Output == "" {
		c.Logging.Output = defaultLogOutput
	}

	// Set files defaults (if files backup is configured but user not specified)
	if c.Files.Host != "" && c.Files.User == "" {
		c.Files.User = "root" // Default SSH user
	}

	// Defaults for boolean fields are already false, which is appropriate
}

// LoadConfig reads the YAML config file at the given path and returns a Config struct
func LoadConfig(path string) (Config, error) {
	var cfg Config
	f, err := os.Open(path)
	if err != nil {
		return cfg, fmt.Errorf("failed to open config file %s: %w", path, err)
	}
	defer f.Close()
	dec := yaml.NewDecoder(f)
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("failed to decode YAML config: %w", err)
	}
	cfg.SetDefaults()
	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("config validation failed: %w", err)
	}
	return cfg, nil
}

// Redacted returns a copy of the config with sensitive fields masked.
func (c *Config) Redacted() Config {
	redacted := *c
	redactSensitiveFields(reflect.ValueOf(&redacted).Elem())
	return redacted
}

// SensitiveValues returns the non-empty values of every field tagged sensitive:"true",
// for use by log redaction. The order is the struct declaration order.
func (c *Config) SensitiveValues() []string {
	var values []string
	collectSensitiveValues(reflect.ValueOf(*c), &values)
	return values
}

// redactSensitiveFields recursively walks a struct and redacts fields tagged with sensitive:"true"
func redactSensitiveFields(v reflect.Value) {
	if !v.IsValid() || !v.CanSet() {
		return
	}

	t := v.Type()

	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			field := v.Field(i)
			fieldType := t.Field(i)

			// Check if field is marked as sensitive
			if fieldType.Tag.Get("sensitive") == "true" {
				// Redact the field based on its type
				if field.Kind() == reflect.String && field.CanSet() {
					if field.String() != "" {
						field.SetString("***REDACTED***")
					}
				}
			} else {
				// Recursively process nested structs
				redactSensitiveFields(field)
			}
		}
	}
}

// collectSensitiveValues recursively walks a struct and appends the non-empty string
// values of fields tagged with sensitive:"true" to out.
func collectSensitiveValues(v reflect.Value, out *[]string) {
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return
	}

	t := v.Type()
	for i := 0; i < v.NumField(); i++ {
		field := v.Field(i)
		fieldType := t.Field(i)

		if fieldType.Tag.Get("sensitive") == "true" {
			if field.Kind() == reflect.String && field.String() != "" {
				*out = append(*out, field.String())
			}
			continue
		}
		collectSensitiveValues(field, out)
	}
}

package backup

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/proxmoxclient"
	"github.com/nomis52/goback/metrics"
	"github.com/nomis52/goback/workflows/poweron"
)

const (
	backupStatusCheckInterval = 10 * time.Second
	// taskStatusMaxConsecutiveFailures is how many status polls in a row may fail
	// before a backup is given up on: 5 minutes at backupStatusCheckInterval. A
	// failed poll says nothing about the vzdump task, which keeps running on the
	// node, so a transient API error (a dropped proxied connection, a DNS blip, a
	// pveproxy restart) must not mark the backup failed. One run lost a guest to a
	// single HTTP 596 and another lost 21 to a five-second DNS outage.
	taskStatusMaxConsecutiveFailures = 30
	pbsStorageRetryInterval          = 5 * time.Second
	pbsStorageMaxRetries             = 6 // 30 seconds total
	backupProgressTemplate           = "Backing up VMs, %d/%d complete"
	metricLastBackup                 = "last_backup"
	metricBackupFailure              = "backup_failure"
	resourceStatusStopped            = "stopped"
)

// BackupVMs manages the execution of Proxmox backups. It runs after PowerOnPBS so
// PBS is guaranteed to be available before the backup starts.
type BackupVMs struct {
	// Dependencies
	ProxmoxClient *proxmoxclient.Client
	Logger        *slog.Logger
	Registry      metrics.Registry
	StatusLine    *activity.StatusLine
	_             *poweron.PowerOnPBS // Unnamed dependency: run after PBS is powered on

	// Configuration
	BackupTimeout time.Duration `config:"proxmox.backup_timeout"`
	Storage       string        `config:"proxmox.storage"`
	MaxBackupAge  time.Duration `config:"compute.max_backup_age"`
	// MaxStoppedBackupAge replaces MaxBackupAge for a stopped guest that has not
	// changed state since its last backup.
	MaxStoppedBackupAge time.Duration `config:"compute.max_stopped_backup_age"`
	Mode                string        `config:"compute.mode"`
	Compress            string        `config:"compute.compress"`

	// StatusCheckInterval is how often a running backup task is polled. Zero
	// means backupStatusCheckInterval; it is settable so tests can poll quickly.
	StatusCheckInterval time.Duration

	// Metrics (initialized in Init)
	lastBackupGauge metrics.GaugeVec
	failureCounter  metrics.CounterVec
}

func (a *BackupVMs) Init() error {
	var err error
	a.lastBackupGauge, err = a.Registry.NewGaugeVec(prometheus.GaugeOpts{
		Name: metricLastBackup,
		Help: "Unix timestamp of last successful backup",
	}, []string{"vmid", "name"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricLastBackup, err)
	}

	a.failureCounter, err = a.Registry.NewCounterVec(prometheus.CounterOpts{
		Name: metricBackupFailure,
		Help: "Count of backup failures",
	}, []string{"vmid", "name"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricBackupFailure, err)
	}

	return nil
}

func (a *BackupVMs) Execute(ctx context.Context) error {
	return activity.CaptureError(a.StatusLine, func() error {
		a.StatusLine.Set("checking Proxmox version")

		// Get and log Proxmox version
		version, err := a.ProxmoxClient.Version()
		if err != nil {
			a.Logger.Error("Failed to get Proxmox version", "error", err)
			return err
		}
		a.Logger.Debug("Proxmox version", "version", version)

		a.StatusLine.Set("determining resources to backup")

		// Determine which resources need to be backed up
		resourcesToBackup, err := a.determineBackups(ctx)
		if err != nil {
			a.Logger.Error("Failed to determine resources to backup", "error", err)
			return err
		}
		a.Logger.Debug("Resources that need backup", "count", len(resourcesToBackup))

		if len(resourcesToBackup) == 0 {
			a.StatusLine.Set("no resources need backup")
			return nil
		}

		a.StatusLine.Set(fmt.Sprintf(backupProgressTemplate, 0, len(resourcesToBackup)))

		// Use wait group to track all backup operations
		var wg sync.WaitGroup
		errChan := make(chan error, len(resourcesToBackup))
		var completedCount atomic.Int32

		// Launch backup operations concurrently
		for _, resource := range resourcesToBackup {
			wg.Add(1)
			go func(r proxmoxclient.Resource) {
				defer wg.Done()
				if err := a.performBackupWithMetrics(ctx, r); err != nil {
					a.Logger.Error("Failed to perform backup",
						"vmid", r.VMID,
						"name", r.Name,
						"node", r.Node,
						"error", err)
					errChan <- fmt.Errorf("backup failed for VMID %d: %w", r.VMID, err)
				}
				// Update progress regardless of success/failure
				completed := completedCount.Add(1)
				a.StatusLine.Set(fmt.Sprintf(backupProgressTemplate, completed, len(resourcesToBackup)))
			}(resource)
		}

		// Wait for all backups to complete
		wg.Wait()
		close(errChan)

		// Collect any errors that occurred
		errors := make([]error, 0)
		for err := range errChan {
			errors = append(errors, err)
		}

		// If any errors occurred, return a combined error
		if len(errors) > 0 {
			errMsg := fmt.Sprintf("%d backup(s) failed:", len(errors))
			for _, err := range errors {
				errMsg += "\n  - " + err.Error()
			}
			return fmt.Errorf("%s", errMsg)
		}

		a.StatusLine.Set("backups complete")
		return nil // All backups completed successfully!
	})
}

// performBackupWithMetrics wraps performBackup and updates metrics based on the result.
func (a *BackupVMs) performBackupWithMetrics(ctx context.Context, resource proxmoxclient.Resource) error {
	err := a.performBackup(ctx, resource)

	labels := prometheus.Labels{
		"vmid": fmt.Sprintf("%d", resource.VMID),
		"name": resource.Name,
	}
	if err != nil {
		a.failureCounter.With(labels).Inc()
	} else {
		a.lastBackupGauge.With(labels).Set(float64(time.Now().Unix()))
	}

	return err
}

// performBackup initiates a backup for a given resource and waits for it to complete.
// It returns an error if the backup fails or times out.
func (a *BackupVMs) performBackup(ctx context.Context, resource proxmoxclient.Resource) error {
	// Build backup options based on configuration
	var backupOpts []proxmoxclient.BackupOption
	if a.Mode != "" {
		backupOpts = append(backupOpts, proxmoxclient.WithMode(a.Mode))
	}
	if a.Compress != "" {
		backupOpts = append(backupOpts, proxmoxclient.WithCompress(a.Compress))
	}
	// Disable email notifications by using legacy-sendmail mode with no mailto configured
	backupOpts = append(backupOpts, proxmoxclient.WithNotificationMode("legacy-sendmail"))

	// Start the backup
	a.Logger.Debug("Starting backup for resource",
		"vmid", resource.VMID,
		"name", resource.Name,
		"node", resource.Node,
		"storage", a.Storage,
		"mode", a.Mode,
		"compress", a.Compress)

	taskID, err := a.ProxmoxClient.Backup(ctx, resource.Node, resource.VMID, a.Storage, backupOpts...)
	if err != nil {
		a.Logger.Error("Failed to start backup",
			"vmid", resource.VMID,
			"name", resource.Name,
			"node", resource.Node,
			"mode", a.Mode,
			"compress", a.Compress,
			"error", err)
		return err
	}

	// Poll for task completion
	interval := a.StatusCheckInterval
	if interval <= 0 {
		interval = backupStatusCheckInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	timeout := time.After(a.BackupTimeout)

	var (
		lastStatus          string
		consecutiveFailures int
	)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return fmt.Errorf("backup timed out after %v for VMID %d", a.BackupTimeout, resource.VMID)
		case <-ticker.C:
			status, err := a.ProxmoxClient.TaskStatus(ctx, resource.Node, taskID)
			if err != nil {
				// The task runs on the node whether or not we can see it, so keep
				// polling through transient API failures and only give up once
				// they persist.
				consecutiveFailures++
				if consecutiveFailures >= taskStatusMaxConsecutiveFailures {
					a.Logger.Error("Failed to get task status, giving up",
						"vmid", resource.VMID,
						"name", resource.Name,
						"node", resource.Node,
						"task_id", taskID,
						"consecutive_failures", consecutiveFailures,
						"error", err)
					return fmt.Errorf("task status unavailable after %d consecutive polls: %w", consecutiveFailures, err)
				}
				a.Logger.Warn("Failed to get task status, retrying",
					"vmid", resource.VMID,
					"name", resource.Name,
					"node", resource.Node,
					"task_id", taskID,
					"consecutive_failures", consecutiveFailures,
					"max_consecutive_failures", taskStatusMaxConsecutiveFailures,
					"error", err)
				continue
			}
			consecutiveFailures = 0

			// Only log when the task status changes to avoid spamming the logs
			// on every poll.
			if status.Status != lastStatus {
				a.Logger.Debug("Backup task status",
					"vmid", resource.VMID,
					"name", resource.Name,
					"node", resource.Node,
					"task_id", taskID,
					"status", status.Status,
					"exit_status", status.ExitStatus)
				lastStatus = status.Status
			}

			// Check if task is complete
			if status.Status == "stopped" {
				if status.ExitStatus != "OK" {
					return fmt.Errorf("backup failed with exit status: %s", status.ExitStatus)
				}
				a.Logger.Debug("Backup completed successfully",
					"vmid", resource.VMID,
					"name", resource.Name,
					"node", resource.Node,
					"task_id", taskID)
				return nil
			}
		}
	}
}

// determineBackups analyzes resources and their backup status to decide which ones need backing up.
// It returns the resources that need to be backed up.
func (a *BackupVMs) determineBackups(ctx context.Context) ([]proxmoxclient.Resource, error) {
	resources, err := a.ProxmoxClient.ListComputeResources(ctx)
	if err != nil {
		a.Logger.Error("Failed to get list of resources", "error", err)
		return nil, err
	}

	// Retry PBS storage access with backoff since it may not be ready immediately
	var backups []proxmoxclient.Backup
	for attempt := 1; attempt <= pbsStorageMaxRetries; attempt++ {
		backups, err = a.ProxmoxClient.ListBackups(ctx, a.ProxmoxClient.Host(), a.Storage)
		if err == nil {
			break // Success!
		}

		a.Logger.Warn("Failed to get list of backups, retrying", "attempt", attempt, "max_retries", pbsStorageMaxRetries, "error", err)

		if attempt < pbsStorageMaxRetries {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(pbsStorageRetryInterval):
				// Continue to next attempt
			}
		}
	}

	if err != nil {
		a.Logger.Error("Failed to get list of backups after retries", "error", err)
		return nil, err
	}

	resourceMap := make(map[proxmoxclient.VMID]proxmoxclient.Resource, len(resources))
	for _, resource := range resources {
		resourceMap[resource.VMID] = resource
	}

	nodes := resourceNodes(resources)

	var resourcesToBackup []proxmoxclient.Resource
	for vmID, lastBackup := range getMostRecentBackupTimes(backups, resources) {
		resource, exists := resourceMap[vmID]
		if !exists {
			continue
		}

		// Dump the raw inputs to the skip decision so it is possible to see, at
		// debug level, why a guest was or was not skipped (e.g. its actual status
		// string, or whether it has any prior backup).
		a.Logger.Debug("Evaluating resource for backup",
			"vmid", vmID, "name", resource.Name, "type", resource.Type,
			"status", resource.Status, "last_backup", lastBackup)

		if resource.Status == resourceStatusStopped && !lastBackup.IsZero() &&
			time.Since(lastBackup) <= a.MaxStoppedBackupAge &&
			a.unchangedSince(ctx, resource, lastBackup, nodes) {
			a.Logger.Debug("Skipping stopped resource unchanged since last backup",
				"vmid", vmID, "name", resource.Name, "type", resource.Type,
				"last_backup", lastBackup, "max_stopped_backup_age", a.MaxStoppedBackupAge)
			continue
		}

		switch {
		case lastBackup.IsZero():
			a.Logger.Debug("Selecting resource for backup",
				"vmid", vmID, "name", resource.Name, "type", resource.Type,
				"reason", "no prior backup", "max_backup_age", a.MaxBackupAge)
			resourcesToBackup = append(resourcesToBackup, resource)
		case time.Since(lastBackup) > a.MaxBackupAge:
			a.Logger.Debug("Selecting resource for backup",
				"vmid", vmID, "name", resource.Name, "type", resource.Type,
				"reason", "backup older than max age",
				"last_backup", lastBackup, "max_backup_age", a.MaxBackupAge)
			resourcesToBackup = append(resourcesToBackup, resource)
		default:
			a.Logger.Debug("Skipping resource with recent backup",
				"vmid", vmID, "name", resource.Name, "type", resource.Type,
				"last_backup", lastBackup, "max_backup_age", a.MaxBackupAge)
		}
	}

	return resourcesToBackup, nil
}

// unchangedSince reports whether a stopped guest has not been started, stopped,
// restored or rolled back since its last backup. Every node is checked because a
// guest may have moved while its history stayed behind. Whenever this cannot be
// established it returns false, so that the guest is treated like a running one.
func (a *BackupVMs) unchangedSince(ctx context.Context, resource proxmoxclient.Resource, lastBackup time.Time, nodes []string) bool {
	logger := a.Logger.With("vmid", resource.VMID, "name", resource.Name)

	for _, node := range nodes {
		canAudit, err := a.ProxmoxClient.CanAuditTasks(ctx, node)
		if err != nil {
			logger.Warn("Failed to check task permissions, not skipping stopped resource", "node", node, "error", err)
			return false
		}
		if !canAudit {
			logger.Warn("API token lacks Sys.Audit, so start and stop tasks are hidden; not skipping stopped resource", "node", node)
			return false
		}

		changed, found, err := a.ProxmoxClient.LastStateChange(ctx, node, resource.VMID)
		if err != nil {
			logger.Warn("Failed to look up state changes, not skipping stopped resource", "node", node, "error", err)
			return false
		}
		if found && !changed.Before(lastBackup) {
			logger.Debug("Stopped resource changed state since last backup",
				"node", node, "last_backup", lastBackup, "changed_at", changed)
			return false
		}
	}

	return true
}

// resourceNodes returns the distinct nodes hosting the given resources, sorted.
func resourceNodes(resources []proxmoxclient.Resource) []string {
	var nodes []string
	for _, r := range resources {
		if !slices.Contains(nodes, r.Node) {
			nodes = append(nodes, r.Node)
		}
	}
	slices.Sort(nodes)
	return nodes
}

// getMostRecentBackupTimes returns a map of VMID to the most recent backup time.
// If a resource has no backups, it returns the zero time (time.Time{}).
func getMostRecentBackupTimes(backups []proxmoxclient.Backup, resources []proxmoxclient.Resource) map[proxmoxclient.VMID]time.Time {
	result := make(map[proxmoxclient.VMID]time.Time, len(resources))

	for _, r := range resources {
		result[r.VMID] = time.Time{}
	}

	for _, backup := range backups {
		if current, exists := result[backup.VMID]; exists && (current.IsZero() || backup.CTime.After(current)) {
			result[backup.VMID] = backup.CTime
		}
	}

	return result
}

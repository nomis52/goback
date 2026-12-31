// Package backup provides the activities that back up Proxmox guests (BackupVMs) and
// directories (BackupDirs) to PBS. Both depend on poweron.PowerOnPBS, so they are skipped
// if PBS could not be powered on. Package runs combines them into workflows.
package backup

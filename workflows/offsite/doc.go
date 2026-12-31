// Package offsite provides the activities that copy PBS backups off-site (OffsiteBackup)
// and clean up the off-site copy (PruneOffsite, GarbageCollectOffsite).
//
// The copy itself is a sync job configured on PBS; the activity starts it through the PBS
// API and waits for it to finish. The clean-up works on the off-site datastore the same way
// package maintenance does on the local one. Package runs combines them into workflows.
package offsite

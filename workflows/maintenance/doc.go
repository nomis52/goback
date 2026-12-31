// Package maintenance provides the activities for PBS datastore maintenance: pruning old
// snapshots (PrunePBS), garbage-collecting the chunks they referenced (GarbageCollectPBS),
// and verifying that the remaining snapshots are intact (VerifyPBS).
//
// PBS can schedule all of these itself, but on a server that is only powered on for the
// daily backup run every schedule fires as a missed-job catch-up right after boot, on top
// of the backup. These activities run the same PBS jobs through the PBS API at a chosen
// point in a run instead. Package runs combines them into workflows.
//
// PrunePBS runs a prune job that is configured in PBS, so the retention policy stays
// visible and editable in the PBS UI. Keep that job disabled in PBS: the disable flag only
// stops the PBS scheduler (and the boot-time catch-up); a manual run through the API still
// works.
//
// GarbageCollectPBS does not depend on PrunePBS, so it still runs when the prune fails: it
// only frees chunks that are already unreferenced, and a prune failure is usually a lock on
// one group rather than a datastore problem.
//
// VerifyPBS runs a verify job configured in PBS. It can take hours, so it is meant to run
// less often than the backup.
package maintenance

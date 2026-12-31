package offsite

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/metrics"
	"github.com/nomis52/goback/workflows/maintenance"
	"github.com/nomis52/goback/workflows/poweron"
)

var ErrMissingOffsitePruneJob = errors.New("missing PBS config: offsite_prune_job is not set")

// PruneOffsite runs the prune job for the off-site datastore. It is maintenance.PrunePBS
// with a different job; it has its own type because results are keyed by activity type,
// so sharing one would hide a result when a run prunes both datastores.
//
// It does not depend on PowerOnPBS: PBS must already be on, or the activity fails.
type PruneOffsite struct {
	// Dependencies
	PBSClient  *pbsclient.Client
	Logger     *slog.Logger
	StatusLine *activity.StatusLine
	Registry   metrics.Registry
	_          *poweron.PowerOnPBS // Unnamed dependency: run after PBS is powered on

	// Configuration
	Token       string        `config:"pbs.token"`
	PruneJob    string        `config:"pbs.offsite_prune_job"`
	TaskTimeout time.Duration `config:"pbs.task_timeout"`

	prune *maintenance.PrunePBS // built in Init
}

func (a *PruneOffsite) Init() error {
	if a.PruneJob == "" {
		return ErrMissingOffsitePruneJob
	}
	a.prune = &maintenance.PrunePBS{
		PBSClient:   a.PBSClient,
		Logger:      a.Logger,
		StatusLine:  a.StatusLine,
		Registry:    a.Registry,
		Token:       a.Token,
		PruneJob:    a.PruneJob,
		TaskTimeout: a.TaskTimeout,
	}
	return a.prune.Init()
}

func (a *PruneOffsite) Execute(ctx context.Context) error {
	return a.prune.Execute(ctx)
}

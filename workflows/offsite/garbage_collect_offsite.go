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

var ErrMissingOffsiteDatastore = errors.New("missing PBS config: offsite_datastore is not set")

// GarbageCollectOffsite garbage-collects the off-site datastore. It is
// maintenance.GarbageCollectPBS with a different datastore; see PruneOffsite for why it
// has its own type.
//
// It does not depend on PowerOnPBS: PBS must already be on, or the activity fails.
type GarbageCollectOffsite struct {
	// Dependencies
	PBSClient  *pbsclient.Client
	Logger     *slog.Logger
	StatusLine *activity.StatusLine
	Registry   metrics.Registry
	_          *poweron.PowerOnPBS // Unnamed dependency: run after PBS is powered on

	// Configuration
	Token       string        `config:"pbs.token"`
	Datastore   string        `config:"pbs.offsite_datastore"`
	TaskTimeout time.Duration `config:"pbs.task_timeout"`

	gc *maintenance.GarbageCollectPBS // built in Init
}

func (a *GarbageCollectOffsite) Init() error {
	if a.Datastore == "" {
		return ErrMissingOffsiteDatastore
	}
	a.gc = &maintenance.GarbageCollectPBS{
		PBSClient:   a.PBSClient,
		Logger:      a.Logger,
		StatusLine:  a.StatusLine,
		Registry:    a.Registry,
		Token:       a.Token,
		Datastore:   a.Datastore,
		TaskTimeout: a.TaskTimeout,
	}
	return a.gc.Init()
}

func (a *GarbageCollectOffsite) Execute(ctx context.Context) error {
	return a.gc.Execute(ctx)
}

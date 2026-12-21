package maintenance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/metrics"
)

var ErrMissingSyncJob = errors.New("missing PBS config: sync_job is not set")

const (
	metricSyncLastSuccess = "sync_last_success"
	metricSyncLastSeconds = "sync_last_duration_seconds"
	metricSyncFailure     = "sync_failure"
)

// SyncPBS runs a sync job that is configured on PBS and waits for it to finish.
// What is copied, where to, and how it is encrypted all stay in the PBS job; only
// goback decides when it runs. Leave the job without a schedule in PBS.
//
// Unlike the prune and GC activities it does not depend on PowerOnPBS: PBS must
// already be on, or the activity fails.
type SyncPBS struct {
	// Dependencies
	PBSClient  *pbsclient.Client
	Logger     *slog.Logger
	StatusLine *activity.StatusLine
	Registry   metrics.Registry

	// Configuration
	Token       string        `config:"pbs.token"`
	SyncJob     string        `config:"pbs.sync_job"`
	SyncTimeout time.Duration `config:"pbs.sync_timeout"`

	// Metrics (initialized in Init)
	lastSuccessGauge  metrics.GaugeVec
	lastDurationGauge metrics.GaugeVec
	failureCounter    metrics.CounterVec
}

func (a *SyncPBS) Init() error {
	var err error
	a.lastSuccessGauge, err = a.Registry.NewGaugeVec(prometheus.GaugeOpts{
		Name: metricSyncLastSuccess,
		Help: "Unix timestamp of the last successful PBS sync job run",
	}, []string{"job"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricSyncLastSuccess, err)
	}

	a.lastDurationGauge, err = a.Registry.NewGaugeVec(prometheus.GaugeOpts{
		Name: metricSyncLastSeconds,
		Help: "Duration in seconds of the last successful PBS sync job run",
	}, []string{"job"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricSyncLastSeconds, err)
	}

	a.failureCounter, err = a.Registry.NewCounterVec(prometheus.CounterOpts{
		Name: metricSyncFailure,
		Help: "Count of PBS sync job runs that failed or timed out",
	}, []string{"job"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricSyncFailure, err)
	}

	if a.SyncJob == "" {
		return ErrMissingSyncJob
	}
	if a.Token == "" {
		return ErrMissingToken
	}
	if a.SyncTimeout <= 0 {
		return fmt.Errorf("PBS sync_timeout must be positive, got %v", a.SyncTimeout)
	}

	return nil
}

func (a *SyncPBS) Execute(ctx context.Context) error {
	return activity.CaptureError(a.StatusLine, func() error {
		label := fmt.Sprintf("sync job %s", a.SyncJob)
		labels := prometheus.Labels{"job": a.SyncJob}

		status, elapsed, err := runTask(ctx, a.PBSClient, a.StatusLine, a.Logger, label, a.SyncTimeout,
			func(ctx context.Context) (pbsclient.TaskID, error) {
				return a.PBSClient.RunSyncJob(ctx, a.SyncJob)
			})
		if err != nil {
			a.failureCounter.With(labels).Inc()
			return err
		}

		a.lastSuccessGauge.With(labels).Set(float64(time.Now().Unix()))
		a.lastDurationGauge.With(labels).Set(elapsed.Seconds())

		a.StatusLine.Set(fmt.Sprintf("%s finished in %s: %s", label, elapsed.Round(time.Second), status.ExitStatus))
		return nil
	})
}

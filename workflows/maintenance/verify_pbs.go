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
	"github.com/nomis52/goback/workflows/pbstask"
	"github.com/nomis52/goback/workflows/poweron"
)

var ErrMissingVerifyJob = errors.New("missing PBS config: verify_job is not set")

const (
	metricVerifyLastSuccess = "verify_last_success"
	metricVerifyLastSeconds = "verify_last_duration_seconds"
	metricVerifyFailure     = "verify_failure"
)

// VerifyPBS runs a verify job that is configured on PBS and waits for it to finish.
// It runs after PowerOnPBS so PBS is guaranteed to be available.
//
// Which snapshots are checked, and when they are due again, stays in the PBS job; only
// goback decides when it runs. Leave the job without a schedule in PBS. The activity
// fails when the job finds a corrupt snapshot.
type VerifyPBS struct {
	// Dependencies
	PBSClient  *pbsclient.Client
	Logger     *slog.Logger
	StatusLine *activity.StatusLine
	Registry   metrics.Registry
	_          *poweron.PowerOnPBS // Unnamed dependency: run after PBS is powered on

	// Configuration
	Token         string        `config:"pbs.token"`
	VerifyJob     string        `config:"pbs.verify_job"`
	VerifyTimeout time.Duration `config:"pbs.verify_timeout"`

	// Metrics (initialized in Init)
	lastSuccessGauge  metrics.GaugeVec
	lastDurationGauge metrics.GaugeVec
	failureCounter    metrics.CounterVec
}

func (a *VerifyPBS) Init() error {
	var err error
	a.lastSuccessGauge, err = a.Registry.NewGaugeVec(prometheus.GaugeOpts{
		Name: metricVerifyLastSuccess,
		Help: "Unix timestamp of the last successful PBS verify job run",
	}, []string{"job"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricVerifyLastSuccess, err)
	}

	a.lastDurationGauge, err = a.Registry.NewGaugeVec(prometheus.GaugeOpts{
		Name: metricVerifyLastSeconds,
		Help: "Duration in seconds of the last successful PBS verify job run",
	}, []string{"job"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricVerifyLastSeconds, err)
	}

	a.failureCounter, err = a.Registry.NewCounterVec(prometheus.CounterOpts{
		Name: metricVerifyFailure,
		Help: "Count of PBS verify job runs that failed or timed out",
	}, []string{"job"})
	if err != nil {
		return fmt.Errorf("creating %s metric: %w", metricVerifyFailure, err)
	}

	if a.VerifyJob == "" {
		return ErrMissingVerifyJob
	}
	if a.Token == "" {
		return ErrMissingToken
	}
	if a.VerifyTimeout <= 0 {
		return fmt.Errorf("PBS verify_timeout must be positive, got %v", a.VerifyTimeout)
	}

	return nil
}

func (a *VerifyPBS) Execute(ctx context.Context) error {
	return activity.CaptureError(a.StatusLine, func() error {
		label := fmt.Sprintf("verify job %s", a.VerifyJob)
		labels := prometheus.Labels{"job": a.VerifyJob}

		status, elapsed, err := pbstask.Run(ctx, a.PBSClient, a.StatusLine, a.Logger, label, a.VerifyTimeout,
			func(ctx context.Context) (pbsclient.TaskID, error) {
				return a.PBSClient.RunVerifyJob(ctx, a.VerifyJob)
			},
			pbstask.WithProgress(pbstask.VerifyProgress))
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

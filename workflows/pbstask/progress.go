package pbstask

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/nomis52/goback/clients/pbsclient"
)

const (
	// logLinesPerFetch caps how many task log lines are read per status update.
	// Lines beyond it are picked up by the next update.
	logLinesPerFetch = 1000

	// stallThreshold is how long the progress may stay the same before the status
	// says so. Tasks report progress in steps, so short gaps are normal.
	stallThreshold = 2 * time.Minute
)

// gcProgressLine matches the lines in which GC reports how far it is, e.g.
// "marked 91% (133 of 146 index files)", "processed 85% (402374 chunks)" and, on S3
// datastores, "processed 140099 total chunks".
var gcProgressLine = regexp.MustCompile(`^(marked|processed) \d+(%| total chunks)`)

// syncProgressLine matches the line a sync job logs when it is done with a backup
// group, e.g. "[ct/104]: group sync done: percentage done: 16.67% (4/24 groups)". A job
// with a single group counts its snapshots instead.
var syncProgressLine = regexp.MustCompile(`: percentage done: (\d+)\.\d+% \((\d+)/(\d+) (groups|snapshots)`)

// verifyProgressLine matches the line a verify job logs after each snapshot, checked or
// skipped, e.g. "percentage done: 92.00% (23/25 groups)" or, inside a group,
// "percentage done: 0.09% (0/25 groups, 1/44 snapshots in group #1)".
var verifyProgressLine = regexp.MustCompile(`^percentage done: (\d+)\.\d+% \((\d+)/(\d+) groups`)

// ParseProgress extracts a short progress description from the text of a task log
// line, without its timestamp. It returns false for lines that don't report progress.
type ParseProgress func(string) (string, bool)

// GCProgress is the ParseProgress for garbage collection tasks. GC counts to 100%
// twice, first marking the chunks in use and then sweeping the rest, so the phase is
// part of the description.
func GCProgress(text string) (string, bool) {
	switch {
	case strings.HasPrefix(text, "Start GC phase1"):
		return "phase 1/2, marking", true
	case strings.HasPrefix(text, "Start GC phase2"):
		return "phase 2/2, sweeping", true
	}

	match := gcProgressLine.FindStringSubmatch(text)
	if match == nil {
		return "", false
	}
	if match[1] == "marked" {
		return "phase 1/2, " + strings.Replace(text, " index files)", ")", 1), true
	}
	return "phase 2/2, " + text, true
}

// SyncProgress is the ParseProgress for sync jobs. A group with nothing new to send is
// logged as "0.00% (0/24 groups)" however far the job is, so lines that count nothing
// as done are ignored; the next line that does count includes the skipped groups.
func SyncProgress(text string) (string, bool) {
	match := syncProgressLine.FindStringSubmatch(text)
	if match == nil {
		return "", false
	}
	percent, done, total, unit := match[1], match[2], match[3], match[4]
	if done == "0" {
		return "", false
	}
	return fmt.Sprintf("synced %s%% (%s of %s %s)", percent, done, total, unit), true
}

// VerifyProgress is the ParseProgress for verify jobs. The percentage counts snapshots,
// not bytes, so it stands still while a large one is read.
func VerifyProgress(text string) (string, bool) {
	match := verifyProgressLine.FindStringSubmatch(text)
	if match == nil {
		return "", false
	}
	return fmt.Sprintf("verified %s%% (%s of %s groups)", match[1], match[2], match[3]), true
}

// Progress follows the log of a running PBS task and describes how far the task is.
// It is not safe for concurrent use.
type Progress struct {
	client *pbsclient.Client
	logger *slog.Logger
	taskID pbsclient.TaskID
	parse  ParseProgress

	lastLine  int       // number of the last log line read
	current   string    // latest progress, empty until the task reports any
	changedAt time.Time // when current was first seen
	failing   bool      // whether the last log request failed
}

// NewProgress creates a Progress for the given task.
func NewProgress(client *pbsclient.Client, logger *slog.Logger, taskID pbsclient.TaskID, parse ParseProgress) *Progress {
	return &Progress{client: client, logger: logger, taskID: taskID, parse: parse}
}

// Update reads the log lines added since the last call and returns the task's latest
// progress, or "" when it hasn't reported any. now is the current time, used to point
// out progress that hasn't moved for a while. A log that can't be read is not an
// error, since it says nothing about the task: the last known progress is returned.
func (p *Progress) Update(ctx context.Context, now time.Time) string {
	// Starting at the last line read, rather than after it, keeps the request inside
	// the log when nothing was added; the repeated line is skipped below.
	lines, err := p.client.TaskLog(ctx, p.taskID, p.lastLine, logLinesPerFetch)
	if err != nil {
		if !p.failing && ctx.Err() == nil {
			p.logger.Warn("failed to read PBS task log, progress may be out of date", "upid", p.taskID, "error", err)
			p.failing = true
		}
	} else {
		p.failing = false
	}

	for _, line := range lines {
		if line.Number <= p.lastLine {
			continue
		}
		p.lastLine = line.Number
		if progress, ok := p.parse(line.Message()); ok && progress != p.current {
			p.current = progress
			p.changedAt = now
		}
	}

	if p.current == "" {
		return ""
	}
	if stalled := now.Sub(p.changedAt); stalled >= stallThreshold {
		return fmt.Sprintf("%s, unchanged for %s", p.current, stalled.Round(time.Second))
	}
	return p.current
}

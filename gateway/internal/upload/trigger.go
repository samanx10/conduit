package upload

import (
	"context"
	"fmt"
)

// Trigger starts ingestion for a queued job. The upload is already committed
// when it runs, so a trigger is only ever a speed-up: a worker that polls the
// queue picks the job up either way, and a failed trigger is logged, not
// returned to the user.
type Trigger interface {
	Trigger(ctx context.Context, jobID int64) error
}

// PollingTrigger is the default and works on any host: the ingest worker
// (`python -m ingest.worker`) polls the queue, so there is nothing to start.
type PollingTrigger struct{}

func (PollingTrigger) Trigger(context.Context, int64) error { return nil }

// Trigger kinds for INGEST_TRIGGER.
const (
	TriggerPoll = "poll"
	// TriggerCloudRunJob would execute a Cloud Run job per upload
	// (run.googleapis.com jobs.run) for hosts that scale the worker to zero.
	// It is one optional target, not built: production hosting is deferred
	// and polling already works on Cloud Run with min-instances=1.
	TriggerCloudRunJob = "cloudrun-job"
)

// NewTrigger returns the configured trigger. Unknown or unbuilt kinds fail at
// startup rather than silently falling back, so a deploy never believes it
// has a trigger it doesn't.
func NewTrigger(kind string) (Trigger, error) {
	switch kind {
	case "", TriggerPoll:
		return PollingTrigger{}, nil
	case TriggerCloudRunJob:
		return nil, fmt.Errorf("INGEST_TRIGGER=%s is not built yet; use %q (the worker polls the queue on any host)", kind, TriggerPoll)
	}
	return nil, fmt.Errorf("INGEST_TRIGGER must be %q (or the unbuilt %q), got %q", TriggerPoll, TriggerCloudRunJob, kind)
}

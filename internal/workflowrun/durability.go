package workflowrun

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

const (
	Application        = "application"
	Deployment         = "deployment"
	CheckpointRecovery = "checkpoint"
	InspectionRecovery = "inspect"
	ManualRecovery     = "manual"
)

// Committer is the shared atomic boundary for app and deployment execution receipts.
type Committer interface {
	CommitWorkflow(*Run, *Step, Event) error
}

// Commit publishes timestamps and accounting only after a complete durable transition succeeds.
func Commit(journal Committer, run *Run, step *Step, item Event) error {
	next := *run
	next.UpdatedAt = time.Now().UnixMilli()
	next.HistoryBytes += int64(len(item.Data))
	// Existing app receipts predate explicit execution kinds.
	if next.Kind == "" {
		next.Kind = Application
	}
	// The journal fences revisions and atomically appends the accompanying event.
	if err := journal.CommitWorkflow(&next, step, item); err != nil {
		return err
	}
	*run = next
	return nil
}

// DeploymentID gives an accepted controller operation a stable execution-history identity.
func DeploymentID(operation string) string {
	digest := sha256.Sum256([]byte("hostlier-deployment\x00" + operation))
	return hex.EncodeToString(digest[:])
}

// BeginActivity records effect ownership before either execution driver invokes user code.
func BeginActivity(run *Run, step *Step) Event {
	step.Status, step.Attempt = "running", step.Attempt+1
	run.Steps = max(run.Steps, step.Index+1)
	declaration := *step
	declaration.Checkpoint, declaration.Output = nil, nil
	data, _ := json.Marshal(declaration)
	return event("activity-started", step, data)
}

// CompleteActivity records reusable output independently of any long-lived deployment resource.
func CompleteActivity(step *Step, data json.RawMessage) Event {
	step.Status, step.Output = "completed", data
	return event("activity-completed", step, data)
}

// SaveCheckpoint updates only acknowledged application progress, never infrastructure ownership.
func SaveCheckpoint(step *Step, data json.RawMessage) Event {
	step.Checkpoint = data
	return event("checkpoint", step, data)
}

// CanResume permits replay only for completed work or an explicitly checkpoint-safe activity.
func (s Step) CanResume() bool {
	return s.Status == "completed" || s.Recovery == CheckpointRecovery || (s.Recovery == "" && s.ResumeSafe)
}

// HistoryPage uses bounded pages for both small checkpoints and legacy deployment result sizes.
func HistoryPage(journal Journal, run Run, after int64) ([]Event, error) {
	limit := 50
	// A deployment package can return up to four MiB in one private receipt.
	if run.Kind == Deployment {
		limit = 1
	}
	return journal.WorkflowHistory(run.ID, after, limit)
}

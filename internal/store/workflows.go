package store

import (
	"database/sql"
	"encoding/json"
	"errors"

	"hostlier/internal/workflowrun"
)

// initializeWorkflowJournal creates additive tables in the existing protected controller database.
func (s *Store) initializeWorkflowJournal() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS workflow_runs (
	 id TEXT PRIMARY KEY, owner TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'application', status TEXT NOT NULL, revision INTEGER NOT NULL,
	 created_at INTEGER NOT NULL, payload TEXT NOT NULL);
	 CREATE INDEX IF NOT EXISTS workflow_run_status ON workflow_runs(status,created_at);
	 CREATE TABLE IF NOT EXISTS workflow_steps (
	 run_id TEXT NOT NULL, position INTEGER NOT NULL, step_id TEXT NOT NULL, payload TEXT NOT NULL,
	 PRIMARY KEY(run_id,position), UNIQUE(run_id,step_id));
	 CREATE TABLE IF NOT EXISTS workflow_history (
	 run_id TEXT NOT NULL, sequence INTEGER NOT NULL, payload TEXT NOT NULL,
	 PRIMARY KEY(run_id,sequence));
	 CREATE TABLE IF NOT EXISTS workflow_schedules (
	 target TEXT PRIMARY KEY, payload TEXT NOT NULL);`)
	// Upgrade journals created before deployment and application runs shared a schema.
	if err != nil {
		return err
	}
	return s.ensureWorkflowKind()
}

// GetWorkflowRun decrypts one run without loading the controller aggregate or other histories.
func (s *Store) GetWorkflowRun(id string) (workflowrun.Run, error) {
	var run workflowrun.Run
	var payload string
	err := s.db.QueryRow("SELECT payload FROM workflow_runs WHERE id=?", id).Scan(&payload)
	// Normalize absence so callers can distinguish an idempotent start from storage failure.
	if errors.Is(err, sql.ErrNoRows) {
		return run, workflowrun.ErrNotFound
	}
	// Never decode an unavailable or partial record.
	if err != nil {
		return run, err
	}
	err = s.decodeWorkflow(payload, &run)
	return run, err
}

// WorkflowRuns bounds indexed scheduler and inventory reads independently of history length.
func (s *Store) WorkflowRuns(kind string, active bool, limit int) ([]workflowrun.Run, error) {
	query := "SELECT payload FROM workflow_runs WHERE (?='' OR kind=?)"
	order := " ORDER BY created_at DESC,id"
	// Drivers select their own leases; management can read every execution kind.
	if active {
		query += " AND status IN ('queued','running','cleanup','waiting')"
		order = " ORDER BY created_at,id"
	}
	rows, err := s.db.Query(query+order+" LIMIT ?", kind, kind, limit)
	// Failed queries must not be interpreted as an empty queue.
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []workflowrun.Run{}
	// Decode only the bounded result set selected by SQLite.
	for rows.Next() {
		var payload string
		var run workflowrun.Run
		// Keep ciphertext authentication and row iteration failures visible.
		if err = rows.Scan(&payload); err != nil {
			return nil, err
		}
		// Corrupt state cannot silently disappear from recovery scans.
		if err = s.decodeWorkflow(payload, &run); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// WorkflowStep loads one activity receipt by deterministic orchestration position.
func (s *Store) WorkflowStep(id string, position int) (*workflowrun.Step, error) {
	var payload string
	err := s.db.QueryRow("SELECT payload FROM workflow_steps WHERE run_id=? AND position=?", id, position).Scan(&payload)
	// Absence denotes a new activity, never a successful empty output.
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	// Fail closed on storage errors before any external work can begin.
	if err != nil {
		return nil, err
	}
	var step workflowrun.Step
	err = s.decodeWorkflow(payload, &step)
	return &step, err
}

// encodeWorkflow reuses the controller's original authenticated encryption key.
func (s *Store) encodeWorkflow(value any) (string, error) {
	raw, err := json.Marshal(value)
	// Invalid values never enter durable history.
	if err != nil {
		return "", err
	}
	return s.Encrypt(string(raw))
}

// decodeWorkflow authenticates private state before it influences replay.
func (s *Store) decodeWorkflow(payload string, value any) error {
	raw, err := s.Decrypt(payload)
	// Authentication failure must not produce default state.
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), value)
}

// CommitWorkflow atomically saves one transition without rewriting other activities or controller state.
func (s *Store) CommitWorkflow(run *workflowrun.Run, step *workflowrun.Step, event workflowrun.Event) error {
	return s.SaveWorkflow(nil, run, step, event)
}

// SaveWorkflow atomically includes resource ownership when a deployment changes controller state.
// App checkpoints pass nil and never serialize the controller aggregate.
func (s *Store) SaveWorkflow(state any, run *workflowrun.Run, step *workflowrun.Step, event workflowrun.Event) error {
	next := *run
	next.Kind = next.ExecutionKind()
	next.Revision++
	event.Version, event.RunID, event.Sequence, event.Time = 1, next.ID, next.Revision, next.UpdatedAt
	tx, err := s.db.Begin()
	// Every execution driver uses one transaction for its receipt and history.
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Deployment ownership and execution state cannot disagree across a crash.
	if state != nil {
		data, err := json.Marshal(state)
		// Serialization must finish before any ownership update can be committed.
		if err != nil {
			return err
		}
		// Preserve the existing aggregate indexes and audit archive in the same transaction.
		if err := saveSnapshot(tx, data); err != nil {
			return err
		}
	}
	// Both drivers share ciphertext encoding, revision fencing and event insertion.
	if err := s.saveWorkflowTransition(tx, next, step, event); err != nil {
		return err
	}
	// Only a committed revision can be returned as an acknowledgement.
	if err := tx.Commit(); err != nil {
		return err
	}
	*run = next
	return nil
}

// saveWorkflowTransition writes one encrypted run, optional activity and immutable event.
func (s *Store) saveWorkflowTransition(tx *sql.Tx, run workflowrun.Run, step *workflowrun.Step, event workflowrun.Event) error {
	payload, err := s.encodeWorkflow(run)
	// Invalid run state cannot be committed independently of history.
	if err != nil {
		return err
	}
	history, err := s.encodeWorkflow(event)
	// Events receive the same authenticated encryption as checkpoint state.
	if err != nil {
		return err
	}
	// The expected revision fences stale or revoked effect owners.
	if err := saveWorkflowRun(tx, run, payload); err != nil {
		return err
	}
	// An unchanged activity needs no update for run-level transitions.
	if err := s.saveWorkflowStep(tx, run.ID, step); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO workflow_history(run_id,sequence,payload) VALUES(?,?,?)", run.ID, run.Revision, history)
	return err
}

// saveWorkflowRun performs creation or a compare-and-swap transition within the transaction.
func saveWorkflowRun(tx *sql.Tx, run workflowrun.Run, payload string) error {
	// The first history event creates the actor-bound execution identity.
	if run.Revision == 1 {
		_, err := tx.Exec("INSERT INTO workflow_runs(id,owner,kind,status,revision,created_at,payload) VALUES(?,?,?,?,?,?,?)", run.ID, run.Owner, run.Kind, run.Status, run.Revision, run.CreatedAt, payload)
		return err
	}
	result, err := tx.Exec("UPDATE workflow_runs SET status=?,revision=?,payload=? WHERE id=? AND revision=? AND kind=?", run.Status, run.Revision, payload, run.ID, run.Revision-1, run.Kind)
	// Database errors retain their original cause for protected diagnostics.
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	// An obsolete process cannot overwrite a newer cancellation or checkpoint.
	if err == nil && count != 1 {
		return workflowrun.ErrConflict
	}
	return err
}

// saveWorkflowStep changes a single activity receipt alongside its run transition.
func (s *Store) saveWorkflowStep(tx *sql.Tx, id string, step *workflowrun.Step) error {
	// Workflow-only events have no activity state to replace.
	if step == nil {
		return nil
	}
	payload, err := s.encodeWorkflow(step)
	// Never persist invalid state under a valid activity identity.
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO workflow_steps(run_id,position,step_id,payload) VALUES(?,?,?,?)
	 ON CONFLICT(run_id,position) DO UPDATE SET payload=excluded.payload`, id, step.Index, step.ID, payload)
	return err
}

// WorkflowHistory pages immutable events for export without loading an entire execution.
func (s *Store) WorkflowHistory(id string, after int64, limit int) ([]workflowrun.Event, error) {
	rows, err := s.db.Query("SELECT payload FROM workflow_history WHERE run_id=? AND sequence>? ORDER BY sequence LIMIT ?", id, after, limit)
	// A failed history read is never a valid end-of-file marker.
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []workflowrun.Event{}
	// Each page is bounded by the caller and each payload by the worker protocol.
	for rows.Next() {
		var payload string
		var event workflowrun.Event
		// Preserve row and ciphertext failures instead of skipping events.
		if err = rows.Scan(&payload); err != nil {
			return nil, err
		}
		// Playback must never fabricate a gap in the authenticated sequence.
		if err = s.decodeWorkflow(payload, &event); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

// ensureWorkflowKind migrates existing pod-only journals without rewriting encrypted payloads.
func (s *Store) ensureWorkflowKind() error {
	var count int
	// Inspect schema metadata before adding an indexed driver discriminator.
	if err := s.db.QueryRow("SELECT count(*) FROM pragma_table_info('workflow_runs') WHERE name='kind'").Scan(&count); err != nil {
		return err
	}
	// The original schema contained application runs exclusively.
	if count == 0 {
		// Add the driver without modifying encrypted history.
		if _, err := s.db.Exec("ALTER TABLE workflow_runs ADD COLUMN kind TEXT NOT NULL DEFAULT 'application'"); err != nil {
			return err
		}
	}
	_, err := s.db.Exec("CREATE INDEX IF NOT EXISTS workflow_run_driver ON workflow_runs(kind,status,created_at)")
	return err
}

// SaveWorkflowSchedule encrypts and persists one workflow-backed cron registration.
func (s *Store) SaveWorkflowSchedule(schedule workflowrun.Schedule) error {
	payload, err := s.encodeWorkflow(schedule)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO workflow_schedules(target,payload) VALUES(?,?)
	 ON CONFLICT(target) DO UPDATE SET payload=excluded.payload`, schedule.Target, payload)
	return err
}

// GetWorkflowSchedule loads and decrypts one workflow-backed cron schedule.
func (s *Store) GetWorkflowSchedule(target string) (workflowrun.Schedule, error) {
	var schedule workflowrun.Schedule
	var payload string
	err := s.db.QueryRow("SELECT payload FROM workflow_schedules WHERE target=?", target).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return schedule, workflowrun.ErrNotFound
	}
	if err != nil {
		return schedule, err
	}
	err = s.decodeWorkflow(payload, &schedule)
	return schedule, err
}

// ListWorkflowSchedules loads all persisted workflow-backed cron schedules in deterministic order.
func (s *Store) ListWorkflowSchedules() ([]workflowrun.Schedule, error) {
	rows, err := s.db.Query("SELECT payload FROM workflow_schedules ORDER BY target")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	schedules := []workflowrun.Schedule{}
	for rows.Next() {
		var payload string
		var schedule workflowrun.Schedule
		if err = rows.Scan(&payload); err != nil {
			return nil, err
		}
		if err = s.decodeWorkflow(payload, &schedule); err != nil {
			return nil, err
		}
		schedules = append(schedules, schedule)
	}
	return schedules, rows.Err()
}

// DeleteWorkflowSchedule removes a workflow-backed cron schedule from durable storage.
func (s *Store) DeleteWorkflowSchedule(target string) error {
	_, err := s.db.Exec("DELETE FROM workflow_schedules WHERE target=?", target)
	return err
}

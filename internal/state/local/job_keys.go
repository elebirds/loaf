package local

import (
    "context"
    "database/sql"
    "encoding/json"
    "errors"
    "os"

    "github.com/elebirds/loaf/internal/fault"
    "github.com/elebirds/loaf/internal/task"
)

type jobReader interface {
    QueryRowContext(context.Context, string, ...any) *sql.Row
}

func findJob(ctx context.Context, reader jobReader, projectID, key string) (task.RunRef, error) {
    var id string
    err := reader.QueryRowContext(ctx, "SELECT run_id FROM job_keys WHERE project_id=? AND job_key=?", projectID, key).Scan(&id)
    if errors.Is(err, sql.ErrNoRows) {
        return task.RunRef{}, nil
    }
    if err != nil {
        return task.RunRef{}, err
    }
    ref, err := loadRun(ctx, reader, id)
    if err == nil && ref.ProjectID != projectID {
        return task.RunRef{}, errors.New("JOB_KEY_BINDING_MISMATCH")
    }
    return ref, err
}

// FindJob reads one project's keyed locator without creating a database.
func (s *Store) FindJob(ctx context.Context, projectID, key string) (task.RunRef, error) {
    if err := task.ValidateJobKey(key); err != nil {
        return task.RunRef{}, err
    }
    if projectID == "" {
        return task.RunRef{}, nil
    }
    database, release, err := s.Open(ctx, false)
    if os.IsNotExist(err) {
        return task.RunRef{}, nil
    }
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    defer release()
    ref, err := findJob(ctx, database, projectID, key)
    return ref, stateError(err)
}

// ClaimJob atomically binds a job key to a prepared run locator.
func (s *Store) ClaimJob(ctx context.Context, key string, ref task.RunRef) (task.RunRef, error) {
    if err := task.ValidateJobKey(key); err != nil {
        return task.RunRef{}, err
    }
    if !task.ValidRun(ref) || ref.Submission != "preparing" || ref.AttemptedAt != nil {
        return task.RunRef{}, fault.New("BAD_CONFIG", "run_state", nil)
    }
    ref.JobKey = key
    database, release, err := s.Open(ctx, true)
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    defer release()
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    defer tx.Rollback()
    old, err := findJob(ctx, tx, ref.ProjectID, key)
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    if old.ID != "" {
        return old, task.JobKeyExists(old.ID)
    }
    data, err := json.Marshal(ref)
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    created := ref.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
    _, err = tx.ExecContext(ctx, "INSERT INTO runs(id,project_id,created_at,submission,queue_request_id,data) VALUES(?,?,?,?,?,?)",
        ref.ID, ref.ProjectID, created, ref.Submission, ref.QueueRequestID, data)
    if err == nil {
        _, err = tx.ExecContext(ctx, "INSERT INTO job_keys(project_id,job_key,run_id) VALUES(?,?,?)", ref.ProjectID, key, ref.ID)
    }
    if err == nil {
        err = tx.Commit()
    }
    if err != nil {
        return task.RunRef{}, stateError(err)
    }
    return ref, nil
}

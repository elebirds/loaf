package local

import (
    "context"
    "database/sql"
    "errors"
    "os"

    "github.com/elebirds/loaf/internal/task"
)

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
    ref, err := scanRun(database.QueryRowContext(ctx, "SELECT id,project_id,submission,attempted_at,data,job_key FROM runs WHERE project_id=? AND job_key=?", projectID, key).Scan)
    if errors.Is(err, sql.ErrNoRows) {
        return task.RunRef{}, nil
    }
    return ref, stateError(err)
}

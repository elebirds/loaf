package local

import (
    "context"
    "database/sql"
    "errors"
)

// SaveQueueBinding persists an immutable private request locator on its owning run row.
func (s *Store) SaveQueueBinding(ctx context.Context, id, project string, data []byte) error {
    database, err := s.open(ctx, true)
    if err != nil {
        return stateError(err)
    }
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return stateError(err)
    }
    defer tx.Rollback()
    var existing []byte
    err = tx.QueryRowContext(ctx, "SELECT queue_binding FROM runs WHERE queue_request_id=? AND project_id=?", id, project).Scan(&existing)
    if err != nil {
        return stateError(err)
    }
    if len(existing) > 0 {
        if string(existing) != string(data) {
            return stateError(errors.New("QUEUE_BINDING_EXISTS"))
        }
        return nil
    }
    if _, err = tx.ExecContext(ctx, "UPDATE runs SET queue_binding=? WHERE queue_request_id=? AND project_id=?", data, id, project); err != nil {
        return stateError(err)
    }
    return stateError(tx.Commit())
}

// QueueBinding reads an exact project-scoped locator without current aliases.
func (s *Store) QueueBinding(ctx context.Context, id, project string) ([]byte, error) {
    database, err := s.open(ctx, false)
    if err != nil {
        return nil, stateError(err)
    }
    var data []byte
    err = database.QueryRowContext(ctx, "SELECT queue_binding FROM runs WHERE queue_request_id=? AND project_id=?", id, project).Scan(&data)
    if err == nil && len(data) == 0 {
        err = sql.ErrNoRows
    }
    return data, stateError(err)
}

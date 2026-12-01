package db

import (
    "context"
    "database/sql"
    "errors"
    "os"
)

// SaveCloudRequest atomically persists one cloud request receipt.
func (p *Pool) SaveCloudRequest(ctx context.Context, id, created string, data []byte) error {
    database, release, err := p.Open(ctx, true)
    if err != nil {
        return err
    }
    defer release()
    _, err = database.ExecContext(ctx, `INSERT INTO cloud_requests(id,created_at,data) VALUES(?,?,?)
        ON CONFLICT(id) DO UPDATE SET data=excluded.data`, id, created, data)
    return err
}

// LoadCloudRequest reads one original request without creating storage.
func (p *Pool) LoadCloudRequest(ctx context.Context, id string) ([]byte, error) {
    database, release, err := p.Open(ctx, false)
    if err != nil {
        return nil, err
    }
    defer release()
    var data []byte
    err = database.QueryRowContext(ctx, "SELECT data FROM cloud_requests WHERE id=?", id).Scan(&data)
    if errors.Is(err, sql.ErrNoRows) {
        err = os.ErrNotExist
    }
    return data, err
}

// ListCloudRequests returns the bounded request inventory in deterministic order.
func (p *Pool) ListCloudRequests(ctx context.Context, limit int) ([][]byte, error) {
    database, release, err := p.Open(ctx, false)
    if os.IsNotExist(err) {
        return [][]byte{}, nil
    }
    if err != nil {
        return nil, err
    }
    defer release()
    rows, err := database.QueryContext(ctx, "SELECT data FROM cloud_requests ORDER BY created_at DESC,id LIMIT ?", limit)
    if err != nil {
        return nil, err
    }
    defer rows.Close()
    result := [][]byte{}
    for rows.Next() {
        var data []byte
        if err := rows.Scan(&data); err != nil {
            return nil, err
        }
        result = append(result, data)
    }
    return result, rows.Err()
}

// PruneCloudRequests removes old settled receipts in the same transaction
// that reads them. The caller classifies which receipts are eligible.
func (p *Pool) PruneCloudRequests(ctx context.Context, threshold, target int, settled func([]byte) bool) error {
    database, release, err := p.Open(ctx, true)
    if err != nil {
        return err
    }
    defer release()
    tx, err := database.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback()
    var total int
    if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM cloud_requests").Scan(&total); err != nil {
        return err
    }
    if total <= threshold {
        return nil
    }
    excess := total - target
    rows, err := tx.QueryContext(ctx, "SELECT id, data FROM cloud_requests ORDER BY created_at ASC, id ASC")
    if err != nil {
        return err
    }
    toDelete := make([]string, 0, min(excess, 1024))
    for len(toDelete) < excess && rows.Next() {
        var id string
        var raw []byte
        if err := rows.Scan(&id, &raw); err != nil {
            rows.Close()
            return err
        }
        if settled(raw) {
            toDelete = append(toDelete, id)
        }
    }
    if err := rows.Err(); err != nil {
        rows.Close()
        return err
    }
    rows.Close()
    for _, id := range toDelete {
        if _, err := tx.ExecContext(ctx, "DELETE FROM cloud_requests WHERE id=?", id); err != nil {
            return err
        }
    }
    return tx.Commit()
}

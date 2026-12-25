package cloud

import "context"

// inventoryScan belongs to one foreground observation. It never stores mutable
// paging state on a shared provider or treats several rounds as one snapshot.
type inventoryScan struct {
    provider Inventory
    offset   int
}

func (s *inventoryScan) read(ctx context.Context, plan Plan, limit int) (InventoryPage, error) {
    return s.provider.Search(ctx, plan, limit, s.offset)
}

func (s *inventoryScan) advance(page InventoryPage) {
    if page.HasMore && page.NextOffset > s.offset {
        s.offset = page.NextOffset
    } else {
        s.offset = 0
    }
}

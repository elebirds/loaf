package cloud

import (
    "context"
    "errors"
)

// inventoryScan belongs to one foreground observation. It never stores mutable
// paging state on a shared provider or treats several rounds as one snapshot.
type inventoryScan struct {
    provider Inventory
    offset   int
    waiting  bool
}

func (s *inventoryScan) read(ctx context.Context, plan Plan, limit int) (InventoryPage, error) {
    page, err := s.provider.Search(ctx, plan, limit, s.offset)
    // A confirmed stock race during pricing is an empty poll when waiting.
    // A single lookup should instead report the provider's explanation.
    if api, ok := errors.AsType[*APIError](err); ok && s.waiting && api.NoStock && !api.Unconfirmed {
        page.Offers = nil
        return page, nil
    }
    return page, err
}

func (s *inventoryScan) advance(page InventoryPage) {
    if page.HasMore && page.NextOffset > s.offset {
        s.offset = page.NextOffset
    } else {
        s.offset = 0
    }
}

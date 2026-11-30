package config

import "github.com/elebirds/loaf/internal/fault"

// StatusSettings controls the number of eligible recent locators queried, not the
// number of status matches returned. A missing value retains the previous scope.
type StatusSettings struct {
    Limit *int `toml:"limit,omitempty"`
}

// ResolveStatusLimit applies scalar overrides with the existing default of 20.
// Zero remains invalid; it must not silently remove the bounded-query guarantee.
func ResolveStatusLimit(layers ...StatusSettings) (int, error) {
    limit := 20
    for _, layer := range layers {
        if layer.Limit == nil {
            continue
        }
        if *layer.Limit < 1 || *layer.Limit > 1000 {
            return 0, fault.Invalid("--limit", "out_of_range", "ps_invalid_limit")
        }
        limit = *layer.Limit
    }
    return limit, nil
}

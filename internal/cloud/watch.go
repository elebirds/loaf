package cloud

import (
    "encoding/json"
)

// Compare semantic inventory values, not timestamps. JSON here is a transient
// comparison key, not an on-disk manifest or a hash/integrity mechanism.
func observationKey(r SearchResult) string {
    // Build only fields which determine the observation's meaning.
    values := make([]any, 0, len(r.Matches))
    for _, o := range r.Matches {
        values = append(values, []any{o.ID, o.Vendor, o.Model, o.GPUCount, o.GPUMemoryGiB, o.CPUs, o.MemoryGiB, o.DiskGiB, o.Region, o.Available, o.ImageAvailable, o.ComputeHourlyPrice, o.StorageDailyPrice, o.Architecture, o.Driver, o.HighestCUDA})
    }
    data, _ := json.Marshal([]any{values, r.RejectedSummary, r.Rejected, r.Examined, r.Complete, r.ScanOffset, r.NextOffset, r.HasMore})
    return string(data)
}

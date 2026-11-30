package client

import (
    "encoding/json"
    "testing"

    "github.com/elebirds/loaf/internal/cloud"
)

func TestCloudSearchOnlyIncludesRejectedOffersOnRequest(t *testing.T) {
    available := false
    p := &m4MockProvider{offers: []cloud.Offer{
        {ID: "one", GPUCount: 1, Available: &available},
        {ID: "two", GPUCount: 2, Available: &available},
    }}
    r, _, _ := m4ResourcesFixture(t, p, nil)
    for _, show := range []bool{false, true} {
        got, err := r.CloudSearch(t.Context(), CloudSearchInput{Limit: 10, ShowRejected: show})
        if err != nil || got.Examined != 2 || len(got.RejectedSummary) != 2 || got.RejectedSummary["no_stock"] != 2 || got.RejectedSummary["gpu_count"] != 1 {
            t.Fatal(got, err)
        }
        if show && len(got.Rejected) != 2 || !show && got.Rejected != nil {
            t.Fatalf("show_rejected=%v: got %v", show, got.Rejected)
        }
        raw, err := json.Marshal(got)
        if err != nil {
            t.Fatal(err)
        }
        var body map[string]json.RawMessage
        if err := json.Unmarshal(raw, &body); err != nil {
            t.Fatal(err)
        }
        if _, ok := body["rejected"]; ok != show || body["rejected_summary"] == nil {
            t.Fatalf("show_rejected=%v: got %s", show, raw)
        }
    }
}

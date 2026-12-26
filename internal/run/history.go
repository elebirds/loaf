package run

import "github.com/elebirds/loaf/internal/fault"

// History lists local submissions. Only dated observations describe execution.
type History struct {
    Source    string `json:"source"`
    Runs      []View `json:"runs"`
    Total     int    `json:"total"`
    Limit     int    `json:"limit"`
    Truncated bool   `json:"truncated"`
}

func (s Service) History(projectID, target string, limit int) (History, error) {
    result := History{Source: "local", Runs: []View{}, Limit: limit}
    if limit < 1 || limit > 1000 {
        return result, fault.Invalid("--limit", "out_of_range", "ps_invalid_limit")
    }
    refs, err := s.Index.Runs(projectID)
    if err != nil {
        return result, err
    }
    for _, ref := range refs {
        if target != "" && ref.Target != target {
            continue
        }
        result.Total++
        if result.Total > limit {
            result.Truncated = true
            continue
        }
        v, err := s.localView(ref)
        if err != nil {
            return result, err
        }
        v.LogTail, v.WorkDir = "", ""
        result.Runs = append(result.Runs, v)
    }
    return result, nil
}

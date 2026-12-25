package policy

import "encoding/json"

// Use JSON null for unknown latency and score after a failed round.
func (h History) MarshalJSON() ([]byte, error) {
	type row struct {
		Timestamp float64  `json:"timestamp"`
		Median    *float64 `json:"median_ms"`
		Score     *float64 `json:"raw_score"`
		Rate      float64  `json:"success_rate"`
		Outage    *bool    `json:"global_outage,omitempty"`
	}
	r := row{Timestamp: h.Timestamp, Rate: h.SuccessRate}
	if h.GlobalOutage || h.explicitOutage {
		r.Outage = &h.GlobalOutage
	}
	if h.MedianMS > 0 {
		r.Median = &h.MedianMS
	}
	if h.RawScore > 0 {
		r.Score = &h.RawScore
	}
	return json.Marshal(r)
}

func (h *History) UnmarshalJSON(b []byte) error {
	type record History
	var row struct {
		record
		Outage *bool `json:"global_outage"`
	}
	if err := json.Unmarshal(b, &row); err != nil {
		return err
	}
	*h = History(row.record)
	if row.Outage != nil {
		h.explicitOutage = true
		h.GlobalOutage = *row.Outage
	}
	return nil
}

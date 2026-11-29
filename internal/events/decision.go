package events

type Decision struct {
	EventID string `json:"event_id"`
	Action  string `json:"action"`
	Reason  string `json:"reason"`
}

// Rule вычисляет решение для предварительно проверенного события.
func Rule(e Event) Decision {
	decision := Decision{
		EventID: e.ID,
		Action:  "observe",
		Reason:  "low_severity",
	}

	if e.Severity >= 7 {
		decision.Action = "review"
		decision.Reason = "high_severity"
	}

	return decision
}

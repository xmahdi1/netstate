package planner

import (
	"encoding/json"
	"slices"

	"github.com/xmahdi1/netstate/internal/driver"
	"github.com/xmahdi1/netstate/internal/intent"
)

type ObservedFieldReview struct {
	Field
	State    string          `json:"state"`
	Value    json.RawMessage `json:"value,omitempty"`
	Redacted bool            `json:"redacted,omitempty"`
}

// ReviewObservationFields exposes only normalized, typed values. Free-form
// descriptions and native egress identifiers remain private.
func ReviewObservationFields(observation driver.Observation) []ObservedFieldReview {
	fields := make([]ObservedFieldReview, 0, len(observation.Fields))
	for _, observed := range observation.Fields {
		field := Field{Device: observation.Device, Resource: observed.Resource, Name: observed.Field}
		entry := ObservedFieldReview{Field: field, State: "unknown"}
		switch observed.State {
		case intent.ObservationAbsent:
			entry.State = "absent"
		case intent.ObservationPresent:
			if value, valid := normalizeValue(field, observed.Value); valid {
				entry.State = "present"
				if privateReviewField(field.Name) {
					entry.Redacted = true
				} else {
					entry.Value = value
				}
			}
		}
		fields = append(fields, entry)
	}
	slices.SortFunc(fields, func(a, b ObservedFieldReview) int { return compareField(a.Field, b.Field) })
	return fields
}

func privateReviewField(name intent.ManagedField) bool {
	return name == "description" || name == "egress"
}

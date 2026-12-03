package domain

import "encoding/json"

// PlannedDelivery describes a delivery intent; it has no database identity
// until the event transaction inserts it.
type PlannedDelivery struct {
	Channel          string
	Destination      string
	Payload          json.RawMessage
	MaxAttempts      int
	TemplateFallback bool
}

type DeliveryPlanner func(Event, Source) ([]PlannedDelivery, error)

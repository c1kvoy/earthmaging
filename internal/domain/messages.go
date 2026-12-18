package domain

import "time"

const (
	QueueNew    = "images.new"
	QueueStatus = "images.status"
)

// NewOrderMessage: api → processor.
type NewOrderMessage struct {
	OrderID     int64     `json:"order_id"`
	ResolutionM float64   `json:"resolution_m"`
	CreatedAt   time.Time `json:"created_at"`
}

// StatusMessage: processor → api.
type StatusMessage struct {
	OrderID  int64     `json:"order_id"`
	Status   Status    `json:"status"`
	ImageURL string    `json:"image_url,omitempty"`
	At       time.Time `json:"at"`
}

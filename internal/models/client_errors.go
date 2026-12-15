package models

import "time"

// ClientError is one failure the contracts desk ran into (a save the service
// refused, a list that would not load), recorded so it can be read on the
// Audit log rather than shown to the user as a pop-up.
type ClientError struct {
	ID         int64     `json:"id"`
	LoggedAt   time.Time `json:"loggedAt"`
	User       string    `json:"user"`
	Area       string    `json:"area"`
	Action     string    `json:"action"`
	Message    string    `json:"message"`
	Page       string    `json:"page"`
	Status     int       `json:"status"`
	ContractID string    `json:"contractId"`
}

// ClientErrorInput is what the desk sends. The user is taken from the
// session, never from the body.
type ClientErrorInput struct {
	Area       string `json:"area"`
	Action     string `json:"action"`
	Message    string `json:"message"`
	Page       string `json:"page"`
	Status     int    `json:"status"`
	ContractID string `json:"contractId"`
}

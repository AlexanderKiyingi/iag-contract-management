package models

// RefusedError is a request the service understood and will not carry out,
// with a message that says why and what to do instead. It answers 409.
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string { return e.Msg }

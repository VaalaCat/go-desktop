// Package errcode carries stable error codes without coupling protocol packages.
package errcode

type coded struct{ code, message string }

func (e *coded) Error() string     { return e.message }
func (e *coded) ErrorCode() string { return e.code }

// New creates a sentinel with a stable code and a human-readable message.
func New(code, message string) error { return &coded{code, message} }

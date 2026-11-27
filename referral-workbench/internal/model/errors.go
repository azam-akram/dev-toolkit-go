package model

import (
	"errors"
	"net/http"
)

// Error is a failure that can be shown to a caller: an HTTP status, a machine-readable code and a message.
// It is sent as JSON in the form {"code": "...", "error": "..."}.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"error"`
}

func (e *Error) Error() string { return e.Message }

// Fail builds an Error.
func Fail(status int, code, message string) error {
	return &Error{Status: status, Code: code, Message: message}
}

// Status returns the HTTP status that describes err: 0 for nil, the status of an Error, and 500 for anything else.
func Status(err error) int {
	if err == nil {
		return 0
	}
	var failure *Error
	if errors.As(err, &failure) {
		return failure.Status
	}
	return http.StatusInternalServerError
}

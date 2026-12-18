package domain

import "fmt"

// Error codes exposed by the HTTP API.
const (
	CodeInvalidRequest    = "invalid_request"
	CodeNotEncrypted      = "not_encrypted"
	CodeUnauthorized      = "unauthorized"
	CodeForbidden         = "forbidden"
	CodeNotFound          = "not_found"
	CodeNameTaken         = "name_taken"
	CodeThreadClaimed     = "thread_claimed"
	CodeInvalidTransition = "invalid_transition"
	CodeTaskExpired       = "task_expired"
	CodeTooLarge          = "too_large"
	CodeInternal          = "internal"
	CodeAuthKeyInvalid    = "auth_key_invalid"
	CodeTooManyRequests   = "too_many_requests"
)

// Error is a business error with a stable code.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// E builds an Error.
func E(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

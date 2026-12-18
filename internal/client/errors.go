package client

import "errors"

// ErrFingerprintChanged is returned (wrapped in *url.Error) when the server
// certificate does not match the pinned fingerprint.
var ErrFingerprintChanged = errors.New("server fingerprint changed")

// APIError is an HTTP answer with status >= 400. Code is empty when the body
// is not the JSON error format (plain-text 404/405 of the mux).
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Message + " (" + e.Code + ")"
}

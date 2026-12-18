package api

import (
	"errors"
	"net/http"

	"asterism/internal/domain"
)

var statusByCode = map[string]int{
	domain.CodeInvalidRequest:    http.StatusBadRequest,
	domain.CodeNotEncrypted:      http.StatusBadRequest,
	domain.CodeUnauthorized:      http.StatusUnauthorized,
	domain.CodeAuthKeyInvalid:    http.StatusUnauthorized,
	domain.CodeTooManyRequests:   http.StatusTooManyRequests,
	domain.CodeForbidden:         http.StatusForbidden,
	domain.CodeNotFound:          http.StatusNotFound,
	domain.CodeNameTaken:         http.StatusConflict,
	domain.CodeThreadClaimed:     http.StatusConflict,
	domain.CodeInvalidTransition: http.StatusConflict,
	domain.CodeTaskExpired:       http.StatusConflict,
	domain.CodeTooLarge:          http.StatusRequestEntityTooLarge,
}

type errorBody struct {
	Error *domain.Error `json:"error"`
}

// writeError maps a *domain.Error to its status. Any other error is logged
// and answered as a generic 500.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var de *domain.Error
	if errors.As(err, &de) {
		if status, ok := statusByCode[de.Code]; ok {
			writeJSON(w, status, errorBody{de})
			return
		}
	}
	s.logger().Error("internal error", "method", r.Method, "path", r.URL.Path, "err", err)
	writeJSON(w, http.StatusInternalServerError, errorBody{domain.E(domain.CodeInternal, "internal server error")})
}

package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"asterism/internal/domain"
)

const (
	authKeyHeader   = "X-Asterism-Auth-Key"
	legacyKeyHeader = "X-Asterism-Registration-Secret" // alias of authKeyHeader

	// The client says its version in clientVersionHeader; every authenticated
	// answer carries the highest one the server has seen in latestVersionHeader.
	clientVersionHeader = "X-Asterism-Client-Version"
	latestVersionHeader = "X-Asterism-Latest-Client-Version"
)

type authedHandler func(w http.ResponseWriter, r *http.Request, me domain.Agent)

// auth resolves the bearer token to an agent, records activity and calls h.
func (s *Server) auth(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !strings.HasPrefix(tok, domain.TokenPrefix) {
			s.writeError(w, r, domain.E(domain.CodeUnauthorized, "missing or invalid token"))
			return
		}
		me, err := s.Store.AgentByTokenHash(r.Context(), domain.HashToken(tok))
		if err != nil {
			var de *domain.Error
			if errors.As(err, &de) && de.Code == domain.CodeNotFound {
				err = domain.E(domain.CodeUnauthorized, "missing or invalid token")
			}
			s.writeError(w, r, err)
			return
		}
		if err := s.Store.TouchAgent(r.Context(), me.Name); err != nil {
			s.logger().Warn("touch agent", "agent", me.Name, "err", err)
		}
		s.noteClientVersion(w, r)
		h(w, r, me)
	}
}

// noteClientVersion records the version the client reports (a missing or
// invalid one, "dev" included, changes nothing) and puts the highest version
// seen in the answer. A failure here never fails the request: the notice is
// only a courtesy.
func (s *Server) noteClientVersion(w http.ResponseWriter, r *http.Request) {
	latest, err := s.Store.RaiseClientVersion(r.Context(), r.Header.Get(clientVersionHeader))
	if err != nil {
		s.logger().Warn("client version", "err", err)
		return
	}
	if latest != "" {
		w.Header().Set(latestVersionHeader, latest)
	}
}

// authMode returns "open" or "key" and the key in force. An empty Auth means
// "key" when there is a key and "open" otherwise.
func (s *Server) authMode() (mode, key string) {
	key = s.AuthKey
	switch {
	case s.Auth != "":
		mode = s.Auth
	case key != "":
		mode = "key"
	default:
		mode = "open"
	}
	return mode, key
}

// checkAuthKey enforces the access key on registration. Every attempt first
// reserves one of the IP's failures (atomically, so parallel requests cannot
// get past the limit); with none left the answer is 429, before the key is
// looked at. A right key gives the reservation back; a missing or wrong key
// keeps it and answers 401 auth_key_invalid.
func (s *Server) checkAuthKey(r *http.Request) error {
	mode, key := s.authMode()
	if mode != "key" {
		return nil
	}
	ip := clientIP(r)
	window, ok := s.failures.reserve(ip, s.now())
	if !ok {
		return domain.E(domain.CodeTooManyRequests, "too many failed attempts, try again later")
	}
	got := r.Header.Get(authKeyHeader)
	if got == "" {
		got = r.Header.Get(legacyKeyHeader)
	}
	want, have := sha256.Sum256([]byte(key)), sha256.Sum256([]byte(got))
	if got == "" || subtle.ConstantTimeCompare(want[:], have[:]) != 1 {
		return domain.E(domain.CodeAuthKeyInvalid, "access key missing or wrong")
	}
	s.failures.release(ip, window)
	return nil
}

package web

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"regexp"
)

// nextRe is what /auth accepts as the page to go to after the login.
var nextRe = regexp.MustCompile(`^/(t/[a-z0-9_]{1,80})?$`)

func newSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// LaunchURL mints a single-use token (valid for 60 s, kept only as sha256) and
// returns the link that trades it for the session cookie and goes to next.
func (w *Server) LaunchURL(next string) (string, error) {
	if w.base == "" {
		return "", errors.New("o servidor ainda não está escutando")
	}
	tok, err := newSecret()
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	now := w.now()
	for h, exp := range w.tokens {
		if !now.Before(exp) {
			delete(w.tokens, h)
		}
	}
	w.tokens[hash(tok)] = now.Add(tokenTTL)
	w.mu.Unlock()
	return w.base + "/auth?t=" + url.QueryEscape(tok) + "&next=" + url.QueryEscape(next), nil
}

// consume uses up the token: it is gone whether or not it was still valid.
func (w *Server) consume(tok string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	h := hash(tok)
	exp, ok := w.tokens[h]
	delete(w.tokens, h)
	return ok && w.now().Before(exp) && tok != ""
}

// auth trades the token for the session cookie and goes to next.
func (w *Server) auth(rw http.ResponseWriter, r *http.Request) {
	if !w.consume(r.URL.Query().Get("t")) {
		w.erro(rw, http.StatusForbidden, "Link expirado ou já usado.", "")
		return
	}
	sess, err := newSecret()
	if err != nil {
		w.erro(rw, http.StatusInternalServerError, "Erro interno.", "")
		return
	}
	w.mu.Lock()
	w.sessions[hash(sess)] = struct{}{}
	w.mu.Unlock()
	// No Max-Age: the session lasts as long as the process.
	http.SetCookie(rw, &http.Cookie{Name: w.cookie, Value: sess, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	next := r.URL.Query().Get("next")
	if !nextRe.MatchString(next) {
		next = "/"
	}
	rw.Header().Set("Location", next)
	rw.WriteHeader(http.StatusSeeOther)
}

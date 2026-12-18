package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// The launch protocol proves, to each side, that the other knows the secret of
// web.json, and the secret never crosses the wire:
//
//  1. POST /api/launch/nonce -> {"nonce"}: a single-use nonce of the server, 10 s.
//  2. POST /api/launch {"nonce","cnonce","next","mac"}: cnonce is the client's own
//     nonce and mac = HMAC(secret, "req", nonce, cnonce, next). The nonce is
//     burnt whatever the answer, so a captured request is useless (401).
//  3. The answer {"url","mac"} has mac = HMAC(secret, "resp", cnonce, url): only
//     the owner of the secret can make it, and cnonce is fresh, so it cannot be
//     replayed. `open` checks it before it opens anything.
const (
	nonceTTL  = 10 * time.Second
	maxNonces = 256

	labelReq  = "asterism-launch-req"
	labelResp = "asterism-launch-resp"
)

// launchReq is the body of POST /api/launch.
type launchReq struct {
	Nonce  string `json:"nonce"`
	CNonce string `json:"cnonce"`
	Next   string `json:"next"`
	MAC    string `json:"mac"`
}

// launchResp is the answer of POST /api/launch.
type launchResp struct {
	URL string `json:"url"`
	MAC string `json:"mac"`
}

// launchMAC is HMAC-SHA256(secret, label || len(part) || part ...), base64url;
// the lengths make the concatenation unambiguous.
func launchMAC(secret, label string, parts ...string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(label))
	for _, p := range parts {
		m.Write(binary.BigEndian.AppendUint32(nil, uint32(len(p))))
		m.Write([]byte(p))
	}
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// launchNonce is POST /api/launch/nonce.
func (w *Server) launchNonce(rw http.ResponseWriter, r *http.Request) {
	n, err := newSecret()
	if err != nil {
		writeJSON(rw, http.StatusInternalServerError, map[string]string{"erro": "erro interno"})
		return
	}
	w.mu.Lock()
	now := w.now()
	for k, exp := range w.nonces {
		if !now.Before(exp) {
			delete(w.nonces, k)
		}
	}
	full := len(w.nonces) >= maxNonces
	if !full {
		w.nonces[n] = now.Add(nonceTTL)
	}
	w.mu.Unlock()
	if full {
		writeJSON(rw, http.StatusTooManyRequests, map[string]string{"erro": "muitos desafios abertos"})
		return
	}
	writeJSON(rw, http.StatusOK, map[string]string{"nonce": n})
}

// useNonce burns the nonce: it is gone whether or not it was still valid.
func (w *Server) useNonce(n string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	exp, ok := w.nonces[n]
	delete(w.nonces, n)
	return ok && w.now().Before(exp)
}

// launch is POST /api/launch (see the protocol above; no cookie, no Origin,
// which the guard already refused). It returns a single-use link to the page next.
func (w *Server) launch(rw http.ResponseWriter, r *http.Request) {
	var req launchReq
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(rw, http.StatusBadRequest, map[string]string{"erro": "corpo inválido"})
		return
	}
	fresh := w.useNonce(req.Nonce)
	want := launchMAC(w.secret, labelReq, req.Nonce, req.CNonce, req.Next)
	if !fresh || req.CNonce == "" || !hmac.Equal([]byte(want), []byte(req.MAC)) {
		writeJSON(rw, http.StatusUnauthorized, map[string]string{"erro": "não autorizado"})
		return
	}
	next := req.Next
	if next == "" {
		next = "/"
	}
	if !nextRe.MatchString(next) {
		writeJSON(rw, http.StatusBadRequest, map[string]string{"erro": "next inválido"})
		return
	}
	link, err := w.LaunchURL(next)
	if err != nil {
		writeJSON(rw, http.StatusInternalServerError, map[string]string{"erro": "erro interno"})
		return
	}
	writeJSON(rw, http.StatusOK, launchResp{URL: link, MAC: launchMAC(w.secret, labelResp, req.CNonce, link)})
}

func writeJSON(rw http.ResponseWriter, status int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(v)
}

package admin

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

func (h *handler) authorize(r *http.Request) bool {
	if h.cfg.APIToken == "" {
		return true
	}
	token := r.Header.Get("X-Admin-Token")
	if token == "" {
		auth := r.Header.Get("Authorization")
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			token = strings.TrimSpace(auth[len("Bearer "):])
		}
	}
	if token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(h.cfg.APIToken)) == 1
}

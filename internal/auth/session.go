package auth

import (
	"net/http"
	"strings"
	"time"
)

// SessionCookieName is the name of the session cookie set on a successful auth.
const SessionCookieName = "shortlinks_session"

// NewSessionToken returns a fresh URL-safe session token over 32 random bytes.
// It is exported so the login (#0016) and recovery (#0017) ceremonies mint
// tokens the same way as registration.
func NewSessionToken() (string, error) {
	return randomURLToken(sessionTokenLen)
}

// SetSessionCookie writes the session cookie on the response with the security
// attributes mandated by the PRD: HttpOnly, Secure, SameSite=Strict, scoped to
// the whole site, expiring with the session row.
//
// This is the single place cookie attributes are defined so every auth flow
// (registration, login, recovery) produces an identical cookie.
//
// It replaces a session cookie already on the response, such as the one the
// session guard re-issues on every signed-in request (#0199), so a handler that
// signs in afresh sends exactly one.
func SetSessionCookie(w http.ResponseWriter, token string, expiresAt time.Time) {
	dropSessionCookie(w.Header())
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expiresAt,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

// ClearSessionCookie expires the session cookie in the browser, with the
// attributes SetSessionCookie uses so the deletion is accepted. Like
// SetSessionCookie it replaces a session cookie already on the response: a
// sign-out behind the session guard must not also send the guard's re-issued
// cookie (#0199).
func ClearSessionCookie(w http.ResponseWriter) {
	dropSessionCookie(w.Header())
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

// dropSessionCookie removes any session cookie already queued on h, keeping
// every other Set-Cookie.
func dropSessionCookie(h http.Header) {
	vals := h.Values("Set-Cookie")
	if len(vals) == 0 {
		return
	}
	h.Del("Set-Cookie")
	for _, v := range vals {
		if !strings.HasPrefix(v, SessionCookieName+"=") {
			h.Add("Set-Cookie", v)
		}
	}
}

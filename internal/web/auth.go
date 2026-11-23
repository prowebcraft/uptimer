package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	cookieName = "uptimer_session"
	sessionTTL = 30 * 24 * time.Hour
)

type auth struct {
	user     string
	password string
	hash     []byte
	secret   []byte
	secure   bool

	mu       sync.Mutex
	failures map[string][]time.Time
}

func (a *auth) sign(parts ...string) string {
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(strings.Join(parts, "|")))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *auth) checkCredentials(user, pass string) bool {
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(a.user)) == 1
	var passOK bool
	if len(a.hash) > 0 {
		passOK = bcrypt.CompareHashAndPassword(a.hash, []byte(pass)) == nil
	} else {
		passOK = subtle.ConstantTimeCompare([]byte(pass), []byte(a.password)) == 1
	}
	return userOK && passOK
}

// tooManyFailures implements a simple per-IP brute force protection (10 failures / 15 min).
func (a *auth) tooManyFailures(ip string, add bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := time.Now().Add(-15 * time.Minute)
	list := a.failures[ip][:0]
	for _, t := range a.failures[ip] {
		if t.After(cutoff) {
			list = append(list, t)
		}
	}
	if add {
		list = append(list, time.Now())
	}
	if len(list) == 0 {
		delete(a.failures, ip)
	} else {
		a.failures[ip] = list
	}
	return len(list) >= 10
}

func (a *auth) issue(w http.ResponseWriter) {
	exp := strconv.FormatInt(time.Now().Add(sessionTTL).Unix(), 10)
	value := exp + "." + a.sign("session", a.user, exp)
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/", HttpOnly: true, Secure: a.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL.Seconds()),
	})
}

func (a *auth) clear(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: a.secure})
}

// session returns the cookie value when the session is valid.
func (a *auth) session(r *http.Request) (string, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	exp, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return "", false
	}
	ts, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || time.Now().Unix() > ts {
		return "", false
	}
	if !hmac.Equal([]byte(sig), []byte(a.sign("session", a.user, exp))) {
		return "", false
	}
	return c.Value, true
}

func (a *auth) csrfToken(session string) string { return a.sign("csrf", session) }

func (a *auth) validCSRF(r *http.Request, session string) bool {
	tok := r.Header.Get("X-CSRF-Token")
	if tok == "" {
		tok = r.PostFormValue("_csrf")
	}
	return tok != "" && hmac.Equal([]byte(tok), []byte(a.csrfToken(session)))
}

func clientIP(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return host
}

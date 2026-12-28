package server

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	oidcStart        = "/auth/oidc"
	oidcCallback     = "/auth/oidc/callback"
	oidcFlowCookie   = "__Host-degitide_oidc"
	oidcFlowLifetime = 5 * time.Minute
)

type oidcFlow struct {
	state, nonce, verifier string
	expires                time.Time
}

// OIDCLogin serves a single administrator. Only opaque random handles reach
// the browser. Provider tokens are discarded after checking the ID token.
type OIDCLogin struct {
	issuer, host, subject string
	only                  bool
	client                *http.Client
	discovery             sync.Mutex
	oauth                 oauth2.Config
	verifier              *oidc.IDTokenVerifier

	mu       sync.Mutex
	pending  map[string]oidcFlow
	sessions map[string]time.Time
}

func LoadOIDC(allowedHosts string) (*OIDCLogin, error) {
	issuer := os.Getenv("DEGITIDE_OIDC_ISSUER")
	origin := os.Getenv("DEGITIDE_OIDC_ORIGIN")
	id := os.Getenv("DEGITIDE_OIDC_CLIENT_ID")
	secret := os.Getenv("DEGITIDE_OIDC_CLIENT_SECRET")
	file := os.Getenv("DEGITIDE_OIDC_CLIENT_SECRET_FILE")
	subject := os.Getenv("DEGITIDE_OIDC_SUBJECT")
	mode := os.Getenv("DEGITIDE_OIDC_ONLY")
	only := false
	if mode != "" {
		var err error
		if only, err = strconv.ParseBool(mode); err != nil {
			return nil, errors.New("DEGITIDE_OIDC_ONLY must be true or false")
		}
	}
	if !only && issuer == "" && origin == "" && id == "" && secret == "" && file == "" && subject == "" {
		return nil, nil
	}
	if file != "" {
		if secret != "" {
			return nil, errors.New("set only one OIDC client secret source")
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, errors.New("cannot read OIDC client secret file")
		}
		secret = strings.TrimSpace(string(data))
	}
	if strings.TrimSpace(id) == "" || strings.TrimSpace(secret) == "" || strings.TrimSpace(subject) == "" {
		return nil, errors.New("OIDC requires a client ID, client secret and administrator subject")
	}
	if !oidcHTTPS(issuer) {
		return nil, errors.New("OIDC issuer must be an HTTPS URL without query or fragment")
	}
	u, err := url.Parse(origin)
	if err != nil || !oidcHTTPS(origin) || origin != "https://"+u.Host {
		return nil, errors.New("OIDC origin must be the HTTPS dashboard origin without a trailing slash")
	}
	allowed := false
	for _, host := range strings.Split(allowedHosts, ",") {
		if normalizeHostname(host) == normalizeHostname(u.Host) {
			allowed = true
		}
	}
	if !allowed {
		return nil, errors.New("add the OIDC dashboard host to DEGITIDE_ALLOWED_HOSTS")
	}
	return &OIDCLogin{
		issuer: issuer, subject: subject, host: u.Host, only: only,
		client:  &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		oauth:   oauth2.Config{ClientID: id, ClientSecret: secret, RedirectURL: origin + oidcCallback, Scopes: []string{oidc.ScopeOpenID}},
		pending: make(map[string]oidcFlow), sessions: make(map[string]time.Time),
	}, nil
}

func oidcHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(raw, "?#")
}

// Discover on first use so an unavailable provider never blocks startup or sync.
func (l *OIDCLogin) discover(ctx context.Context) bool {
	l.discovery.Lock()
	defer l.discovery.Unlock()
	if l.verifier != nil {
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, l.client), l.issuer)
	if err != nil {
		return false
	}
	endpoint := provider.Endpoint()
	var metadata struct {
		Keys string `json:"jwks_uri"`
	}
	if provider.Claims(&metadata) != nil || !oidcHTTPS(endpoint.AuthURL) || !oidcHTTPS(endpoint.TokenURL) || !oidcHTTPS(metadata.Keys) {
		return false
	}
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	l.oauth.Endpoint = endpoint
	l.verifier = provider.Verifier(&oidc.Config{ClientID: l.oauth.ClientID})
	return true
}

func (l *OIDCLogin) validOrigin(r *http.Request) bool {
	return requestIsSecure(r) && strings.EqualFold(r.Host, l.host)
}

func (l *OIDCLogin) start(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet || !l.validOrigin(r) {
		http.Error(w, "Use the configured HTTPS dashboard address.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if !l.discover(ctx) {
		log.Print("OIDC discovery failed")
		http.Redirect(w, r, "/login?error=oidc", http.StatusSeeOther)
		return
	}
	handle := rand.Text()
	flow := oidcFlow{state: rand.Text(), nonce: rand.Text(), verifier: oauth2.GenerateVerifier(), expires: time.Now().Add(oidcFlowLifetime)}
	l.mu.Lock()
	maps.DeleteFunc(l.pending, func(_ string, f oidcFlow) bool { return time.Now().After(f.expires) })
	if old, err := r.Cookie(oidcFlowCookie); err == nil {
		delete(l.pending, old.Value)
	}
	if len(l.pending) >= 256 {
		l.mu.Unlock()
		http.Error(w, "Too many pending sign-ins. Try again later.", http.StatusTooManyRequests)
		return
	}
	l.pending[handle] = flow
	l.mu.Unlock()
	setFlowCookie(w, handle, int(oidcFlowLifetime.Seconds()))
	http.Redirect(w, r, l.oauth.AuthCodeURL(flow.state, oidc.Nonce(flow.nonce), oauth2.S256ChallengeOption(flow.verifier)), http.StatusSeeOther)
}

func setFlowCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: oidcFlowCookie, Value: value, Path: "/", MaxAge: age, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (l *OIDCLogin) takeFlow(r *http.Request, state string) (oidcFlow, bool) {
	cookie, err := r.Cookie(oidcFlowCookie)
	if err != nil {
		return oidcFlow{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.pending[cookie.Value]
	if !ok || state != f.state {
		return oidcFlow{}, false
	}
	delete(l.pending, cookie.Value)
	return f, time.Now().Before(f.expires)
}

func (l *OIDCLogin) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if r.Method != http.MethodGet || !l.validOrigin(r) || err != nil || len(q["state"]) != 1 || len(q["iss"]) > 1 || (q.Has("iss") && q.Get("iss") != l.issuer) {
		http.Error(w, "Invalid sign-in callback.", http.StatusBadRequest)
		return
	}
	f, ok := l.takeFlow(r, q.Get("state"))
	if !ok {
		http.Error(w, "Sign-in expired. Start again from the dashboard.", http.StatusBadRequest)
		return
	}
	setFlowCookie(w, "", -1)
	// Render a same-origin document before navigating. An HTTP redirect would
	// carry cross-site Fetch Metadata and omit the strict session cookie.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if !q.Has("error") && len(q["code"]) == 1 && q.Get("code") != "" {
		if expiry, ok := l.exchange(r.Context(), f, q.Get("code")); ok {
			handle := rand.Text()
			l.mu.Lock()
			maps.DeleteFunc(l.sessions, func(_ string, expiry time.Time) bool { return time.Now().After(expiry) })
			l.sessions[handle] = expiry
			l.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: dashboardSessionCookie, Value: handle, Path: "/", Expires: expiry, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			_, _ = w.Write([]byte(`<!doctype html><meta http-equiv="refresh" content="0;url=/"><a href="/">Open dashboard</a>`))
			return
		}
	}
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`<!doctype html><meta http-equiv="refresh" content="0;url=/login?error=oidc"><a href="/login">Sign-in failed. Try again</a>`))
}

func (l *OIDCLogin) exchange(ctx context.Context, f oidcFlow, code string) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, l.client), 15*time.Second)
	defer cancel()
	token, err := l.oauth.Exchange(ctx, code, oauth2.VerifierOption(f.verifier))
	if err != nil {
		log.Print("OIDC code exchange failed")
		return time.Time{}, false
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := l.verifier.Verify(ctx, raw)
	var claims struct {
		AuthorizedParty string `json:"azp"`
	}
	if err != nil || id.Nonce != f.nonce || id.Subject != l.subject || len(id.Audience) != 1 ||
		id.Claims(&claims) != nil || (claims.AuthorizedParty != "" && claims.AuthorizedParty != l.oauth.ClientID) {
		log.Print("OIDC identity verification failed")
		return time.Time{}, false
	}
	expiry := id.Expiry
	if limit := time.Now().Add(time.Hour); expiry.After(limit) {
		expiry = limit
	}
	return expiry, true
}

func (l *OIDCLogin) authenticated(r *http.Request) bool {
	cookie, err := r.Cookie(dashboardSessionCookie)
	if err != nil || !l.validOrigin(r) {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Now().Before(l.sessions[cookie.Value])
}

func (l *OIDCLogin) logout(r *http.Request) {
	if cookie, err := r.Cookie(dashboardSessionCookie); err == nil {
		l.mu.Lock()
		delete(l.sessions, cookie.Value)
		l.mu.Unlock()
	}
}

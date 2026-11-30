package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/tatoalo/degitide/internal/db"
)

var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSONStatus(w, status, map[string]string{"error": code})
}

func parseOAuthForm(w http.ResponseWriter, r *http.Request) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		oauthError(w, 400, "invalid_request")
		return false
	}
	for key, values := range r.PostForm {
		if key != "account" && len(values) != 1 {
			oauthError(w, 400, "invalid_request")
			return false
		}
	}
	return true
}

func validMCPResource(values url.Values, resource string) bool {
	targets, ok := values["resource"]
	return !ok || (len(targets) == 1 && targets[0] == resource)
}

func (s *Server) oauthClient(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !parseOAuthForm(w, r) {
		return "", false
	}
	id, secret := r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	if r.Header.Get("Authorization") != "" {
		user, password, ok := r.BasicAuth()
		user, userErr := url.QueryUnescape(user)
		password, passwordErr := url.QueryUnescape(password)
		if !ok || userErr != nil || passwordErr != nil || r.PostForm.Has("client_secret") || (id != "" && id != user) {
			oauthError(w, 400, "invalid_request")
			return "", false
		}
		id, secret = user, password
	}
	client, ok := s.options.MCP.Clients[id]
	if !ok || secret == "" || subtle.ConstantTimeCompare([]byte(secretHash(secret)), []byte(client.SecretHash)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="degitide-mcp"`)
		oauthError(w, 401, "invalid_client")
		return "", false
	}
	return id, true
}

func (s *Server) tokenMCP(w http.ResponseWriter, r *http.Request) {
	id, ok := s.oauthClient(w, r)
	if !ok {
		return
	}
	resource := s.options.MCP.Origin + "/mcp"
	form := r.PostForm
	if !validMCPResource(form, resource) {
		oauthError(w, 400, "invalid_target")
		return
	}
	if scope := form.Get("scope"); scope != "" && scope != portfolioScope {
		oauthError(w, 400, "invalid_scope")
		return
	}
	now := time.Now().UTC()
	callback := s.options.MCP.Clients[id].RedirectURI
	matching := s.db.WithContext(r.Context()).Model(&db.MCPGrant{}).
		Where("client_id = ? AND redirect_uri = ? AND resource = ? AND expires_at > ?", id, callback, resource, now)
	access, refresh := rand.Text(), rand.Text()
	const lifetime = 15 * time.Minute
	update := map[string]any{"access_hash": secretHash(access), "access_expires_at": now.Add(lifetime), "refresh_hash": secretHash(refresh)}
	switch form.Get("grant_type") {
	case "authorization_code":
		verifier := form.Get("code_verifier")
		invalidRedirect := form.Has("redirect_uri") && form.Get("redirect_uri") != callback
		if !verifierPattern.MatchString(verifier) || form.Get("code") == "" || invalidRedirect {
			oauthError(w, 400, "invalid_grant")
			return
		}
		digest := sha256.Sum256([]byte(verifier))
		matching = matching.Where("code_hash = ? AND challenge = ?", secretHash(form.Get("code")), base64.RawURLEncoding.EncodeToString(digest[:]))
		update["code_hash"], update["challenge"] = "", ""
		update["expires_at"] = now.Add(30 * 24 * time.Hour)
	case "refresh_token":
		if form.Get("refresh_token") == "" {
			oauthError(w, 400, "invalid_grant")
			return
		}
		matching = matching.Where("refresh_hash = ?", secretHash(form.Get("refresh_token")))
	default:
		oauthError(w, 400, "unsupported_grant_type")
		return
	}
	updated := matching.Updates(update)
	if updated.Error != nil {
		oauthError(w, 500, "server_error")
		return
	}
	if updated.RowsAffected != 1 {
		oauthError(w, 400, "invalid_grant")
		return
	}
	writeJSON(w, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": int(lifetime.Seconds()),
		"refresh_token": refresh, "scope": portfolioScope,
	})
}

func (s *Server) revokeMCPToken(w http.ResponseWriter, r *http.Request) {
	id, ok := s.oauthClient(w, r)
	if !ok {
		return
	}
	if r.PostForm.Get("token") == "" {
		oauthError(w, 400, "invalid_request")
		return
	}
	hash := secretHash(r.PostForm.Get("token"))
	result := s.db.WithContext(r.Context()).
		Where("client_id = ? AND resource = ? AND (refresh_hash = ? OR access_hash = ?)", id, s.options.MCP.Origin+"/mcp", hash, hash).
		Delete(&db.MCPGrant{})
	if result.Error != nil {
		oauthError(w, 500, "server_error")
		return
	}
	w.WriteHeader(http.StatusOK)
}

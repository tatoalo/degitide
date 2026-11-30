package server

import (
	"crypto/rand"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tatoalo/degitide/internal/db"
	"gorm.io/gorm"
)

var mcpConsentPage = template.Must(template.ParseFS(webFiles, "static/mcp-consent.html"))

type consentPage struct {
	ClientID   string
	ClientName string
	CSRF       string
	Approval   string
	Accounts   []db.Account
	Error      string
}

func (s *Server) renderConsent(w http.ResponseWriter, r *http.Request, status int, page consentPage) {
	token, err := authCSRFTokenForRequest(r)
	if err != nil {
		oauthError(w, 500, "server_error")
		return
	}
	page.CSRF = token
	client := s.options.MCP.Clients[page.ClientID]
	page.ClientName = strings.TrimSpace(client.Name)
	callback, _ := url.Parse(client.RedirectURI)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://"+callback.Host+"; style-src 'self'; font-src 'self'; img-src 'self'")
	setAuthCSRFCookie(w, r, token)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	_ = mcpConsentPage.Execute(w, page)
}

func (s *Server) authorizeMCP(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		oauthError(w, 400, "invalid_request")
		return
	}
	for _, values := range query {
		if len(values) != 1 {
			oauthError(w, 400, "invalid_request")
			return
		}
	}
	id := query.Get("client_id")
	client, ok := s.options.MCP.Clients[id]
	if !ok || query.Get("redirect_uri") != client.RedirectURI {
		oauthError(w, 400, "invalid_request")
		return
	}
	callback, _ := url.Parse(client.RedirectURI)
	redirectError := func(code string) { s.oauthRedirect(w, r, callback, query.Get("state"), "error", code) }
	if query.Get("response_type") != "code" {
		redirectError("unsupported_response_type")
		return
	}
	if scope := query.Get("scope"); scope != "" && scope != portfolioScope {
		redirectError("invalid_scope")
		return
	}
	resource := s.options.MCP.Origin + "/mcp"
	if !validMCPResource(query, resource) {
		redirectError("invalid_target")
		return
	}
	challenge := query.Get("code_challenge")
	if query.Get("code_challenge_method") != "S256" || !validAuthCSRFToken(challenge) || len(query.Get("state")) > 2048 {
		redirectError("invalid_request")
		return
	}
	page := consentPage{ClientID: id}
	if r.Method == http.MethodGet {
		s.renderConsent(w, r, 200, page)
		return
	}
	if !parseConsentForm(w, r) {
		return
	}
	admin, err := s.db.GetAdmin()
	if err != nil || admin == nil {
		oauthError(w, 503, "temporarily_unavailable")
		return
	}
	if !beginPasswordWork() {
		oauthError(w, 429, "temporarily_unavailable")
		return
	}
	valid := verifyAdminCredentials(admin, r.PostForm.Get("username"), r.PostForm.Get("password"))
	endPasswordWork()
	if !valid {
		page.Error = "Check your Degitide username and password."
		s.renderConsent(w, r, 401, page)
		return
	}
	page.Accounts, err = s.db.Accounts()
	if err != nil {
		oauthError(w, 500, "server_error")
		return
	}
	page.Approval = rand.Text()
	now := time.Now().UTC()
	grant := db.MCPGrant{
		ID: rand.Text(), ClientID: id, Resource: resource,
		RedirectURI: client.RedirectURI, State: query.Get("state"), Challenge: challenge,
		ApprovalHash: secretHash(r.PostForm.Get(authCSRFField) + ":" + page.Approval),
		ExpiresAt:    now.Add(5 * time.Minute),
	}
	if err := s.db.Where("expires_at <= ?", now).Delete(&db.MCPGrant{}).Error; err != nil {
		oauthError(w, 500, "server_error")
		return
	}
	if err := s.db.Create(&grant).Error; err != nil {
		oauthError(w, 500, "server_error")
		return
	}
	s.renderConsent(w, r, 200, page)
}

func parseConsentForm(w http.ResponseWriter, r *http.Request) bool {
	if !parseOAuthForm(w, r) {
		return false
	}
	if authCSRFRejection(r) != "" {
		oauthError(w, 403, "invalid_request")
		return false
	}
	return true
}

func (s *Server) consentMCP(w http.ResponseWriter, r *http.Request) {
	if !parseConsentForm(w, r) {
		return
	}
	now := time.Now().UTC()
	approvalHash := secretHash(r.PostForm.Get(authCSRFField) + ":" + r.PostForm.Get("approval"))
	pending := s.db.WithContext(r.Context()).Model(&db.MCPGrant{}).
		Where("approval_hash = ? AND resource = ? AND expires_at > ?", approvalHash, s.options.MCP.Origin+"/mcp", now)
	var grant db.MCPGrant
	read := pending.Session(&gorm.Session{}).Limit(1).Find(&grant)
	if read.Error != nil {
		oauthError(w, 500, "server_error")
		return
	}
	if read.RowsAffected != 1 || !s.registeredGrant(grant) {
		oauthError(w, 400, "invalid_request")
		return
	}
	callback, _ := url.Parse(grant.RedirectURI)
	if r.PostForm.Get("decision") == "deny" {
		if err := pending.Delete(&db.MCPGrant{}).Error; err != nil {
			oauthError(w, 500, "server_error")
			return
		}
		s.oauthRedirect(w, r, callback, grant.State, "error", "access_denied")
		return
	}
	ids := r.PostForm["account"]
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if r.PostForm.Get("decision") != "allow" || len(ids) == 0 {
		accounts, err := s.db.Accounts()
		if err != nil {
			oauthError(w, 500, "server_error")
			return
		}
		s.renderConsent(w, r, 400, consentPage{ClientID: grant.ClientID, Approval: r.PostForm.Get("approval"), Accounts: accounts, Error: "Choose at least one account to share."})
		return
	}
	var count int64
	if err := s.db.Model(&db.Account{}).Where("id IN ?", ids).Count(&count).Error; err != nil {
		oauthError(w, 500, "server_error")
		return
	}
	if count != int64(len(ids)) {
		oauthError(w, 400, "invalid_request")
		return
	}
	code := rand.Text()
	updated := pending.Updates(map[string]any{
		"approval_hash": "", "state": "", "accounts": strings.Join(ids, " "),
		"code_hash": secretHash(code), "expires_at": now.Add(5 * time.Minute),
	})
	if updated.Error != nil {
		oauthError(w, 500, "server_error")
		return
	}
	if updated.RowsAffected != 1 {
		oauthError(w, 400, "invalid_request")
		return
	}
	s.oauthRedirect(w, r, callback, grant.State, "code", code)
}

func (s *Server) oauthRedirect(w http.ResponseWriter, r *http.Request, callback *url.URL, state, key, value string) {
	query := callback.Query()
	query.Set(key, value)
	query.Set("iss", s.options.MCP.Origin)
	if state != "" {
		query.Set("state", state)
	}
	callback.RawQuery = query.Encode()
	http.Redirect(w, r, callback.String(), http.StatusSeeOther)
}

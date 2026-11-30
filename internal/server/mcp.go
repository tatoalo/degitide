package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/tatoalo/degitide/internal/db"
)

const portfolioScope = "portfolio:read"
const resourceMetadataPath = "/.well-known/oauth-protected-resource/mcp"

func (s *Server) mcpRouter(dashboard http.Handler) http.Handler {
	cfg := s.options.MCP
	origin, _ := url.Parse(cfg.Origin)
	resource := cfg.Origin + "/mcp"
	mux := http.NewServeMux()
	metadata := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource: resource, AuthorizationServers: []string{cfg.Origin}, ScopesSupported: []string{portfolioScope},
	})
	mux.Handle(resourceMetadataPath, metadata)
	mux.Handle("/.well-known/oauth-protected-resource", metadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                 cfg.Origin,
			"authorization_endpoint": cfg.Origin + "/oauth/authorize",
			"token_endpoint":         cfg.Origin + "/oauth/token",
			"revocation_endpoint":    cfg.Origin + "/oauth/revoke",
			"authorization_response_iss_parameter_supported": true,
			"scopes_supported":                           []string{portfolioScope},
			"response_types_supported":                   []string{"code"},
			"grant_types_supported":                      []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":           []string{"S256"},
			"token_endpoint_auth_methods_supported":      []string{"client_secret_basic", "client_secret_post"},
			"revocation_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		})
	})
	mux.HandleFunc("GET /oauth/authorize", s.authorizeMCP)
	mux.HandleFunc("POST /oauth/authorize", s.authorizeMCP)
	mux.HandleFunc("POST /oauth/consent", s.consentMCP)
	mux.HandleFunc("POST /oauth/token", s.tokenMCP)
	mux.HandleFunc("POST /oauth/revoke", s.revokeMCPToken)
	for _, path := range []string{"/auth.css", "/base.css", "/brand.svg", "/fonts/plex-mono.woff2", "/fonts/manrope.woff2"} {
		mux.Handle("GET "+path, s.mux)
	}
	verify := auth.RequireBearerToken(s.verifyMCPToken, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: cfg.Origin + resourceMetadataPath, Scopes: []string{portfolioScope},
	})
	mux.Handle("/mcp", verify(s.mcpTools()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if normalizeHostname(r.Host) != normalizeHostname(origin.Host) {
			dashboard.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !requestIsSecure(r) || !strings.EqualFold(r.Host, origin.Host) {
			http.Error(w, "use the configured MCP HTTPS origin", http.StatusBadRequest)
			return
		}
		browserOrigin := r.Header.Get("Origin") != "" || (r.Method == http.MethodPost && r.Header.Get("Sec-Fetch-Site") != "")
		if browserOrigin && !requestHasSameOrigin(r) {
			http.Error(w, "origin denied", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) verifyMCPToken(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	var grant db.MCPGrant
	row := s.db.WithContext(ctx).
		Where("access_hash = ? AND resource = ? AND expires_at > ?", secretHash(token), s.options.MCP.Origin+"/mcp", time.Now().UTC()).
		Limit(1).Find(&grant)
	if row.Error != nil {
		return nil, errors.New("connection store unavailable")
	}
	if row.RowsAffected != 1 || !s.registeredGrant(grant) {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{
		UserID: grant.ID, Scopes: []string{portfolioScope}, Expiration: grant.AccessExpiresAt,
		Extra: map[string]any{"accounts": strings.Fields(grant.Accounts)},
	}, nil
}

func (s *Server) registeredGrant(grant db.MCPGrant) bool {
	client, ok := s.options.MCP.Clients[grant.ClientID]
	return ok && client.RedirectURI == grant.RedirectURI
}

func (s *Server) mcpGrantSummaries(ctx context.Context) ([]map[string]any, error) {
	var grants []db.MCPGrant
	err := s.db.WithContext(ctx).Select("id, client_id, resource, redirect_uri, accounts, code_hash, created_at, expires_at").
		Where("accounts <> '' AND expires_at > ?", time.Now().UTC()).
		Order("created_at DESC, id").Find(&grants).Error
	if err != nil {
		return nil, errors.New("connection store unavailable")
	}
	rows := make([]map[string]any, 0, len(grants))
	for _, g := range grants {
		status := "active"
		if g.Resource != s.options.MCP.Origin+"/mcp" || !s.registeredGrant(g) {
			status = "inactive"
		} else if g.CodeHash != "" {
			status = "pending"
		}
		rows = append(rows, map[string]any{
			"id": g.ID, "client_id": g.ClientID, "client_name": strings.TrimSpace(s.options.MCP.Clients[g.ClientID].Name),
			"account_ids": strings.Fields(g.Accounts), "created_at": g.CreatedAt, "expires_at": g.ExpiresAt, "status": status,
		})
	}
	return rows, nil
}

func (s *Server) listMCPGrants(w http.ResponseWriter, r *http.Request) {
	rows, err := s.mcpGrantSummaries(r.Context())
	if err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, rows)
}

func (s *Server) mcpIntegration(w http.ResponseWriter, r *http.Request) {
	if s.options.MCP == nil {
		writeJSON(w, map[string]bool{"enabled": false})
		return
	}
	grants, err := s.mcpGrantSummaries(r.Context())
	if err != nil {
		writeError(w, 500, err)
		return
	}
	writeJSON(w, map[string]any{"enabled": true, "endpoint": s.options.MCP.Origin + "/mcp", "grants": grants})
}

func (s *Server) revokeMCPGrant(w http.ResponseWriter, r *http.Request) {
	result := s.db.WithContext(r.Context()).Where("id = ?", r.PathValue("id")).Delete(&db.MCPGrant{})
	if result.Error != nil {
		writeError(w, 500, errors.New("connection store unavailable"))
		return
	}
	if result.RowsAffected == 0 {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

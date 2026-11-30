package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tatoalo/degitide/internal/db"
	"golang.org/x/oauth2"
)

const cloudID = "cloud-client"
const cloudSecret = "synthetic-client-secret"
const callbackURI = "https://client.example/oauth/callback"
const testVerifier = "a-43-character-or-longer-synthetic-test-verifier"

type mcpFixture struct {
	*testing.T
	dbPath   string
	database *db.DB
	app      *httptest.Server
	client   *http.Client
	service  *Server
}

func newMCPFixture(t *testing.T) *mcpFixture {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mcp.db")
	database, err := db.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	hash, err := hashPassword("test-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.CreateAdmin("admin", hash); err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&db.Account{ID: "shared", Name: "Shared account"}).Error; err != nil {
		t.Fatal(err)
	}
	app := httptest.NewUnstartedServer(nil)
	cfg := &MCPConfig{Origin: "https://" + app.Listener.Addr().String(), Clients: map[string]MCPClient{
		cloudID: {Name: "Portfolio Assistant", RedirectURI: callbackURI, SecretHash: secretHash(cloudSecret)},
		"other": {RedirectURI: "https://other.example/callback", SecretHash: secretHash("other-secret")},
	}}
	service := New(database, nil, &fakeScheduler{}, Options{MCP: cfg, APIToken: "dashboard-test-token", Version: "test"})
	app.Config.Handler = service.Router()
	app.StartTLS()
	t.Cleanup(app.Close)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: app.Client().Transport, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &mcpFixture{t, dbPath, database, app, client, service}
}

func (f *mcpFixture) request(method, path string, form url.Values, headers map[string]string, status int) (http.Header, string) {
	f.Helper()
	req, err := http.NewRequest(method, f.app.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		f.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response, err := f.client.Do(req)
	if err != nil {
		f.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		f.Fatal(err)
	}
	if response.StatusCode != status {
		f.Fatalf("%s %s: status %d, want %d, body %s", method, req.URL.Path, response.StatusCode, status, body)
	}
	return response.Header, string(body)
}

func (f *mcpFixture) authorization() url.Values {
	challenge := sha256.Sum256([]byte(testVerifier))
	return url.Values{"client_id": {cloudID}, "redirect_uri": {callbackURI}, "response_type": {"code"}, "scope": {portfolioScope}, "code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "state": {"original-state"}, "resource": {f.app.URL + "/mcp"}}
}

func hiddenField(t *testing.T, body, name string) string {
	t.Helper()
	match := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("missing form field %s", name)
	}
	return match[1]
}

func (f *mcpFixture) signIn() url.Values {
	f.Helper()
	path := "/oauth/authorize?" + f.authorization().Encode()
	_, login := f.request("GET", path, nil, map[string]string{"Sec-Fetch-Site": "cross-site"}, 200)
	if strings.Contains(login, "Shared account") {
		f.Fatal("account name visible before sign-in")
	}
	if !strings.Contains(login, "Portfolio Assistant") {
		f.Fatal("missing registered client name on sign-in")
	}
	form := url.Values{"username": {"admin"}, "password": {"test-password"}}
	f.request("POST", path, form, nil, 403)
	form.Set(authCSRFField, hiddenField(f.T, login, authCSRFField))
	_, page := f.request("POST", path, form, map[string]string{"Origin": f.app.URL}, 200)
	if !strings.Contains(page, "Shared account") || !strings.Contains(page, "Portfolio Assistant") {
		f.Fatal("account picker must identify the requesting client")
	}
	return url.Values{authCSRFField: {hiddenField(f.T, page, authCSRFField)}, "approval": {hiddenField(f.T, page, "approval")}}
}

func (f *mcpFixture) code() string {
	f.Helper()
	form := f.signIn()
	form.Set("decision", "allow")
	f.request("POST", "/oauth/consent", form, nil, 400)
	form.Set("account", "missing")
	f.request("POST", "/oauth/consent", form, nil, 400)
	form.Set("account", "shared")
	h, _ := f.request("POST", "/oauth/consent", form, nil, 303)
	location, err := url.Parse(h.Get("Location"))
	if err != nil || !strings.HasPrefix(h.Get("Location"), callbackURI+"?") || location.Query().Get("state") != "original-state" || location.Query().Get("iss") != f.app.URL || location.Query().Get("code") == "" {
		f.Fatal("invalid authorization response", location, err)
	}
	f.request("POST", "/oauth/consent", form, nil, 400)
	return location.Query().Get("code")
}

func (f *mcpFixture) exchange(form url.Values, status int) oauth2.Token {
	f.Helper()
	_, body := f.request("POST", "/oauth/token", form, nil, status)
	var token oauth2.Token
	if status == 200 {
		if err := json.Unmarshal([]byte(body), &token); err != nil || token.AccessToken == "" || token.RefreshToken == "" {
			f.Fatal("missing tokens", err)
		}
	}
	return token
}

func TestMCPDiscoveryAndConsent(t *testing.T) {
	f := newMCPFixture(t)
	h, _ := f.request("POST", "/mcp", nil, nil, 401)
	if !strings.Contains(h.Get("WWW-Authenticate"), f.app.URL+resourceMetadataPath) {
		t.Fatal("discovery challenge", h)
	}
	_, metadata := f.request("GET", resourceMetadataPath, nil, nil, 200)
	if !strings.Contains(metadata, f.app.URL+"/mcp") {
		t.Fatal(metadata)
	}
	_, issuer := f.request("GET", "/.well-known/oauth-authorization-server", nil, nil, 200)
	if !strings.Contains(issuer, f.app.URL+"/oauth/authorize") || !strings.Contains(issuer, "S256") {
		t.Fatal(issuer)
	}
	for _, path := range []string{"/", "/api/accounts", "/simplefin/info", "/api/mcp/grants", "/api/integrations/mcp", "/login"} {
		f.request("GET", path, nil, nil, 404)
	}
	f.request("POST", "/mcp", nil, map[string]string{"Origin": "https://another.example"}, 403)
	for key, value := range map[string]string{"resource": "https://other.example/mcp", "code_challenge_method": "plain", "scope": "write", "response_type": "token"} {
		q := f.authorization()
		q.Set(key, value)
		h, _ := f.request("GET", "/oauth/authorize?"+q.Encode(), nil, nil, 303)
		if !strings.Contains(h.Get("Location"), "error=") {
			t.Fatal("expected error for", key)
		}
	}
	q := f.authorization()
	q.Set("client_id", "other")
	q.Set("redirect_uri", "https://other.example/callback")
	q.Set("client_name", "Request-supplied name")
	_, login := f.request("GET", "/oauth/authorize?"+q.Encode(), nil, nil, 200)
	if !strings.Contains(login, "MCP client ID") || !strings.Contains(login, ">other<") || strings.Contains(login, "Request-supplied name") {
		t.Fatal("unnamed client must be identified by its registered ID")
	}
	q = f.authorization()
	q.Set("redirect_uri", callbackURI+"/different")
	h, _ = f.request("GET", "/oauth/authorize?"+q.Encode(), nil, nil, 400)
	if h.Get("Location") != "" {
		t.Fatal("redirected to unregistered callback")
	}
	form := f.signIn()
	form.Set("decision", "deny")
	h, _ = f.request("POST", "/oauth/consent", form, nil, 303)
	if !strings.Contains(h.Get("Location"), "error=access_denied") {
		t.Fatal("denial failed")
	}
	f.request("POST", "/oauth/consent", form, nil, 400)
}

func TestMCPAccountGrantLifecycle(t *testing.T) {
	f := newMCPFixture(t)
	code := f.code()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {callbackURI}, "code_verifier": {testVerifier}, "client_id": {cloudID}, "client_secret": {cloudSecret}, "resource": {f.app.URL + "/mcp"}}
	for key, value := range map[string]string{"code_verifier": strings.Repeat("x", 50), "redirect_uri": "https://other.example/callback", "resource": "https://other.example/mcp"} {
		original := form.Get(key)
		form.Set(key, value)
		f.exchange(form, 400)
		form.Set(key, original)
	}
	form.Set("client_secret", "wrong")
	f.exchange(form, 401)
	form.Set("client_secret", cloudSecret)
	initial := f.exchange(form, 200)
	f.exchange(form, 400)
	refresh := url.Values{"grant_type": {"refresh_token"}, "client_id": {"other"}, "client_secret": {"other-secret"}, "refresh_token": {initial.RefreshToken}}
	f.exchange(refresh, 400)
	refresh.Set("client_id", cloudID)
	refresh.Set("client_secret", cloudSecret)
	token := f.exchange(refresh, 200)
	f.exchange(refresh, 400)
	f.request("POST", "/mcp", nil, map[string]string{"Authorization": "Bearer " + initial.AccessToken}, 401)
	f.request("POST", "/mcp", nil, map[string]string{"Authorization": "Bearer " + f.service.options.APIToken}, 401)
	day := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"shared", "default"} {
		err := f.database.ReplaceHoldings(day, []db.Holding{{ProductID: id, Symbol: id, Quantity: 1, MarketValue: 10, Currency: "EUR"}}, id)
		if err != nil {
			t.Fatal(err)
		}
		err = f.database.Create(&db.Transaction{AccountID: id, ID: id, Symbol: id, RawJSON: "private broker payload"}).Error
		if err != nil {
			t.Fatal(err)
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: f.app.URL + "/mcp", HTTPClient: &http.Client{Transport: &oauth2.Transport{Base: f.client.Transport, Source: oauth2.StaticTokenSource(&token)}}}
	ctx := t.Context()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatal("missing read-only annotation", tool.Name)
		}
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "get_portfolio_snapshot,get_value_history,list_accounts,list_transactions" {
		t.Fatal(names)
	}
	for _, name := range names {
		args := map[string]any{}
		if name != "list_accounts" {
			args["account_id"] = "default"
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil || !result.IsError {
				t.Fatalf("%s allowed unshared account, err %v", name, err)
			}
			args["account_id"] = "shared"
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %+v, %v", name, result, err)
		}
		output, _ := json.Marshal(result.StructuredContent)
		for _, forbidden := range []string{"default", "private broker payload", "raw_json"} {
			if strings.Contains(string(output), forbidden) {
				t.Fatalf("%s contains %s", name, forbidden)
			}
		}
		want := "shared"
		if name == "get_value_history" {
			want = "2026-11-20"
		}
		if !strings.Contains(string(output), want) {
			t.Fatalf("%s missing %s: %s", name, want, output)
		}
	}
	var grant db.MCPGrant
	if err := f.database.Where("access_hash = ?", secretHash(token.AccessToken)).First(&grant).Error; err != nil {
		t.Fatal(err)
	}
	expired := time.Now().UTC().Add(-time.Minute)
	if err := f.database.Model(&grant).Update("access_expires_at", expired).Error; err != nil {
		t.Fatal(err)
	}
	f.request("POST", "/mcp", nil, map[string]string{"Authorization": "Bearer " + token.AccessToken}, 401)
	refresh.Set("refresh_token", token.RefreshToken)
	token = f.exchange(refresh, 200)
	f.request("POST", "/oauth/revoke", url.Values{"client_id": {cloudID}, "client_secret": {cloudSecret}, "token": {token.RefreshToken}}, nil, 200)
	refresh.Set("refresh_token", token.RefreshToken)
	f.exchange(refresh, 400)
	f.request("POST", "/mcp", nil, map[string]string{"Authorization": "Bearer " + token.AccessToken}, 401)
}

func TestMCPConfig(t *testing.T) {
	if cfg, err := LoadMCPConfig(""); err != nil || cfg != nil {
		t.Fatal(cfg, err)
	}
	path := filepath.Join(t.TempDir(), "mcp.json")
	for _, tc := range []struct {
		origin, callback, digest string
		valid                    bool
	}{
		{"https://mcp.example", callbackURI, secretHash(cloudSecret), true},
		{"http://mcp.example", callbackURI, secretHash(cloudSecret), false},
		{"https://mcp.example/path", callbackURI, secretHash(cloudSecret), false},
		{"https://mcp.example", "http://client.example/callback", secretHash(cloudSecret), false},
		{"https://mcp.example", callbackURI, "invalid", false},
	} {
		input := MCPConfig{Origin: tc.origin, Clients: map[string]MCPClient{cloudID: {RedirectURI: tc.callback, SecretHash: tc.digest}}}
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		_, err = LoadMCPConfig(path)
		if (err == nil) != tc.valid {
			t.Fatal(tc, err)
		}
	}
}

func TestMCPGrantSurvivesRestartAndAdminCanRevoke(t *testing.T) {
	f := newMCPFixture(t)
	code := f.code()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {testVerifier}, "redirect_uri": {callbackURI}}
	headers := map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(cloudID+":"+cloudSecret))}
	_, body := f.request("POST", "/oauth/token", form, headers, 200)
	var token oauth2.Token
	if err := json.Unmarshal([]byte(body), &token); err != nil {
		t.Fatal(err)
	}
	var grant db.MCPGrant
	if err := f.database.Where("access_hash = ?", secretHash(token.AccessToken)).First(&grant).Error; err != nil {
		t.Fatal(err)
	}
	reopened, err := db.New(f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	server := New(reopened, nil, &fakeScheduler{}, f.service.options)
	router := server.Router()
	checkAccess := func(status int) {
		t.Helper()
		req := httptest.NewRequest("GET", f.app.URL+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("MCP status %d, want %d", response.Code, status)
		}
	}
	checkAccess(405)
	admin := func(method, path string, credential bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://localhost"+path, nil)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://localhost")
		if credential {
			req.SetBasicAuth("degitide", server.options.APIToken)
		} else {
			req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	path := "/api/mcp/grants"
	if resp := admin("GET", path, false); resp.Code != 401 {
		t.Fatal("portfolio token accepted by admin API", resp.Code)
	}
	resp := admin("GET", path, true)
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), grant.ID) || !strings.Contains(resp.Body.String(), `"account_ids":["shared"]`) || strings.Contains(resp.Body.String(), grant.AccessHash) {
		t.Fatal("unexpected grant list", resp.Body.String())
	}
	integrationPath := "/api/integrations/mcp"
	if resp := admin("GET", integrationPath, false); resp.Code != 401 {
		t.Fatal("portfolio token accepted by dashboard integration", resp.Code)
	}
	second := db.MCPGrant{
		ID: "another-grant", ClientID: cloudID, Resource: f.app.URL + "/mcp", RedirectURI: callbackURI,
		Accounts: "default", AccessHash: secretHash("another-token"), AccessExpiresAt: grant.AccessExpiresAt, ExpiresAt: grant.ExpiresAt,
	}
	if err := reopened.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	readIntegration := func() map[string][]string {
		t.Helper()
		resp := admin("GET", integrationPath, true)
		var integration struct {
			Enabled  bool
			Endpoint string
			Grants   []struct {
				ID         string
				ClientName string   `json:"client_name"`
				AccountIDs []string `json:"account_ids"`
				Status     string
			}
		}
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &integration) != nil || !integration.Enabled || integration.Endpoint != f.app.URL+"/mcp" {
			t.Fatal("unexpected MCP endpoint", resp.Body.String())
		}
		if strings.Contains(resp.Body.String(), grant.RefreshHash) || strings.Contains(resp.Body.String(), grant.AccessHash) {
			t.Fatal("integration exposed token hashes")
		}
		accounts := map[string][]string{}
		for _, g := range integration.Grants {
			if g.ClientName != "Portfolio Assistant" || g.Status != "active" {
				t.Fatal("unexpected client details", g)
			}
			accounts[g.ID] = g.AccountIDs
		}
		return accounts
	}
	if scopes := readIntegration(); len(scopes) != 2 || !slices.Equal(scopes[grant.ID], []string{"shared"}) || !slices.Equal(scopes[second.ID], []string{"default"}) {
		t.Fatal("incorrect accounts per grant", scopes)
	}
	if resp := admin("DELETE", path+"/"+grant.ID, true); resp.Code != 204 {
		t.Fatal("revoke failed", resp.Code)
	}
	if scopes := readIntegration(); len(scopes) != 1 || !slices.Equal(scopes[second.ID], []string{"default"}) {
		t.Fatal("revocation changed another connection", scopes)
	}
	f.request("GET", "/mcp", nil, map[string]string{"Authorization": "Bearer another-token"}, 405)
	checkAccess(401)
	form = url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token.RefreshToken}, "client_id": {cloudID}, "client_secret": {cloudSecret}}
	f.exchange(form, 400)

	options := server.options
	options.MCP = nil
	router = New(reopened, nil, &fakeScheduler{}, options).Router()
	resp = admin("GET", integrationPath, true)
	if resp.Code != 200 || strings.TrimSpace(resp.Body.String()) != `{"enabled":false}` {
		t.Fatal("disabled MCP integration", resp.Code, resp.Body.String())
	}
}

package server

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/tatoalo/degitide/internal/db"
	"golang.org/x/oauth2"
)

const testOrigin = "https://dashboard.example"

func oidcEnv(t *testing.T, issuer string) {
	t.Helper()
	t.Setenv("DEGITIDE_OIDC_ISSUER", issuer)
	t.Setenv("DEGITIDE_OIDC_ORIGIN", testOrigin)
	t.Setenv("DEGITIDE_OIDC_CLIENT_ID", "degitide")
	t.Setenv("DEGITIDE_OIDC_CLIENT_SECRET", "test-secret")
	t.Setenv("DEGITIDE_OIDC_CLIENT_SECRET_FILE", "")
	t.Setenv("DEGITIDE_OIDC_SUBJECT", "owner-id")
	t.Setenv("DEGITIDE_OIDC_ONLY", "true")
}

func TestOIDCConfig(t *testing.T) {
	oidcEnv(t, "https://auth.example")
	for key, value := range map[string]string{
		"ISSUER": "http://auth.example", "ORIGIN": testOrigin + "/extra", "SUBJECT": "", "CLIENT_ID": "", "ONLY": "typo",
		"CLIENT_SECRET": "", "CLIENT_SECRET_FILE": "missing",
	} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("DEGITIDE_OIDC_"+key, value)
			if _, err := LoadOIDC("dashboard.example"); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
	if _, err := LoadOIDC("localhost"); err == nil {
		t.Fatal("accepted unlisted host")
	}
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("file-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEGITIDE_OIDC_CLIENT_SECRET", "")
	t.Setenv("DEGITIDE_OIDC_CLIENT_SECRET_FILE", path)
	cfg, err := LoadOIDC("localhost,dashboard.example")
	if err != nil || cfg.oauth.ClientSecret != "file-secret" {
		t.Fatal("secret file not loaded", err)
	}
	for _, key := range []string{"ISSUER", "ORIGIN", "CLIENT_ID", "CLIENT_SECRET_FILE", "SUBJECT", "ONLY"} {
		t.Setenv("DEGITIDE_OIDC_"+key, "")
	}
	if cfg, err := LoadOIDC("localhost"); cfg != nil || err != nil {
		t.Fatal("OIDC should be off by default")
	}
}

// Exercise real discovery, code exchange and JWKS verification over HTTPS.
func testOIDCProvider(t *testing.T) (*httptest.Server, *sync.Map) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	codes := new(sync.Map)
	mux := http.NewServeMux()
	provider := httptest.NewTLSServer(mux)
	t.Cleanup(provider.Close)
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != "degitide" || !strings.HasPrefix(q.Get("redirect_uri"), "https://localhost:") {
			http.Error(w, "unexpected client", http.StatusBadRequest)
			return
		}
		codes.Store("browser", q)
		callback := q.Get("redirect_uri") + "?code=browser&state=" + url.QueryEscape(q.Get("state"))
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<a href="` + html.EscapeString(callback) + `">Approve</a>`))
	})
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"issuer": provider.URL, "authorization_endpoint": provider.URL + "/authorize",
			"token_endpoint": provider.URL + "/token", "jwks_uri": provider.URL + "/keys"})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Use: "sig", Algorithm: "RS256"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		code := r.PostFormValue("code")
		raw, found := codes.LoadAndDelete(code)
		if !ok || id != "degitide" || secret != "test-secret" || !found {
			t.Error("unexpected code exchange")
			w.WriteHeader(400)
			return
		}
		query := raw.(url.Values)
		if r.PostFormValue("grant_type") != "authorization_code" || r.PostFormValue("redirect_uri") != query.Get("redirect_uri") ||
			oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != query.Get("code_challenge") {
			t.Error("bad code verifier or redirect")
			w.WriteHeader(400)
			return
		}
		claims := map[string]any{"iss": provider.URL, "aud": id, "sub": "owner-id", "nonce": query.Get("nonce"), "exp": time.Now().Add(2 * time.Hour).Unix(), "iat": time.Now().Unix()}
		switch code {
		case "sub", "nonce", "iss", "aud", "azp":
			claims[code] = "wrong"
		case "expired":
			claims["exp"] = time.Now().Add(-time.Hour).Unix()
		}
		payload, _ := json.Marshal(claims)
		sig, err := signer.Sign(payload)
		if err != nil {
			t.Error(err)
			return
		}
		jwt, err := sig.CompactSerialize()
		if err != nil {
			t.Error(err)
			return
		}
		if code == "signature" {
			jwt = jwt[:strings.LastIndex(jwt, ".")+1] + "AAAA"
		}
		writeJSON(w, map[string]string{"access_token": "discard-me", "id_token": jwt, "token_type": "Bearer"})
	})
	return provider, codes
}

func TestOIDCBrowser(t *testing.T) {
	python := os.Getenv("DEGITIDE_TEST_BROWSER_PYTHON")
	if python == "" {
		t.Skip("run with make test-browser")
	}
	provider, _ := testOIDCProvider(t)
	database, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	app := httptest.NewUnstartedServer(nil)
	defer app.Close()
	// localhost and 127.0.0.1 are distinct sites, exercising the browser's
	// Fetch Metadata and SameSite behavior on the provider's return trip.
	origin := "https://localhost:" + strconv.Itoa(app.Listener.Addr().(*net.TCPAddr).Port)
	oidcEnv(t, provider.URL)
	t.Setenv("DEGITIDE_OIDC_ORIGIN", origin)
	login, err := LoadOIDC("localhost")
	if err != nil {
		t.Fatal(err)
	}
	login.client.Transport = provider.Client().Transport
	app.Config.Handler = New(database, nil, &fakeScheduler{}, Options{
		APIToken: "token", AllowedHosts: "localhost", OIDC: login,
	}).Router()
	app.StartTLS()
	cmd := exec.CommandContext(t.Context(), python, "../../tests/browser/oidc.py", origin)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser: %v\n%s", err, output)
	}
}

func TestOIDCSignIn(t *testing.T) {
	provider, codes := testOIDCProvider(t)
	oidcEnv(t, provider.URL)
	login, err := LoadOIDC("dashboard.example")
	if err != nil {
		t.Fatal(err)
	}
	login.client.Transport = provider.Client().Transport
	database, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	handler := New(database, nil, &fakeScheduler{}, Options{APIToken: "token", AllowedHosts: "dashboard.example", OIDC: login}).Router()
	request := func(method, path, site string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, testOrigin+path, nil)
		r.Header.Set("Sec-Fetch-Site", site)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	page := request("GET", "/login", "none", nil).Body.String()
	if !strings.Contains(page, oidcStart) || strings.Contains(page, `name="password"`) {
		t.Fatal("wrong sign-in options")
	}
	if request("POST", "/login", "same-origin", nil).Code != 403 || request("GET", "/setup", "none", nil).Header().Get("Location") != "/login" ||
		request("POST", "/setup", "same-origin", nil).Code != 303 {
		t.Fatal("local sign-in still enabled")
	}
	if request("GET", oidcStart, "cross-site", nil).Code != 403 || request("GET", "/", "cross-site", nil).Code != 403 ||
		request("POST", oidcCallback, "cross-site", nil).Code != 403 {
		t.Fatal("cross-site guard bypassed")
	}
	start := func(code string) (*http.Cookie, string) {
		t.Helper()
		w := request("GET", oidcStart, "same-origin", nil)
		u, err := url.Parse(w.Header().Get("Location"))
		if err != nil || w.Code != 303 || !strings.HasPrefix(u.String(), provider.URL+"/authorize?") {
			t.Fatal("discovery failed", w.Code)
		}
		q := u.Query()
		if q.Get("client_id") != "degitide" || q.Get("scope") != "openid" || q.Get("redirect_uri") != testOrigin+oidcCallback ||
			q.Get("response_type") != "code" || q.Get("nonce") == "" || q.Get("state") == "" || q.Get("code_challenge_method") != "S256" {
			t.Fatal("bad authorization request", q)
		}
		cookie := w.Result().Cookies()[0]
		if !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatal("unsafe flow cookie")
		}
		codes.Store(code, q)
		return cookie, oidcCallback + "?state=" + q.Get("state") + "&code=" + code
	}
	for _, code := range []string{"sub", "nonce", "aud", "azp", "iss", "expired", "signature"} {
		cookie, path := start(code)
		w := request("GET", path, "cross-site", cookie)
		if w.Code != 403 || len(login.sessions) != 0 {
			t.Fatalf("accepted invalid %s", code)
		}
	}
	cookie, path := start("timeout")
	flow := login.pending[cookie.Value]
	flow.expires = time.Now().Add(-time.Minute)
	login.pending[cookie.Value] = flow
	if request("GET", path, "cross-site", cookie).Code != 400 {
		t.Fatal("accepted expired state")
	}
	cookie, path = start("valid")
	if request("GET", path, "cross-site", nil).Code != 400 {
		t.Fatal("unbound state")
	}
	for _, bad := range []string{path + "&state=duplicate", strings.Replace(path, "state=", "state=wrong", 1), path + "&iss=https://wrong.example"} {
		if request("GET", bad, "cross-site", cookie).Code != 400 {
			t.Fatal("accepted invalid callback")
		}
	}
	w := request("GET", path, "cross-site", cookie)
	if w.Code != 200 || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("callback failed", w.Code)
	}
	if request("GET", path, "cross-site", cookie).Code != 400 {
		t.Fatal("replayed callback")
	}
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == dashboardSessionCookie {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteStrictMode || time.Until(session.Expires) > time.Hour {
		t.Fatal("unsafe session")
	}
	if request("GET", "/api/accounts", "same-origin", session).Code != 200 {
		t.Fatal("no access")
	}
	if request("POST", "/logout", "same-origin", session).Code != 303 || request("GET", "/api/accounts", "same-origin", session).Code != 401 {
		t.Fatal("session survived logout")
	}

	admin, err := database.CreateAdmin("owner", "hash")
	if err != nil {
		t.Fatal(err)
	}
	local := &http.Cookie{Name: dashboardSessionCookie, Value: dashboardSessionValue("token", admin)}
	basic := httptest.NewRequest("GET", testOrigin+"/api/accounts", nil)
	basic.SetBasicAuth("degitide", "token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, basic)
	if w.Code != 401 || request("GET", "/api/accounts", "same-origin", local).Code != 401 {
		t.Fatal("local credentials accepted in OIDC-only mode")
	}
	login.only = false
	page = request("GET", "/login", "none", nil).Body.String()
	if !strings.Contains(page, oidcStart) || !strings.Contains(page, `name="password"`) || request("GET", "/api/accounts", "same-origin", local).Code != 200 {
		t.Fatal("mixed login unavailable")
	}
}

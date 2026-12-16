package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PKCE holds a Proof Key for Code Exchange verifier and S256 challenge.
type PKCE struct {
	Verifier  string
	Challenge string
	Method    string
}

// GeneratePKCE generates a cryptographically random PKCE verifier and S256 challenge.
func GeneratePKCE() (PKCE, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return PKCE{}, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return PKCE{
		Verifier:  verifier,
		Challenge: challenge,
		Method:    "S256",
	}, nil
}

// OAuth2Config configures an OAuth 2.0 / OIDC authorization code flow client.
type OAuth2Config struct {
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	AuthEndpoint  string
	TokenEndpoint string
	Scopes        []string
	HTTPClient    *http.Client
}

// TokenResponse represents the response from an OAuth 2.0 token endpoint.
type TokenResponse struct {
	AccessToken  string         `json:"access_token"`
	TokenType    string         `json:"token_type"`
	ExpiresIn    int64          `json:"expires_in"`
	RefreshToken string         `json:"refresh_token"`
	IDToken      string         `json:"id_token"`
	Scope        string         `json:"scope"`
	Raw          map[string]any `json:"-"`
}

// AuthURL builds the authorization redirect URL with optional PKCE challenge.
func (c *OAuth2Config) AuthURL(state string, pkce *PKCE) string {
	u, err := url.Parse(c.AuthEndpoint)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.ClientID)
	if c.RedirectURL != "" {
		q.Set("redirect_uri", c.RedirectURL)
	}
	if len(c.Scopes) > 0 {
		q.Set("scope", strings.Join(c.Scopes, " "))
	}
	if state != "" {
		q.Set("state", state)
	}
	if pkce != nil && pkce.Challenge != "" {
		method := pkce.Method
		if method == "" {
			method = "S256"
		}
		q.Set("code_challenge", pkce.Challenge)
		q.Set("code_challenge_method", method)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ExchangeCode exchanges an authorization code (with optional PKCE verifier) for tokens.
func (c *OAuth2Config) ExchangeCode(ctx context.Context, code string, pkce *PKCE) (*TokenResponse, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("auth/oauth2: empty authorization code")
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("client_id", c.ClientID)
	if c.ClientSecret != "" {
		form.Set("client_secret", c.ClientSecret)
	}
	if c.RedirectURL != "" {
		form.Set("redirect_uri", c.RedirectURL)
	}
	if pkce != nil && pkce.Verifier != "" {
		form.Set("code_verifier", pkce.Verifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("auth/oauth2: token endpoint returned %d: %s", resp.StatusCode, string(body))
	}

	var tr TokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err == nil {
		tr.Raw = raw
	}
	return &tr, nil
}

// GoogleProvider returns a preconfigured OAuth2Config for Google OIDC.
func GoogleProvider(clientID, clientSecret, redirectURL string, scopes ...string) *OAuth2Config {
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	return &OAuth2Config{
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		RedirectURL:   redirectURL,
		AuthEndpoint:  "https://accounts.google.com/o/oauth2/v2/auth",
		TokenEndpoint: "https://oauth2.googleapis.com/token",
		Scopes:        scopes,
	}
}

// GitHubProvider returns a preconfigured OAuth2Config for GitHub OAuth2.
func GitHubProvider(clientID, clientSecret, redirectURL string, scopes ...string) *OAuth2Config {
	if len(scopes) == 0 {
		scopes = []string{"read:user", "user:email"}
	}
	return &OAuth2Config{
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		RedirectURL:   redirectURL,
		AuthEndpoint:  "https://github.com/login/oauth/authorize",
		TokenEndpoint: "https://github.com/login/oauth/access_token",
		Scopes:        scopes,
	}
}

// MicrosoftProvider returns a preconfigured OAuth2Config for Microsoft Entra ID / Azure AD.
func MicrosoftProvider(tenant, clientID, clientSecret, redirectURL string, scopes ...string) *OAuth2Config {
	if tenant == "" {
		tenant = "common"
	}
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	return &OAuth2Config{
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		RedirectURL:   redirectURL,
		AuthEndpoint:  fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/authorize", tenant),
		TokenEndpoint: fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", tenant),
		Scopes:        scopes,
	}
}

// KeycloakProvider returns a preconfigured OAuth2Config for a Keycloak realm.
func KeycloakProvider(baseURL, realm, clientID, clientSecret, redirectURL string, scopes ...string) *OAuth2Config {
	base := strings.TrimRight(baseURL, "/")
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	return &OAuth2Config{
		ClientID:      clientID,
		ClientSecret:  clientSecret,
		RedirectURL:   redirectURL,
		AuthEndpoint:  fmt.Sprintf("%s/realms/%s/protocol/openid-connect/auth", base, realm),
		TokenEndpoint: fmt.Sprintf("%s/realms/%s/protocol/openid-connect/token", base, realm),
		Scopes:        scopes,
	}
}

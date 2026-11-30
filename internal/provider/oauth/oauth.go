// SPDX-License-Identifier: GPL-3.0-or-later

// Package oauth is the authorization code flow with PKCE that Spotify and TIDAL use: the
// sign-in address, the code's exchange and the refresh, with the operator's own app (a client
// id, and a client secret only where the provider wants one).
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// PKCE is one provider's app.
type PKCE struct {
	Name         string // for errors: "spotify"
	AuthorizeURL string
	TokenURL     string
	ClientID     string
	ClientSecret string // empty for a public client
	Scopes       string
	HTTP         *http.Client
	Now          func() time.Time
}

func (p *PKCE) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// AuthURL is the provider's sign-in page.
func (p *PKCE) AuthURL(redirect, state, challenge string) string {
	q := url.Values{
		"client_id": {p.ClientID}, "response_type": {"code"}, "redirect_uri": {redirect},
		"code_challenge_method": {"S256"}, "code_challenge": {challenge}, "state": {state}, "scope": {p.Scopes},
	}
	return p.AuthorizeURL + "?" + q.Encode()
}

// Exchange trades the callback's code for a token.
func (p *PKCE) Exchange(ctx context.Context, redirect, code, verifier string) (provider.Token, error) {
	return p.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"client_id": {p.ClientID}, "code_verifier": {verifier},
	}, "")
}

// Refresh renews a token; a provider that hands out no new refresh token keeps the old one.
func (p *PKCE) Refresh(ctx context.Context, t provider.Token) (provider.Token, error) {
	if t.Refresh == "" {
		return provider.Token{}, provider.ErrSignIn
	}
	return p.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}, "client_id": {p.ClientID},
	}, t.Refresh)
}

func (p *PKCE) token(ctx context.Context, form url.Values, oldRefresh string) (provider.Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return provider.Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if p.ClientSecret != "" {
		req.SetBasicAuth(p.ClientID, p.ClientSecret)
	}
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return provider.Token{}, fmt.Errorf("%s token: %w", p.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		return provider.Token{}, provider.ErrSignIn
	}
	if resp.StatusCode != http.StatusOK {
		return provider.Token{}, fmt.Errorf("%s token: HTTP %d", p.Name, resp.StatusCode)
	}
	var body struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil || body.AccessToken == "" {
		return provider.Token{}, errors.New(p.Name + " token: no access token in the answer")
	}
	t := provider.Token{Access: body.AccessToken, Refresh: body.RefreshToken, Expiry: p.now().Add(time.Duration(body.ExpiresIn) * time.Second)}
	if t.Refresh == "" {
		t.Refresh = oldRefresh
	}
	return t, nil
}

// Access returns a valid access token for the connection, refreshed (and saved) a minute
// before it ends.
func (p *PKCE) Access(ctx context.Context, conn *provider.Conn) (string, error) {
	if conn.Token.Access != "" && p.now().Add(time.Minute).Before(conn.Token.Expiry) {
		return conn.Token.Access, nil
	}
	t, err := p.Refresh(ctx, conn.Token)
	if err != nil {
		return "", err
	}
	t.User = conn.Token.User
	conn.Token = t
	if conn.Save != nil {
		if err := conn.Save(ctx, t); err != nil {
			return "", fmt.Errorf("saving the refreshed token: %w", err)
		}
	}
	return t.Access, nil
}

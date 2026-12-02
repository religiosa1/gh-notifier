// Package auth handles the OIDC login flow and cookie sessions.
package auth

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/religiosa1/gh-notifier/internal/reqlog"
	"github.com/religiosa1/gh-notifier/internal/store"
)

const (
	sessionCookie = "session"
	loginCookie   = "login"
	sessionTTL    = 30 * 24 * time.Hour
	loginTTL      = 10 * time.Minute
)

// logoutEvent marks a JWT as an OIDC Back-Channel Logout token.
const logoutEvent = "http://schemas.openid.net/event/backchannel-logout"

var errNotAllowed = errors.New("user is not in the allowed group")

type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	BaseURL      string // public URL of the app, e.g. https://ghn.example.com
	AllowedGroup string // empty: any user of the OIDC provider may log in
}

// Auth is the OIDC login and logout flow; sessions are handed over to Sessions.
type Auth struct {
	db           *store.DB
	sessions     *Sessions
	oauth        oauth2.Config
	verifier     *oidc.IDTokenVerifier
	allowedGroup string
	baseURL      string
	endSession   string // provider's end_session_endpoint; empty if not supported
}

// New discovers the OIDC provider, so the issuer must be reachable on startup.
func New(ctx context.Context, cfg Config, db *store.DB, sessions *Sessions) (*Auth, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("error discovering OIDC provider: %w", err)
	}
	var meta struct {
		EndSessionEndpoint string `json:"end_session_endpoint"`
	}
	if err := provider.Claims(&meta); err != nil {
		return nil, fmt.Errorf("error parsing OIDC provider metadata: %w", err)
	}
	baseURL := strings.TrimSuffix(cfg.BaseURL, "/")
	return &Auth{
		db:       db,
		sessions: sessions,
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  baseURL + "/auth/callback",
			Scopes:       []string{oidc.ScopeOpenID, "profile", "groups"},
		},
		verifier:     provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		allowedGroup: cfg.AllowedGroup,
		baseURL:      baseURL,
		endSession:   meta.EndSessionEndpoint,
	}, nil
}

// Login redirects to the OIDC provider. Flow secrets and the return path are
// kept in a short-lived cookie until the callback.
func (a *Auth) Login(w http.ResponseWriter, r *http.Request) {
	state := rand.Text()
	nonce := rand.Text()
	verifier := oauth2.GenerateVerifier()
	flow := url.Values{
		"state":    {state},
		"nonce":    {nonce},
		"verifier": {verifier},
		"next":     {SafeRedirect(r.URL.Query().Get("next"))},
	}
	a.sessions.setCookie(w, loginCookie, flow.Encode(), loginTTL)
	authURL := a.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce))
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (a *Auth) Callback(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(loginCookie)
	if err != nil {
		http.Error(w, "Login session expired, please try again", http.StatusBadRequest)
		return
	}
	a.sessions.setCookie(w, loginCookie, "", -1)
	flow, err := url.ParseQuery(cookie.Value)
	if err != nil || flow.Get("state") == "" || flow.Get("state") != r.URL.Query().Get("state") {
		http.Error(w, "Invalid state parameter", http.StatusBadRequest)
		return
	}
	if errParam := r.URL.Query().Get("error"); errParam != "" {
		http.Error(w, "Login error: "+errParam, http.StatusForbidden)
		return
	}

	user, rawIDToken, err := a.exchange(r.Context(), r.URL.Query().Get("code"), flow)
	if errors.Is(err, errNotAllowed) {
		reqlog.From(r.Context()).Warn("login denied: not in allowed group", "err", err)
		http.Error(w, "You are not allowed to use this app", http.StatusForbidden)
		return
	}
	if err != nil {
		reqlog.From(r.Context()).Error("OIDC callback failed", "err", err)
		http.Error(w, "Login failed", http.StatusBadGateway)
		return
	}
	a.sessions.Start(w, r, user, rawIDToken, flow.Get("next"))
}

// Logout ends the app session, then the provider's one (RP-initiated logout),
// which redirects back to the app's home page. Without an ID token the
// provider would ask the user to confirm, so the logout stays local then.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	idToken := a.sessions.End(w, r)
	if a.endSession == "" || idToken == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	params := url.Values{
		"client_id":                {a.oauth.ClientID},
		"id_token_hint":            {idToken},
		"post_logout_redirect_uri": {a.baseURL + "/"},
	}
	http.Redirect(w, r, a.endSession+"?"+params.Encode(), http.StatusSeeOther)
}

// BackchannelLogout ends the sessions of a user the provider logged out
// (OIDC Back-Channel Logout). Sessions aren't tied to the provider's sid, so
// every session of that user ends.
func (a *Auth) BackchannelLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sub, err := a.verifyLogoutToken(r.Context(), r.PostFormValue("logout_token"))
	if err != nil {
		reqlog.From(r.Context()).Warn("invalid logout token", "err", err)
		http.Error(w, "invalid logout token", http.StatusBadRequest)
		return
	}
	ended, err := a.db.DeleteUserSessions(sub)
	if err != nil {
		reqlog.From(r.Context()).Error("error ending sessions", "err", err)
		http.Error(w, "error ending sessions", http.StatusInternalServerError)
		return
	}
	reqlog.From(r.Context()).Info("back-channel logout", "sub", sub, "sessions", ended)
}

// verifyLogoutToken checks a logout token and returns its subject.
// ponytail: jti replay isn't tracked; a replayed token only ends sessions again.
func (a *Auth) verifyLogoutToken(ctx context.Context, raw string) (string, error) {
	token, err := a.verifier.Verify(ctx, raw)
	if err != nil {
		return "", err
	}
	var claims struct {
		Events map[string]json.RawMessage `json:"events"`
	}
	if err := token.Claims(&claims); err != nil {
		return "", fmt.Errorf("parsing claims: %w", err)
	}
	switch {
	case claims.Events[logoutEvent] == nil:
		return "", errors.New("no back-channel logout event")
	case token.Nonce != "":
		// Forbidden by the spec, so an ID token can't pass as a logout token.
		return "", errors.New("logout token has a nonce")
	case token.Subject == "":
		return "", errors.New("logout token has no sub")
	}
	return token.Subject, nil
}

// exchange trades the authorization code for an ID token and upserts the user
// from its claims. Returns the raw ID token too.
func (a *Auth) exchange(ctx context.Context, code string, flow url.Values) (store.User, string, error) {
	oauthToken, err := a.oauth.Exchange(ctx, code, oauth2.VerifierOption(flow.Get("verifier")))
	if err != nil {
		return store.User{}, "", fmt.Errorf("code exchange: %w", err)
	}
	rawIDToken, ok := oauthToken.Extra("id_token").(string)
	if !ok {
		return store.User{}, "", errors.New("no id_token in token response")
	}
	idToken, err := a.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return store.User{}, "", fmt.Errorf("id token verification: %w", err)
	}
	if idToken.Nonce != flow.Get("nonce") {
		return store.User{}, "", errors.New("nonce mismatch")
	}

	var claims struct {
		Name              string   `json:"name"`
		PreferredUsername string   `json:"preferred_username"`
		Groups            []string `json:"groups"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return store.User{}, "", fmt.Errorf("parsing claims: %w", err)
	}
	name := cmp.Or(claims.Name, claims.PreferredUsername, idToken.Subject)
	if a.allowedGroup != "" && !slices.Contains(claims.Groups, a.allowedGroup) {
		return store.User{}, "", fmt.Errorf("%w: %s", errNotAllowed, name)
	}
	user, err := a.db.UpsertUser(idToken.Subject, name)
	return user, rawIDToken, err
}

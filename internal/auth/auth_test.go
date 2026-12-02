package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/religiosa1/gh-notifier/internal/store"
)

func TestSafeRedirect(t *testing.T) {
	cases := map[string]string{
		"":                     "/",
		"/items/1?x=y":         "/items/1?x=y",
		"//evil.example":       "/",
		`/\evil.example`:       "/",
		"https://evil.example": "/",
		"/\t/evil.example":     "/",
		"/\n/evil.example":     "/",
		"/\r\\evil.example":    "/",
	}
	for in, want := range cases {
		if got := SafeRedirect(in); got != want {
			t.Errorf("SafeRedirect(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLogout(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	user, err := db.UpsertUser("sub", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	a := &Auth{
		db:         db,
		sessions:   NewSessions(db, false),
		oauth:      oauth2.Config{ClientID: "ghn"},
		baseURL:    "https://ghn.example.com",
		endSession: "https://id.example.com/api/oidc/end-session",
	}

	logout := func(idToken string) *url.URL {
		t.Helper()
		token, err := db.CreateSession(user.ID, idToken, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		rec := httptest.NewRecorder()
		a.Logout(rec, req)
		if _, err := db.SessionUser(token); err == nil {
			t.Error("session still exists after logout")
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return loc
	}

	loc := logout("id-token")
	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != a.endSession {
		t.Errorf("redirected to %q, want end session endpoint", got)
	}
	want := url.Values{
		"client_id":                {"ghn"},
		"id_token_hint":            {"id-token"},
		"post_logout_redirect_uri": {"https://ghn.example.com/"},
	}
	if loc.RawQuery != want.Encode() {
		t.Errorf("query = %q, want %q", loc.RawQuery, want.Encode())
	}

	if loc := logout(""); loc.String() != "/" {
		t.Errorf("without ID token redirected to %q, want local /", loc)
	}
}

func TestBackchannelLogout(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://id.example.com"
	a := &Auth{db: db, verifier: oidc.NewVerifier(issuer,
		&oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{ClientID: "ghn"})}

	alice, _ := db.UpsertUser("alice", "Alice")
	bob, _ := db.UpsertUser("bob", "Bob")
	newSession := func(userID int64) string {
		token, err := db.CreateSession(userID, "", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	aliceLaptop, alicePhone, bobs := newSession(alice.ID), newSession(alice.ID), newSession(bob.ID)

	logout := func(claims map[string]any) int {
		t.Helper()
		form := url.Values{"logout_token": {signJWT(t, key, claims)}}
		req := httptest.NewRequest(http.MethodPost, "/auth/backchannel-logout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		a.BackchannelLogout(rec, req)
		return rec.Code
	}
	valid := func() map[string]any {
		return map[string]any{
			"iss": issuer, "aud": "ghn", "sub": "alice", "jti": "1",
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
			"events": map[string]any{logoutEvent: map[string]any{}},
		}
	}

	for name, change := range map[string]func(map[string]any){
		"wrong audience": func(c map[string]any) { c["aud"] = "other" },
		"expired":        func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() },
		"no event":       func(c map[string]any) { delete(c, "events") },
		"ID token":       func(c map[string]any) { c["nonce"] = "n" },
		"no sub":         func(c map[string]any) { delete(c, "sub") },
	} {
		claims := valid()
		change(claims)
		if code := logout(claims); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if _, err := db.SessionUser(aliceLaptop); err != nil {
		t.Fatal("rejected token ended a session")
	}

	if code := logout(valid()); code != http.StatusOK {
		t.Fatalf("valid token: %d", code)
	}
	for _, token := range []string{aliceLaptop, alicePhone} {
		if _, err := db.SessionUser(token); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("Alice's session survived: %v", err)
		}
	}
	if _, err := db.SessionUser(bobs); err != nil {
		t.Errorf("Bob's session ended: %v", err)
	}
}

// signJWT signs claims with RS256, as the provider would.
func signJWT(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"logout+jwt"}`))
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(signature)
}

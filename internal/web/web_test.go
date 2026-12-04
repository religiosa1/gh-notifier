package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/religiosa1/gh-notifier/internal/auth"
	"github.com/religiosa1/gh-notifier/internal/github"
	"github.com/religiosa1/gh-notifier/internal/notify"
	"github.com/religiosa1/gh-notifier/internal/store"
	"github.com/religiosa1/gh-notifier/internal/watcher"
)

type testApp struct {
	db      *store.DB
	handler http.Handler
	cookie  *http.Cookie
}

// fakeIssue is what the fake GitHub returns for any lookup.
const fakeIssue = `{"data": {"repository": {"issueOrPullRequest": {
	"__typename": "Issue", "id": "I_1", "number": 7, "title": "Broken <thing>",
	"url": "https://github.com/o/r/issues/7", "state": "OPEN",
	"repository": {"owner": {"login": "o"}, "name": "r"},
	"timelineItems": {"nodes": []}}}}}`

// newTestApp wires the app like main does, minus the OIDC routes, and logs a
// user in.
func newTestApp(t *testing.T) testApp {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	fakeGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, fakeIssue)
	}))
	t.Cleanup(fakeGitHub.Close)
	gh := github.New("token")
	gh.Endpoint = fakeGitHub.URL

	server, err := New(db, watcher.New(db, gh, notify.Multi{}))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)

	user, err := db.UpsertUser("sub", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	token, err := db.CreateSession(user.ID, "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return testApp{db: db, handler: Handler(auth.NewSessions(db, false), mux), cookie: &http.Cookie{Name: "session", Value: token}}
}

func (a testApp) do(req *http.Request, cookie *http.Cookie) *httptest.ResponseRecorder {
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	a.handler.ServeHTTP(rec, req)
	return rec
}

func (a testApp) get(path string) *httptest.ResponseRecorder {
	return a.do(httptest.NewRequest(http.MethodGet, path, nil), a.cookie)
}

func (a testApp) post(path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return a.do(req, a.cookie)
}

func (a testApp) addItem(t *testing.T, nodeID, owner, repo string, kind store.Kind) store.Item {
	t.Helper()
	item, err := a.db.Watch(store.Snapshot{
		NodeID: nodeID, Owner: owner, Repo: repo, Number: 1, Kind: kind,
		Title: "Title " + nodeID, URL: "https://github.com/x", State: "OPEN",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestLoginRequired(t *testing.T) {
	app := newTestApp(t)
	for _, path := range []string{"/", "/archived", "/items/1", "/polls", "/nope"} {
		rec := app.do(httptest.NewRequest(http.MethodGet, path, nil), nil)
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/login?next=") {
			t.Errorf("GET %s: %d, Location %q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestSearch(t *testing.T) {
	app := newTestApp(t)
	app.addItem(t, "a", "acme", "api", store.KindPR)
	app.addItem(t, "b", "acme", "frontend", store.KindIssue)
	app.addItem(t, "c", "other", "api", store.KindIssue)
	if err := app.db.UpdateChecked(3, store.Snapshot{Owner: "other", Repo: "api", Title: "Crash on startup", State: "OPEN"}, time.Now()); err != nil {
		t.Fatal(err)
	}

	cases := map[string][]string{
		"/":                  {"Title a", "Title b", "Crash on startup"},
		"/?q=acme":           {"Title a", "Title b"},
		"/?q=ACME":           {"Title a", "Title b"},
		"/?q=frotnend":       {"Title b"}, // typo still matches by trigrams
		"/?q=crash":          {"Crash on startup"},
		"/?q=api&type=issue": {"Crash on startup"},
		"/?q=ap":             {"Title a", "Crash on startup"},            // short: substring
		"/?q=acme/api":       {"Title a", "Title b", "Crash on startup"}, // fuzzy: any shared trigram
		"/?q=zzzz":           {},
		"/?q=%22%25_&type=":  {}, // FTS and LIKE syntax is escaped
	}
	all := []string{"Title a", "Title b", "Crash on startup"}
	for path, want := range cases {
		rec := app.get(path)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, title := range all {
			if got, wanted := strings.Contains(body, title), slices.Contains(want, title); got != wanted {
				t.Errorf("%s: %q shown = %v, want %v", path, title, got, wanted)
			}
		}
	}

	// Substring matches rank above fuzzy ones.
	body := app.get("/?q=acme/api").Body.String()
	if strings.Index(body, "Title a") > strings.Index(body, "Crash on startup") {
		t.Error("acme/api: substring match not first")
	}
}

func TestWatch(t *testing.T) {
	app := newTestApp(t)
	if rec := app.post("/items", url.Values{"ref": {"nonsense"}}); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "not an issue/PR reference") {
		t.Errorf("invalid ref: %d", rec.Code)
	}

	rec := app.post("/items", url.Values{"ref": {"o/r#7"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("watch: %d %s", rec.Code, rec.Body)
	}
	if rec := app.get("/items"); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Errorf("GET /items: %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if body := app.get("/").Body.String(); !strings.Contains(body, "Broken &lt;thing&gt;") || !strings.Contains(body, `href="/items/1"`) {
		t.Errorf("watched item not listed: %s", body)
	}
}

func TestUnwatchAndRestore(t *testing.T) {
	app := newTestApp(t)
	item := app.addItem(t, "a", "acme", "api", store.KindPR)
	itemURL := "/items/1"

	rec := app.post(itemURL+"/unwatch", url.Values{"next": {"/?owner=acme"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?owner=acme" {
		t.Fatalf("unwatch: %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if strings.Contains(app.get("/").Body.String(), item.Title) {
		t.Error("unwatched item still listed as watched")
	}
	if !strings.Contains(app.get("/archived").Body.String(), item.Title) {
		t.Error("unwatched item not listed as archived")
	}
	page := app.get(itemURL)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Unwatched, archived") ||
		!strings.Contains(page.Body.String(), "/items/1/restore") {
		t.Errorf("archived item page: %d %s", page.Code, page.Body)
	}

	// Off-site next is not followed.
	if rec := app.post(itemURL+"/restore", url.Values{"next": {"//evil.example"}}); rec.Header().Get("Location") != "/" {
		t.Errorf("restore redirected to %q", rec.Header().Get("Location"))
	}
	if !strings.Contains(app.get("/").Body.String(), item.Title) {
		t.Error("restored item not listed as watched")
	}
	if rec := app.post("/items/99/restore", nil); rec.Code != http.StatusNotFound {
		t.Errorf("restoring a missing item: %d", rec.Code)
	}
}

func TestSettings(t *testing.T) {
	app := newTestApp(t)
	if body := app.get("/settings").Body.String(); !strings.Contains(body, `value="1"`) {
		t.Errorf("default interval not shown: %s", body)
	}

	for _, value := range []string{"0", "abc", "100000"} {
		rec := app.post("/settings", url.Values{"poll_interval_minutes": {value}})
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `value="`+value+`"`) {
			t.Errorf("%q: %d", value, rec.Code)
		}
	}

	rec := app.post("/settings", url.Values{"poll_interval_minutes": {"15"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?saved" {
		t.Fatalf("save: %d, Location %q", rec.Code, rec.Header().Get("Location"))
	}
	if settings, err := app.db.Settings(); err != nil || settings.PollInterval() != 15*time.Minute {
		t.Errorf("stored %+v, %v", settings, err)
	}
	if body := app.get("/settings?saved").Body.String(); !strings.Contains(body, `value="15"`) || !strings.Contains(body, "Saved.") {
		t.Errorf("saved page: %s", body)
	}

	if rec := app.post("/settings/test-notification", nil); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "Test notification sent") {
		t.Errorf("test notification: %d", rec.Code)
	}
}

func TestPolls(t *testing.T) {
	app := newTestApp(t)
	if body := app.get("/").Body.String(); strings.Contains(body, "GitHub requests failed") {
		t.Error("failure notice without failures")
	}
	if body := app.get("/polls").Body.String(); !strings.Contains(body, "No requests yet") {
		t.Errorf("empty polls page: %s", body)
	}

	// Watching goes through the fake GitHub, so it's recorded.
	if rec := app.post("/items", url.Values{"ref": {"o/r#7"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("watch: %d", rec.Code)
	}
	for i := range 25 {
		call := store.GitHubCall{At: time.Now(), Op: "poll", Items: "o/r#1 o/r#2", Status: 200}
		if i == 24 {
			call.Status, call.Error = 502, "github: HTTP 502: <bad gateway>"
		}
		if err := app.db.AddGitHubCall(call); err != nil {
			t.Fatal(err)
		}
	}

	if body := app.get("/").Body.String(); !strings.Contains(body, "1 of the last 26 GitHub requests failed") {
		t.Errorf("no failure notice: %s", body)
	}
	first := app.get("/polls").Body.String()
	for _, want := range []string{"1 failed", "github: HTTP 502: &lt;bad gateway&gt;", "poll, 2 items", "/polls?page=2"} {
		if !strings.Contains(first, want) {
			t.Errorf("first page lacks %q", want)
		}
	}
	second := app.get("/polls?page=2").Body.String()
	if !strings.Contains(second, "fetch o/r#7") || !strings.Contains(second, "/polls?page=1") || strings.Contains(second, "page=3") {
		t.Errorf("second page: %s", second)
	}
}

func TestCrossOriginPostRejected(t *testing.T) {
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPost, "/items", strings.NewReader("ref=o/r%237"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := app.do(req, app.cookie); rec.Code != http.StatusForbidden {
		t.Errorf("got %d", rec.Code)
	}
}

func TestStaticRevalidates(t *testing.T) {
	app := newTestApp(t)
	first := app.do(httptest.NewRequest(http.MethodGet, "/static/app.css", nil), nil)
	etag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || etag == "" {
		t.Fatalf("status %d, ETag %q", first.Code, etag)
	}
	req := httptest.NewRequest(http.MethodGet, "/static/app.css", nil)
	req.Header.Set("If-None-Match", etag)
	if rec := app.do(req, nil); rec.Code != http.StatusNotModified {
		t.Errorf("revalidation status = %d, want 304", rec.Code)
	}
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"paperwait/internal/builder"
	"paperwait/internal/builder/fetch"
	"paperwait/internal/manage/login"
	"paperwait/internal/store"
)

// mailer keeps what it's asked to send, or fails with err.
type mailer struct {
	sent []string // each email's address, subject and text, on lines
	err  error
}

func (m *mailer) Mail(_ context.Context, to, subject, text string) error {
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, to+"\n"+subject+"\n"+text)
	return nil
}

const token = "test-token"

// setup is the API over a new store with one token, token, sending mail
// through the mailer.
func setup(t *testing.T) (http.Handler, *store.Store, *mailer) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.AddAPIToken(ctx, "signup", login.TokenHash(token)); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := &mailer{}
	links := &login.Links{Mail: m, URL: "https://paperwait.example.com/"}
	return Handler(st, &builder.Builder{Store: st, Fetcher: fetch.New(), Log: log}, links, log), st, m
}

type response struct {
	code int
	body map[string]any
}

// call makes a request with the token, and body as JSON if it isn't empty.
func call(t *testing.T, h http.Handler, method, path, auth, body string) response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s %s: Content-Type %q", method, path, ct)
	}
	r := response{code: rec.Code}
	if err := json.Unmarshal(rec.Body.Bytes(), &r.body); err != nil {
		t.Fatalf("%s %s: %v in %q", method, path, err, rec.Body.String())
	}
	return r
}

const bearer = "Bearer " + token

func TestNeedsToken(t *testing.T) {
	h, _, _ := setup(t)
	for _, auth := range []string{"", "Bearer wrong", token} {
		if r := call(t, h, "GET", "/accounts/1", auth, ""); r.code != http.StatusUnauthorized || r.body["error"] == nil {
			t.Errorf("authorization %q: got %d %v, want 401 with an error", auth, r.code, r.body)
		}
	}
	if r := call(t, h, "GET", "/accounts/1", bearer, ""); r.code != http.StatusNotFound {
		t.Errorf("with the token: got %d, want 404 for no account", r.code)
	}
}

func TestAddAccount(t *testing.T) {
	h, st, m := setup(t)
	ctx := context.Background()

	r := call(t, h, "POST", "/accounts", bearer, `{"email": " New@Example.com "}`)
	if r.code != http.StatusCreated || r.body["email"] != "New@Example.com" || r.body["has_password"] != false {
		t.Fatalf("add: got %d %v", r.code, r.body)
	}
	id := int64(r.body["id"].(float64))
	acc, err := st.GetAccount(ctx, id)
	if err != nil || acc.HasPassword {
		t.Fatalf("the account: %+v, %v; want it with no password", acc, err)
	}
	if len(m.sent) != 1 || !strings.HasPrefix(m.sent[0], "New@Example.com\nSet your paperwait password\n") ||
		!strings.Contains(m.sent[0], "https://paperwait.example.com/login/password?token=") {
		t.Fatalf("emailed %q, want one link to set the password", m.sent)
	}

	if r := call(t, h, "GET", "/accounts/"+strconv.FormatInt(id, 10), bearer, ""); r.code != http.StatusOK || r.body["email"] != "New@Example.com" {
		t.Errorf("get: got %d %v", r.code, r.body)
	}
	if r := call(t, h, "POST", "/accounts", bearer, `{"email": "new@example.COM"}`); r.code != http.StatusConflict {
		t.Errorf("the same email again: got %d %v, want 409", r.code, r.body)
	}
	for _, body := range []string{`{"email": "not an email"}`, `{}`, `nonsense`} {
		if r := call(t, h, "POST", "/accounts", bearer, body); r.code != http.StatusBadRequest || r.body["error"] == nil {
			t.Errorf("%s: got %d %v, want 400 with an error", body, r.code, r.body)
		}
	}
	if len(m.sent) != 1 {
		t.Errorf("failed adds emailed %d more", len(m.sent)-1)
	}

	// If the email can't be sent, there's no account, so it can be asked for again.
	m.err = errors.New("mail server down")
	if r := call(t, h, "POST", "/accounts", bearer, `{"email": "later@example.com"}`); r.code != http.StatusInternalServerError {
		t.Errorf("mail failing: got %d %v, want 500", r.code, r.body)
	}
	if _, _, err := st.FindAccount(ctx, "later@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("mail failing left the account: %v", err)
	}
	m.err = nil
	if r := call(t, h, "POST", "/accounts", bearer, `{"email": "later@example.com"}`); r.code != http.StatusCreated {
		t.Errorf("asking again: got %d %v", r.code, r.body)
	}
}

func TestDeleteAccount(t *testing.T) {
	h, st, _ := setup(t)
	ctx := context.Background()
	acc, err := st.AddAccount(ctx, "gone@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.As(acc.ID).CreateFeed(ctx, "Morning", "0 6 * * *", "UTC"); err != nil {
		t.Fatal(err)
	}
	path := "/accounts/" + strconv.FormatInt(acc.ID, 10)
	r := call(t, h, "DELETE", path, bearer, "")
	if r.code != http.StatusOK || r.body["leftovers"] == nil || len(r.body["leftovers"].([]any)) != 0 {
		t.Fatalf("delete: got %d %v, want 200 and no leftovers", r.code, r.body)
	}
	if _, err := st.GetAccount(ctx, acc.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted account: %v", err)
	}
	for _, p := range []string{path, "/accounts/x"} {
		if r := call(t, h, "DELETE", p, bearer, ""); r.code != http.StatusNotFound {
			t.Errorf("delete %s: got %d, want 404", p, r.code)
		}
	}
	if r := call(t, h, "GET", "/nothing", bearer, ""); r.code != http.StatusNotFound {
		t.Errorf("unknown call: got %d, want 404", r.code)
	}
}

func TestSuspendAccount(t *testing.T) {
	h, st, _ := setup(t)
	ctx := context.Background()
	acc, err := st.AddAccount(ctx, "late@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := "/accounts/" + strconv.FormatInt(acc.ID, 10)
	if r := call(t, h, "GET", path, bearer, ""); r.body["suspended"] != false {
		t.Fatalf("new account: %v, want suspended false", r.body)
	}
	// Each can be called again, as a retried call would be.
	for _, step := range []struct {
		call string
		want bool
	}{{"suspend", true}, {"suspend", true}, {"resume", false}, {"resume", false}} {
		r := call(t, h, "POST", path+"/"+step.call, bearer, "")
		got, _ := st.GetAccount(ctx, acc.ID)
		if r.code != http.StatusOK || r.body["suspended"] != step.want || got.Suspended != step.want {
			t.Errorf("%s: got %d %v, stored %v; want suspended %v", step.call, r.code, r.body, got.Suspended, step.want)
		}
	}
	if r := call(t, h, "POST", "/accounts/999/suspend", bearer, ""); r.code != http.StatusNotFound {
		t.Errorf("suspending no account: got %d, want 404", r.code)
	}
}

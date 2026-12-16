// Package api is the admin API: a front end for programs, such as a hosted
// service's sign-up, on what admins do to accounts, beside the CLI and the
// admin site. It's served on its own address by `paperwait api serve`, and
// every request carries one of the tokens made with `paperwait api token
// add`, as "Authorization: Bearer TOKEN". It speaks JSON:
//
//	POST   /accounts       {"email": "…"}  makes an account with no password and
//	                                       emails it a link to set one: 201 and the account
//	GET    /accounts/{id}                  200 and the account
//	POST   /accounts/{id}/suspend          suspends it, if it isn't already: 200 and the account
//	POST   /accounts/{id}/resume           resumes it, if it's suspended: 200 and the account
//	DELETE /accounts/{id}                  deletes it with everything it has: 200 and
//	                                       {"leftovers": […]}, the pages where email
//	                                       sources it couldn't delete can be deleted by hand
//
// An account is {"id", "email", "has_password", "two_factor", "suspended",
// "created_at"}.
// Failures are a 4xx or 5xx status and {"error": "…"}.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"paperwait/internal/builder"
	"paperwait/internal/manage/accounts"
	"paperwait/internal/manage/login"
	"paperwait/internal/reader/site"
	"paperwait/internal/store"
)

// failDelay slows down guessing a token.
const failDelay = time.Second

// maxBody bounds a request's JSON.
const maxBody = 64 << 10

// A server serves the admin API.
type server struct {
	st      *store.Store
	builder *builder.Builder // deletes the feeds of accounts being deleted
	links   *login.Links     // emails new accounts a link to set their password
	log     *slog.Logger
}

// Handler serves the admin API over the whole store st.
func Handler(st *store.Store, b *builder.Builder, links *login.Links, log *slog.Logger) http.Handler {
	s := &server{st: st, builder: b, links: links, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /accounts", s.addAccount)
	mux.HandleFunc("GET /accounts/{id}", s.getAccount)
	mux.HandleFunc("POST /accounts/{id}/suspend", s.setSuspended(true))
	mux.HandleFunc("POST /accounts/{id}/resume", s.setSuspended(false))
	mux.HandleFunc("DELETE /accounts/{id}", s.deleteAccount)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusNotFound, problem{"there's no such API call"})
	})
	return s.gate(mux)
}

type tokenKey struct{}

// gate lets through only requests with a token, marking them with its name.
func (s *server) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		t, err := s.st.FindAPIToken(r.Context(), login.TokenHash(strings.TrimSpace(token)))
		if !ok || errors.Is(err, store.ErrNotFound) {
			login.Failed(s.log, r, "api")
			select {
			case <-time.After(failDelay):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("WWW-Authenticate", "Bearer")
			reply(w, http.StatusUnauthorized, problem{"that isn't an API token"})
			return
		} else if err != nil {
			s.fail(w, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tokenKey{}, t.Name)))
	})
}

// audit logs what a request did, by its token's name.
func (s *server) audit(r *http.Request, action string, attrs ...any) {
	token, _ := r.Context().Value(tokenKey{}).(string)
	s.log.Info("api action", append([]any{"token", token, "action", action, "ip", site.ClientIP(r)}, attrs...)...)
}

type account struct {
	ID          int64     `json:"id"`
	Email       string    `json:"email"`
	HasPassword bool      `json:"has_password"`
	TwoFactor   bool      `json:"two_factor"`
	Suspended   bool      `json:"suspended"`
	CreatedAt   time.Time `json:"created_at"`
}

func accountOf(a store.Account) account {
	return account{ID: a.ID, Email: a.Email, HasPassword: a.HasPassword, TwoFactor: a.TwoFactor, Suspended: a.Suspended, CreatedAt: a.CreatedAt.UTC()}
}

type problem struct {
	Error string `json:"error"`
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fail logs an error that isn't the caller's and says only that it happened.
func (s *server) fail(w http.ResponseWriter, err error) {
	s.log.Error("api", "err", err)
	reply(w, http.StatusInternalServerError, problem{"something went wrong; it's in Paperwait's log"})
}

func (s *server) addAccount(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		reply(w, http.StatusBadRequest, problem{"the body must be JSON like {\"email\": \"…\"}"})
		return
	}
	email, err := login.CheckEmail(req.Email)
	if err != nil {
		reply(w, http.StatusBadRequest, problem{err.Error()})
		return
	}
	acc, err := accounts.Invite(r.Context(), s.st, s.links, email)
	if errors.Is(err, store.ErrExists) {
		reply(w, http.StatusConflict, problem{err.Error()})
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "add account", "account", acc.Email)
	reply(w, http.StatusCreated, accountOf(acc))
}

// accountFromPath finds the account the path names, replying if it can't.
func (s *server) accountFromPath(w http.ResponseWriter, r *http.Request) (store.Account, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		reply(w, http.StatusNotFound, problem{"there's no such account"})
		return store.Account{}, false
	}
	acc, err := s.st.GetAccount(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		reply(w, http.StatusNotFound, problem{"there's no such account"})
		return acc, false
	} else if err != nil {
		s.fail(w, err)
		return acc, false
	}
	return acc, true
}

func (s *server) getAccount(w http.ResponseWriter, r *http.Request) {
	if acc, ok := s.accountFromPath(w, r); ok {
		reply(w, http.StatusOK, accountOf(acc))
	}
}

// setSuspended suspends the account, or resumes it. Doing it twice is
// fine, so a call can be retried.
func (s *server) setSuspended(suspended bool) http.HandlerFunc {
	do, action := accounts.Resume, "resume account"
	if suspended {
		do, action = accounts.Suspend, "suspend account"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		acc, ok := s.accountFromPath(w, r)
		if !ok {
			return
		}
		if acc.Suspended != suspended {
			if err := do(r.Context(), s.st, acc.ID); err != nil {
				s.fail(w, err)
				return
			}
			s.audit(r, action, "account", acc.Email)
			acc.Suspended = suspended
		}
		reply(w, http.StatusOK, accountOf(acc))
	}
}

func (s *server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	acc, ok := s.accountFromPath(w, r)
	if !ok {
		return
	}
	leftovers, err := accounts.Delete(r.Context(), s.st, s.builder, acc.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, "delete account", "account", acc.Email)
	if leftovers == nil {
		leftovers = []string{}
	}
	reply(w, http.StatusOK, struct {
		Leftovers []string `json:"leftovers"`
	}{leftovers})
}

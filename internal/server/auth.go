package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/kontiner/kontiner-cargo/internal/activity"
	"github.com/kontiner/kontiner-cargo/internal/application"
	"github.com/kontiner/kontiner-cargo/internal/auth"
	"github.com/kontiner/kontiner-cargo/internal/github"
	"github.com/kontiner/kontiner-cargo/internal/input"
	"github.com/kontiner/kontiner-cargo/internal/kontiner"
	"github.com/kontiner/kontiner-cargo/internal/link"
	"github.com/kontiner/kontiner-cargo/internal/logs"
	"github.com/kontiner/kontiner-cargo/internal/registry"
	"github.com/kontiner/kontiner-cargo/internal/store"
)

// handler answers a request that key may make.
type handler func(w http.ResponseWriter, r *http.Request, key auth.Key) error

// handle adds a route that reads. It needs a key whose role allows the action. All
// routes under /v1 are added with it or with change. In a path with {tenant}, the tenant
// exists and the key may act for it when h is called, and the request counts for its limits.
func (s *Server) handle(pattern string, action auth.Action, h handler) {
	s.routes[pattern] = action
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		key, err := s.authorize(r, action)
		if err == nil {
			err = s.limited(r.PathValue("tenant"), r, func(r *http.Request) error { return h(w, r, key) })
		}
		if err != nil {
			s.fail(w, err)
		}
	})
}

// userOf returns who the website says that a request is for.
func userOf(r *http.Request) (string, error) {
	user := r.Header.Get(userHeader)
	if !utf8.ValidString(user) || utf8.RuneCountInString(user) > 200 || strings.ContainsFunc(user, unicode.IsControl) {
		return "", input.Error(userHeader + " must have at most 200 characters, in UTF-8")
	}
	return user, nil
}

// limited calls h, unless the tenant does too much. Without a name there is
// no limit.
func (s *Server) limited(name string, r *http.Request, h func(r *http.Request) error) error {
	if name == "" {
		return h(r)
	}
	u, leave, err := s.limits.enter(name)
	if err != nil {
		return err
	}
	defer leave()
	return h(r.WithContext(context.WithValue(r.Context(), usageKey{}, u)))
}

// changing waits until the tenant may make a change. The caller must call
// done at its end.
func (s *Server) changing(r *http.Request) (done func(), err error) {
	u := usageOf(r)
	if u == nil {
		return func() {}, nil
	}
	return u.changes.give, u.changes.take(r.Context(), s.patience)
}

// userHeader names the user of the website for whom a request is made.
const userHeader = "Kontiner-Cargo-User"

// result is the answer to a request that changed something.
type result struct {
	status int
	body   any    // none if nil
	target string // what was changed, for the activity log
	tenant string // only if it is not in the path
	secret bool   // body holds a secret, which must not be stored
}

// changer makes a change in tx, and only there.
type changer func(r *http.Request, key auth.Key, tx pgx.Tx) (result, error)

// change adds a route that changes something. The change is written to the
// activity log as event, in the same transaction, and the client is told only
// after both are stored. A request with an Idempotency-Key is done once.
func (s *Server) change(pattern string, action auth.Action, event string, h changer) {
	s.handle(pattern, action, func(w http.ResponseWriter, r *http.Request, key auth.Key) error {
		user, err := userOf(r)
		if err != nil {
			return err
		}
		if err := readBody(w, r, maxBody, s.bodyTime); err != nil {
			return err
		}
		done, err := s.changing(r)
		if err != nil {
			return err
		}
		defer done()
		var out stored
		err = pgx.BeginFunc(r.Context(), s.db, func(tx pgx.Tx) (err error) {
			out, err = once(r.Context(), tx, key, r, func() (result, error) {
				res, err := h(r, key, tx)
				if err != nil {
					return result{}, err
				}
				return res, activity.Record(r.Context(), tx, activity.Entry{
					Tenant: cmp.Or(res.tenant, r.PathValue("tenant")), Action: event, Target: res.target, User: user,
					Key:       &activity.Key{ID: key.ID, Role: key.Role, Name: key.Name},
					RequestID: w.Header().Get(requestIDHeader),
				})
			})
			return err
		})
		if err != nil {
			return err
		}
		// An answer can hold a secret that is shown once.
		w.Header().Set("Cache-Control", "no-store")
		if out.replay {
			w.Header().Set(replayHeader, "true")
		}
		if out.body != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(out.status)
		_, _ = w.Write(out.body)
		return nil
	})
}

// encode turns a result into the answer that is sent, and stored to repeat.
func encode(res result) (stored, error) {
	out := stored{status: res.status}
	if res.body == nil {
		return out, nil
	}
	var err error
	out.body, err = json.Marshal(res.body)
	return out, err
}

var errForbidden = errors.New("the role of the key does not allow this")

func (s *Server) authorize(r *http.Request, action auth.Action) (auth.Key, error) {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return auth.Key{}, auth.ErrInvalidKey
	}
	key, err := s.keys.Find(r.Context(), secret)
	if err != nil {
		return auth.Key{}, err
	}
	// Before the tenant, so that a role that may not do this learns nothing
	// about which tenants exist.
	if !key.Role.May(action) {
		return auth.Key{}, errForbidden
	}
	if name := r.PathValue("tenant"); name != "" && name != key.Tenant {
		if key.Role != auth.Platform {
			return auth.Key{}, store.ErrNotFound
		}
		ok, err := s.keys.TenantExists(r.Context(), name)
		if err != nil {
			return auth.Key{}, err
		}
		if !ok {
			return auth.Key{}, store.ErrNotFound
		}
	}
	return key, nil
}

// fail answers with the error. What it does not know is logged, and the
// client only learns that something went wrong.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var invalid input.Error
	var done alreadyDone
	var over application.OverQuota
	var many errTooMany
	switch {
	case errors.Is(err, auth.ErrInvalidKey):
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, CodeUnauthorized,
			"Send a valid API key as \"Authorization: Bearer KEY\". This one is missing, unknown, expired, or revoked.")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, CodeForbidden, "The role of this API key does not allow this.")
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeNotFound, "This does not exist, or the API key has no access to it.")
	case errors.Is(err, kontiner.ErrTenantExists):
		writeError(w, http.StatusConflict, CodeInCluster, "The cluster already has a tenant with this name. It may belong to somebody else. Choose another name, or send useExisting if you are sure that it belongs to this tenant.")
	case errors.Is(err, link.ErrNotConnected):
		writeError(w, http.StatusConflict, CodeNotConnected, "The platform has not connected this tenant to the cluster yet.")
	case errors.Is(err, store.ErrExists):
		writeError(w, http.StatusConflict, CodeAlreadyExists, "This name is taken. The name of a deleted tenant stays taken.")
	case errors.Is(err, store.ErrNotEmpty):
		writeError(w, http.StatusConflict, CodeNotEmpty, "This is not empty. Delete what is in it first, and wait for operations that run.")
	case errors.Is(err, errKeyReused):
		writeError(w, http.StatusConflict, CodeIdempotencyKeyReused, "This Idempotency-Key was used for another request. Use a new one for each request.")
	case errors.As(err, &done):
		writeError(w, http.StatusConflict, CodeAlreadyDone, done.Error())
	case errors.As(err, &over):
		writeError(w, http.StatusConflict, CodeOverQuota, over.Error())
	case errors.Is(err, application.ErrDeleting):
		writeError(w, http.StatusConflict, CodeBeingDeleted, "This is being deleted.")
	case errors.Is(err, application.ErrCannotRollBack):
		writeError(w, http.StatusConflict, CodeCannotRollBack, "It is not possible to roll back to this deployment. The list of rollbacks has the ones that are.")
	case errors.Is(err, errTooManyStreams):
		writeError(w, http.StatusTooManyRequests, CodeTooManyStreams, "This tenant has too many open log streams. Close one first.")
	case errors.As(err, &many):
		w.Header().Set("Retry-After", strconv.Itoa(many.seconds()))
		writeError(w, http.StatusTooManyRequests, CodeTooManyRequests, "There are too many requests for this tenant. Wait a moment, and send this again.")
	case errors.Is(err, errNoHistory):
		writeError(w, http.StatusNotImplemented, CodeNoLogHistory, "This cluster keeps no older logs. Only recent ones can be read.")
	case errors.Is(err, logs.ErrHistory):
		s.log.Error("cannot read older logs", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusServiceUnavailable, CodeLogHistoryUnavailable, "Older logs cannot be read now. Try again later.")
	case errors.Is(err, errNoGitHub):
		writeError(w, http.StatusNotImplemented, CodeNoGitHub, "This installation of Kontiner Cargo has no GitHub App.")
	case errors.Is(err, github.ErrUnavailable):
		s.log.Error("GitHub did not answer as expected", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusServiceUnavailable, CodeGitHubUnavailable, "GitHub cannot be reached now. Try again later.")
	case errors.Is(err, github.ErrLinkedElsewhere):
		writeError(w, http.StatusConflict, CodeLinkedElsewhere, "This installation of the GitHub App belongs to another tenant. Unlink it there first.")
	case errors.Is(err, errNoRegistry):
		writeError(w, http.StatusNotImplemented, CodeNoRegistry, "This installation of Kontiner Cargo has no registry.")
	case errors.Is(err, registry.ErrQuota):
		s.log.Error("cannot set an image quota", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusServiceUnavailable, CodeRegistryUnavailable, "The registry did not confirm the new quota, so the old one may still hold. Try again. If this goes on, the log of Kontiner Cargo says why.")
	case errors.Is(err, registry.ErrUnavailable):
		s.log.Error("Harbor did not answer as expected", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusServiceUnavailable, CodeRegistryUnavailable, "The registry cannot be reached now. Try again later, with a new token.")
	case github.Several(err):
		writeError(w, http.StatusConflict, CodeSeveralInstallations, err.Error())
	case unavailable(err):
		s.log.Error("Kontiner did not answer as expected", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusServiceUnavailable, CodeKontinerUnavailable, "The cluster cannot be reached now. Try again later.")
	case errors.As(err, &invalid):
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
	default:
		s.log.Error("request failed", "requestId", w.Header().Get(requestIDHeader), "error", err)
		writeError(w, http.StatusInternalServerError, CodeInternal, "Something went wrong on the server.")
	}
}

// maxBody is the largest body that is read.
const maxBody = 1 << 20

// readJSON reads the body into v. It refuses fields that v does not have, so
// that a typo is not ignored.
func readJSON(r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return input.Error("the body is not valid: " + err.Error())
	}
	if _, err := d.Token(); err != io.EOF {
		return input.Error("the body must hold one JSON object")
	}
	return nil
}

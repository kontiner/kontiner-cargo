package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/savana-id/kontiner-cargo/internal/auth"
)

type description struct {
	doc    *openapi3.T
	router routers.Router
	err    error
}

// describe reads the description. Clients must accept fields that they do not
// know, but the server must not send any, so here objects are closed.
var describe = sync.OnceValue(func() (d description) {
	if d.doc, d.err = openapi3.NewLoader().LoadFromData(openAPI); d.err != nil {
		return d
	}
	if d.err = d.doc.Validate(context.Background()); d.err != nil {
		return d
	}
	for _, s := range d.doc.Components.Schemas {
		closeObjects(s)
	}
	for _, r := range d.doc.Components.Responses {
		closeContent(r)
	}
	for _, p := range d.doc.Paths.Map() {
		for _, op := range p.Operations() {
			for _, r := range op.Responses.Map() {
				closeContent(r)
			}
		}
	}
	d.router, d.err = gorillamux.NewRouter(d.doc)
	return d
})

func closeContent(r *openapi3.ResponseRef) {
	for _, m := range r.Value.Content {
		closeObjects(m.Schema)
	}
}

func closeObjects(s *openapi3.SchemaRef) {
	if s == nil || s.Value == nil {
		return
	}
	if len(s.Value.Properties) > 0 {
		no := false
		s.Value.AdditionalProperties.Has = &no
	}
	for _, p := range s.Value.Properties {
		closeObjects(p)
	}
	closeObjects(s.Value.Items)
}

// checkDescribed fails the test if the answer, or a request that was
// accepted, is not as described. Every test that uses api.send runs it.
func checkDescribed(t *testing.T, r *http.Request, body string, w *httptest.ResponseRecorder) {
	t.Helper()
	d := describe()
	if d.err != nil {
		t.Fatal(d.err)
	}
	route, params, err := d.router.FindRoute(r)
	if err != nil {
		return // TestEveryRouteIsDescribed finds routes that are missing
	}
	r = r.Clone(context.Background())
	r.Body = io.NopCloser(strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	in := &openapi3filter.RequestValidationInput{
		Request: r, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	}
	if w.Code < 300 {
		if err := openapi3filter.ValidateRequest(context.Background(), in); err != nil {
			t.Errorf("%s %s: accepted, but not as described: %v", r.Method, r.URL, err)
		}
	}
	out := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: in, Status: w.Code, Header: w.Header(),
		Body:    io.NopCloser(bytes.NewReader(w.Body.Bytes())),
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}
	if err := openapi3filter.ValidateResponse(context.Background(), out); err != nil {
		t.Errorf("%s %s: the answer is not as described: %v", r.Method, r.URL, err)
	}
}

func init() {
	openapi3filter.RegisterBodyDecoder("text/event-stream", func(body io.Reader, _ http.Header, _ *openapi3.SchemaRef, _ openapi3filter.EncodingFn) (any, error) {
		b, err := io.ReadAll(body)
		return string(b), err
	})
}

func TestEveryRouteIsDescribed(t *testing.T) {
	d := describe()
	if d.err != nil {
		t.Fatal(d.err)
	}
	var described []string
	for path, item := range d.doc.Paths.Map() {
		for method, op := range item.Operations() {
			pattern := method + " " + path
			described = append(described, pattern)
			action, ok := New(slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil).routes[pattern]
			if !ok {
				t.Errorf("%s is described, but does not exist", pattern)
				continue
			}
			for _, header := range []string{userHeader, idempotencyHeader} {
				if has := op.Parameters.GetByInAndName("header", header) != nil; has != (method != "GET") {
					t.Errorf("%s: describes %s: %v", pattern, header, has)
				}
			}
			var want []any
			for _, role := range []auth.Role{auth.Platform, auth.Owner, auth.Developer, auth.Viewer} {
				if role.May(action) {
					want = append(want, string(role))
				}
			}
			if got, _ := op.Extensions["x-roles"].([]any); !slices.Equal(got, want) {
				t.Errorf("%s: x-roles is %v, want %v", pattern, got, want)
			}
		}
	}
	for pattern := range New(slog.New(slog.DiscardHandler), nil, nil, nil, nil, nil).routes {
		if !slices.Contains(described, pattern) {
			t.Errorf("%s is not described", pattern)
		}
	}
}

// The codes are part of the API, so each one is explained.
func TestEveryErrorCodeIsDescribed(t *testing.T) {
	for _, code := range []string{CodeInvalidRequest, CodeUnauthorized, CodeForbidden, CodeNotFound, CodeMethodNotAllowed, CodeAlreadyExists, CodeNotEmpty,
		CodeIdempotencyKeyReused, CodeAlreadyDone, CodeBeingDeleted, CodeKontinerUnavailable, CodeNoLogHistory,
		CodeLogHistoryUnavailable, CodeTooManyStreams, CodeTooManyRequests, CodeCannotRollBack, CodeNoGitHub, CodeGitHubUnavailable,
		CodeLinkedElsewhere, CodeSeveralInstallations, CodeNoRegistry, CodeRegistryUnavailable, CodeInternal} {
		if !bytes.Contains(openAPI, []byte("- `"+code+"` (")) {
			t.Errorf("%s is not described", code)
		}
	}
}

func TestDescriptionNeedsNoKey(t *testing.T) {
	s, _ := newTest()
	w := do(s, "GET", "/openapi.yaml")
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), openAPI) {
		t.Errorf("got %d", w.Code)
	}
}

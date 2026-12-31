package server

import (
	"encoding/json"
	"net/http"
)

// Codes of errors. Clients rely on them, so a code never changes its meaning.
const (
	CodeNotFound         = "not_found"
	CodeMethodNotAllowed = "method_not_allowed"
	CodeInvalidRequest   = "invalid_request"
	CodeUnauthorized     = "unauthorized"
	CodeForbidden        = "forbidden"
	CodeAlreadyExists    = "already_exists"
	CodeNotEmpty         = "not_empty"
	// The Idempotency-Key belongs to another request.
	CodeIdempotencyKeyReused = "idempotency_key_reused"
	// The request was done before, and its answer cannot be given again.
	CodeAlreadyDone           = "already_done"
	CodeBeingDeleted          = "being_deleted"
	CodeOverQuota             = "over_quota"
	CodeInCluster             = "exists_in_cluster"
	CodeNotConnected          = "not_connected"
	CodeKontinerUnavailable   = "kontiner_unavailable"
	CodeNoLogHistory          = "no_log_history"
	CodeLogHistoryUnavailable = "log_history_unavailable"
	CodeTooManyStreams        = "too_many_streams"
	CodeTooManyRequests       = "too_many_requests"
	CodeCannotRollBack        = "cannot_roll_back"
	CodeNoGitHub              = "no_github"
	CodeGitHubUnavailable     = "github_unavailable"
	CodeLinkedElsewhere       = "linked_elsewhere"
	CodeSeveralInstallations  = "several_installations"
	CodeNoRegistry            = "no_registry"
	CodeRegistryUnavailable   = "registry_unavailable"
	CodeInternal              = "internal"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"requestId,omitempty"`
}

// writeError answers with an error in the one form that the API uses. The
// request ID is the one that the handler put in the response's header.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{errorDetail{code, message, w.Header().Get(requestIDHeader)}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The status is sent, so a client that went away cannot be told.
	_ = json.NewEncoder(w).Encode(v)
}

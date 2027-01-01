package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/savana-id/kontiner-cargo/internal/auth"
	"github.com/savana-id/kontiner-cargo/internal/input"
)

const (
	idempotencyHeader = "Idempotency-Key"
	// replayHeader marks an answer that was given before.
	replayHeader = "Idempotent-Replay"
)

var errKeyReused = errors.New("the idempotency key was used for another request")

// alreadyDone is the answer to a repeated request whose first answer held a
// secret. That is not stored, so it cannot be given again.
type alreadyDone struct{ target string }

func (e alreadyDone) Error() string {
	return "This request was carried out before and made " + e.target + ". Its secret cannot be shown again: revoke it and make another."
}

// stored is the answer to a request, as it is sent.
type stored struct {
	status int
	body   []byte
	replay bool
}

// once calls do, unless the same key was sent with the same request before:
// then it returns that answer. Two such requests at the same time wait for
// each other. If do fails nothing is stored, and the request can be repeated.
func once(ctx context.Context, tx pgx.Tx, apiKey auth.Key, r *http.Request, do func() (result, error)) (stored, error) {
	key := r.Header.Get(idempotencyHeader)
	if len(key) > 128 || strings.ContainsFunc(key, func(c rune) bool { return c <= ' ' || c > '~' }) {
		return stored{}, input.Error(idempotencyHeader + " must have at most 128 visible ASCII characters")
	}
	if key == "" {
		res, err := do()
		if err != nil {
			return stored{}, err
		}
		return encode(res)
	}

	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return stored{}, input.Error("the body is not valid: " + err.Error())
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	// The body can hold a secret, so this is made with the API key, which the
	// database does not have: nobody can use it to guess what was sent.
	_, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	h := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(h, r.Method+" "+r.URL.EscapedPath()+"\n")
	_, _ = h.Write(body)
	request := h.Sum(nil)

	if _, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE (api_key, key) IN (
		SELECT api_key, key FROM idempotency_keys WHERE created_at < now() - interval '24 hours' FOR UPDATE SKIP LOCKED)`); err != nil {
		return stored{}, err
	}
	// This waits if another request with the key is not finished yet.
	tag, err := tx.Exec(ctx, "INSERT INTO idempotency_keys (api_key, key, request) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING",
		apiKey.ID, key, request)
	if err != nil {
		return stored{}, err
	}
	if tag.RowsAffected() == 0 {
		var before []byte
		var text *string
		var secret bool
		var target string
		out := stored{replay: true}
		if err := tx.QueryRow(ctx, "SELECT request, status, body, secret, target FROM idempotency_keys WHERE api_key = $1 AND key = $2",
			apiKey.ID, key).Scan(&before, &out.status, &text, &secret, &target); err != nil {
			return stored{}, err
		}
		switch {
		case !bytes.Equal(before, request):
			return stored{}, errKeyReused
		case secret:
			return stored{}, alreadyDone{target}
		case text != nil:
			out.body = []byte(*text)
		}
		return out, nil
	}

	res, err := do()
	if err != nil {
		return stored{}, err
	}
	out, err := encode(res)
	if err != nil {
		return stored{}, err
	}
	var text *string
	if out.body != nil && !res.secret {
		s := string(out.body)
		text = &s
	}
	_, err = tx.Exec(ctx, "UPDATE idempotency_keys SET status = $3, body = $4, secret = $5, target = $6 WHERE api_key = $1 AND key = $2",
		apiKey.ID, key, res.status, text, res.secret, res.target)
	return out, err
}

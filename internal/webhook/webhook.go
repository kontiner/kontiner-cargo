// Package webhook tells the website about events. An event is stored in the
// transaction that makes it, and sent until the website accepts it. Requests
// are signed as https://www.standardwebhooks.com describes, for which most
// languages have a library.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/savana-id/kontiner-cargo/internal/database"
)

// Record stores an event. db is the transaction that makes it happen, so that
// there is never one without the other.
func Record(ctx context.Context, db database.DB, kind string, data any) error {
	body, err := json.Marshal(struct {
		Type      string    `json:"type"`
		Timestamp time.Time `json:"timestamp"`
		Data      any       `json:"data"`
	}{kind, time.Now().UTC(), data})
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, "INSERT INTO webhooks (id, type, body) VALUES ($1, $2, $3)", "evt_"+strings.ToLower(rand.Text()), kind, string(body))
	return err
}

// CheckURL says what is wrong with the address of the website. The error does
// not hold the address, which can have a password.
func CheckURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("must be like https://example.com/webhooks, without a user or fragment")
	}
	return checkHost(u.Hostname())
}

const secretPrefix = "whsec_"

// CheckSecret says what is wrong with the secret that signs.
func CheckSecret(secret string) error { _, err := parseSecret(secret); return err }

func parseSecret(secret string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(secret, secretPrefix)
	key, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil || len(key) < 24 || len(key) > 64 {
		return nil, errors.New("must be " + secretPrefix + " and then 24 to 64 random bytes in base64")
	}
	return key, nil
}

// Sender sends the events. Each replica has one.
type Sender struct {
	db     *pgxpool.Pool
	log    *slog.Logger
	url    string
	key    []byte
	client *http.Client

	parallel int
	poll     time.Duration // between two looks for events, if there was none
	lease    time.Duration // after this, an attempt counts as lost
	backoff  time.Duration // after the first failure; doubles up to an hour
	giveUp   time.Duration // for an event that is this old
}

// NewSender returns a sender to the website at address.
func NewSender(db *pgxpool.Pool, log *slog.Logger, address, secret string) (*Sender, error) {
	if err := CheckURL(address); err != nil {
		return nil, fmt.Errorf("address of the webhooks: %w", err)
	}
	key, err := parseSecret(secret)
	if err != nil {
		return nil, fmt.Errorf("secret of the webhooks: %w", err)
	}
	return &Sender{db: db, log: log, url: address, key: key, client: newClient(refusePrivate),
		parallel: 4, poll: time.Second, lease: time.Minute, backoff: 10 * time.Second, giveUp: 72 * time.Hour}, nil
}

type event struct {
	id, kind, body string
	created        time.Time
	attempts       int
}

// Run sends until ctx ends, and returns when no attempt runs any more.
func (s *Sender) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range s.parallel {
		wg.Go(func() {
			for ctx.Err() == nil {
				sent, err := s.next(ctx)
				if err != nil && ctx.Err() == nil {
					s.log.Error("cannot work on webhooks", "error", err)
				}
				if sent && err == nil {
					continue // there can be more
				}
				select {
				case <-ctx.Done():
				case <-time.After(s.poll):
				}
			}
		})
	}
	wg.Wait()
}

// next makes one attempt that is due, if there is one.
func (s *Sender) next(ctx context.Context) (bool, error) {
	lease := rand.Text()
	var e event
	// Not cancelled when the program stops: PostgreSQL can finish a statement
	// that is cancelled, and then the event would wait for the end of the lease.
	claim, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	err := s.db.QueryRow(claim, `UPDATE webhooks SET lease = $1, leased_until = now() + $2
		WHERE id = (
			SELECT id FROM webhooks WHERE due_at <= now() AND (leased_until IS NULL OR leased_until < now())
			ORDER BY due_at LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING id, type, body, created_at, attempts`, lease, s.lease).Scan(&e.id, &e.kind, &e.body, &e.created, &e.attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	failed := s.send(ctx, e)
	// Also saved when the program stops, so that another replica can go on at
	// once instead of after the lease.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	log := s.log.With("webhook", e.id, "type", e.kind, "attempt", e.attempts+1)
	switch {
	case failed == nil:
		log.Info("webhook sent")
		_, err = s.db.Exec(save, "DELETE FROM webhooks WHERE id = $1", e.id)
	case ctx.Err() != nil: // stopping: not the fault of the website
		_, err = s.db.Exec(save, "UPDATE webhooks SET lease = NULL, leased_until = NULL WHERE id = $1 AND lease = $2", e.id, lease)
	case time.Since(e.created) > s.giveUp:
		var body struct{ Data struct{ Tenant string } }
		_ = json.Unmarshal([]byte(e.body), &body) // made here
		log.Error("webhook given up", "tenant", body.Data.Tenant, "error", failed)
		_, err = s.db.Exec(save, "DELETE FROM webhooks WHERE id = $1 AND lease = $2", e.id, lease)
	default:
		log.Warn("webhook not sent", "error", failed)
		_, err = s.db.Exec(save, `UPDATE webhooks SET lease = NULL, leased_until = NULL, attempts = attempts + 1, due_at = now() + $3
			WHERE id = $1 AND lease = $2`, e.id, lease, min(s.backoff<<min(e.attempts, 10), time.Hour))
	}
	return true, err
}

// send makes one attempt. Only an answer 2xx means that the website has it.
func (s *Sender) send(ctx context.Context, e event) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, strings.NewReader(e.body))
	if err != nil {
		return errors.New("the address is not valid")
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "kontiner-cargo")
	r.Header.Set("webhook-id", e.id)
	r.Header.Set("webhook-timestamp", now)
	r.Header.Set("webhook-signature", sign(s.key, e.id, now, e.body))
	res, err := s.client.Do(r)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err // without the address, whose query can have a secret
		}
		return err
	}
	defer res.Body.Close()
	_, _ = io.CopyN(io.Discard, res.Body, 64<<10) // so that the connection can be used again
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("the website answered %d", res.StatusCode)
	}
	return nil
}

func sign(key []byte, id, timestamp, body string) string {
	h := hmac.New(sha256.New, key)
	_, _ = io.WriteString(h, id+"."+timestamp+"."+body)
	return "v1," + base64.StdEncoding.EncodeToString(h.Sum(nil))
}

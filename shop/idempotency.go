package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// Idempotency-Key support (GEN-07).
// Table idempotency_keys: see db/01-shop.sql.

const opCreateOrder = "POST /api/orders"

type storedResponse struct {
	hash string
	code *int // nil while the first request is still running
	body []byte
}

// requestHash is the sha256 of the request in a fixed field order.
func requestHash(in orderRequest) string {
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// claimKey reserves an Idempotency-Key before charging.
// Returns true if this request owns the key, or false if it was already used.
func claimKey(ctx context.Context, q dbtx, key, op, hash string) (bool, error) {
	tag, err := q.Exec(ctx,
		`INSERT INTO idempotency_keys (key, operation, request_hash)
		 VALUES ($1, $2, $3) ON CONFLICT (key, operation) DO NOTHING`,
		key, op, hash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// findKey looks for a key that was used before.
func findKey(ctx context.Context, q dbtx, key, op string) (prev storedResponse, found bool, err error) {
	err = q.QueryRow(ctx,
		`SELECT request_hash, status_code, response_body FROM idempotency_keys WHERE key = $1 AND operation = $2`,
		key, op).Scan(&prev.hash, &prev.code, &prev.body)
	if errors.Is(err, pgx.ErrNoRows) {
		return prev, false, nil
	}
	return prev, err == nil, err
}

// completeKey stores the final response for a previously claimed key.
func completeKey(ctx context.Context, q dbtx, key, op string, resp response) error {
	_, err := q.Exec(ctx,
		`UPDATE idempotency_keys SET status_code = $3, response_body = $4
		 WHERE key = $1 AND operation = $2`,
		key, op, resp.code, resp.body)
	return err
}

// replay answers a request whose key was used before.
func replay(prev storedResponse, hash string) response {
	if prev.hash != hash {
		return problem(http.StatusConflict, "IDEMPOTENCY_KEY_REUSED", "idempotency key was already used with a different request body", 0)
	}
	if prev.code == nil {
		return problem(http.StatusConflict, "REQUEST_IN_PROGRESS", "a request with this idempotency key is already in progress", 0)
	}
	return response{code: *prev.code, body: prev.body}
}
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	mrand "math/rand"
	"net"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// ChargeResult is what we learned from PayFast.
type ChargeResult int

const (
	Charged     ChargeResult = iota // the card was charged
	Declined                        // PayFast said no: the card was declined
	Unavailable                     // nothing was charged: PayFast refused the connection or answered 5xx
	Unknown                         // the request may have reached PayFast, but no answer came back
)

const (
	maxAttempts        = 3
	cbFailureThreshold = 2
	cbOpenDuration     = 5 * time.Second
)

type cbState int

const (
	cbClosed cbState = iota
	cbOpen
	cbHalfOpen
)

type circuitBreaker struct {
	mu            sync.Mutex
	state         cbState
	failures      int
	openUntil     time.Time
	probeInFlight bool
}

func (cb *circuitBreaker) allow() bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	switch cb.state {
	case cbClosed:
		return true
	case cbOpen:
		if time.Now().Before(cb.openUntil) {
			return false
		}
		cb.state = cbHalfOpen
		cb.probeInFlight = true
		return true
	case cbHalfOpen:
		if cb.probeInFlight {
			return false
		}
		cb.probeInFlight = true
		return true
	default:
		return true
	}
}

func (cb *circuitBreaker) recordSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	cb.state = cbClosed
	cb.failures = 0
	cb.probeInFlight = false
}

func (cb *circuitBreaker) recordFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.state == cbHalfOpen {
		cb.state = cbOpen
		cb.openUntil = time.Now().Add(cbOpenDuration)
		cb.probeInFlight = false
		return
	}
	cb.failures++
	if cb.failures >= cbFailureThreshold {
		cb.state = cbOpen
		cb.openUntil = time.Now().Add(cbOpenDuration)
		cb.probeInFlight = false
	}
}

type PayFast struct {
	base   string
	client *http.Client
	cb     circuitBreaker
}

func NewPayFast(base string, timeout time.Duration) *PayFast {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: timeout}).DialContext
	return &PayFast{
		base: base,
		client: &http.Client{
			Timeout:   timeout,
			Transport: transport,
		},
	}
}

// Charge charges the card for one order.
// PayFast is sometimes flaky on the café wifi, so we try a few times.
func (p *PayFast) Charge(ctx context.Context, orderID int64, amountCents int, card string) ChargeResult {
	if !p.cb.allow() {
		log.Printf("payfast order=%d circuit=open fast_fail=503", orderID)
		return Unavailable
	}

	body, _ := json.Marshal(map[string]any{"order_id": orderID, "amount_cents": amountCents, "card": card})

	key := newID() // PayFast requires an Idempotency-Key
	result := Unavailable
	everUnknown := false
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		code, err := p.post(ctx, key, body)
		switch {
		case err == nil && (code == http.StatusCreated || code == http.StatusOK):
			p.cb.recordSuccess()
			return Charged
		case err == nil && code == http.StatusPaymentRequired:
			p.cb.recordSuccess()
			log.Printf("payfast order=%d attempt=%d result=%s next_wait=none", orderID, attempt, describe(code, err))
			return Declined
		case err != nil && refused(err):
			result = Unavailable
		case err != nil:
			everUnknown = true
			result = Unknown
		default:
			result = Unavailable
		}

		if !retryable(code, err) || attempt == maxAttempts {
			log.Printf("payfast order=%d attempt=%d result=%s next_wait=none", orderID, attempt, describe(code, err))
			break
		}
		wait := backoff(attempt)
		log.Printf("payfast order=%d attempt=%d result=%s next_wait=%dms", orderID, attempt, describe(code, err), wait.Milliseconds())
		time.Sleep(wait)
	}
	p.cb.recordFailure()
	if everUnknown {
		return Unknown
	}
	return result
}

func retryable(code int, err error) bool {
	if err != nil {
		return true
	}
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// backoff implements exponential backoff with full jitter:
// random(0, min(1s, 200ms * 2^(attempt-1)))
func backoff(attempt int) time.Duration {
	delay := (200 * time.Millisecond) << (attempt - 1)
	if delay > time.Second {
		delay = time.Second
	}
	return time.Duration(mrand.Int63n(int64(delay)))
}

// Find tells whether PayFast holds a successful charge for this order.
func (p *PayFast) Find(ctx context.Context, orderID int64) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+"/v1/charges?order_id="+strconv.FormatInt(orderID, 10), nil)
	if err != nil {
		return false, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("payfast answered %d", resp.StatusCode)
	}
	var out struct {
		Charges []struct {
			Status string `json:"status"`
		} `json:"charges"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	for _, c := range out.Charges {
		if c.Status == "succeeded" {
			return true, nil
		}
	}
	return false, nil
}

func (p *PayFast) post(ctx context.Context, key string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+"/v1/charges", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// refused means the connection was never made, so nothing was sent.
func refused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

func describe(code int, err error) string {
	var ne net.Error
	switch {
	case err != nil && errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case err != nil && refused(err):
		return "refused"
	case err != nil:
		return "error"
	}
	return strconv.Itoa(code)
}

// newID returns a random UUID (version 4).
func newID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
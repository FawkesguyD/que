package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type apiError struct {
	method     string
	problem    string
	status     int
	code       int
	retryable  bool
	retryAfter time.Duration
}

func (e *apiError) Error() string {
	if e.problem != "" {
		return fmt.Sprintf("telegram %s: %s", e.method, e.problem)
	}
	return fmt.Sprintf("telegram %s: HTTP %d, API code %d", e.method, e.status, e.code)
}

// Never propagate HTTP client errors (which include the credential-bearing URL),
// response bodies, or Telegram's free-form error descriptions.
func (b *Bot) call(ctx context.Context, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.token == "" || strings.ContainsFunc(b.token, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ':' || r == '-' || r == '_')
	}) {
		return errors.New("telegram: invalid bot token")
	}
	payload, err := json.Marshal(params)
	if err != nil {
		return &apiError{method: method, problem: "cannot encode request"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+b.token+"/"+method, bytes.NewReader(payload))
	if err != nil {
		return &apiError{method: method, problem: "cannot construct request"}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &apiError{method: method, problem: "request failed", retryable: true}
	}
	defer resp.Body.Close()
	const maxResponse = 4 << 20
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err := ctx.Err(); err != nil {
		return err
	}
	var envelope struct {
		OK         bool            `json:"ok"`
		Result     json.RawMessage `json:"result"`
		Code       int             `json:"error_code"`
		Parameters struct {
			RetryAfter int64 `json:"retry_after"`
		} `json:"parameters"`
	}
	valid := readErr == nil && len(data) <= maxResponse && json.Unmarshal(data, &envelope) == nil
	status := resp.StatusCode
	if status < 200 || status >= 300 || (valid && !envelope.OK && envelope.Code != 0) {
		failure := &apiError{method: method, status: status}
		if valid {
			failure.code = envelope.Code
		}
		rateLimited := status == http.StatusTooManyRequests || failure.code == http.StatusTooManyRequests
		failure.retryable = rateLimited || status >= 500 || (status >= 200 && status < 300 && failure.code >= 500)
		if rateLimited {
			header := resp.Header.Get("Retry-After")
			seconds, _ := strconv.ParseInt(header, 10, 64)
			failure.retryAfter = retrySeconds(max(seconds, envelope.Parameters.RetryAfter))
			if date, err := http.ParseTime(header); err == nil {
				failure.retryAfter = max(failure.retryAfter, date.Sub(b.now()))
			}
		}
		return failure
	}
	if !valid || !envelope.OK || len(envelope.Result) == 0 || bytes.Equal(envelope.Result, []byte("null")) ||
		(result != nil && json.Unmarshal(envelope.Result, result) != nil) {
		return &apiError{method: method, problem: "invalid response", retryable: true}
	}
	return nil
}

func (b *Bot) request(ctx context.Context, method string, params, result any) error {
	var backoff retryBackoff
	for attempt := 1; ; attempt++ {
		err := b.call(ctx, method, params, result)
		var failure *apiError
		if attempt >= 3 || !errors.As(err, &failure) || !failure.retryable {
			return err
		}
		// A failed write may already have reached Telegram. Retry only explicit 429s.
		if method != "getMe" && failure.status != http.StatusTooManyRequests && failure.code != http.StatusTooManyRequests {
			return err
		}
		if err := b.wait(ctx, backoff.next(failure.retryAfter)); err != nil {
			return err
		}
	}
}

type retryBackoff time.Duration

func (b *retryBackoff) next(retryAfter time.Duration) time.Duration {
	*b = retryBackoff(min(30*time.Second, max(time.Second, 2*time.Duration(*b))))
	return max(time.Duration(*b), retryAfter)
}

func retrySeconds(seconds int64) time.Duration {
	return time.Duration(min(max(seconds, 0), (1<<63-1)/int64(time.Second))) * time.Second
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

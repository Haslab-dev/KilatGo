package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	kilat "github.com/Haslab-dev/KilatGo"
)

const DefaultWebhookHeader = "X-Webhook-Signature"

var (
	ErrWebhookMissingHeader    = errors.New("jobs/webhook: missing signature header")
	ErrWebhookInvalidHeader    = errors.New("jobs/webhook: malformed signature header")
	ErrWebhookExpired          = errors.New("jobs/webhook: timestamp outside replay tolerance")
	ErrWebhookInvalidSignature = errors.New("jobs/webhook: signature mismatch")
)

// SignWebhook generates a timestamped HMAC-SHA256 signature header in the format
// "t=<unix>,v1=<hex>" over "<ts>.<payload>".
func SignWebhook(secret string, ts int64, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(payload)
	sig := hex.EncodeToString(mac.Sum(nil))
	return fmt.Sprintf("t=%d,v1=%s", ts, sig)
}

// VerifyWebhook verifies a "t=<unix>,v1=<hex>" signature header against payload
// using constant-time HMAC comparison and anti-replay timestamp tolerance.
// If tolerance <= 0, timestamp age is not checked.
func VerifyWebhook(secret, header string, payload []byte, tolerance time.Duration) error {
	header = strings.TrimSpace(header)
	if header == "" {
		return ErrWebhookMissingHeader
	}

	var ts int64
	var hasTS bool
	var sigs []string

	for _, part := range strings.Split(header, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		k, v := strings.TrimSpace(kv[0]), strings.TrimSpace(kv[1])
		switch k {
		case "t":
			parsed, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return ErrWebhookInvalidHeader
			}
			ts = parsed
			hasTS = true
		case "v1":
			if v != "" {
				sigs = append(sigs, v)
			}
		}
	}

	if !hasTS || len(sigs) == 0 {
		return ErrWebhookInvalidHeader
	}

	if tolerance > 0 {
		diff := time.Since(time.Unix(ts, 0))
		if diff < 0 {
			diff = -diff
		}
		if diff > tolerance {
			return ErrWebhookExpired
		}
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(payload)
	expected := mac.Sum(nil)

	for _, s := range sigs {
		got, err := hex.DecodeString(s)
		if err != nil {
			continue
		}
		if hmac.Equal(expected, got) {
			return nil
		}
	}
	return ErrWebhookInvalidSignature
}

// WebhookMiddleware verifies inbound webhook requests using VerifyWebhook.
// By default it reads the signature from "X-Webhook-Signature".
func WebhookMiddleware(secret string, tolerance time.Duration, headerName ...string) kilat.Middleware {
	hdr := DefaultWebhookHeader
	if len(headerName) > 0 && headerName[0] != "" {
		hdr = headerName[0]
	}
	return func(c *kilat.Ctx) error {
		sig := c.GetHeader(hdr)
		body, err := c.Body()
		if err != nil {
			return c.Status(http.StatusBadRequest).JSON(http.StatusBadRequest, map[string]string{
				"error": "unable to read request body",
			})
		}
		if err := VerifyWebhook(secret, sig, body, tolerance); err != nil {
			return c.Status(http.StatusUnauthorized).JSON(http.StatusUnauthorized, map[string]string{
				"error": err.Error(),
			})
		}
		return c.Next()
	}
}

// DeliverWebhook sends a signed HTTP POST webhook with exponential backoff retries.
func DeliverWebhook(ctx context.Context, client *http.Client, url, secret string, payload []byte, maxRetries int) error {
	if client == nil {
		client = http.DefaultClient
	}
	if maxRetries < 0 {
		maxRetries = 0
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(DefaultWebhookHeader, SignWebhook(secret, time.Now().Unix(), payload))

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			lastErr = fmt.Errorf("jobs/webhook: remote returned status %d", resp.StatusCode)
		} else {
			lastErr = err
		}

		if attempt == maxRetries {
			break
		}

		delay := 50 * time.Millisecond * time.Duration(1<<attempt)
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	return lastErr
}

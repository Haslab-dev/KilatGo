package jobs_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/jobs"
)

func TestQueue_RetryDLQAndShutdown(t *testing.T) {
	q := jobs.NewQueue(2)

	var flakyAttempts atomic.Int32
	flakyDone := make(chan struct{})
	q.Register("flaky", func(ctx context.Context, payload []byte) error {
		if flakyAttempts.Add(1) < 3 {
			return errors.New("temporary error")
		}
		close(flakyDone)
		return nil
	})

	q.Register("always_fail", func(ctx context.Context, payload []byte) error {
		return errors.New("permanent failure")
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	q.Start(ctx)

	if err := q.Enqueue("flaky", []byte("ok"), jobs.WithMaxRetries(3), jobs.WithBackoff(10*time.Millisecond)); err != nil {
		t.Fatalf("Enqueue flaky failed: %v", err)
	}
	if err := q.Enqueue("always_fail", []byte("bad"), jobs.WithMaxRetries(2), jobs.WithBackoff(10*time.Millisecond)); err != nil {
		t.Fatalf("Enqueue always_fail failed: %v", err)
	}

	select {
	case <-flakyDone:
	case <-time.After(2 * time.Second):
		t.Fatal("flaky job did not succeed within timeout")
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shutCancel()
	if err := q.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}

	dlq := q.DLQ()
	if len(dlq) != 1 {
		t.Fatalf("expected 1 DLQ item, got %d", len(dlq))
	}
	if dlq[0].Name != "always_fail" || dlq[0].Attempts != 3 || string(dlq[0].Payload) != "bad" {
		t.Fatalf("unexpected DLQ entry: %+v", dlq[0])
	}

	if err := q.Enqueue("flaky", nil); !errors.Is(err, jobs.ErrQueueClosed) {
		t.Fatalf("expected ErrQueueClosed after shutdown, got %v", err)
	}
}

func TestCron_EveryAndParseCron(t *testing.T) {
	sched, err := jobs.ParseCron("*/5 12 * * 1,3,5")
	if err != nil {
		t.Fatalf("ParseCron failed: %v", err)
	}
	// Wednesday 2026-12-16 12:15:00
	matchTime := time.Date(2026, 12, 16, 12, 15, 0, 0, time.UTC)
	if !sched.Match(matchTime) {
		t.Fatalf("expected %v to match", matchTime)
	}
	// Minute 14 should not match */5
	if sched.Match(time.Date(2026, 12, 16, 12, 14, 0, 0, time.UTC)) {
		t.Fatal("expected minute 14 not to match */5")
	}
	// Thursday (weekday 4) should not match 1,3,5
	if sched.Match(time.Date(2026, 12, 17, 12, 15, 0, 0, time.UTC)) {
		t.Fatal("expected Thursday not to match 1,3,5")
	}

	if _, err := jobs.ParseCron("invalid expr"); err == nil {
		t.Fatal("expected error for invalid cron expression")
	}

	q := jobs.NewQueue(1)
	qCtx, qCancel := context.WithCancel(context.Background())
	defer qCancel()
	q.Start(qCtx)
	defer q.Shutdown(context.Background())

	c := jobs.NewCron(q)
	var ticks atomic.Int32
	if err := c.Every(20*time.Millisecond, "heartbeat", func(ctx context.Context) error {
		ticks.Add(1)
		return nil
	}); err != nil {
		t.Fatalf("Every failed: %v", err)
	}

	cronCtx, cronCancel := context.WithCancel(context.Background())
	c.Start(cronCtx)
	time.Sleep(85 * time.Millisecond)
	cronCancel()

	if ticks.Load() < 2 {
		t.Fatalf("expected at least 2 cron ticks, got %d", ticks.Load())
	}
}

func TestWebhook_SignVerifyMiddlewareAndDeliver(t *testing.T) {
	secret := "whsec_supersecret"
	payload := []byte(`{"event":"invoice.paid","amount":4200}`)
	now := time.Now().Unix()

	sig := jobs.SignWebhook(secret, now, payload)
	if err := jobs.VerifyWebhook(secret, sig, payload, time.Minute); err != nil {
		t.Fatalf("VerifyWebhook valid failed: %v", err)
	}

	// Tampered payload
	if err := jobs.VerifyWebhook(secret, sig, []byte(`{"event":"tampered"}`), time.Minute); !errors.Is(err, jobs.ErrWebhookInvalidSignature) {
		t.Fatalf("expected ErrWebhookInvalidSignature, got %v", err)
	}

	// Anti-replay expired timestamp
	oldSig := jobs.SignWebhook(secret, now-300, payload)
	if err := jobs.VerifyWebhook(secret, oldSig, payload, time.Minute); !errors.Is(err, jobs.ErrWebhookExpired) {
		t.Fatalf("expected ErrWebhookExpired, got %v", err)
	}

	// Middleware + DeliverWebhook with retry
	var deliveryAttempts atomic.Int32
	app := kilatgo.New()
	app.POST("/hook", func(c *kilatgo.Ctx) error {
		if deliveryAttempts.Add(1) == 1 {
			return c.Status(500).SendString("retry me")
		}
		return c.Status(200).SendString("accepted")
	}, jobs.WebhookMiddleware(secret, time.Minute))

	srv := httptest.NewServer(app)
	defer srv.Close()

	// Unauthenticated request rejected with 401
	badResp, err := http.Post(srv.URL+"/hook", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != 401 {
		t.Fatalf("expected 401 for missing signature, got %d", badResp.StatusCode)
	}

	// DeliverWebhook retries 500 -> 200
	if err := jobs.DeliverWebhook(context.Background(), srv.Client(), srv.URL+"/hook", secret, payload, 2); err != nil {
		t.Fatalf("DeliverWebhook failed: %v", err)
	}
	if deliveryAttempts.Load() != 2 {
		t.Fatalf("expected 2 delivery attempts, got %d", deliveryAttempts.Load())
	}

	// Verify bad signature returns 401
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/hook", strings.NewReader(string(payload)))
	req.Header.Set(jobs.DefaultWebhookHeader, "t=123,v1=deadbeef")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401 for invalid signature, got %d", resp.StatusCode)
	}
}

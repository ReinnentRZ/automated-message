package gemini

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCallWithRetryTransientAndPermanent(t *testing.T) {
	ctx := context.Background()

	// 1. Transient 503 succeeds on 3rd attempt.
	attempts := 0
	err := callWithRetry(ctx, 2, 10*time.Millisecond, func() error {
		attempts++
		if attempts < 3 {
			return errors.New("Error 503, Message: This model is currently experiencing high demand., Status: UNAVAILABLE")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("expected retry to succeed, got %v", err)
	}
	if attempts != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts)
	}

	// 2. Non-transient 400 fails immediately without retry.
	permAttempts := 0
	err = callWithRetry(ctx, 2, 10*time.Millisecond, func() error {
		permAttempts++
		return errors.New("Error 400, Status: INVALID_ARGUMENT")
	})
	if err == nil {
		t.Fatalf("expected permanent error, got nil")
	}
	if permAttempts != 1 {
		t.Fatalf("expected 1 attempt for non-transient error, got %d", permAttempts)
	}

	// 3. Context cancellation aborts retry promptly.
	cancelCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	err = callWithRetry(cancelCtx, 3, 200*time.Millisecond, func() error {
		return errors.New("Error 503, Status: UNAVAILABLE")
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

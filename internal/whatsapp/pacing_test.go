package whatsapp

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"
)

func TestTypingDurationBoundsAndJitter(t *testing.T) {
	p := NewSendPacer(2 * time.Second)

	for i := 0; i < 50; i++ {
		shortDur := p.TypingDuration(2, false)
		if shortDur < 1750*time.Millisecond || shortDur > 3250*time.Millisecond {
			t.Fatalf("short text typing duration %v out of [1.75s, 3.25s]", shortDur)
		}

		emptyDur := p.TypingDuration(0, false)
		if emptyDur < 1750*time.Millisecond || emptyDur > 3250*time.Millisecond {
			t.Fatalf("empty text typing duration %v out of [1.75s, 3.25s]", emptyDur)
		}

		longDur := p.TypingDuration(5000, false)
		if longDur < 6300*time.Millisecond || longDur > 11700*time.Millisecond {
			t.Fatalf("long text typing duration %v out of [6.3s, 11.7s]", longDur)
		}

		mediaDur := p.TypingDuration(2, true)
		if mediaDur < 3750*time.Millisecond || mediaDur > 6750*time.Millisecond {
			t.Fatalf("media typing duration %v out of [3.75s, 6.75s]", mediaDur)
		}
	}

	disabled := NewSendPacer(0)
	if got := disabled.TypingDuration(100, true); got != 0 {
		t.Fatalf("expected 0 when baseTypingDelay <= 0, got %v", got)
	}
}

func TestReadPauseBounds(t *testing.T) {
	p := NewSendPacer(2 * time.Second)
	for i := 0; i < 50; i++ {
		d := p.ReadPause()
		if d < 1000*time.Millisecond || d > 2500*time.Millisecond {
			t.Fatalf("read pause %v out of [1.0s, 2.5s]", d)
		}
	}

	disabled := NewSendPacer(0)
	if got := disabled.ReadPause(); got != 0 {
		t.Fatalf("expected 0 read pause when disabled, got %v", got)
	}
}

func TestPerChatGap(t *testing.T) {
	ctx := context.Background()
	p := NewSendPacer(2 * time.Second)

	// Different JID with no recent send should not wait.
	start := time.Now()
	if err := p.WaitPerChatGap(ctx, "fresh@s.whatsapp.net"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("expected no wait for fresh JID, waited %v", elapsed)
	}

	// Same JID right after a send should wait 2.0s-4.0s.
	p.RecordChatSend("repeat@s.whatsapp.net")
	start = time.Now()
	if err := p.WaitPerChatGap(ctx, "repeat@s.whatsapp.net"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 1950*time.Millisecond || elapsed > 4300*time.Millisecond {
		t.Fatalf("expected per-chat gap in [2.0s, 4.0s], got %v", elapsed)
	}

	// Disabled pacer should skip per-chat gap.
	disabled := NewSendPacer(0)
	disabled.RecordChatSend("repeat@s.whatsapp.net")
	start = time.Now()
	if err := disabled.WaitPerChatGap(ctx, "repeat@s.whatsapp.net"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("expected no per-chat gap when disabled, waited %v", elapsed)
	}
}

func TestGlobalPacingSerialization(t *testing.T) {
	ctx := context.Background()
	p := NewSendPacer(2 * time.Second)

	const workers = 3
	times := make([]time.Time, workers)
	var wg sync.WaitGroup
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		idx := i
		go func() {
			defer wg.Done()
			if err := p.WaitGlobalSlot(ctx); err != nil {
				t.Errorf("worker %d WaitGlobalSlot failed: %v", idx, err)
				return
			}
			times[idx] = time.Now()
		}()
	}
	wg.Wait()

	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < 480*time.Millisecond {
			t.Fatalf("global pacing gap %d too short: %v (want >= 500ms)", i, gap)
		}
		if gap > 1500*time.Millisecond {
			t.Fatalf("global pacing gap %d too long: %v (want <= 1200ms + jitter)", i, gap)
		}
	}
}

func TestSleepContextCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := sleepContext(ctx, 5*time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("sleepContext did not abort promptly: %v", elapsed)
	}
}

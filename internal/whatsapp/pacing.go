package whatsapp

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	defaultBaseTypingDelay = 2 * time.Second

	readPauseMinSec = 1.0
	readPauseMaxSec = 2.5

	typingCPSMin        = 14.0
	typingCPSMax        = 18.0
	typingClampMinSec   = 2.5
	typingClampMaxSec   = 9.0
	typingJitterSpread  = 0.30 // ±30%
	mediaSelectMinSec   = 2.0
	mediaSelectMaxSec   = 3.5

	perChatBurstWindow  = 6 * time.Second
	perChatGapMinSec    = 2.0
	perChatGapMaxSec    = 4.0
	perChatPruneMaxAge  = 1 * time.Minute
	perChatPruneTrigger = 256

	globalPacingMinMs = 500
	globalPacingMaxMs = 1200
)

// SendPacer coordinates human-like read pauses, length-proportional typing duration
// with random jitter, per-chat burst spacing, and global outgoing message pacing.
type SendPacer struct {
	baseTypingDelay time.Duration
	scale           float64

	mu             sync.Mutex
	nextGlobalSlot time.Time
	lastChatSend   map[string]time.Time
}

// NewSendPacer creates a SendPacer scaled from baseTypingDelay (default 2s = 1.0x).
// When baseTypingDelay <= 0, read pause, typing duration, and per-chat burst gaps are disabled.
func NewSendPacer(baseTypingDelay time.Duration) *SendPacer {
	scale := 0.0
	if baseTypingDelay > 0 {
		scale = float64(baseTypingDelay) / float64(defaultBaseTypingDelay)
	}
	return &SendPacer{
		baseTypingDelay: baseTypingDelay,
		scale:           scale,
		lastChatSend:    make(map[string]time.Time),
	}
}

func randBetween(minVal, maxVal float64) float64 {
	return minVal + rand.Float64()*(maxVal-minVal)
}

func secondsDuration(sec float64) time.Duration {
	return time.Duration(sec * float64(time.Second))
}

// ReadPause returns a randomized pre-typing pause in [1.0s, 2.5s] (scaled by TYPING_DELAY_SECONDS).
func (p *SendPacer) ReadPause() time.Duration {
	if p == nil || p.baseTypingDelay <= 0 {
		return 0
	}
	return secondsDuration(randBetween(readPauseMinSec, readPauseMaxSec) * p.scale)
}

// TypingDuration computes a human-like typing duration proportional to runeCount
// (~14-18 chars/sec, clamped to [2.5s, 9.0s], ±30% jitter, plus [2.0s, 3.5s] for media).
func (p *SendPacer) TypingDuration(runeCount int, isMedia bool) time.Duration {
	if p == nil || p.baseTypingDelay <= 0 {
		return 0
	}
	cps := randBetween(typingCPSMin, typingCPSMax)
	baseSec := float64(runeCount) / cps
	if baseSec < typingClampMinSec {
		baseSec = typingClampMinSec
	} else if baseSec > typingClampMaxSec {
		baseSec = typingClampMaxSec
	}

	jitter := randBetween(1.0-typingJitterSpread, 1.0+typingJitterSpread)
	totalSec := baseSec * jitter * p.scale

	if isMedia {
		totalSec += randBetween(mediaSelectMinSec, mediaSelectMaxSec) * p.scale
	}
	return secondsDuration(totalSec)
}

// WaitPerChatGap adds a [2.0s, 4.0s] pause when sending consecutive messages to the same JID.
func (p *SendPacer) WaitPerChatGap(ctx context.Context, chatKey string) error {
	if p == nil || p.baseTypingDelay <= 0 || chatKey == "" {
		return ctx.Err()
	}

	p.mu.Lock()
	last, ok := p.lastChatSend[chatKey]
	p.mu.Unlock()

	if !ok || time.Since(last) >= perChatBurstWindow {
		return ctx.Err()
	}

	gap := secondsDuration(randBetween(perChatGapMinSec, perChatGapMaxSec) * p.scale)
	return sleepContext(ctx, gap)
}

// RecordChatSend records the timestamp of the last outgoing message to chatKey.
func (p *SendPacer) RecordChatSend(chatKey string) {
	if p == nil || chatKey == "" {
		return
	}
	now := time.Now()
	p.mu.Lock()
	p.lastChatSend[chatKey] = now
	if len(p.lastChatSend) > perChatPruneTrigger {
		for k, ts := range p.lastChatSend {
			if now.Sub(ts) > perChatPruneMaxAge {
				delete(p.lastChatSend, k)
			}
		}
	}
	p.mu.Unlock()
}

// WaitGlobalSlot enforces a randomized [500ms, 1200ms] minimum interval across all outgoing
// WhatsApp sends so concurrent goroutines never fire simultaneous bursts.
func (p *SendPacer) WaitGlobalSlot(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p == nil {
		return nil
	}

	p.mu.Lock()
	now := time.Now()
	slot := now
	if p.nextGlobalSlot.After(now) {
		slot = p.nextGlobalSlot
	}
	spacingMs := globalPacingMinMs + rand.IntN(globalPacingMaxMs-globalPacingMinMs+1)
	p.nextGlobalSlot = slot.Add(time.Duration(spacingMs) * time.Millisecond)
	wait := slot.Sub(now)
	p.mu.Unlock()

	return sleepContext(ctx, wait)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

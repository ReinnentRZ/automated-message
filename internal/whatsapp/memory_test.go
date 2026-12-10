package whatsapp

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChatMemoryCapTTLAndClear(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	mem := NewChatMemory(100, 6*time.Hour)
	mem.nowFn = func() time.Time { return now }

	cust := "6281234567890@s.whatsapp.net"

	// 1. Append 105 messages and verify only the latest 100 are retained.
	for i := 1; i <= 105; i++ {
		role := "Pelanggan"
		if i%2 == 0 {
			role = "Admin Aeris"
		}
		mem.AppendMessage(cust, role, fmt.Sprintf("msg-%d", i))
	}

	history := mem.GetFormattedHistory(cust)
	lines := strings.Split(history, "\n")
	if len(lines) != 100 {
		t.Fatalf("expected 100 lines in history, got %d", len(lines))
	}
	if strings.Contains(history, "msg-5\n") || !strings.Contains(history, "msg-6") || !strings.Contains(history, "msg-105") {
		t.Fatalf("unexpected history window contents")
	}

	// 2. Advance time past 6h TTL and verify automatic reset.
	now = now.Add(6*time.Hour + time.Minute)
	if expired := mem.GetFormattedHistory(cust); expired != "" {
		t.Fatalf("expected empty history after 6h TTL, got %q", expired)
	}

	// Appending after expiry starts a clean session.
	mem.AppendMessage(cust, "Pelanggan", "halo baru")
	if h := mem.GetFormattedHistory(cust); h != "Pelanggan: halo baru" {
		t.Fatalf("expected fresh history after expiry, got %q", h)
	}

	// 3. ClearHistory removes conversation state immediately.
	mem.ClearHistory(cust)
	if h := mem.GetFormattedHistory(cust); h != "" {
		t.Fatalf("expected empty history after ClearHistory, got %q", h)
	}
}

func TestChatMemoryConcurrentAccess(t *testing.T) {
	mem := NewChatMemory(100, 6*time.Hour)
	cust := "628999888777@s.whatsapp.net"

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				mem.AppendMessage(cust, "Pelanggan", fmt.Sprintf("g%d-%d", id, i))
				_ = mem.GetFormattedHistory(cust)
			}
		}(g)
	}
	wg.Wait()

	lines := strings.Split(mem.GetFormattedHistory(cust), "\n")
	if len(lines) != 100 {
		t.Fatalf("expected 100 capped lines after concurrent writes, got %d", len(lines))
	}
}

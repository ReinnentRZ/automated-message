package whatsapp

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// MaxCustomerMemoryMessages caps short-term memory to the latest 100 messages (50 turns).
	MaxCustomerMemoryMessages = 100
	// CustomerMemoryTTL resets stale conversations after 6 hours of inactivity.
	CustomerMemoryTTL = 6 * time.Hour
)

type memoryEntry struct {
	role string
	text string
}

type customerConversation struct {
	mu           sync.Mutex
	messages     []memoryEntry
	lastActivity time.Time
}

// ChatMemory provides thread-safe short-term conversation memory per customer JID
// backed by sync.Map with per-customer mutexes and automatic TTL expiration.
type ChatMemory struct {
	store       sync.Map
	maxMessages int
	ttl         time.Duration
	nowFn       func() time.Time
}

// NewChatMemory creates a ChatMemory store with the given capacity and inactivity TTL.
func NewChatMemory(maxMessages int, ttl time.Duration) *ChatMemory {
	if maxMessages <= 0 {
		maxMessages = MaxCustomerMemoryMessages
	}
	if ttl <= 0 {
		ttl = CustomerMemoryTTL
	}
	return &ChatMemory{
		maxMessages: maxMessages,
		ttl:         ttl,
		nowFn:       time.Now,
	}
}

var defaultChatMemory = NewChatMemory(MaxCustomerMemoryMessages, CustomerMemoryTTL)

func (m *ChatMemory) getOrCreateConversation(customerJID string) *customerConversation {
	if val, ok := m.store.Load(customerJID); ok {
		return val.(*customerConversation)
	}
	conv := &customerConversation{}
	actual, _ := m.store.LoadOrStore(customerJID, conv)
	return actual.(*customerConversation)
}

// AppendMessage appends a message for customerJID with role ("Pelanggan" or "Admin Aeris"),
// resetting expired history (>6h) and keeping at most the latest 100 messages.
func (m *ChatMemory) AppendMessage(customerJID, role, text string) {
	customerJID = strings.TrimSpace(customerJID)
	text = strings.TrimSpace(text)
	if customerJID == "" || text == "" {
		return
	}
	if strings.TrimSpace(role) == "" {
		role = "Pelanggan"
	}

	conv := m.getOrCreateConversation(customerJID)
	conv.mu.Lock()
	defer conv.mu.Unlock()

	now := m.nowFn()
	if !conv.lastActivity.IsZero() && now.Sub(conv.lastActivity) > m.ttl {
		conv.messages = nil
	}

	conv.messages = append(conv.messages, memoryEntry{
		role: role,
		text: text,
	})
	if len(conv.messages) > m.maxMessages {
		excess := len(conv.messages) - m.maxMessages
		// Copy into a fresh slice so the backing array can be garbage collected.
		trimmed := make([]memoryEntry, m.maxMessages)
		copy(trimmed, conv.messages[excess:])
		conv.messages = trimmed
	}
	conv.lastActivity = now
}

// GetFormattedHistory returns the formatted conversation history for customerJID,
// or an empty string if none exists or if the 6-hour TTL has expired.
func (m *ChatMemory) GetFormattedHistory(customerJID string) string {
	customerJID = strings.TrimSpace(customerJID)
	if customerJID == "" {
		return ""
	}

	val, ok := m.store.Load(customerJID)
	if !ok {
		return ""
	}
	conv := val.(*customerConversation)

	conv.mu.Lock()
	defer conv.mu.Unlock()

	if len(conv.messages) == 0 {
		return ""
	}
	if !conv.lastActivity.IsZero() && m.nowFn().Sub(conv.lastActivity) > m.ttl {
		conv.messages = nil
		conv.lastActivity = time.Time{}
		return ""
	}

	var b strings.Builder
	for i, msg := range conv.messages {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(fmt.Sprintf("%s: %s", msg.role, msg.text))
	}
	return b.String()
}

// ClearHistory removes all stored conversation context for customerJID.
func (m *ChatMemory) ClearHistory(customerJID string) {
	customerJID = strings.TrimSpace(customerJID)
	if customerJID == "" {
		return
	}
	if val, ok := m.store.Load(customerJID); ok {
		conv := val.(*customerConversation)
		conv.mu.Lock()
		conv.messages = nil
		conv.lastActivity = time.Time{}
		conv.mu.Unlock()
	}
	m.store.Delete(customerJID)
}

// AppendMessage appends a message to the package-level short-term customer chat memory.
func AppendMessage(customerJID, role, text string) {
	defaultChatMemory.AppendMessage(customerJID, role, text)
}

// GetFormattedHistory retrieves formatted short-term chat history for customerJID.
func GetFormattedHistory(customerJID string) string {
	return defaultChatMemory.GetFormattedHistory(customerJID)
}

// ClearHistory clears short-term chat memory for customerJID (e.g. on COMPLETED or CANCELLED orders).
func ClearHistory(customerJID string) {
	defaultChatMemory.ClearHistory(customerJID)
}

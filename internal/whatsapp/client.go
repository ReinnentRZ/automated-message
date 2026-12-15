package whatsapp

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"aeris-bot/internal/config"
	"aeris-bot/internal/database"

	_ "github.com/mattn/go-sqlite3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// Client wraps whatsmeow.Client with natural typing/pacing simulation,
// bot-sent message tracking, and media upload/download helpers.
type Client struct {
	raw   *whatsmeow.Client
	repo  *database.Repository
	cfg   *config.Config
	pacer *SendPacer
}

// NewClient initializes the SQLite session store and creates a whatsmeow client.
func NewClient(ctx context.Context, cfg *config.Config, repo *database.Repository) (*Client, error) {
	if dir := filepath.Dir(cfg.WASessionDBPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create whatsapp session directory: %w", err)
		}
	}

	dbLog := waLog.Stdout("WA-DB", cfg.LogLevel, true)
	dsn := fmt.Sprintf("file:%s?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000", cfg.WASessionDBPath)

	container, err := sqlstore.New(ctx, "sqlite3", dsn, dbLog)
	if err != nil {
		return nil, fmt.Errorf("init whatsmeow sqlstore: %w", err)
	}

	deviceStore, err := container.GetFirstDevice(ctx)
	if err != nil {
		return nil, fmt.Errorf("get whatsapp device store: %w", err)
	}

	clientLog := waLog.Stdout("WA-Client", cfg.LogLevel, true)
	rawClient := whatsmeow.NewClient(deviceStore, clientLog)

	return &Client{
		raw:   rawClient,
		repo:  repo,
		cfg:   cfg,
		pacer: NewSendPacer(cfg.TypingDelay),
	}, nil
}

// Raw exposes the underlying whatsmeow.Client when direct access is required.
func (c *Client) Raw() *whatsmeow.Client {
	return c.raw
}

// AddEventHandler registers an event handler callback on the underlying client.
func (c *Client) AddEventHandler(handler whatsmeow.EventHandler) uint32 {
	return c.raw.AddEventHandler(handler)
}

// Connect connects to WhatsApp. If no existing login session is found, it pairs using
// an 8-digit Link with Phone Number code via whatsmeow.PairPhone.
func (c *Client) Connect(ctx context.Context) error {
	if c.raw.Store.ID == nil {
		if strings.TrimSpace(c.cfg.WAPhoneNumber) == "" {
			return fmt.Errorf("WA_PHONE_NUMBER belum diatur: silakan isi WA_PHONE_NUMBER di file .env (format internasional tanpa '+' atau spasi, contoh: 6281234567890)")
		}

		if err := c.raw.Connect(); err != nil {
			return fmt.Errorf("connect whatsapp for phone pairing: %w", err)
		}

		// Wait briefly for the WebSocket connection to become ready before requesting PairPhone.
		select {
		case <-ctx.Done():
			c.raw.Disconnect()
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}

		code, err := c.raw.PairPhone(ctx, c.cfg.WAPhoneNumber, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
		if err != nil {
			c.raw.Disconnect()
			return fmt.Errorf("request WhatsApp pair code for %s: %w", c.cfg.WAPhoneNumber, err)
		}

		fmt.Println()
		fmt.Println("============================================================")
		fmt.Println("       WHATSAPP PAIRING CODE (LINK WITH PHONE NUMBER)       ")
		fmt.Println("============================================================")
		fmt.Printf("  Nomor Telepon : %s\n", c.cfg.WAPhoneNumber)
		fmt.Printf("  KODE PAIRING  : >>>  %s  <<<\n", code)
		fmt.Println("------------------------------------------------------------")
		fmt.Println("  Langkah-langkah di HP Anda:")
		fmt.Println("  1. Buka aplikasi WhatsApp")
		fmt.Println("  2. Ketuk menu -> Perangkat Tertaut (Linked Devices)")
		fmt.Println("  3. Pilih 'Tautkan Perangkat' (Link a Device)")
		fmt.Println("  4. Pilih 'Tautkan dengan nomor telepon saja'")
		fmt.Printf("  5. Masukkan kode 8 digit di atas: %s\n", code)
		fmt.Println("============================================================")
		fmt.Println()
		return nil
	}

	if err := c.raw.Connect(); err != nil {
		return fmt.Errorf("connect whatsapp: %w", err)
	}
	return nil
}

// Disconnect closes the WhatsApp websocket connection cleanly.
func (c *Client) Disconnect() {
	c.raw.Disconnect()
}

// OwnJID returns the logged-in WhatsApp account's non-AD JID.
func (c *Client) OwnJID() (types.JID, bool) {
	if c.raw == nil || c.raw.Store == nil || c.raw.Store.ID == nil {
		return types.EmptyJID, false
	}
	return c.raw.Store.ID.ToNonAD(), true
}

// OwnLID returns the logged-in WhatsApp account's non-AD LID JID if available.
func (c *Client) OwnLID() (types.JID, bool) {
	if c.raw == nil || c.raw.Store == nil || c.raw.Store.LID.IsEmpty() {
		return types.EmptyJID, false
	}
	return c.raw.Store.LID.ToNonAD(), true
}

// simulateTyping waits a randomized pre-typing read pause, then broadcasts
// ChatPresenceComposing for a length-proportional duration with random jitter
// before pausing, mimicking natural human responsiveness.
func (c *Client) simulateTyping(ctx context.Context, to types.JID, text string, isMedia bool) {
	if c.cfg.TypingDelay <= 0 || c.pacer == nil {
		return
	}
	if err := sleepContext(ctx, c.pacer.ReadPause()); err != nil {
		return
	}

	_ = c.raw.SendChatPresence(ctx, to, types.ChatPresenceComposing, types.ChatPresenceMediaText)
	_ = sleepContext(ctx, c.pacer.TypingDuration(utf8.RuneCountInString(text), isMedia))
	_ = c.raw.SendChatPresence(ctx, to, types.ChatPresencePaused, types.ChatPresenceMediaText)
}

// sendMessageWithPreRegister generates the WhatsApp message ID and records it in both the
// in-memory 5-minute TTL cache and SQLite BEFORE executing SendMessage over the network,
// eliminating race conditions with echoed IsFromMe events.
func (c *Client) sendMessageWithPreRegister(ctx context.Context, to types.JID, payload *waE2E.Message) (types.MessageID, error) {
	msgID := c.raw.GenerateMessageID()
	if err := c.repo.RecordBotSentMessage(ctx, msgID, to.ToNonAD().String()); err != nil {
		log.Printf("[WA] warning: failed to pre-record bot message %s: %v", msgID, err)
	}

	resp, err := c.raw.SendMessage(
		ctx,
		to,
		payload,
		whatsmeow.SendRequestExtra{ID: msgID},
	)
	if err != nil {
		return "", err
	}
	if resp.ID != "" && resp.ID != msgID {
		_ = c.repo.RecordBotSentMessage(ctx, resp.ID, to.ToNonAD().String())
		return resp.ID, nil
	}
	return msgID, nil
}

// SendText enforces per-chat burst spacing, simulates natural typing, acquires
// a global pacing slot, pre-records the message ID to prevent Auto-Pause false
// triggers, and sends a plain text WhatsApp message.
func (c *Client) SendText(ctx context.Context, to types.JID, text string) (types.MessageID, error) {
	chatKey := to.ToNonAD().String()
	if err := c.pacer.WaitPerChatGap(ctx, chatKey); err != nil {
		return "", fmt.Errorf("per-chat pacing for %s: %w", to.String(), err)
	}

	c.simulateTyping(ctx, to, text, false)

	if err := c.pacer.WaitGlobalSlot(ctx); err != nil {
		return "", fmt.Errorf("global pacing for %s: %w", to.String(), err)
	}

	id, err := c.sendMessageWithPreRegister(ctx, to, &waE2E.Message{
		Conversation: proto.String(text),
	})
	if err != nil {
		return "", fmt.Errorf("send text to %s: %w", to.String(), err)
	}
	c.pacer.RecordChatSend(chatKey)
	return id, nil
}

// SendImage uploads a local image file and sends it with a caption after per-chat
// spacing, natural media/typing simulation, and global pacing.
func (c *Client) SendImage(ctx context.Context, to types.JID, imagePath, caption string) (types.MessageID, error) {
	data, err := os.ReadFile(imagePath)
	if err != nil {
		return "", fmt.Errorf("read image %q: %w", imagePath, err)
	}

	mimeType := http.DetectContentType(data)
	if !strings.HasPrefix(mimeType, "image/") {
		mimeType = "image/jpeg"
	}

	chatKey := to.ToNonAD().String()
	if err := c.pacer.WaitPerChatGap(ctx, chatKey); err != nil {
		return "", fmt.Errorf("per-chat pacing for %s: %w", to.String(), err)
	}

	c.simulateTyping(ctx, to, caption, true)

	uploaded, err := c.raw.Upload(ctx, data, whatsmeow.MediaImage)
	if err != nil {
		return "", fmt.Errorf("upload image %q: %w", imagePath, err)
	}

	imgMsg := &waE2E.ImageMessage{
		Caption:       proto.String(caption),
		Mimetype:      proto.String(mimeType),
		URL:           proto.String(uploaded.URL),
		DirectPath:    proto.String(uploaded.DirectPath),
		MediaKey:      uploaded.MediaKey,
		FileEncSHA256: uploaded.FileEncSHA256,
		FileSHA256:    uploaded.FileSHA256,
		FileLength:    proto.Uint64(uint64(len(data))),
	}

	if err := c.pacer.WaitGlobalSlot(ctx); err != nil {
		return "", fmt.Errorf("global pacing for %s: %w", to.String(), err)
	}

	id, err := c.sendMessageWithPreRegister(ctx, to, &waE2E.Message{ImageMessage: imgMsg})
	if err != nil {
		return "", fmt.Errorf("send image to %s: %w", to.String(), err)
	}
	c.pacer.RecordChatSend(chatKey)
	return id, nil
}

// SendSelfText sends an operational notification or command response to the owner's
// Self-Chat, bypassing read/typing/per-chat delays while still respecting global pacing.
func (c *Client) SendSelfText(ctx context.Context, text string) error {
	ownJID, ok := c.OwnJID()
	if !ok {
		return fmt.Errorf("whatsapp client not logged in")
	}
	if err := c.pacer.WaitGlobalSlot(ctx); err != nil {
		return fmt.Errorf("global pacing for self-chat: %w", err)
	}
	_, err := c.sendMessageWithPreRegister(ctx, ownJID, &waE2E.Message{
		Conversation: proto.String(text),
	})
	if err != nil {
		return fmt.Errorf("send self text: %w", err)
	}
	return nil
}

// SendDocument uploads an in-memory document (e.g., .xlsx report) and sends it with a caption.
func (c *Client) SendDocument(ctx context.Context, to types.JID, fileName string, data []byte, mimeType, caption string) (types.MessageID, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("document %q is empty", fileName)
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "application/octet-stream"
	}

	uploaded, err := c.raw.Upload(ctx, data, whatsmeow.MediaDocument)
	if err != nil {
		return "", fmt.Errorf("upload document %q: %w", fileName, err)
	}

	docMsg := &waE2E.DocumentMessage{
		Caption:       proto.String(caption),
		Mimetype:      proto.String(mimeType),
		Title:         proto.String(fileName),
		FileName:      proto.String(fileName),
		URL:           proto.String(uploaded.URL),
		DirectPath:    proto.String(uploaded.DirectPath),
		MediaKey:      uploaded.MediaKey,
		FileEncSHA256: uploaded.FileEncSHA256,
		FileSHA256:    uploaded.FileSHA256,
		FileLength:    proto.Uint64(uint64(len(data))),
	}

	if err := c.pacer.WaitGlobalSlot(ctx); err != nil {
		return "", fmt.Errorf("global pacing for document %q: %w", fileName, err)
	}

	id, err := c.sendMessageWithPreRegister(ctx, to, &waE2E.Message{DocumentMessage: docMsg})
	if err != nil {
		return "", fmt.Errorf("send document %q to %s: %w", fileName, to.String(), err)
	}
	return id, nil
}

// SendSelfDocument sends a document (such as a scheduled .xlsx sales report) to the owner's Self-Chat.
func (c *Client) SendSelfDocument(ctx context.Context, fileName string, data []byte, mimeType, caption string) error {
	ownJID, ok := c.OwnJID()
	if !ok {
		return fmt.Errorf("whatsapp client not logged in")
	}
	_, err := c.SendDocument(ctx, ownJID, fileName, data, mimeType, caption)
	return err
}

// DownloadImage downloads and decrypts an incoming WhatsApp ImageMessage.
func (c *Client) DownloadImage(ctx context.Context, img *waE2E.ImageMessage) ([]byte, string, error) {
	if img == nil {
		return nil, "", fmt.Errorf("image message is nil")
	}
	data, err := c.raw.Download(ctx, img)
	if err != nil {
		return nil, "", fmt.Errorf("download whatsapp image: %w", err)
	}
	mimeType := img.GetMimetype()
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	return data, mimeType, nil
}

// DownloadDocument downloads and decrypts an incoming WhatsApp DocumentMessage.
func (c *Client) DownloadDocument(ctx context.Context, doc *waE2E.DocumentMessage) ([]byte, error) {
	if doc == nil {
		return nil, fmt.Errorf("document message is nil")
	}
	data, err := c.raw.Download(ctx, doc)
	if err != nil {
		return nil, fmt.Errorf("download whatsapp document: %w", err)
	}
	return data, nil
}

// GetJoinedGroups returns all WhatsApp groups the bot account is currently participating in.
func (c *Client) GetJoinedGroups(ctx context.Context) ([]*types.GroupInfo, error) {
	return c.raw.GetJoinedGroups(ctx)
}

// GetGroupInfo fetches metadata and participants for a WhatsApp group.
func (c *Client) GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error) {
	return c.raw.GetGroupInfo(ctx, jid)
}

// IsGroupAdmin verifies via GetGroupInfo whether senderJID has IsAdmin or IsSuperAdmin privileges.
func (c *Client) IsGroupAdmin(ctx context.Context, groupJID, senderJID types.JID) (bool, error) {
	info, err := c.GetGroupInfo(ctx, groupJID)
	if err != nil {
		return false, fmt.Errorf("get group info %s: %w", groupJID.String(), err)
	}

	target := senderJID.ToNonAD()
	for _, p := range info.Participants {
		if !p.IsAdmin && !p.IsSuperAdmin {
			continue
		}
		if p.JID.ToNonAD() == target || p.JID.User == target.User {
			return true, nil
		}
		if !p.LID.IsEmpty() && (p.LID.ToNonAD() == target || p.LID.User == target.User) {
			return true, nil
		}
		if !p.PhoneNumber.IsEmpty() && (p.PhoneNumber.ToNonAD() == target || p.PhoneNumber.User == target.User) {
			return true, nil
		}
	}
	return false, nil
}

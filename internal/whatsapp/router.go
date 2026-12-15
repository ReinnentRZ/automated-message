package whatsapp

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"aeris-bot/internal/config"
	"aeris-bot/internal/database"
	"aeris-bot/internal/gemini"
	"aeris-bot/internal/report"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// WhatsAppSender abstracts WhatsApp client operations so Router can be tested with mocks.
type WhatsAppSender interface {
	SendText(ctx context.Context, to types.JID, text string) (types.MessageID, error)
	SendImage(ctx context.Context, to types.JID, imagePath, caption string) (types.MessageID, error)
	SendDocument(ctx context.Context, to types.JID, fileName string, data []byte, mimeType, caption string) (types.MessageID, error)
	SendSelfText(ctx context.Context, text string) error
	SendSelfDocument(ctx context.Context, fileName string, data []byte, mimeType, caption string) error
	DownloadImage(ctx context.Context, img *waE2E.ImageMessage) ([]byte, string, error)
	DownloadDocument(ctx context.Context, doc *waE2E.DocumentMessage) ([]byte, error)
	GetJoinedGroups(ctx context.Context) ([]*types.GroupInfo, error)
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	IsGroupAdmin(ctx context.Context, groupJID, senderJID types.JID) (bool, error)
	OwnJID() (types.JID, bool)
	OwnLID() (types.JID, bool)
}

// GeminiClient abstracts Gemini structured parsing & vision calls for testing with mocks.
type GeminiClient interface {
	ParseCustomerMessage(ctx context.Context, rawText, chatHistory, productCatalog string) (*gemini.CustomerMessageResult, error)
	ClassifySupplierMessage(ctx context.Context, contextMode, productSummary, message string) (*gemini.SupplierMessageResult, error)
	VerifyPaymentReceipt(ctx context.Context, imageBytes []byte, mimeType string, expectedAmount int64) (*gemini.PaymentVerificationResult, error)
}

type dmBuffer struct {
	adminJID types.JID
	isPaused bool
	messages []string
	timer    *time.Timer
}

// Router separates incoming WhatsApp traffic across Customer DM, Registered Supplier Groups,
// Supplier Admin DMs (with 4s debounce & silent listening), and Owner Self-Chat commands.
type Router struct {
	wa   WhatsAppSender
	repo *database.Repository
	ai   GeminiClient
	cfg  *config.Config

	dmMu      sync.Mutex
	dmBuffers map[string]*dmBuffer
	baseCtx   context.Context
	startTime time.Time
}

func NewRouter(ctx context.Context, wa WhatsAppSender, repo *database.Repository, ai GeminiClient, cfg *config.Config) *Router {
	return &Router{
		wa:        wa,
		repo:      repo,
		ai:        ai,
		cfg:       cfg,
		dmBuffers: make(map[string]*dmBuffer),
		baseCtx:   ctx,
		startTime: time.Now(),
	}
}

// Stop cancels all pending DM debounce timers during graceful shutdown.
func (r *Router) Stop() {
	r.dmMu.Lock()
	defer r.dmMu.Unlock()
	for k, buf := range r.dmBuffers {
		if buf.timer != nil {
			buf.timer.Stop()
		}
		delete(r.dmBuffers, k)
	}
}

// HandleEvent is registered with whatsmeow.Client.AddEventHandler.
func (r *Router) HandleEvent(evt any) {
	switch v := evt.(type) {
	case *events.Message:
		if v == nil || v.Message == nil {
			return
		}

		// Ignore WhatsApp system/control events (ProtocolMessage, SenderKeyDistributionMessage,
		// ReactionMessage, or empty payload) before evaluating IsFromMe.
		if !hasRealMessageContent(v.Message) {
			return
		}

		// Filter out old History Sync / offline messages before checking IsFromMe.
		if v.Info.Timestamp.Before(r.startTime.Add(-30 * time.Second)) {
			return
		}

		// Fast-path: ignore echoed IsFromMe events whose ID was pre-registered by the bot.
		if v.Info.IsFromMe {
			if isBot, err := r.repo.IsBotSentMessage(r.baseCtx, string(v.Info.ID)); err == nil && isBot {
				return
			}
		}

		// Ignore Note to Self (@lid) messages so they never trigger Auto-Pause,
		// while still allowing owner slash commands (/rekap, /pending, /resume).
		if v.Info.Chat.Server == types.HiddenUserServer {
			if ownLID, ok := r.wa.OwnLID(); ok && v.Info.Chat.User == ownLID.User {
				text := strings.TrimSpace(extractMessageText(v.Message))
				if !v.Info.IsFromMe || !strings.HasPrefix(text, "/") {
					return
				}
			}
		}

		// Process each message asynchronously so we never block whatsmeow's event loop.
		go r.routeMessage(v)
	}
}

func (r *Router) routeMessage(evt *events.Message) {
	ctx, cancel := context.WithTimeout(r.baseCtx, 45*time.Second)
	defer cancel()

	chatJID := evt.Info.Chat.ToNonAD()
	senderJID := evt.Info.Sender.ToNonAD()
	msgID := evt.Info.ID

	// Ignore status broadcasts and WhatsApp Channels/newsletters.
	if chatJID.User == "status" || chatJID.Server == types.BroadcastServer || chatJID.Server == types.NewsletterServer {
		return
	}

	text := extractMessageText(evt.Message)

	// 1) Outgoing messages (IsFromMe == true): Self-Chat Commands & Auto-Pause Detection.
	if evt.Info.IsFromMe {
		r.handleOutgoingMessage(ctx, evt, chatJID, msgID, text)
		return
	}

	// 2) Registered Supplier Group messages (only process verified Group Admins / SuperAdmins).
	if evt.Info.IsGroup {
		r.routeGroupMessage(ctx, evt, chatJID, senderJID, text)
		return
	}

	// 3) Direct Messages: Supplier Admin DM vs Customer DM.
	if r.isSupplierAdminDM(ctx, senderJID) {
		r.routeSupplierAdminDM(ctx, evt, chatJID, senderJID, text)
		return
	}

	// Customer DM — respect 60-minute Auto-Pause.
	paused, until, err := r.repo.IsChatPaused(ctx, chatJID.String())
	if err != nil {
		log.Printf("[Router] check pause failed for %s: %v", MaskJID(chatJID.String()), err)
	}
	if paused {
		log.Printf("[Router] chat %s is auto-paused until %s, skipping customer message", MaskJID(chatJID.String()), until.Format(time.RFC3339))
		return
	}

	r.handleCustomerMessage(ctx, evt, chatJID, text)
}

func (r *Router) handleOutgoingMessage(ctx context.Context, evt *events.Message, chatJID types.JID, msgID, text string) {
	isBotMsg, err := r.repo.IsBotSentMessage(ctx, msgID)
	if err != nil {
		log.Printf("[Router] IsBotSentMessage error for %s: %v", msgID, err)
	}
	if isBotMsg {
		// Sent programmatically by Aeris Bot; never trigger Auto-Pause or command recursion.
		return
	}

	// SECURITY: Admin commands are ONLY processed when evt.Info.IsFromMe is true AND targeting Self-Chat / Note to Self.
	if evt.Info.IsFromMe && r.isSelfChat(evt.Info.IsGroup, chatJID) {
		if trimmed := strings.TrimSpace(text); strings.HasPrefix(trimmed, "/") {
			r.handleOwnerCommand(ctx, evt, chatJID, trimmed)
		}
		return
	}

	// Auto-Pause ONLY applies to private 1-on-1 chats (!IsGroup); never pause supplier groups (@g.us).
	if evt.Info.IsGroup || chatJID.Server == types.GroupServer {
		return
	}

	// Owner manually sent a message to a private chat -> activate 60-minute Auto-Pause on this ChatJID.
	if err := r.repo.PauseChat(ctx, chatJID.String(), r.cfg.AutoPauseDuration, "owner_manual_reply"); err != nil {
		log.Printf("[Router] failed to pause chat %s: %v", MaskJID(chatJID.String()), err)
	} else {
		log.Printf("[Router] auto-paused chat %s for %v due to manual owner message (%s)", MaskJID(chatJID.String()), r.cfg.AutoPauseDuration, msgID)
	}

	// If owner manually entered a supplier admin DM (e.g. transferring modal manually),
	// transition active order from AWAITING_MANUAL_PAY / DM_ADMIN_ORDERED -> AWAITING_DELIVERY
	// so silent listening catches the delivered account credentials automatically.
	activeOrder, err := r.repo.GetActiveOrderForAdmin(ctx, chatJID.String())
	if err == nil && activeOrder != nil {
		if activeOrder.Status == database.StatusAwaitingManualPay || activeOrder.Status == database.StatusDMAdminOrdered {
			if err := r.repo.UpdateOrderStatus(ctx, activeOrder.ID, database.StatusAwaitingDelivery); err != nil {
				log.Printf("[Router] failed to transition order %s to AWAITING_DELIVERY: %v", activeOrder.OrderCode, err)
			} else {
				log.Printf("[Router] order %s transitioned to AWAITING_DELIVERY (silent listening active on %s)", activeOrder.OrderCode, MaskJID(chatJID.String()))
			}
		}
	}
}

func (r *Router) isSelfChat(isGroup bool, chatJID types.JID) bool {
	if isGroup {
		return false
	}
	if ownJID, ok := r.wa.OwnJID(); ok && chatJID.User == ownJID.User {
		return true
	}
	if ownLID, ok := r.wa.OwnLID(); ok && chatJID.Server == types.HiddenUserServer && chatJID.User == ownLID.User {
		return true
	}
	return false
}

func (r *Router) routeGroupMessage(ctx context.Context, evt *events.Message, groupJID, senderJID types.JID, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}

	group, err := r.repo.GetSupplierGroupByJID(ctx, groupJID.String())
	if err != nil {
		if !errors.Is(err, database.ErrNotFound) {
			log.Printf("[Router] lookup supplier group %s error: %v", groupJID.String(), err)
		}
		// Unregistered group: ignore silently.
		return
	}

	paused, _, err := r.repo.IsChatPaused(ctx, groupJID.String())
	if err == nil && paused {
		log.Printf("[Router] supplier group %s is auto-paused, ignoring", group.Name)
		return
	}

	isAdmin, err := r.wa.IsGroupAdmin(ctx, groupJID, senderJID)
	if err != nil {
		log.Printf("[Router] verify group admin in %s failed: %v", groupJID.String(), err)
		return
	}
	if !isAdmin {
		// Strictly ignore non-admin participants in supplier groups.
		return
	}

	r.handleSupplierGroupMessage(ctx, group, evt, senderJID, text)
}

func (r *Router) isSupplierAdminDM(ctx context.Context, senderJID types.JID) bool {
	_, err := r.repo.GetSupplierAdminByJID(ctx, senderJID.String())
	return err == nil
}

func (r *Router) routeSupplierAdminDM(ctx context.Context, evt *events.Message, chatJID, senderJID types.JID, text string) {
	// Include image caption if admin sent QRIS / credential screenshot.
	if text == "" && evt.Message.GetImageMessage() != nil {
		text = "[Admin mengirim gambar]"
	}
	if strings.TrimSpace(text) == "" {
		return
	}

	paused, _, err := r.repo.IsChatPaused(ctx, chatJID.String())
	if err != nil {
		log.Printf("[Router] check pause for admin DM %s failed: %v", chatJID.String(), err)
	}

	if paused {
		// Silent listening rule: if this admin has an order in AWAITING_DELIVERY,
		// keep listening silently even while chat is auto-paused.
		activeOrder, ordErr := r.repo.GetActiveOrderForAdmin(ctx, senderJID.String())
		if ordErr != nil || activeOrder == nil || activeOrder.Status != database.StatusAwaitingDelivery {
			log.Printf("[Router] admin DM %s is paused and not in AWAITING_DELIVERY, ignoring", MaskJID(senderJID.String()))
			return
		}
		log.Printf("[Router] silent listening active for order %s in paused admin DM %s", activeOrder.OrderCode, MaskJID(senderJID.String()))
	}

	// Anti-bubble splitting: debounce consecutive admin messages for cfg.DMDebounceDuration (4s).
	r.enqueueAdminDMMessage(senderJID, text, paused)
}

func (r *Router) enqueueAdminDMMessage(adminJID types.JID, text string, isPaused bool) {
	key := adminJID.String()

	r.dmMu.Lock()
	defer r.dmMu.Unlock()

	buf, exists := r.dmBuffers[key]
	if !exists {
		buf = &dmBuffer{
			adminJID: adminJID,
			isPaused: isPaused,
		}
		r.dmBuffers[key] = buf
	}
	buf.isPaused = isPaused
	buf.messages = append(buf.messages, text)

	if buf.timer != nil {
		buf.timer.Stop()
	}

	buf.timer = time.AfterFunc(r.cfg.DMDebounceDuration, func() {
		r.flushAdminDMBuffer(key)
	})
}

func (r *Router) flushAdminDMBuffer(key string) {
	r.dmMu.Lock()
	buf, exists := r.dmBuffers[key]
	if !exists {
		r.dmMu.Unlock()
		return
	}
	delete(r.dmBuffers, key)
	r.dmMu.Unlock()

	merged := strings.Join(buf.messages, "\n")
	if strings.TrimSpace(merged) == "" {
		return
	}

	ctx, cancel := context.WithTimeout(r.baseCtx, 45*time.Second)
	defer cancel()

	r.handleSupplierAdminDMMessage(ctx, buf.adminJID, merged, buf.isPaused)
}

// hasRealMessageContent returns true only for messages carrying real user/bot text or media,
// filtering out WhatsApp control/system payloads (ProtocolMessage, SenderKeyDistributionMessage,
// ReactionMessage, or empty messages).
func hasRealMessageContent(msg *waE2E.Message) bool {
	if msg == nil {
		return false
	}
	if msg.GetProtocolMessage() != nil ||
		msg.GetSenderKeyDistributionMessage() != nil ||
		msg.GetFastRatchetKeySenderKeyDistributionMessage() != nil ||
		msg.GetReactionMessage() != nil {
		return false
	}
	if extractMessageText(msg) != "" {
		return true
	}
	return msg.GetImageMessage() != nil ||
		msg.GetDocumentMessage() != nil ||
		msg.GetVideoMessage() != nil ||
		msg.GetAudioMessage() != nil ||
		msg.GetStickerMessage() != nil
}

// extractMessageText retrieves readable text across standard, extended, and captioned WhatsApp messages.
func extractMessageText(msg *waE2E.Message) string {
	if msg == nil {
		return ""
	}
	if s := strings.TrimSpace(msg.GetConversation()); s != "" {
		return s
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil {
		if s := strings.TrimSpace(ext.GetText()); s != "" {
			return s
		}
	}
	if img := msg.GetImageMessage(); img != nil {
		if s := strings.TrimSpace(img.GetCaption()); s != "" {
			return s
		}
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		if s := strings.TrimSpace(doc.GetCaption()); s != "" {
			return s
		}
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		if s := strings.TrimSpace(vid.GetCaption()); s != "" {
			return s
		}
	}
	return ""
}

func (r *Router) storeName() string {
	if r.cfg != nil && strings.TrimSpace(r.cfg.StoreName) != "" {
		return strings.TrimSpace(r.cfg.StoreName)
	}
	return "Toko Digital"
}

func (r *Router) adminLabel() string {
	return "Admin " + r.storeName()
}

// handleOwnerCommand dispatches Self-Chat / Note to Self admin commands prefixed with '/'.
func (r *Router) handleOwnerCommand(ctx context.Context, evt *events.Message, replyTo types.JID, raw string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}

	cmdToken := trimmed
	argStr := ""
	if idx := strings.IndexAny(trimmed, " \t\r\n"); idx > 0 {
		cmdToken = trimmed[:idx]
		argStr = strings.TrimSpace(trimmed[idx+1:])
	}
	cmd := strings.ToLower(cmdToken)

	reply := func(msg string) {
		if !replyTo.IsEmpty() {
			_, _ = r.wa.SendText(ctx, replyTo, msg)
			return
		}
		_ = r.wa.SendSelfText(ctx, msg)
	}

	switch cmd {
	case "/menu", "/help":
		reply(r.buildAdminMenuText())
	case "/katalog":
		r.cmdListCatalog(ctx, reply)
	case "/tambahproduk":
		r.cmdUpsertProduct(ctx, argStr, reply)
	case "/updateharga":
		r.cmdUpdateProductPrice(ctx, argStr, reply)
	case "/hapusproduk":
		r.cmdDeactivateProduct(ctx, argStr, reply)
	case "/importkatalog":
		r.cmdImportCatalogCSV(ctx, evt, argStr, reply)
	case "/listgrup":
		r.cmdListJoinedGroups(ctx, reply)
	case "/tambahgrup":
		r.cmdUpsertSupplierGroup(ctx, argStr, reply)
	case "/rekap":
		r.cmdSalesRecap(ctx, argStr, reply)
	case "/pending":
		r.cmdPendingOrders(ctx, reply)
	case "/resume":
		r.cmdResumeChat(ctx, argStr, reply)
	}
}

func (r *Router) buildAdminMenuText() string {
	return fmt.Sprintf("🛠️ *MENU ADMIN %s*\n\n", strings.ToUpper(r.storeName())) +
		"1. `/menu` atau `/help`\n" +
		"   Menampilkan daftar perintah admin.\n\n" +
		"2. `/katalog`\n" +
		"   Menampilkan semua produk aktif beserta harga jual & harga modal.\n\n" +
		"3. `/tambahproduk [Nama] | [Durasi] | [Tipe] | [HargaJual] | [HargaModal]`\n" +
		"   Tambah/update produk.\n" +
		"   Contoh: `/tambahproduk Spotify | 1 Bulan | Individual | 25000 | 12000`\n\n" +
		"4. `/updateharga [Nama] | [Durasi] | [Tipe] | [HargaJualBaru]`\n" +
		"   Ubah harga jual produk.\n" +
		"   Contoh: `/updateharga Canva Prem | 1 Tahun | Member | 38000`\n\n" +
		"5. `/hapusproduk [Nama] | [Durasi] | [Tipe]`\n" +
		"   Nonaktifkan produk dari katalog.\n" +
		"   Contoh: `/hapusproduk Netflix | 1 Hari | Sharing 1p1u`\n\n" +
		"6. `/importkatalog` (lampirkan file CSV atau tempel baris CSV)\n" +
		"   Impor massal produk berformat: `Nama,Durasi,Tipe,HargaJual,HargaModal`\n\n" +
		"7. `/listgrup`\n" +
		"   Menampilkan seluruh grup WhatsApp yang diikuti beserta `GroupJID`-nya.\n\n" +
		"8. `/tambahgrup [GroupJID] | [NamaGrup] | [Prioritas]`\n" +
		"   Daftarkan grup supplier baru.\n" +
		"   Contoh: `/tambahgrup 120363000000@g.us | Supplier Utama | 1`\n\n" +
		"9. `/rekap [harian|mingguan|bulanan]`\n" +
		"   Ringkasan order, omzet, profit, leaderboard & file Excel `.xlsx` (default: harian).\n\n" +
		"10. `/pending`\n" +
		"    Daftar order yang masih berjalan beserta statusnya.\n\n" +
		"11. `/resume [NomorHP]`\n" +
		"    Cabut auto-pause pada nomor pelanggan/admin.\n" +
		"    Contoh: `/resume 6281234567890`"
}

func (r *Router) cmdListCatalog(ctx context.Context, reply func(string)) {
	products, err := r.repo.ListActiveProducts(ctx)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal mengambil katalog: %v", err))
		return
	}
	if len(products) == 0 {
		reply("ℹ️ Katalog produk aktif masih kosong.")
		return
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("📦 *KATALOG PRODUK AKTIF (%d item)*\n", len(products)))
	currentApp := ""
	for _, p := range products {
		if p.AppName != currentApp {
			currentApp = p.AppName
			b.WriteString(fmt.Sprintf("\n*%s*\n", currentApp))
		}
		b.WriteString(fmt.Sprintf("• %s | %s — Jual: %s | Modal: %s\n",
			p.AccountType, p.Duration, FormatRupiah(p.SellPrice), FormatRupiah(p.CostPrice)))
	}
	reply(b.String())
}

func (r *Router) cmdUpsertProduct(ctx context.Context, argStr string, reply func(string)) {
	parts := splitPipeArgs(argStr)
	if len(parts) != 5 {
		reply("❌ Format salah.\nGunakan: `/tambahproduk [Nama] | [Durasi] | [Tipe] | [HargaJual] | [HargaModal]`\nContoh: `/tambahproduk Spotify | 1 Bulan | Individual | 25000 | 12000`")
		return
	}
	sellPrice, err := parseAmountInt(parts[3])
	if err != nil {
		reply(fmt.Sprintf("❌ Harga jual tidak valid (%q): %v", parts[3], err))
		return
	}
	costPrice, err := parseAmountInt(parts[4])
	if err != nil {
		reply(fmt.Sprintf("❌ Harga modal tidak valid (%q): %v", parts[4], err))
		return
	}

	if err := r.repo.UpsertProduct(ctx, parts[0], parts[1], parts[2], sellPrice, costPrice); err != nil {
		reply(fmt.Sprintf("❌ Gagal menyimpan produk: %v", err))
		return
	}
	reply(fmt.Sprintf("✅ Produk disimpan:\n*%s* | %s | %s\nJual: %s | Modal: %s",
		parts[0], parts[1], parts[2], FormatRupiah(sellPrice), FormatRupiah(costPrice)))
}

func (r *Router) cmdUpdateProductPrice(ctx context.Context, argStr string, reply func(string)) {
	parts := splitPipeArgs(argStr)
	if len(parts) != 4 {
		reply("❌ Format salah.\nGunakan: `/updateharga [Nama] | [Durasi] | [Tipe] | [HargaJualBaru]`\nContoh: `/updateharga Canva Prem | 1 Tahun | Member | 38000`")
		return
	}
	newPrice, err := parseAmountInt(parts[3])
	if err != nil {
		reply(fmt.Sprintf("❌ Harga baru tidak valid (%q): %v", parts[3], err))
		return
	}
	updated, err := r.repo.UpdateProductSellPrice(ctx, parts[0], parts[1], parts[2], newPrice)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal update harga: %v", err))
		return
	}
	if !updated {
		reply(fmt.Sprintf("⚠️ Produk *%s | %s | %s* tidak ditemukan di database.", parts[0], parts[1], parts[2]))
		return
	}
	reply(fmt.Sprintf("✅ Harga jual *%s | %s | %s* diperbarui menjadi *%s*.",
		parts[0], parts[1], parts[2], FormatRupiah(newPrice)))
}

func (r *Router) cmdDeactivateProduct(ctx context.Context, argStr string, reply func(string)) {
	parts := splitPipeArgs(argStr)
	if len(parts) != 3 {
		reply("❌ Format salah.\nGunakan: `/hapusproduk [Nama] | [Durasi] | [Tipe]`\nContoh: `/hapusproduk Netflix | 1 Hari | Sharing 1p1u`")
		return
	}
	removed, err := r.repo.DeactivateProduct(ctx, parts[0], parts[1], parts[2])
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal menonaktifkan produk: %v", err))
		return
	}
	if !removed {
		reply(fmt.Sprintf("⚠️ Produk aktif *%s | %s | %s* tidak ditemukan.", parts[0], parts[1], parts[2]))
		return
	}
	reply(fmt.Sprintf("🗑️ Produk *%s | %s | %s* telah dinonaktifkan (`is_active = 0`).", parts[0], parts[1], parts[2]))
}

func (r *Router) cmdListJoinedGroups(ctx context.Context, reply func(string)) {
	groups, err := r.wa.GetJoinedGroups(ctx)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal mengambil daftar grup WhatsApp: %v", err))
		return
	}
	if len(groups) == 0 {
		reply("ℹ️ Bot belum bergabung ke grup WhatsApp mana pun.")
		return
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("👥 *DAFTAR GRUP WHATSAPP (%d grup)*\n", len(groups)))
	for i, g := range groups {
		if g == nil {
			continue
		}
		name := strings.TrimSpace(g.Name)
		if name == "" {
			name = "(Tanpa Nama)"
		}
		jidStr := g.JID.ToNonAD().String()
		b.WriteString(fmt.Sprintf("\n%d. *%s*\n   JID: `%s`\n   Daftar: `/tambahgrup %s | %s | 1`",
			i+1, name, jidStr, jidStr, name))
	}
	reply(b.String())
}

func (r *Router) cmdImportCatalogCSV(ctx context.Context, evt *events.Message, argStr string, reply func(string)) {
	var rawCSV []byte
	if evt != nil && evt.Message != nil && evt.Message.GetDocumentMessage() != nil {
		data, err := r.wa.DownloadDocument(ctx, evt.Message.GetDocumentMessage())
		if err != nil {
			reply(fmt.Sprintf("❌ Gagal mengunduh dokumen CSV: %v", err))
			return
		}
		rawCSV = data
	} else if strings.TrimSpace(argStr) != "" {
		rawCSV = []byte(argStr)
	} else {
		reply("ℹ️ Kirim file dokumen `.csv` dengan caption `/importkatalog` (atau tempel isi CSV setelah `/importkatalog`).\nFormat kolom: `Nama,Durasi,Tipe,HargaJual,HargaModal`")
		return
	}

	// Strip UTF-8 BOM if present (e.g., exported from Excel).
	rawCSV = bytes.TrimPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF})

	reader := csv.NewReader(bytes.NewReader(rawCSV))
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true

	imported := 0
	var rowErrors []string
	rowNum := 0

	for {
		rec, err := reader.Read()
		if err == io.EOF {
			break
		}
		rowNum++
		if err != nil {
			rowErrors = append(rowErrors, fmt.Sprintf("baris %d: %v", rowNum, err))
			continue
		}
		if len(rec) == 0 || (len(rec) == 1 && strings.TrimSpace(rec[0]) == "") {
			continue
		}
		// Skip optional CSV header row.
		if rowNum == 1 {
			firstCol := strings.ToLower(strings.TrimSpace(rec[0]))
			if firstCol == "nama" || firstCol == "name" || firstCol == "aplikasi" || firstCol == "app_name" {
				continue
			}
		}
		if len(rec) < 5 {
			rowErrors = append(rowErrors, fmt.Sprintf("baris %d: jumlah kolom harus 5 (Nama,Durasi,Tipe,HargaJual,HargaModal)", rowNum))
			continue
		}

		appName := strings.TrimSpace(rec[0])
		duration := strings.TrimSpace(rec[1])
		accType := strings.TrimSpace(rec[2])
		sellPrice, err := parseAmountInt(rec[3])
		if err != nil {
			rowErrors = append(rowErrors, fmt.Sprintf("baris %d (%s): harga jual tidak valid", rowNum, appName))
			continue
		}
		costPrice, err := parseAmountInt(rec[4])
		if err != nil {
			rowErrors = append(rowErrors, fmt.Sprintf("baris %d (%s): harga modal tidak valid", rowNum, appName))
			continue
		}

		if err := r.repo.UpsertProduct(ctx, appName, duration, accType, sellPrice, costPrice); err != nil {
			rowErrors = append(rowErrors, fmt.Sprintf("baris %d (%s): %v", rowNum, appName, err))
			continue
		}
		imported++
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("📥 *IMPORT KATALOG CSV SELESAI*\n✅ Berhasil impor/update: *%d* produk", imported))
	if len(rowErrors) > 0 {
		b.WriteString(fmt.Sprintf("\n⚠️ Gagal/dilewati (%d baris):", len(rowErrors)))
		maxShow := 10
		if len(rowErrors) < maxShow {
			maxShow = len(rowErrors)
		}
		for i := 0; i < maxShow; i++ {
			b.WriteString("\n- " + rowErrors[i])
		}
		if len(rowErrors) > maxShow {
			b.WriteString(fmt.Sprintf("\n... dan %d baris lainnya", len(rowErrors)-maxShow))
		}
	}
	reply(b.String())
}

func (r *Router) cmdUpsertSupplierGroup(ctx context.Context, argStr string, reply func(string)) {
	parts := splitPipeArgs(argStr)
	if len(parts) != 3 {
		reply("❌ Format salah.\nGunakan: `/tambahgrup [GroupJID] | [NamaGrup] | [Prioritas]`\nContoh: `/tambahgrup 120363000000@g.us | Supplier Utama | 1`")
		return
	}
	priority, err := strconv.Atoi(parts[2])
	if err != nil || priority <= 0 {
		reply(fmt.Sprintf("❌ Prioritas harus berupa angka bulat positif (%q).", parts[2]))
		return
	}
	groupJID := parts[0]
	if !strings.Contains(groupJID, "@") {
		groupJID += "@" + types.GroupServer
	}
	if err := r.repo.UpsertSupplierGroup(ctx, groupJID, parts[1], priority); err != nil {
		reply(fmt.Sprintf("❌ Gagal mendaftarkan grup supplier: %v", err))
		return
	}
	reply(fmt.Sprintf("✅ Grup supplier terdaftar:\nNama: *%s*\nJID: `%s`\nPrioritas: %d", parts[1], groupJID, priority))
}

func (r *Router) cmdSalesRecap(ctx context.Context, argStr string, reply func(string)) {
	var kind report.PeriodKind
	switch strings.ToLower(strings.TrimSpace(argStr)) {
	case "", "harian", "hari":
		kind = report.PeriodDaily
	case "mingguan", "minggu":
		kind = report.PeriodWeekly
	case "bulanan", "bulan":
		kind = report.PeriodMonthly
	default:
		reply("❌ Periode rekap tidak dikenali.\nGunakan: `/rekap`, `/rekap harian`, `/rekap mingguan`, atau `/rekap bulanan`")
		return
	}

	window := report.WindowForCurrent(kind, time.Now())
	recap, err := r.repo.GetRecapByRange(ctx, window.Start, window.End)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal mengambil rekap %s: %v", strings.ToLower(window.Title), err))
		return
	}
	orders, err := r.repo.ListOrdersByRange(ctx, window.Start, window.End)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal mengambil detail transaksi: %v", err))
		return
	}
	leaderboards, err := r.repo.GetCustomerLeaderboards(ctx, window.Start, window.End, 10)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal mengambil leaderboard pelanggan: %v", err))
		return
	}

	in := report.SalesReportInput{
		StoreName:    r.storeName(),
		Period:       window,
		Recap:        recap,
		Orders:       orders,
		Leaderboards: leaderboards,
	}
	caption := report.FormatRecapCaption(in)
	xlsxBytes, err := report.BuildSalesWorkbook(in)
	if err != nil {
		log.Printf("[Admin] BuildSalesWorkbook error: %v", err)
		reply(caption)
		return
	}

	if err := r.wa.SendSelfDocument(ctx, window.FileName, xlsxBytes, report.XLSXMimeType, caption); err != nil {
		log.Printf("[Admin] SendSelfDocument failed (falling back to text): %v", err)
		reply(caption)
	}
}

func (r *Router) cmdPendingOrders(ctx context.Context, reply func(string)) {
	orders, err := r.repo.ListPendingOrders(ctx)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal mengambil daftar pending: %v", err))
		return
	}
	if len(orders) == 0 {
		reply("✅ Tidak ada pesanan pending saat ini.")
		return
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("⏳ *PESANAN PENDING (%d)*\n", len(orders)))
	for i, o := range orders {
		b.WriteString(fmt.Sprintf(
			"\n%d. *%s* [%s]\n   Produk: %s (%s - %s)\n   Cust: %s | Jual: %s",
			i+1, o.OrderCode, o.Status,
			o.AppName, o.Duration, o.AccountType,
			o.CustomerJID, FormatRupiah(o.SellPrice),
		))
		if o.TargetAdminJID != "" {
			b.WriteString(fmt.Sprintf("\n   Admin: %s", o.TargetAdminJID))
		}
	}
	reply(b.String())
}

func (r *Router) cmdResumeChat(ctx context.Context, argStr string, reply func(string)) {
	fields := strings.Fields(argStr)
	if len(fields) == 0 {
		reply("Format: `/resume [NomorHP]`\nContoh: `/resume 6281234567890` atau `/resume 081234567890`")
		return
	}
	target := strings.TrimSpace(fields[0])
	affected, err := r.repo.ResumeChat(ctx, target)
	if err != nil {
		reply(fmt.Sprintf("❌ Gagal resume chat %s: %v", target, err))
		return
	}
	if affected == 0 {
		reply(fmt.Sprintf("ℹ️ Chat `%s` tidak sedang dalam status auto-pause.", target))
		return
	}
	reply(fmt.Sprintf("▶️ Auto-pause untuk `%s` berhasil dicabut (%d chat aktif kembali).", target, affected))
}

// MaskJID partially redacts phone numbers / user identifiers in JIDs for safe terminal logging.
func MaskJID(jid string) string {
	jid = strings.TrimSpace(jid)
	if jid == "" {
		return ""
	}
	user := jid
	domain := ""
	if at := strings.Index(jid, "@"); at > 0 {
		user = jid[:at]
		domain = jid[at:]
	}
	if len(user) <= 6 {
		return "***" + domain
	}
	return user[:4] + "***" + user[len(user)-3:] + domain
}

func splitPipeArgs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	segments := strings.Split(raw, "|")
	out := make([]string, len(segments))
	for i, s := range segments {
		out[i] = strings.TrimSpace(s)
	}
	return out
}

func parseAmountInt(raw string) (int64, error) {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.TrimPrefix(strings.ToLower(cleaned), "rp")
	cleaned = strings.ReplaceAll(cleaned, ".", "")
	cleaned = strings.ReplaceAll(cleaned, ",", "")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return 0, fmt.Errorf("nominal kosong")
	}
	val, err := strconv.ParseInt(cleaned, 10, 64)
	if err != nil || val < 0 {
		return 0, fmt.Errorf("harus angka >= 0")
	}
	return val, nil
}

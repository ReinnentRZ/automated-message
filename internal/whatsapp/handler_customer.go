package whatsapp

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"

	"aeris-bot/internal/database"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func (r *Router) handleCustomerMessage(ctx context.Context, evt *events.Message, chatJID types.JID, text string) {
	// 1) Check if customer sent an image while an order is awaiting payment verification.
	if imgMsg := evt.Message.GetImageMessage(); imgMsg != nil {
		activeOrder, err := r.repo.GetLatestActiveOrderByCustomer(ctx, chatJID.String())
		if err == nil && activeOrder != nil && activeOrder.Status == database.StatusAwaitingCustPayment {
			r.handleCustomerPaymentProof(ctx, chatJID, activeOrder, imgMsg)
			return
		}
	}

	if strings.TrimSpace(text) == "" {
		return
	}

	custKey := chatJID.String()

	// 2) Load conversation history and active product catalog, then call Gemini parser.
	// Record the incoming message into memory only after parsing succeeds so failed/503
	// attempts do not leave phantom form submissions in chatHistory.
	chatHistory := GetFormattedHistory(custKey)
	productCatalog := r.formatProductCatalogForAI(ctx)

	parsed, err := r.ai.ParseCustomerMessage(ctx, text, chatHistory, productCatalog)
	if err != nil {
		log.Printf("[Customer] ParseCustomerMessage error for %s: %v", custKey, err)
		_, _ = r.wa.SendText(ctx, chatJID, "Maaf kak, sistem sedang sedikit sibuk sebentar. Boleh kirim ulang pesannya ya? 🍵")
		return
	}

	AppendMessage(custKey, "Pelanggan", text)

	adminRole := r.adminLabel()

	switch parsed.Intent {
	case "GREETING":
		if parsed.ReplyText != "" {
			if _, err := r.wa.SendText(ctx, chatJID, parsed.ReplyText); err == nil {
				AppendMessage(custKey, adminRole, parsed.ReplyText)
			}
		}
		if _, err := r.wa.SendText(ctx, chatJID, FormPembelianTemplate); err != nil {
			log.Printf("[Customer] failed to send FormPembelianTemplate to %s: %v", custKey, err)
		} else {
			AppendMessage(custKey, adminRole, FormPembelianTemplate)
		}
		return

	case "QUESTION":
		reply := parsed.ReplyText
		if reply == "" {
			reply = fmt.Sprintf("Halo kak! Ada yang bisa kami bantu terkait produk di %s? 🍓", r.storeName())
		}
		reply = r.guardQRISHallucination(ctx, chatJID, reply)
		if _, err := r.wa.SendText(ctx, chatJID, reply); err != nil {
			log.Printf("[Customer] failed to send QUESTION reply to %s: %v", custKey, err)
		} else {
			AppendMessage(custKey, adminRole, reply)
		}
		return

	case "REQUEST_FORM":
		lead := parsed.ReplyText
		if lead == "" {
			lead = "Siap kak! Silakan isi formulir pemesanan di bawah ini ya 🍓✨"
		}
		if _, err := r.wa.SendText(ctx, chatJID, lead); err == nil {
			AppendMessage(custKey, adminRole, lead)
		}
		if _, err := r.wa.SendText(ctx, chatJID, FormPembelianTemplate); err != nil {
			log.Printf("[Customer] failed to send FormPembelianTemplate to %s: %v", custKey, err)
		} else {
			AppendMessage(custKey, adminRole, FormPembelianTemplate)
		}
		return

	case "SUBMIT_FORM":
		// Proceed to form validation and stock check below.

	default:
		if parsed.ReplyText != "" {
			reply := r.guardQRISHallucination(ctx, chatJID, parsed.ReplyText)
			if _, err := r.wa.SendText(ctx, chatJID, reply); err == nil {
				AppendMessage(custKey, adminRole, reply)
			}
		}
		return
	}

	// 4) Validate required order fields for SUBMIT_FORM.
	if parsed.Aplikasi == "" || parsed.Durasi == "" {
		msg := "Halo kak, sepertinya formulirnya belum lengkap (mohon pastikan bagian *aplikasi* dan *durasi* terisi ya). Silakan lengkapi menggunakan format berikut:"
		if _, err := r.wa.SendText(ctx, chatJID, msg); err == nil {
			AppendMessage(custKey, adminRole, msg)
		}
		if _, err := r.wa.SendText(ctx, chatJID, FormPembelianTemplate); err == nil {
			AppendMessage(custKey, adminRole, FormPembelianTemplate)
		}
		return
	}

	// 5) Match requested product against SQLite catalog.
	product, err := r.repo.FindProduct(ctx, parsed.Aplikasi, parsed.Durasi, parsed.Type)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			catalogText := r.formatCatalogSnippet(ctx)
			reply := fmt.Sprintf(
				"Mohon maaf kak, produk *%s (%s - %s)* belum ditemukan di katalog kami.%s\n\nSilakan isi kembali formulir sesuai katalog ya:",
				parsed.Aplikasi, parsed.Durasi, parsed.Type, catalogText,
			)
			if _, err := r.wa.SendText(ctx, chatJID, reply); err == nil {
				AppendMessage(custKey, adminRole, reply)
			}
			if _, err := r.wa.SendText(ctx, chatJID, FormPembelianTemplate); err == nil {
				AppendMessage(custKey, adminRole, FormPembelianTemplate)
			}
			return
		}
		log.Printf("[Customer] FindProduct error: %v", err)
		return
	}

	// 5) Create order starting at VALIDATING_FORM.
	// SECURITY: SellPrice and CostPrice MUST come strictly from SQLite catalog (product),
	// never from customer form input or Gemini extraction.
	order := &database.Order{
		CustomerJID:   chatJID.String(),
		ProductID:     sql.NullInt64{Int64: product.ID, Valid: true},
		AppName:       product.AppName,
		CustomerPhone: parsed.NomorHP,
		CustomerEmail: parsed.Email,
		Duration:      product.Duration,
		AccountType:   product.AccountType,
		LoginLocation: parsed.LokasiLogin,
		DeviceBrand:   parsed.MerkDevice,
		SellPrice:     product.SellPrice,
		CostPrice:     product.CostPrice,
		Status:        database.StatusValidatingForm,
	}

	if err := r.repo.CreateOrder(ctx, order); err != nil {
		log.Printf("[Customer] CreateOrder error: %v", err)
		return
	}

	log.Printf("[Customer] created order %s for %s (%s %s %s)", order.OrderCode, MaskJID(chatJID.String()), order.AppName, order.Duration, order.AccountType)

	// 6) Pick top dynamically ranked supplier group and begin CHECKING_STOCK.
	if err := r.DispatchStockCheckToNextGroup(ctx, order); err != nil {
		log.Printf("[Customer] DispatchStockCheckToNextGroup error for %s: %v", order.OrderCode, err)
	}
}

func (r *Router) handleCustomerPaymentProof(
	ctx context.Context,
	chatJID types.JID,
	order *database.Order,
	imgMsg interface{ GetMimetype() string },
) {
	// Atomically transition to VERIFYING_PAYMENT to prevent duplicate parallel verifications.
	okTransition, err := r.repo.TryTransitionOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment, database.StatusVerifyingPayment)
	if err != nil {
		log.Printf("[Customer] failed to set VERIFYING_PAYMENT for %s: %v", order.OrderCode, err)
		return
	}
	if !okTransition {
		log.Printf("[Customer] order %s is already being verified or moved state; skipping duplicate proof", order.OrderCode)
		return
	}

	// Type-assert to *waE2E.ImageMessage via DownloadImage helper.
	rawImg, ok := imgMsg.(*waE2EImageAlias)
	if !ok {
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		return
	}

	imgBytes, mimeType, err := r.wa.DownloadImage(ctx, rawImg)
	if err != nil {
		log.Printf("[Customer] download payment proof failed for %s: %v", order.OrderCode, err)
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		_, _ = r.wa.SendText(ctx, chatJID, "Maaf kak, gambar bukti pembayarannya gagal diunduh. Boleh kirim ulang gambarnya ya? 🍓")
		return
	}

	// Anti-fraud replay check: compute SHA-256 fingerprint of receipt bytes before calling Vision.
	hashBytes := sha256.Sum256(imgBytes)
	receiptHash := hex.EncodeToString(hashBytes[:])
	if used, hashErr := r.repo.IsReceiptHashUsed(ctx, receiptHash); hashErr != nil {
		log.Printf("[Customer] IsReceiptHashUsed error for %s: %v", order.OrderCode, hashErr)
	} else if used {
		log.Printf("[Customer] rejected duplicate payment receipt (replay) for order %s from %s", order.OrderCode, MaskJID(chatJID.String()))
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		_, _ = r.wa.SendText(ctx, chatJID, "Mohon maaf kak, bukti pembayaran tersebut sudah pernah digunakan pada transaksi sebelumnya. Silakan kirim bukti transfer terbaru yang sah sesuai nominal tagihan ya 🍓")
		return
	}

	verif, err := r.ai.VerifyPaymentReceipt(ctx, imgBytes, mimeType, order.SellPrice)
	if err != nil {
		log.Printf("[Customer] VerifyPaymentReceipt failed for %s: %v", order.OrderCode, err)
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		_, _ = r.wa.SendText(ctx, chatJID, "Maaf kak, sistem sedang kendala saat memverifikasi bukti pembayaran. Mohon tunggu sebentar atau kirim ulang ya 🍵")
		return
	}

	if !verif.IsValidReceipt || !verif.IsTransactionSuccess || !verif.AmountMatches {
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		reason := verif.Reason
		if reason == "" {
			reason = fmt.Sprintf("Status transaksi harus berhasil dengan nominal tepat %s.", FormatRupiah(order.SellPrice))
		}
		_, _ = r.wa.SendText(ctx, chatJID, fmt.Sprintf(
			"Mohon maaf kak, bukti pembayaran belum dapat diverifikasi.\nAlasan: %s\n\nNominal tagihan: *%s*\nSilakan kirim kembali bukti transfer yang jelas dan sesuai ya 🍓",
			reason, FormatRupiah(order.SellPrice),
		))
		return
	}

	// Atomically claim the receipt hash so concurrent/subsequent replay attempts fail.
	claimed, claimErr := r.repo.ClaimReceiptHash(ctx, receiptHash, order.ID)
	if claimErr != nil {
		log.Printf("[Customer] ClaimReceiptHash error for %s: %v", order.OrderCode, claimErr)
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		return
	}
	if !claimed {
		log.Printf("[Customer] rejected concurrent duplicate receipt for order %s from %s", order.OrderCode, MaskJID(chatJID.String()))
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingCustPayment)
		_, _ = r.wa.SendText(ctx, chatJID, "Mohon maaf kak, bukti pembayaran tersebut sudah pernah digunakan pada transaksi sebelumnya. Silakan kirim bukti transfer baru yang sah ya 🍓")
		return
	}

	log.Printf("[Customer] payment verified for order %s (amount=%d, method=%s, ref=%s)", order.OrderCode, verif.DetectedAmount, verif.PaymentMethod, verif.ReferenceID)

	// Send exact static confirmation message to customer.
	if _, err := r.wa.SendText(ctx, chatJID, BuildPaymentSuccess(r.storeName())); err != nil {
		log.Printf("[Customer] failed to send payment confirmation to %s: %v", MaskJID(chatJID.String()), err)
	}

	// Proceed to Stealth Reseller ordering in supplier admin DM.
	r.dispatchOrderToSupplierAdmin(ctx, order)
}

// guardQRISHallucination prevents Gemini from falsely promising that QRIS is being
// prepared/sent when no active order exists in SQLite (or when stock is still being checked).
func (r *Router) guardQRISHallucination(ctx context.Context, chatJID types.JID, reply string) string {
	lower := strings.ToLower(reply)
	if !strings.Contains(lower, "qris") {
		return reply
	}
	promisesSend := false
	for _, phrase := range []string{"sedang kami", "akan kami kirim", "akan dikirim", "sebentar lagi", "kami siapkan", "segera dikirim"} {
		if strings.Contains(lower, phrase) {
			promisesSend = true
			break
		}
	}
	if !promisesSend {
		return reply
	}

	activeOrder, err := r.repo.GetLatestActiveOrderByCustomer(ctx, chatJID.String())
	if err != nil || activeOrder == nil {
		return "Mohon maaf kak, saat ini belum ada pesanan aktif yang tercatat di sistem kami. Silakan kirim ulang formulir pemesanan yang sudah diisi agar kami bisa cek stoknya dan kirimkan QRIS ya 🍓✨"
	}
	if activeOrder.Status == database.StatusValidatingForm || activeOrder.Status == database.StatusCheckingStock {
		return fmt.Sprintf("Pesanan %s (%s %s) sedang dalam proses pengecekan stok terlebih dahulu ya kak. QRIS akan otomatis kami kirimkan setelah stok terkonfirmasi tersedia 🍵✨", activeOrder.AppName, activeOrder.Duration, activeOrder.AccountType)
	}
	return reply
}

func (r *Router) dispatchOrderToSupplierAdmin(ctx context.Context, order *database.Order) {
	if strings.TrimSpace(order.TargetAdminJID) == "" {
		log.Printf("[Customer] order %s has no target_admin_jid", order.OrderCode)
		_ = r.wa.SendSelfText(ctx, fmt.Sprintf("⚠️ Order %s sudah dibayar pelanggan tetapi tidak memiliki target_admin_jid. Mohon proses manual.", order.OrderCode))
		return
	}

	adminJID, err := types.ParseJID(order.TargetAdminJID)
	if err != nil {
		log.Printf("[Customer] invalid target_admin_jid %q for order %s: %v", order.TargetAdminJID, order.OrderCode, err)
		return
	}

	// Acquire DM session lock so concurrent orders to the same supplier admin never collide.
	locked, err := r.repo.LockAdminSession(ctx, adminJID.ToNonAD().String(), order.ID)
	if err != nil {
		log.Printf("[Customer] LockAdminSession error for %s: %v", order.OrderCode, err)
		return
	}
	if !locked {
		log.Printf("[Customer] admin %s is busy with another active order; notifying owner for %s", MaskJID(adminJID.String()), order.OrderCode)
		_ = r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingManualPay)
		_ = r.wa.SendSelfText(ctx, fmt.Sprintf(
			"⚠️ *[ADMIN SUPPLIER SIBUK / SESSION LOCKED]*\nOrder %s (%s %s %s) sudah lunas dari pelanggan, tetapi DM admin %s masih terkunci oleh order lain. Mohon cek atau selesaikan order sebelumnya terlebih dahulu.",
			order.OrderCode, order.AppName, order.Duration, order.AccountType, adminJID.String(),
		))
		return
	}

	// Stealth Reseller form: customer phone stripped, cost_price used instead of sell_price,
	// no customer identity or payment receipt leaked.
	stealthMsg := BuildStealthSupplierOrderForm(order)
	if _, err := r.wa.SendText(ctx, adminJID.ToNonAD(), stealthMsg); err != nil {
		log.Printf("[Customer] failed to DM supplier admin %s for %s: %v", MaskJID(adminJID.String()), order.OrderCode, err)
		_ = r.repo.UnlockAdminSession(ctx, adminJID.ToNonAD().String(), order.ID)
		_ = r.wa.SendSelfText(ctx, fmt.Sprintf("⚠️ Gagal mengirim order %s ke DM admin supplier %s: %v", order.OrderCode, adminJID.String(), err))
		return
	}

	if err := r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusDMAdminOrdered); err != nil {
		log.Printf("[Customer] failed to update order %s to DM_ADMIN_ORDERED: %v", order.OrderCode, err)
	}
	log.Printf("[Customer] dispatched stealth order %s to supplier admin %s", order.OrderCode, MaskJID(adminJID.String()))
}

func (r *Router) formatCatalogSnippet(ctx context.Context) string {
	products, err := r.repo.ListActiveProducts(ctx)
	if err != nil || len(products) == 0 {
		return ""
	}
	type appRange struct {
		name string
		min  int64
		max  int64
	}
	order := make([]*appRange, 0)
	byName := make(map[string]*appRange)
	for _, p := range products {
		ar, ok := byName[p.AppName]
		if !ok {
			ar = &appRange{name: p.AppName, min: p.SellPrice, max: p.SellPrice}
			byName[p.AppName] = ar
			order = append(order, ar)
			continue
		}
		if p.SellPrice < ar.min {
			ar.min = p.SellPrice
		}
		if p.SellPrice > ar.max {
			ar.max = p.SellPrice
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("\n\nDaftar aplikasi tersedia di %s:", r.storeName()))
	for _, ar := range order {
		if ar.min == ar.max {
			b.WriteString(fmt.Sprintf("\n• *%s* (%s)", ar.name, FormatRupiah(ar.min)))
		} else {
			b.WriteString(fmt.Sprintf("\n• *%s* (%s – %s)", ar.name, FormatRupiah(ar.min), FormatRupiah(ar.max)))
		}
	}
	return b.String()
}

// formatProductCatalogForAI formats active products grouped by app name with sell prices
// (never cost_price) for Gemini contextual Q&A grounding.
func (r *Router) formatProductCatalogForAI(ctx context.Context) string {
	products, err := r.repo.ListActiveProducts(ctx)
	if err != nil || len(products) == 0 {
		return ""
	}
	var b strings.Builder
	currentApp := ""
	for _, p := range products {
		if p.AppName != currentApp {
			if currentApp != "" {
				b.WriteByte('\n')
			}
			currentApp = p.AppName
			b.WriteString(fmt.Sprintf("[%s]\n", currentApp))
		}
		b.WriteString(fmt.Sprintf("- %s | %s | %s\n", p.AccountType, p.Duration, FormatRupiah(p.SellPrice)))
	}
	return b.String()
}

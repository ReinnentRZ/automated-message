package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"aeris-bot/internal/database"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// waE2EImageAlias keeps handler_customer.go cleanly typed against waE2E.ImageMessage.
type waE2EImageAlias = waE2E.ImageMessage

// DispatchStockCheckToNextGroup routes an order to the highest-ranked untried supplier group
// based on the 3-4 day rolling average admin response time, or marks it OUT_OF_STOCK if none left.
func (r *Router) DispatchStockCheckToNextGroup(ctx context.Context, order *database.Order) error {
	triedIDs := database.ParseIDList(order.TriedGroupIDs)
	groups, err := r.repo.GetRankedSupplierGroups(ctx, triedIDs, 4)
	if err != nil {
		return fmt.Errorf("rank supplier groups: %w", err)
	}

	if len(groups) == 0 {
		// Case A: 0 active supplier groups registered yet -> do NOT tell customer stock is empty.
		if len(triedIDs) == 0 {
			if custJID, parseErr := types.ParseJID(order.CustomerJID); parseErr == nil {
				waitMsg := fmt.Sprintf(
					"Baik kak, pesanan %s (%s - %s) sudah diterima dan sedang dicek terlebih dahulu ya, mohon ditunggu sebentar 🍓",
					order.AppName, order.Duration, order.AccountType,
				)
				if _, sendErr := r.wa.SendText(ctx, custJID, waitMsg); sendErr == nil {
					AppendMessage(order.CustomerJID, r.adminLabel(), waitMsg)
				}
			}
			_ = r.wa.SendSelfText(ctx, fmt.Sprintf(
				"⚠️ PERINGATAN: Ada pesanan masuk (%s — %s %s %s) tapi belum ada grup supplier aktif terdaftar. Gunakan /tambahgrup untuk mendaftarkan grup supplier.",
				order.OrderCode, order.AppName, order.Duration, order.AccountType,
			))
			log.Printf("[Supplier] order %s held in %s: 0 active supplier groups registered", order.OrderCode, order.Status)
			return nil
		}

		// Case B: All registered supplier groups were tried and returned EMPTY / TROUBLE / TIMEOUT.
		if err := r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusOutOfStock); err != nil {
			log.Printf("[Supplier] failed to mark order %s OUT_OF_STOCK: %v", order.OrderCode, err)
		}
		if custJID, parseErr := types.ParseJID(order.CustomerJID); parseErr == nil {
			outMsg := fmt.Sprintf(
				"Mohon maaf kak, stok %s (%s - %s) saat ini sedang kosong / full slot ya. Silakan coba lagi nanti atau pilih varian lainnya 🍓",
				order.AppName, order.Duration, order.AccountType,
			)
			if _, sendErr := r.wa.SendText(ctx, custJID, outMsg); sendErr == nil {
				AppendMessage(order.CustomerJID, r.adminLabel(), outMsg)
			}
		}
		_ = r.wa.SendSelfText(ctx, fmt.Sprintf("ℹ️ Order %s (%s %s %s) ditandai OUT_OF_STOCK karena seluruh grup supplier sudah dicoba.", order.OrderCode, order.AppName, order.Duration, order.AccountType))
		return nil
	}

	nextGroup := groups[0]
	triedIDs = append(triedIDs, nextGroup.ID)

	if err := r.repo.AssignOrderToSupplierGroup(ctx, order.ID, nextGroup.ID, triedIDs); err != nil {
		return fmt.Errorf("assign order %s to group %d: %w", order.OrderCode, nextGroup.ID, err)
	}
	order.TriedGroupIDs = database.FormatIDList(triedIDs)

	groupJID, err := types.ParseJID(nextGroup.GroupJID)
	if err != nil {
		return fmt.Errorf("parse supplier group JID %q: %w", nextGroup.GroupJID, err)
	}

	checkMsg := BuildSupplierStockCheckMessage(order)
	if _, err := r.wa.SendText(ctx, groupJID, checkMsg); err != nil {
		return fmt.Errorf("send stock check to group %s: %w", nextGroup.Name, err)
	}

	// Notify customer on initial stock check (when only 1 group has been tried so far).
	if len(triedIDs) == 1 {
		if custJID, parseErr := types.ParseJID(order.CustomerJID); parseErr == nil {
			ackMsg := fmt.Sprintf("Formulir diterima! %s sedang mengecek ketersediaan stok terlebih dahulu ya kak, mohon ditunggu sebentar 🍵✨", r.storeName())
			if _, sendErr := r.wa.SendText(ctx, custJID, ackMsg); sendErr == nil {
				AppendMessage(order.CustomerJID, r.adminLabel(), ackMsg)
			}
		}
	}

	log.Printf("[Supplier] order %s checking stock in group %q (%s) [avg_rt=%.1fs, samples=%d]",
		order.OrderCode, nextGroup.Name, nextGroup.GroupJID, nextGroup.AvgResponseSec, nextGroup.SampleCount)
	return nil
}

func (r *Router) handleSupplierGroupMessage(
	ctx context.Context,
	group *database.SupplierGroup,
	evt *events.Message,
	senderJID types.JID,
	text string,
) {
	order, err := r.repo.GetCheckingStockOrderByGroup(ctx, group.ID)
	if err != nil {
		if !errors.Is(err, database.ErrNotFound) {
			log.Printf("[Supplier] GetCheckingStockOrderByGroup error: %v", err)
		}
		return
	}

	// Ensure this verified group admin is registered in supplier_admins.
	groupID := group.ID
	if err := r.repo.UpsertSupplierAdmin(ctx, senderJID.String(), evt.Info.PushName, &groupID); err != nil {
		log.Printf("[Supplier] UpsertSupplierAdmin warning: %v", err)
	}

	productSummary := fmt.Sprintf("%s %s %s", order.AppName, order.Duration, order.AccountType)
	result, err := r.ai.ClassifySupplierMessage(ctx, "GROUP_STOCK", productSummary, text)
	if err != nil {
		log.Printf("[Supplier] ClassifySupplierMessage error in group %s: %v", group.Name, err)
		return
	}

	responseSec := 0.0
	if order.StockCheckedAt.Valid {
		responseSec = time.Since(order.StockCheckedAt.Time).Seconds()
	}

	log.Printf("[Supplier] group=%q admin=%s order=%s classification=%s (%.1fs)",
		group.Name, MaskJID(senderJID.String()), order.OrderCode, result.Status, responseSec)

	switch result.Status {
	case database.ResponseReady:
		_ = r.repo.LogSupplierResponse(ctx, group.ID, senderJID.String(), order.ID, database.ResponseReady, responseSec)
		if err := r.repo.AssignOrderTargetAdmin(ctx, order.ID, senderJID.String(), database.StatusAwaitingCustPayment); err != nil {
			log.Printf("[Supplier] AssignOrderTargetAdmin error for %s: %v", order.OrderCode, err)
			return
		}
		r.sendCustomerInvoiceAndQRIS(ctx, order)

	case database.ResponseEmpty, database.ResponseTrouble:
		_ = r.repo.LogSupplierResponse(ctx, group.ID, senderJID.String(), order.ID, result.Status, responseSec)
		if err := r.DispatchStockCheckToNextGroup(ctx, order); err != nil {
			log.Printf("[Supplier] failover dispatch failed for %s: %v", order.OrderCode, err)
		}

	default:
		// IGNORE unrelated messages.
	}
}

func (r *Router) sendCustomerInvoiceAndQRIS(ctx context.Context, order *database.Order) {
	custJID, err := types.ParseJID(order.CustomerJID)
	if err != nil {
		log.Printf("[Supplier] invalid customer JID %q: %v", order.CustomerJID, err)
		return
	}

	items := fmt.Sprintf("%s %s (%s)", order.AppName, order.Duration, order.AccountType)
	nominal := FormatRupiah(order.SellPrice)
	caption := BuildNotaTagihan(items, nominal)

	if _, statErr := os.Stat(r.cfg.QRISImagePath); statErr == nil {
		if _, err := r.wa.SendImage(ctx, custJID, r.cfg.QRISImagePath, caption); err != nil {
			log.Printf("[Supplier] failed to send QRIS image to %s (falling back to text): %v", custJID.String(), err)
			_, _ = r.wa.SendText(ctx, custJID, caption)
		}
		return
	}

	log.Printf("[Supplier] warning: QRIS image not found at %q; sending text-only invoice", r.cfg.QRISImagePath)
	_, _ = r.wa.SendText(ctx, custJID, caption)
}

func (r *Router) handleSupplierAdminDMMessage(ctx context.Context, adminJID types.JID, mergedText string, isPaused bool) {
	order, err := r.repo.GetActiveOrderForAdmin(ctx, adminJID.String())
	if err != nil {
		if !errors.Is(err, database.ErrNotFound) {
			log.Printf("[SupplierDM] GetActiveOrderForAdmin error for %s: %v", adminJID.String(), err)
		}
		return
	}

	productSummary := fmt.Sprintf("%s %s %s", order.AppName, order.Duration, order.AccountType)
	result, err := r.ai.ClassifySupplierMessage(ctx, "ADMIN_DM", productSummary, mergedText)
	if err != nil {
		log.Printf("[SupplierDM] ClassifySupplierMessage error for %s: %v", adminJID.String(), err)
		return
	}

	log.Printf("[SupplierDM] admin=%s order=%s paused=%v delivered=%v manualPay=%v status=%s",
		MaskJID(adminJID.String()), order.OrderCode, isPaused, result.IsDelivered, result.NeedsManualPayment, result.Status)

	// 1) Account credentials delivered (works in normal AND silent-listening mode while paused!).
	if result.IsDelivered {
		if err := r.repo.CompleteOrderDelivery(ctx, order.ID, result.Email, result.Password, result.Notes); err != nil {
			log.Printf("[SupplierDM] CompleteOrderDelivery error for %s: %v", order.OrderCode, err)
			return
		}
		if err := r.repo.UnlockAdminSession(ctx, adminJID.String(), order.ID); err != nil {
			log.Printf("[SupplierDM] UnlockAdminSession warning for %s: %v", MaskJID(adminJID.String()), err)
		}

		if custJID, parseErr := types.ParseJID(order.CustomerJID); parseErr == nil {
			deliveryMsg := BuildCustomerDeliveryMessage(order, result.Email, result.Password, result.Notes, r.storeName())
			if _, sendErr := r.wa.SendText(ctx, custJID, deliveryMsg); sendErr != nil {
				log.Printf("[SupplierDM] failed to forward credentials to customer %s: %v", MaskJID(custJID.String()), sendErr)
			}
		}

		// Reset short-term chat memory once the order is COMPLETED.
		ClearHistory(order.CustomerJID)

		_ = r.wa.SendSelfText(ctx, fmt.Sprintf(
			"✅ *[ORDER SELESAI]*\nOrder: %s\nProduk: %s (%s - %s)\nProfit: %s\nAkun sudah otomatis diteruskan ke pelanggan.",
			order.OrderCode, order.AppName, order.Duration, order.AccountType, FormatRupiah(order.SellPrice-order.CostPrice),
		))
		return
	}

	// If DM is paused (silent-listening mode), do not trigger outbound messages or duplicate manual-pay alerts.
	if isPaused {
		return
	}

	// 2) Supplier asks for manual modal transfer (QRIS/rekening/total).
	if result.NeedsManualPayment && order.Status == database.StatusDMAdminOrdered {
		if err := r.repo.UpdateOrderStatus(ctx, order.ID, database.StatusAwaitingManualPay); err != nil {
			log.Printf("[SupplierDM] update to AWAITING_MANUAL_PAY error: %v", err)
		}
		alert := BuildOwnerManualPayAlert(order, adminJID.String(), mergedText)
		if err := r.wa.SendSelfText(ctx, alert); err != nil {
			log.Printf("[SupplierDM] failed to send owner manual pay alert: %v", err)
		}
		return
	}

	// 3) Supplier suddenly reports stock empty or trouble after payment.
	if result.Status == database.ResponseEmpty || result.Status == database.ResponseTrouble {
		_ = r.repo.UnlockAdminSession(ctx, adminJID.String(), order.ID)
		_ = r.wa.SendSelfText(ctx, fmt.Sprintf(
			"⚠️ *[KENDALA DI DM SUPPLIER]*\nOrder: %s (%s %s %s)\nAdmin: %s\nStatus: %s\nPesan:\n%s\n\nSession lock admin dilepas. Mohon tindak lanjuti secara manual.",
			order.OrderCode, order.AppName, order.Duration, order.AccountType, adminJID.String(), result.Status, mergedText,
		))
	}
}

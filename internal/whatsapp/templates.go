package whatsapp

import (
	"fmt"
	"strconv"
	"strings"

	"aeris-bot/internal/database"
)

// FormPembelianTemplate is the static blank customer purchase form template.
const FormPembelianTemplate = `✧  ˖ ࣪ .  ᨦ  formᥙᥣιr ρᥱmbᥱᥣιᥲᥒ  ദ  . ࣪ ˖  ʚĭɞ

──────ིྀ꒰˖♡۫˖꒱ིྀ──────

    ࣪𓇼˙˖° aplikasi : 
    ࣪𓇼˙˖° nomor hp : 
    ࣪𓇼˙˖° email : 
    ࣪𓇼˙˖° durasi : 
    ࣪𓇼˙˖° type : 
    ࣪𓇼˙˖° estimasi harga : 
    ࣪𓇼˙˖° lokasi login : 
    ࣪𓇼˙˖° merk device : 

──────ིྀ꒰˖♡۫˖꒱ིྀ──────


꒰  🖇️.   thᥱ fιrst stᥱρ 🔥⊹  that must be done 🍵﹟  is to fill out the form ៸៸🍓 so thᥲt ᥕᥱ ᥴᥲᥒ ᥴoᥒtιᥒᥙᥱ thᥱ sᥱrvιᥴᥱ  ៹  🔮𓂃 ⩇ . ⩇⩇`

// TemplateFormPembelian is kept as an alias to FormPembelianTemplate for backward compatibility.
const TemplateFormPembelian = FormPembelianTemplate

// TemplatePaymentSuccess is the static payment confirmation message template.
const TemplatePaymentSuccess = `˚𓂃˖ 𝜗𝜚๋ྀིྀ ρᥱmbᥲყᥲrᥲᥒ tᥱrᥣᥲh bᥱrhᥲsιᥣ  ྀི︶໒ྀི ͜◞

  ₊˚ ౨ৎ ⁺ 🍓pesanan anda akan segera kami proses, mohon untuk menunggu sebentar, estimasi waktu maksimal 10 menit. ☆⁝𓂋 🍵ֺ  ࣭`

// BuildPaymentSuccess returns the payment confirmation message customized with storeName.
func BuildPaymentSuccess(storeName string) string {
	storeName = strings.TrimSpace(storeName)
	if storeName == "" {
		return TemplatePaymentSuccess
	}
	return fmt.Sprintf(`˚𓂃˖ 𝜗𝜚๋ྀིྀ ρᥱmbᥲყᥲrᥲᥒ tᥱrᥣᥲh bᥱrhᥲsιᥣ  ྀི︶໒ྀི ͜◞

  ₊˚ ౨ৎ ⁺ 🍓%s akan memproses pesanan anda, mohon untuk menunggu sebentar, estimasi waktu maksimal 10 menit. ☆⁝𓂋 🍵ֺ  ࣭`, storeName)
}

const notaTagihanFormat = `૮꒰ྀི ˶˃ᆺ˂˶ ꒱ྀིა Cᥣιᥒgg - Cᥣᥲᥒgg ;; 
rᥱᥴᥱιρt  ᥲᥕᥲιts  bᥲbყ  ꒰ 🍓 ꒱
Silahkan ambil nota belanja kamu 𓍼˖

──────ིྀ꒰˖♡۫˖꒱ིྀ──────

    ࣪𓇼˙˖° ιtᥱms : %s
    ࣪𓇼˙˖° ᥒomιᥒᥲᥣ : %s
    ࣪𓇼˙˖° mᥱtodᥱ : qr code

──────ིྀ꒰˖♡۫˖꒱ིྀ──────


◌˚🧾◛ silahkan melakukan pembayaran melalui qr tersebut 🍵💗꒱ྀི⸝..” 𝙟𝙖𝙣𝙜𝙖𝙣 𝙡𝙪𝙥𝙖 𝙢𝙚𝙣𝙜𝙞𝙧𝙞𝙢𝙠𝙖𝙣 𝙗𝙪𝙠𝙩𝙞 𝙥𝙚𝙢𝙗𝙖𝙮𝙖𝙧𝙖𝙣 💸agar pesananmu dapat di proses 🛍️ꫂ᭪݁.   ་༘࿐`

// BuildNotaTagihan formats the exact static store invoice & QRIS caption template.
func BuildNotaTagihan(items, nominal string) string {
	return fmt.Sprintf(notaTagihanFormat, items, nominal)
}

// BuildFormPembelianForProduct returns the static purchase form filled with a specific product's metadata,
// or the blank FormPembelianTemplate when product is nil.
func BuildFormPembelianForProduct(p *database.Product) string {
	if p == nil {
		return FormPembelianTemplate
	}
	return fmt.Sprintf(`✧  ˖ ࣪ .  ᨦ  formᥙᥣιr ρᥱmbᥱᥣιᥲᥒ  ദ  . ࣪ ˖  ʚĭɞ

──────ིྀ꒰˖♡۫˖꒱ིྀ──────

    ࣪𓇼˙˖° aplikasi : %s
    ࣪𓇼˙˖° nomor hp : 
    ࣪𓇼˙˖° email : 
    ࣪𓇼˙˖° durasi : %s
    ࣪𓇼˙˖° type : %s
    ࣪𓇼˙˖° estimasi harga : %s
    ࣪𓇼˙˖° lokasi login : 
    ࣪𓇼˙˖° merk device : 

──────ིྀ꒰˖♡۫˖꒱ིྀ──────


꒰  🖇️.   thᥱ fιrst stᥱρ 🔥⊹  that must be done 🍵﹟  is to fill out the form ៸៸🍓 so thᥲt ᥲᥱrιs ᥴᥲᥒ ᥴoᥒtιᥒᥙᥱ thᥱ sᥱrvιᥴᥱ  ៹  🔮𓂃 ⩇ . ⩇⩇`,
		p.AppName,
		p.Duration,
		p.AccountType,
		FormatRupiah(p.SellPrice),
	)
}

// BuildSupplierStockCheckMessage creates a clean, stealth stock inquiry for a supplier group.
func BuildSupplierStockCheckMessage(o *database.Order) string {
	parts := []string{o.AppName}
	if o.Duration != "" {
		parts = append(parts, o.Duration)
	}
	if o.AccountType != "" {
		parts = append(parts, o.AccountType)
	}
	return fmt.Sprintf("Halo min, mau tanya stok %s ready kak?", strings.Join(parts, " "))
}

// BuildStealthSupplierOrderForm formats an order for a supplier admin DM while enforcing
// Stealth Reseller identity isolation: customer phone and sell price are stripped/replaced
// with cost_price, and no customer payment proof or identity is disclosed.
func BuildStealthSupplierOrderForm(o *database.Order) string {
	costText := ""
	if o.CostPrice > 0 {
		costText = FormatRupiah(o.CostPrice)
	}
	return fmt.Sprintf(`Halo min, mau order yaa 🙏

aplikasi : %s
nomor hp : 
email : %s
durasi : %s
type : %s
estimasi harga : %s
lokasi login : %s
merk device : %s

Ditunggu info total & QRIS/rekeningnya ya min, makasih!`,
		o.AppName,
		o.CustomerEmail,
		o.Duration,
		o.AccountType,
		costText,
		o.LoginLocation,
		o.DeviceBrand,
	)
}

// BuildCustomerDeliveryMessage sends extracted account credentials cleanly to the customer.
func BuildCustomerDeliveryMessage(o *database.Order, email, password, notes string, storeName ...string) string {
	shop := "toko kami"
	if len(storeName) > 0 && strings.TrimSpace(storeName[0]) != "" {
		shop = strings.TrimSpace(storeName[0])
	}
	var b strings.Builder
	b.WriteString("Pesanan kamu sudah selesai diproses! 🍓✨\n\n")
	b.WriteString(fmt.Sprintf("Produk : %s (%s - %s)\n", o.AppName, o.Duration, o.AccountType))
	if email != "" {
		b.WriteString(fmt.Sprintf("Email : %s\n", email))
	}
	if password != "" {
		b.WriteString(fmt.Sprintf("Password : %s\n", password))
	}
	if notes != "" {
		b.WriteString(fmt.Sprintf("Catatan : %s\n", notes))
	}
	b.WriteString(fmt.Sprintf("\nTerima kasih sudah order di %s! 🍵💗", shop))
	return b.String()
}

// BuildOwnerManualPayAlert notifies the store owner in Self-Chat to transfer supplier cost manually.
func BuildOwnerManualPayAlert(o *database.Order, adminJID, adminMsg string) string {
	return fmt.Sprintf(
		"⚠️ *[PERLU TRANSFER MODAL MANUAL]*\n"+
			"Order: %s\n"+
			"Produk: %s (%s / %s)\n"+
			"Modal: %s | Jual: %s\n"+
			"Admin Supplier: %s\n"+
			"Pesan Admin:\n%s\n\n"+
			"Silakan transfer langsung ke DM admin supplier tersebut. Bot akan otomatis silent-listen sampai akun dikirimkan.",
		o.OrderCode,
		o.AppName, o.Duration, o.AccountType,
		FormatRupiah(o.CostPrice), FormatRupiah(o.SellPrice),
		adminJID,
		adminMsg,
	)
}

// FormatRupiah formats an integer amount into Indonesian Rupiah (e.g., 35000 -> "Rp 35.000").
func FormatRupiah(amount int64) string {
	negative := amount < 0
	if negative {
		amount = -amount
	}
	s := strconv.FormatInt(amount, 10)
	var b strings.Builder
	if negative {
		b.WriteString("-")
	}
	b.WriteString("Rp ")
	n := len(s)
	for i, ch := range s {
		if i > 0 && (n-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(ch)
	}
	return b.String()
}

package whatsapp

import (
	"strings"
	"testing"

	"aeris-bot/internal/database"
)

func TestStaticTemplatesAndStealthIsolation(t *testing.T) {
	if !strings.Contains(FormPembelianTemplate, "formᥙᥣιr ρᥱmbᥱᥣιᥲᥒ") {
		t.Fatalf("FormPembelianTemplate missing expected header")
	}
	for _, forbiddenDefault := range []string{"Canva Prem", "1 Tahun", "Member", "Rp 35.000", "(jika diperlukan)"} {
		if strings.Contains(FormPembelianTemplate, forbiddenDefault) {
			t.Fatalf("FormPembelianTemplate should have blank fields, found %q", forbiddenDefault)
		}
	}
	if !strings.Contains(TemplatePaymentSuccess, "ρᥱmbᥲყᥲrᥲᥒ tᥱrᥣᥲh bᥱrhᥲsιᥣ") {
		t.Fatalf("TemplatePaymentSuccess missing expected confirmation text")
	}
	if ps := BuildPaymentSuccess("Toko Bintang"); !strings.Contains(ps, "Toko Bintang akan memproses") {
		t.Fatalf("BuildPaymentSuccess missing white-label store name: %s", ps)
	}

	nota := BuildNotaTagihan("Canva Prem 1 Tahun (Member)", FormatRupiah(35000))
	if !strings.Contains(nota, "ιtᥱms : Canva Prem 1 Tahun (Member)") {
		t.Fatalf("BuildNotaTagihan missing formatted items: %s", nota)
	}
	if !strings.Contains(nota, "ᥒomιᥒᥲᥣ : Rp 35.000") {
		t.Fatalf("BuildNotaTagihan missing formatted nominal: %s", nota)
	}

	// Verify Stealth Reseller isolation: never leak customer phone or sell price.
	order := &database.Order{
		AppName:       "Canva Prem",
		CustomerPhone: "081299998888",
		CustomerEmail: "user@example.com",
		Duration:      "1 Tahun",
		AccountType:   "Member",
		SellPrice:     35000,
		CostPrice:     15000,
		LoginLocation: "Jakarta",
		DeviceBrand:   "iPhone 15",
	}
	stealth := BuildStealthSupplierOrderForm(order)
	if strings.Contains(stealth, "081299998888") {
		t.Fatalf("stealth form leaked customer phone number")
	}
	if strings.Contains(stealth, "35.000") {
		t.Fatalf("stealth form leaked customer sell price")
	}
	if !strings.Contains(stealth, "Rp 15.000") {
		t.Fatalf("stealth form should reference cost_price")
	}
}

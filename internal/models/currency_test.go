package models

import "testing"

func TestNormalizeCurrency(t *testing.T) {
	for in, want := range map[string]string{"": "", " usd ": "USD", "EUR": "EUR"} {
		if got, ok := NormalizeCurrency(in); !ok || got != want {
			t.Errorf("%q: got %q ok=%v", in, got, ok)
		}
	}
	for _, bad := range []string{"US", "USDT", "U$D", "12A"} {
		if _, ok := NormalizeCurrency(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if ValidRate(-1) || !ValidRate(0) || !ValidRate(3712.5) {
		t.Error("ValidRate")
	}
}

func TestContractCurrencies(t *testing.T) {
	c := GovContract{OtherValues: map[string]int64{"USD": 500}}
	if c.MainCurrency() != "UGX" || c.EffectiveCurrency("") != "UGX" || c.EffectiveCurrency("usd") != "USD" {
		t.Fatal("main/effective currency")
	}
	if !c.Holds("") || !c.Holds("UGX") || !c.Holds("USD") || c.Holds("EUR") {
		t.Fatal("holds")
	}
	c.Currency = "eur"
	if c.MainCurrency() != "EUR" || !c.Holds("EUR") || c.Holds("UGX") {
		t.Fatal("main currency change")
	}
}

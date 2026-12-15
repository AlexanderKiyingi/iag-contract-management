package controllers

import (
	"testing"

	"github.com/alvor-technologies/iag-contract-management/internal/models"
)

func TestVariationRate(t *testing.T) {
	usd := models.GovContract{Currency: "USD", ExchangeRate: 3700}
	cases := []struct {
		c        models.GovContract
		cur      string
		rate     float64
		wantCur  string
		wantRate float64
	}{
		{usd, "", 0, "USD", 3700},       // main currency, no rate: the contract's
		{usd, "usd", 3650, "USD", 3650}, // its own rate wins
		{usd, "EUR", 0, "EUR", 0},       // another currency with no rate stays unknown
		{usd, "EUR", 4100, "EUR", 4100},
		{usd, "UGX", 99, "UGX", 1}, // the base currency is always 1
		{models.GovContract{}, "", 0, "UGX", 1},
	}
	for _, tc := range cases {
		gotCur, gotRate := variationRate(tc.c, tc.cur, tc.rate)
		if gotCur != tc.wantCur || gotRate != tc.wantRate {
			t.Errorf("variationRate(%s, %q, %v) = %s %v, want %s %v", tc.c.MainCurrency(), tc.cur, tc.rate, gotCur, gotRate, tc.wantCur, tc.wantRate)
		}
	}
}

func TestNormalizeContractRate(t *testing.T) {
	c := models.GovContract{Currency: "UGX", ExchangeRate: 0}
	normalizeContractRate(&c)
	if c.ExchangeRate != 1 {
		t.Fatal("UGX contract rate should be 1")
	}
	c = models.GovContract{Currency: "USD", ExchangeRate: 0}
	normalizeContractRate(&c)
	if c.ExchangeRate != 0 {
		t.Fatal("an unknown USD rate must stay 0, never 1:1")
	}
}

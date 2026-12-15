package models

import (
	"regexp"
	"strings"
)

// BaseCurrency is the currency exchange rates convert into, as in finance.
const BaseCurrency = "UGX"

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// NormalizeCurrency upper-cases and trims a currency code. "" stays "" (use the
// contract's main currency); anything that is not three letters is refused.
func NormalizeCurrency(s string) (string, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" {
		return "", true
	}
	return s, currencyCode.MatchString(s)
}

// ValidRate accepts an exchange rate: units of BaseCurrency per 1 unit of the
// currency. 0 means "not known yet"; negative is refused.
func ValidRate(r float64) bool { return r >= 0 }

// MainCurrency is the contract's own currency; blank rows are the base currency.
func (c GovContract) MainCurrency() string {
	if cur := strings.ToUpper(strings.TrimSpace(c.Currency)); cur != "" {
		return cur
	}
	return BaseCurrency
}

// EffectiveCurrency resolves a child row's currency; "" is the main currency.
func (c GovContract) EffectiveCurrency(cur string) string {
	if cur = strings.ToUpper(strings.TrimSpace(cur)); cur != "" {
		return cur
	}
	return c.MainCurrency()
}

// Holds reports whether the contract carries value in cur: its main currency,
// or one that an approved variation added.
func (c GovContract) Holds(cur string) bool {
	cur = c.EffectiveCurrency(cur)
	if cur == c.MainCurrency() {
		return true
	}
	_, ok := c.OtherValues[cur]
	return ok
}

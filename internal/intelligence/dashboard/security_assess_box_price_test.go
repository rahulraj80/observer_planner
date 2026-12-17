//go:build !sbo_omit_security

package dashboard

import (
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// A review's tokens get a dollar figure only for a keyed (paid) model the machine's price
// table knows; a free model, a model the table does not know, a machine with no table and a
// step that is not the review carry none, so a figure is never made up.
func TestBoxStepRawPricedPricesOnlyAKeyedModelTheTableKnows(t *testing.T) {
	price := func(model string, in, out int64) (float64, bool) {
		if model == "known" {
			return float64(in+out) / 1e6, true
		}
		return 0, false
	}
	mk := func(model string, paid, free bool) dashapi.BoxStepRaw {
		return dashapi.BoxStepRaw{Step: "review", Ran: true, Review: &dashapi.BoxReview{Model: model, Paid: paid, Free: free, PromptTokens: 1000, CompletionTokens: 500}}
	}
	if got := boxStepRawPriced(mk("known", true, false), price).Review.Cost; !got.Paid || !got.Priced || got.USD != 0.0015 {
		t.Errorf("keyed and known: %+v", got)
	}
	if got := boxStepRawPriced(mk("unknown", true, false), price).Review.Cost; !got.Paid || got.Priced || got.USD != 0 {
		t.Errorf("keyed and unknown: %+v", got)
	}
	if got := boxStepRawPriced(mk("known", false, true), price).Review.Cost; !got.Free || got.Paid || got.Priced || got.USD != 0 {
		t.Errorf("free: %+v", got)
	}
	if got := boxStepRawPriced(mk("known", true, false), nil).Review.Cost; got.Priced || got.USD != 0 {
		t.Errorf("no price table: %+v", got)
	}
	noTokens := mk("known", true, false)
	noTokens.Review.PromptTokens, noTokens.Review.CompletionTokens = 0, 0
	if got := boxStepRawPriced(noTokens, price).Review.Cost; got.Priced {
		t.Errorf("a call with no tokens was priced: %+v", got)
	}
	if got := boxStepRawPriced(dashapi.BoxStepRaw{Step: "sast", Ran: true}, price); got.Review != nil {
		t.Errorf("another step grew a review: %+v", got)
	}
}

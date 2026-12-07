package colab

import (
	"math"
	"sort"
	"time"
)

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func parseDateISO(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, false
	}
	return dateOnly(t), true
}

// ComputeRenewalInfo calculates the next expected monthly CU grant date.
func ComputeRenewalInfo(cfg *AccountBilling, today time.Time) *RenewalInfo {
	grant := DefaultMonthlyGrantCU
	if cfg != nil && cfg.MonthlyGrantUnits > 0 {
		grant = cfg.MonthlyGrantUnits
	}
	if cfg == nil || cfg.BillingDay < 1 || cfg.BillingDay > 31 {
		return &RenewalInfo{MonthlyGrantUnits: grant}
	}
	ref := dateOnly(today)
	y, m := ref.Year(), ref.Month()
	day := cfg.BillingDay
	if last := daysInMonth(y, m); day > last {
		day = last
	}
	cand := time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
	if !cand.After(ref) {
		if m == time.December {
			y++
			m = time.January
		} else {
			m++
		}
		day = cfg.BillingDay
		if last := daysInMonth(y, m); day > last {
			day = last
		}
		cand = time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
	}
	daysLeft := int(cand.Sub(ref).Hours() / 24)
	return &RenewalInfo{
		BillingDay:        cfg.BillingDay,
		MonthlyGrantUnits: grant,
		NextRenewalDate:   cand.Format("2006-01-02"),
		DaysUntilRenewal:  daysLeft,
	}
}

func recentMonthlyGrantDates(billingDay int, today time.Time) []time.Time {
	ref := dateOnly(today)
	y, m := ref.Year(), ref.Month()
	var dates []time.Time
	for i := 0; i < 5; i++ {
		day := billingDay
		if last := daysInMonth(y, m); day > last {
			day = last
		}
		cand := time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
		exp := cand.AddDate(0, 0, CUExpiryDays)
		if !cand.After(ref) && !exp.Before(ref) {
			dates = append(dates, cand)
		}
		if m == time.January {
			y--
			m = time.December
		} else {
			m--
		}
	}
	sort.Slice(dates, func(i, j int) bool { return dates[i].After(dates[j]) })
	return dates
}

// ComputeExpiryInfo estimates the soonest-expiring CU batch under Google Colab's
// 90-day FIFO rule (oldest units are consumed first, so remaining balance lives
// in the newest non-expired grant batches).
func ComputeExpiryInfo(cfg *AccountBilling, currentBalance float64, today time.Time) *ExpiryInfo {
	if cfg == nil || currentBalance <= 0.01 {
		return nil
	}
	ref := dateOnly(today)
	monthlyGrant := cfg.MonthlyGrantUnits
	if monthlyGrant <= 0 {
		monthlyGrant = DefaultMonthlyGrantCU
	}

	type rawBatch struct {
		grantedAt time.Time
		expiresAt time.Time
		amount    float64
		source    string
	}
	var recorded []rawBatch
	for _, b := range cfg.GrantBatches {
		if b.Amount <= 0 {
			continue
		}
		gd, ok := parseDateISO(b.Date)
		if !ok {
			continue
		}
		ed := gd.AddDate(0, 0, CUExpiryDays)
		if b.ExpiresAt != "" {
			if parsed, ok := parseDateISO(b.ExpiresAt); ok {
				ed = parsed
			}
		}
		if !ed.Before(ref) {
			src := b.Source
			if src == "" {
				src = "recorded"
			}
			recorded = append(recorded, rawBatch{
				grantedAt: gd,
				expiresAt: ed,
				amount:    b.Amount,
				source:    src,
			})
		}
	}
	sort.Slice(recorded, func(i, j int) bool { return recorded[i].grantedAt.After(recorded[j].grantedAt) })
	recordedTotal := 0.0
	for _, r := range recorded {
		recordedTotal += r.amount
	}

	var batches []rawBatch
	overallSource := "estimated"
	switch {
	case len(recorded) > 0 && recordedTotal >= currentBalance*0.99:
		batches = recorded
		overallSource = "recorded"
	case cfg.BillingDay >= 1 && cfg.BillingDay <= 31:
		batches = append(batches, recorded...)
		for _, gd := range recentMonthlyGrantDates(cfg.BillingDay, ref) {
			dup := false
			for _, existing := range batches {
				diff := math.Abs(existing.grantedAt.Sub(gd).Hours() / 24)
				if diff <= 2 {
					dup = true
					break
				}
			}
			if !dup {
				batches = append(batches, rawBatch{
					grantedAt: gd,
					expiresAt: gd.AddDate(0, 0, CUExpiryDays),
					amount:    monthlyGrant,
					source:    "estimated",
				})
			}
		}
		sort.Slice(batches, func(i, j int) bool { return batches[i].grantedAt.After(batches[j].grantedAt) })
		overallSource = "estimated"
	case len(recorded) > 0:
		batches = recorded
		overallSource = "recorded"
	default:
		return nil
	}
	if len(batches) == 0 {
		return nil
	}

	type allocBatch struct {
		rawBatch
		remaining float64
	}
	rem := currentBalance
	var allocated []allocBatch
	for _, b := range batches {
		if rem <= 0.005 {
			break
		}
		take := math.Min(rem, b.amount)
		allocated = append(allocated, allocBatch{rawBatch: b, remaining: take})
		rem -= take
	}
	if rem > 0.01 && len(allocated) > 0 {
		allocated[len(allocated)-1].remaining += rem
	}
	if len(allocated) == 0 {
		return nil
	}

	sort.Slice(allocated, func(i, j int) bool { return allocated[i].expiresAt.Before(allocated[j].expiresAt) })
	soonest := allocated[0]
	daysLeft := int(soonest.expiresAt.Sub(ref).Hours() / 24)
	if daysLeft < 0 {
		daysLeft = 0
	}

	out := &ExpiryInfo{
		Units:           math.Round(soonest.remaining*100) / 100,
		GrantedAt:       soonest.grantedAt.Format("2006-01-02"),
		ExpiresAt:       soonest.expiresAt.Format("2006-01-02"),
		DaysUntilExpiry: daysLeft,
		Source:          overallSource,
		Batches:         make([]ExpiryBatch, 0, len(allocated)),
	}
	for _, a := range allocated {
		dl := int(a.expiresAt.Sub(ref).Hours() / 24)
		if dl < 0 {
			dl = 0
		}
		out.Batches = append(out.Batches, ExpiryBatch{
			GrantedAt:       a.grantedAt.Format("2006-01-02"),
			ExpiresAt:       a.expiresAt.Format("2006-01-02"),
			DaysUntilExpiry: dl,
			RemainingUnits:  math.Round(a.remaining*100) / 100,
			Source:          a.source,
		})
	}
	return out
}

// ObserveBalance updates billing state when a live CCU balance is fetched,
// automatically recording a grant batch if the balance jumped by >= GrantDetectThresholdCU.
// Returns (detectedDelta, expiryDateISO) when a new grant is detected.
func ObserveBalance(cfg *AccountBilling, currentBalance float64, today time.Time) (float64, string) {
	if cfg == nil {
		return 0, ""
	}
	ref := dateOnly(today)
	var detected float64
	var expISO string

	if cfg.LastSeenBalance != nil {
		delta := math.Round((currentBalance-*cfg.LastSeenBalance)*100) / 100
		if delta >= GrantDetectThresholdCU {
			detected = delta
			if cfg.BillingDaySource != "manual" {
				cfg.BillingDay = ref.Day()
				cfg.BillingDaySource = "auto"
			}
			cfg.LastGrantAt = ref.Format("2006-01-02")
			cfg.LastGrantDelta = delta
			exp := ref.AddDate(0, 0, CUExpiryDays)
			expISO = exp.Format("2006-01-02")
			cfg.GrantBatches = append(cfg.GrantBatches, GrantBatch{
				Date:      ref.Format("2006-01-02"),
				Amount:    delta,
				ExpiresAt: expISO,
				Source:    "auto",
			})
			cutoff := ref.AddDate(0, 0, -(CUExpiryDays + 30))
			kept := make([]GrantBatch, 0, len(cfg.GrantBatches))
			for _, b := range cfg.GrantBatches {
				if gd, ok := parseDateISO(b.Date); ok && !gd.Before(cutoff) {
					kept = append(kept, b)
				}
			}
			cfg.GrantBatches = kept
		}
	}

	rounded := math.Round(currentBalance*100) / 100
	if cfg.LastSeenBalance == nil || math.Abs(rounded-*cfg.LastSeenBalance) >= 0.01 {
		cfg.LastSeenBalance = &rounded
	}
	return detected, expISO
}

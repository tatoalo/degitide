package db

import (
	"math"
	"strings"
	"time"
)

func netPurchase(trade Transaction) (float64, bool) {
	amount := math.Abs(trade.Quantity * trade.Price)
	if math.IsNaN(amount) || math.IsInf(amount, 0) || trade.Price < 0 {
		return 0, false
	}
	switch strings.ToUpper(trade.Type) {
	case "BUY":
		return amount, true
	case "SELL":
		return -amount, true
	}
	return 0, false
}

// addTradePerformance compares securities value with cumulative buys minus sales
// in the same currency. This includes realized and unrealized trading P&L, but
// not cash, dividends, taxes or fees (fees can be in a different currency).
// Transfers have no recorded cost basis and can distort this comparison.
// It is not a deposit balance or a time-weighted return.
func (d *DB) addTradePerformance(accountID string, points []ValuePoint) error {
	backfilled, err := d.GetMeta("transactions_backfilled:" + accountID)
	if err != nil || backfilled == "" || len(points) == 0 {
		return err
	}
	var trades []Transaction
	if err := d.Where("account_id = ?", accountID).
		Select("date, type, quantity, price, currency").Order("date ASC").Find(&trades).Error; err != nil {
		return err
	}
	net := map[string]float64{}
	seen := map[string]bool{}
	next := 0
	for i := range points {
		point := &points[i]
		for next < len(trades) && dayKey(trades[next].Date) <= point.Date {
			trade := trades[next]
			next++
			if amount, ok := netPurchase(trade); ok {
				net[trade.Currency] += amount
				seen[trade.Currency] = true
			}
		}
		// Unknown cost is not zero cost. Keep values unavailable until a
		// currency has saved trades and the full-history import has completed.
		// Base-currency valuations include foreign assets. Native-currency
		// trades cannot supply their historical FX-adjusted cost or proceeds.
		// Missing cost data must not turn into an overstated profit figure.
		canCompare := !point.converted
		if point.baseCurrencyValue {
			for currency := range seen {
				if currency != point.Currency {
					canCompare = false
				}
			}
		}
		if canCompare && seen[point.Currency] {
			invested := net[point.Currency]
			profit := point.Value - invested
			point.NetInvested, point.ProfitLoss = &invested, &profit
		}
	}
	addPeriodReturns(points, trades)
	addAnnualizedReturns(points, trades)
	return nil
}

// Use the full trade ledger through the latest valuation in each currency.
// The first purchase may predate the oldest report on the chart.
func addAnnualizedReturns(points []ValuePoint, trades []Transaction) {
	latest := make(map[string]*ValuePoint)
	for i := range points {
		latest[points[i].Currency] = &points[i]
	}
	flows := make(map[string][]datedFlow)
	for _, trade := range trades {
		p := latest[trade.Currency]
		if p == nil || p.ProfitLoss == nil || dayKey(trade.Date) > p.Date {
			continue
		}
		if amount, ok := netPurchase(trade); ok {
			flows[trade.Currency] = appendFlow(flows[trade.Currency], Day(trade.Date), amount)
		}
	}
	for currency, series := range flows {
		p := latest[currency]
		end, err := time.Parse(time.DateOnly, p.Date)
		if err == nil && p.Value >= 0 {
			// Treat the remaining securities as sold at the ending valuation.
			p.AnnualizedXIRRPct = annualizedXIRR(appendFlow(series, end, -p.Value))
		}
	}
}

type datedFlow struct {
	date   time.Time
	amount float64 // purchases positive, proceeds negative
}

func appendFlow(flows []datedFlow, day time.Time, amount float64) []datedFlow {
	if n := len(flows); n > 0 && flows[n-1].date.Equal(day) {
		amount += flows[n-1].amount
		flows = flows[:n-1]
	}
	if amount != 0 {
		flows = append(flows, datedFlow{day, amount})
	}
	return flows
}

// XIRR is the annual rate that compounds the dated investments to the
// proceeds, using a 365-day year. Avoid extrapolating short histories.
func annualizedXIRR(flows []datedFlow) *float64 {
	const year = 365 * 24 * time.Hour
	last := len(flows) - 1
	if last < 1 || flows[0].amount <= 0 || flows[last].amount >= 0 ||
		flows[last].date.Sub(flows[0].date) < year {
		return nil
	}
	// A sale followed by more purchases can produce multiple mathematical
	// roots. Only accept a rate that keeps invested capital nonnegative at
	// every step. On that domain the closing balance increases with the rate.
	balance := func(rate float64) float64 {
		value := flows[0].amount
		logGrowth := math.Log1p(rate)
		for i := 1; i <= last; i++ {
			years := float64(flows[i].date.Sub(flows[i-1].date)) / float64(year)
			value = value*math.Exp(logGrowth*years) + flows[i].amount
			if value < 0 {
				break
			}
		}
		return value
	}
	lo, hi := -1.0, 1.0
	for balance(hi) < 0 {
		hi *= 2
		if math.IsInf(hi, 1) {
			return nil
		}
	}
	for range 64 {
		mid := lo + (hi-lo)/2
		if mid == lo || mid == hi {
			break
		}
		if balance(mid) < 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	// If a prior sale exhausted the capital, the boundary above may be a
	// discontinuity rather than a solution. Verify the final residual.
	if residual := balance(hi); !isFiniteReturn(residual) || math.Abs(residual) > 1e-8*math.Abs(flows[last].amount) {
		return nil
	}
	pct := hi * 100
	if !isFiniteReturn(pct) {
		return nil
	}
	return &pct
}

func isFiniteReturn(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

// Each chart range ends at the newest point in its currency. Walk backwards
// once, weighting each net purchase by the days after its trade date through
// that endpoint (Modified Dietz). Trades on the opening day are in its value.
func addPeriodReturns(points []ValuePoint, trades []Transaction) {
	type window struct {
		end      time.Time
		profit   *float64
		flowDays float64
	}
	windows := make(map[string]*window)
	next := len(trades) - 1
	for i := len(points) - 1; i >= 0; i-- {
		p := &points[i]
		for next >= 0 && dayKey(trades[next].Date) > p.Date {
			trade := trades[next]
			next--
			if w := windows[trade.Currency]; w != nil {
				amount, _ := netPurchase(trade)
				w.flowDays += amount * w.end.Sub(Day(trade.Date)).Hours() / 24
			}
		}
		date, err := time.Parse(time.DateOnly, p.Date)
		if err != nil {
			continue
		}
		w := windows[p.Currency]
		if w == nil {
			windows[p.Currency] = &window{end: date, profit: p.ProfitLoss}
			continue
		}
		if w.profit == nil || p.ProfitLoss == nil || !date.Before(w.end) {
			continue
		}
		days := w.end.Sub(date).Hours() / 24
		capital := p.Value + w.flowDays/days
		if capital > 0 {
			pct := (*w.profit - *p.ProfitLoss) / capital * 100
			if isFiniteReturn(pct) {
				p.ReturnToLatestPct = &pct
			}
		}
	}
}

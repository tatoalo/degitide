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
	return nil
}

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
			if !math.IsNaN(pct) && !math.IsInf(pct, 0) {
				p.ReturnToLatestPct = &pct
			}
		}
	}
}

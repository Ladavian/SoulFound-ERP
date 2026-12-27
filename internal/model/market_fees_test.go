package model

import "testing"

func TestMarketFeeBoundaryAndTimezone(t *testing.T) {
	fee := MarketExpense{Calc: ExpenseCalcTimed, Rate: 2000, Changes: []FeeChange{{"2026-12-26T00:00", 1000}, {"2026-12-26T15:00", 0}}}
	m := Market{Expenses: []MarketExpense{fee}}
	for _, when := range []string{"2026-12-25T15:59:59Z", "2026-12-25T16:00:00Z", "2026-12-26 14:59:59", "2026-12-26T15:00:00+08:00"} {
		m.Records = append(m.Records, MarketRecord{OccurredAt: when, Kind: RecordSale, Qty: QtyFromInt(1), UnitPrice: MustMoney("100")})
	}
	f := m.FeeReport()
	if f.Fees != MustMoney("40") || f.Fees != m.Totals().ExpenseCost || len(f.Days) != 2 || f.Days[0].Fees != MustMoney("20") {
		t.Fatalf("时区或临界时间错误 %+v", f)
	}
	m.Records[0].OccurredAt = ""
	if ValidateFeeHistory(m.Expenses, nil, m.Records) == nil {
		t.Fatal("缺时间不能结算")
	}
	if ValidateFeeHistory(m.Expenses, []MarketItem{{SoldQty: QtyFromInt(1)}}, nil) == nil {
		t.Fatal("无流水不能分时")
	}
}

package model

import "testing"

func TestMarketProductCostsAndTimedCommission(t *testing.T) {
	m := Market{Items: []MarketItem{{ProductID: 1, AvgCost: MustMoney("10")}, {ProductID: 2, AvgCost: MustMoney("30")}}, Expenses: []MarketExpense{{Calc: ExpenseCalcFixed, Amount: MustMoney("15")}, {Calc: ExpenseCalcTimed, Rate: 2000, Changes: []FeeChange{{Start: "2026-12-26T00:00", Rate: 1000}}}}}
	add := func(id int64, at, kind, method string) {
		m.Records = append(m.Records, MarketRecord{ProductID: id, Kind: kind, OccurredAt: at, Qty: QtyFromInt(1), UnitPrice: MustMoney("100"), AvgCost: m.Items[id-1].AvgCost, Payment: method})
	}
	add(1, "2026-12-25T20:00", RecordSale, PaymentOnline)
	add(2, "2026-12-26T11:00", RecordSale, PaymentOnline)
	add(1, "2026-12-26T16:00", RecordSale, PaymentCash)
	add(2, "2026-12-26T16:01", RecordGift, PaymentOnline)
	add(2, "2026-12-26T16:03", RecordLoss, PaymentOnline)
	p := m.ProductProfits()
	if p.Rows[0].NetProfit() != MustMoney("160") || p.Rows[1].NetProfit() != 0 || p.Contribution-p.Fixed != m.Totals().NetProfit {
		t.Fatalf("单品扣点或成本错误 %+v", p)
	}
	m.Records = nil
	m.Items[0].UnitPrice = MustMoney("100")
	m.Items[0].SoldQty = QtyFromInt(2)
	m.Expenses[1] = MarketExpense{Calc: ExpenseCalcPercent, Rate: 1000}
	p = m.ProductProfits()
	if p.Contribution != MustMoney("160") || p.Contribution-p.Fixed != m.Totals().NetProfit {
		t.Fatal("无逐笔流水的历史活动口径错误")
	}
}

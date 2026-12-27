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

func TestMarketSummaryCostGroups(t *testing.T) {
	M, Q := MustMoney, QtyFromInt
	m := Market{Items: []MarketItem{
		{ProductID: 1, CostPrice: M("45.1234"), UnitPrice: M("100"), SoldQty: Q(2), TastingQty: Q(1), GiftQty: Q(1)},
		{ProductID: 2, CostPrice: M("7"), UnitPrice: M("60"), SoldQty: Q(1), LossQty: Q(2)},
	}, Expenses: []MarketExpense{{Calc: ExpenseCalcPercent, Rate: 1000}, {Calc: ExpenseCalcFixed, Amount: M("35")}}}
	for _, live := range []bool{false, true} {
		if live {
			for _, it := range m.Items {
				for kind, qty := range map[string]Qty{RecordSale: it.SoldQty, RecordTasting: it.TastingQty, RecordGift: it.GiftQty, RecordLoss: it.LossQty} {
					if qty > 0 {
						m.Records = append(m.Records, MarketRecord{ProductID: it.ProductID, Kind: kind, Qty: qty, UnitPrice: it.UnitPrice, CostPrice: it.CostPrice, Payment: PaymentOnline})
					}
				}
			}
		}
		p := m.ProductProfits()
		v := p.Total
		if v.SoldQty != Q(3) || v.TastingQty != Q(1) || v.GiftQty != Q(1) || v.LossQty != Q(2) || v.OutQty() != Q(7) || v.SoldCost != M("97.2468") || v.SampleCost != M("45.1234") || v.GiftCost != M("45.1234") || v.DamageCost != M("14") || v.Consumption() != M("201.4936") || v.Fees != M("26") || p.Fixed != M("35") || v.NetProfit()-p.Fixed != M("-2.4936") || v.NetProfit()-p.Fixed != m.Totals().NetProfit {
			t.Fatalf("逐笔 %v, 产品合计 %+v", live, v)
		}
	}
}

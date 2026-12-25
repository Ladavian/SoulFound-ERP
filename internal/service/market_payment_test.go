package service

import (
	"context"
	"testing"

	"icewine-erp/internal/model"
)

// TestCashSaleExcludedFromFeeBase 现金收款不扣点：按销售额扣点的基数只含线上收款。
//
// 用户现场：有的订单是现金（没走线上账号），没有扣点费用。
// 一笔销售记了 Payment=cash 后，按销售额扣点的费用只按线上那部分算，
// 净利润才是准确的。
func TestCashSaleExcludedFromFeeBase(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	admin := adminUser(t, svc)

	pid, err := svc.Store.CreateProduct(ctx, &model.Product{
		SKU: "CASH-001", Name: "现金收款测试", Unit: "瓶",
		SalePrice: model.MustMoney("100"), IsActive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdjustStock(ctx, AdjustInput{
		ProductID: pid, Qty: model.MustQty("20"), UnitCost: model.MustMoney("40"),
		Reason: model.ReasonOpening, OccurredOn: "2026-12-01",
	}, admin); err != nil {
		t.Fatal(err)
	}

	marketID, err := svc.SaveMarket(ctx, MarketInput{
		Name: "现金扣点测试市集", StartDate: "2026-12-26", EndDate: "2026-12-26",
	}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddMarketProduct(ctx, marketID, pid, admin); err != nil {
		t.Fatal(err)
	}

	// 线上收款 10 瓶 × 100 = 1000
	if _, err := svc.AddMarketRecord(ctx, marketID, MarketRecordInput{
		ProductID: pid, Kind: model.RecordSale, Qty: model.MustQty("10"),
	}, admin); err != nil {
		t.Fatal(err)
	}
	// 现金收款 5 瓶 × 100 = 500（不扣点）
	if _, err := svc.AddMarketRecord(ctx, marketID, MarketRecordInput{
		ProductID: pid, Kind: model.RecordSale, Qty: model.MustQty("5"),
		Payment: model.PaymentCash,
	}, admin); err != nil {
		t.Fatal(err)
	}

	// 主办方按销售额扣点 5%
	if err := svc.SaveMarketExpenses(ctx, marketID, []model.MarketExpense{
		{Category: model.ExpenseOther, Calc: model.ExpenseCalcPercent, Rate: 500, Note: "主办方抽成 5%"},
	}, admin); err != nil {
		t.Fatal(err)
	}

	m, err := svc.Store.MarketByID(ctx, marketID)
	if err != nil {
		t.Fatal(err)
	}
	totals := m.Totals()

	if totals.Revenue != model.MustMoney("1500") {
		t.Errorf("销售额应为 1500（线上 1000 + 现金 500），实际 %s", totals.Revenue)
	}
	if totals.FeeBase != model.MustMoney("1000") {
		t.Errorf("扣点基数应只含线上收款 1000，实际 %s", totals.FeeBase)
	}
	if totals.CashRevenue() != model.MustMoney("500") {
		t.Errorf("现金收款应为 500，实际 %s", totals.CashRevenue())
	}
	// 扣点 = 1000 × 5% = 50（不是 1500×5%=75）
	if totals.ExpenseCost != model.MustMoney("50") {
		t.Errorf("扣点费用应只按线上 1000×5%% = 50，实际 %s", totals.ExpenseCost)
	}
	// 净利润 = 1500 − 600 成本 − 50 费用 = 850
	if totals.NetProfit != model.MustMoney("850") {
		t.Errorf("净利润应为 850，实际 %s", totals.NetProfit)
	}

	// 页面上「本场实际」用的 ExpenseActual 也要按线上基数
	for _, e := range m.Expenses {
		if e.IsPercent() {
			if got := m.ExpenseActual(e); got != model.MustMoney("50") {
				t.Errorf("本场实际应为 50（线上基数），实际 %s", got)
			}
		}
	}

	// 收款方式要落库
	recs, _ := svc.Store.MarketRecords(ctx, marketID, 0)
	var cash, online int
	for _, r := range recs {
		if r.Kind != model.RecordSale {
			continue
		}
		if r.Payment == model.PaymentCash {
			cash++
		} else if r.Payment == model.PaymentOnline {
			online++
		}
	}
	if cash != 1 || online != 1 {
		t.Errorf("收款方式应落库：现金 1 笔、线上 1 笔，实际 cash=%d online=%d", cash, online)
	}
}

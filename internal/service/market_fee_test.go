package service

import (
	"bytes"
	"github.com/xuri/excelize/v2"
	"icewine-erp/internal/model"
	"testing"
)

func TestRetroactiveMarketFees(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	u := adminUser(t, svc)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	M, Q := model.MustMoney, model.QtyFromInt
	pid, err := svc.Store.CreateProduct(ctx, &model.Product{SKU: "DAY001", Name: "冰酒", IsActive: true, Unit: "瓶", SalePrice: M("100")})
	must(err)
	must(svc.AdjustStock(ctx, AdjustInput{ProductID: pid, Qty: Q(20), UnitCost: M("40"), Reason: model.ReasonOpening, OccurredOn: "2026-12-01"}, u))
	id, err := svc.SaveMarket(ctx, MarketInput{Name: "周末市集", StartDate: "2026-12-25", EndDate: "2026-12-26"}, u)
	must(err)
	_, err = svc.AddMarketProduct(ctx, id, pid, u)
	must(err)
	read := func() *model.Market { m, err := svc.Store.MarketByID(ctx, id); must(err); return m }
	stock := func(want int64) {
		t.Helper()
		p, err := svc.Store.ProductByID(ctx, pid)
		must(err)
		if p.StockQty != Q(want) {
			t.Fatalf("库存 %s 期望 %d", p.StockQty, want)
		}
	}
	add := func(n int64, at, pay, channel string) int64 {
		rid, err := svc.AddMarketRecord(ctx, id, MarketRecordInput{ProductID: pid, Qty: Q(n), Kind: model.RecordSale, Payment: pay, OccurredAt: at, Channel: channel}, u)
		must(err)
		return rid
	}
	first := add(3, "2026-12-25T23:59", "online", "summary")
	second := add(2, "2026-12-26T00:00", "online", "manual")
	add(1, "2026-12-26T10:00", "cash", "manual")
	add(1, "2026-12-26T15:00", "online", "manual")
	fixed := model.MarketExpense{Category: "booth", Amount: M("30")}
	fee := model.MarketExpense{Category: "other", Calc: "percent", Rate: 2000}
	save := func() error { return svc.SaveMarketExpenses(ctx, id, []model.MarketExpense{fixed, fee}, u) }
	must(save())
	before := read()
	if before.ExpenseTotal != M("150") {
		t.Fatalf("原扣点 %s", before.ExpenseTotal)
	}
	fee.Calc = "timed"
	fee.Changes = []model.FeeChange{{Start: "2026-12-26T15:00", Rate: 0}, {Start: "2026-12-26T00:00", Rate: 1000}}
	must(save())
	stock(20)
	m := read()
	f := m.FeeReport()
	if m.ExpenseTotal != M("110") || m.Totals().ExpenseCost != M("110") || f.Fees != M("80") || f.Due != M("520") || len(f.Days) != 2 || f.Days[0].Fees != M("60") || f.Days[1].Fees != M("20") || len(m.Records) != 4 {
		t.Fatalf("分日计算 %+v %+v", f, m.Totals())
	}
	if svc.SaveMarketExpensesVersion(ctx, id, nil, u, model.FeeVersion(before.Expenses)) == nil {
		t.Fatal("旧页面覆盖新费用")
	}
	bad := fee
	bad.Changes = []model.FeeChange{fee.Changes[0], fee.Changes[0]}
	if svc.SaveMarketExpenses(ctx, id, []model.MarketExpense{bad}, u) == nil || read().ExpenseTotal != M("110") {
		t.Fatal("重复时间未被拦截")
	}
	data, _, err := svc.ExportMarketDetail(ctx, id)
	must(err)
	book, err := excelize.OpenReader(bytes.NewReader(data))
	must(err)
	defer book.Close()
	for _, c := range []struct{ sheet, cell, want string }{{"每日结算", "F2", "60"}, {"每日结算", "G3", "280"}, {"扣点明细", "D4", "0%"}} {
		v, err := book.GetCellValue(c.sheet, c.cell, excelize.Options{RawCellValue: true})
		must(err)
		if v != c.want {
			t.Errorf("%s %s=%q", c.sheet, c.cell, v)
		}
	}
	must(svc.SettleMarket(ctx, id, u))
	stock(13)
	if save() == nil {
		t.Fatal("结算后费用未锁定")
	}
	must(svc.UnsettleMarket(ctx, id, u))
	rec, err := svc.Store.MarketRecordByID(ctx, first)
	must(err)
	split := func() error { return svc.CorrectSale(ctx, id, first, rec.Revision(), "2026-12-26T11:00", Q(1), 0, u) }
	must(split())
	if split() == nil {
		t.Fatal("重复拆分")
	}
	m = read()
	if m.Revenue != M("700") || m.SoldQty() != Q(7) || m.ExpenseTotal != M("100") {
		t.Fatalf("拆分后 %+v", m.Totals())
	}
	rec, err = svc.Store.MarketRecordByID(ctx, second)
	must(err)
	refund := func() error { return svc.CorrectSale(ctx, id, second, rec.Revision(), "", 0, M("50"), u) }
	must(refund())
	if refund() == nil {
		t.Fatal("重复退款")
	}
	must(svc.SettleMarket(ctx, id, u))
	stock(13)
	m = read()
	if m.ExpenseTotal != M("95") || m.Revenue != M("650") || m.NetProfit != M("275") {
		t.Fatalf("重新结算 %+v", m.Totals())
	}
}

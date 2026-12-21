package service

import (
	"context"
	"testing"

	"icewine-erp/internal/model"
)

// TestGroupOrderSystemStock 团单可选「本系统仓库」，出货扣库存、退回回滚。
//
// 原来团单一律"大仓发货、不动库存"；用户有时要从自己仓库出货，
// 需要扣减系统库存。现在：
//
//	stock_source=transit（默认）→ 不动库存
//	stock_source=system          → 状态变成「已出货」时扣，退回时回滚
func TestGroupOrderSystemStock(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	admin := adminUser(t, svc)

	pid, err := svc.Store.CreateProduct(ctx, &model.Product{
		SKU: "GO-P1", Name: "团单测试品", Unit: "瓶", IsActive: true, IsWine: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdjustStock(ctx, AdjustInput{
		ProductID: pid, Qty: model.MustQty("100"), Reason: model.ReasonOpening,
		OccurredOn: "2026-12-01", Note: "期初",
	}, admin); err != nil {
		t.Fatal(err)
	}
	stock := func() float64 {
		p, err := svc.Store.ProductByID(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		return p.StockQty.Float()
	}
	if stock() != 100 {
		t.Fatalf("期初应为 100，实际 %.2f", stock())
	}

	// 本系统仓库：出货时扣
	id, err := svc.SaveGroupOrder(ctx, 0, GroupOrderInput{
		CustomerName: "测试客户", StockSource: model.GroupStockSystem,
		Items: []GroupItemInput{{
			ProductID: &pid, ProductName: "团单测试品",
			Qty: model.MustQty("10"), UnitPrice: model.MustMoney("100"),
		}},
	}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if stock() != 100 {
		t.Errorf("草稿状态不该动库存，实际 %.2f", stock())
	}
	// 已确认也不动（出货才动）
	if err := svc.SetGroupOrderStatus(ctx, id, model.GroupConfirmed, admin); err != nil {
		t.Fatal(err)
	}
	if stock() != 100 {
		t.Errorf("已确认不该动库存，实际 %.2f", stock())
	}
	// 已出货 → 扣 10
	if err := svc.SetGroupOrderStatus(ctx, id, model.GroupShipped, admin); err != nil {
		t.Fatal(err)
	}
	if got := stock(); got != 90 {
		t.Errorf("已出货应扣 10（100→90），实际 %.2f", got)
	}
	// 退回已确认 → 回滚
	if err := svc.SetGroupOrderStatus(ctx, id, model.GroupConfirmed, admin); err != nil {
		t.Fatal(err)
	}
	if got := stock(); got != 100 {
		t.Errorf("退回已确认应回滚到 100，实际 %.2f", got)
	}

	// 大仓来源：到已出货也不动库存
	id2, err := svc.SaveGroupOrder(ctx, 0, GroupOrderInput{
		CustomerName: "大仓客户", StockSource: model.GroupStockTransit,
		Items: []GroupItemInput{{
			ProductID: &pid, ProductName: "团单测试品",
			Qty: model.MustQty("5"), UnitPrice: model.MustMoney("100"),
		}},
	}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetGroupOrderStatus(ctx, id2, model.GroupShipped, admin); err != nil {
		t.Fatal(err)
	}
	if got := stock(); got != 100 {
		t.Errorf("大仓来源不该动库存，实际 %.2f", got)
	}

	// 草稿直接改成「已完成」也要扣（用户实测：跳过"已出货"导致不扣）
	id3, err := svc.SaveGroupOrder(ctx, 0, GroupOrderInput{
		CustomerName: "直完成客户", StockSource: model.GroupStockSystem,
		Items: []GroupItemInput{{
			ProductID: &pid, ProductName: "团单测试品",
			Qty: model.MustQty("7"), UnitPrice: model.MustMoney("100"),
		}},
	}, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetGroupOrderStatus(ctx, id3, model.GroupDone, admin); err != nil {
		t.Fatal(err)
	}
	if got := stock(); got != 93 {
		t.Errorf("草稿→已完成应扣 7（100→93），实际 %.2f", got)
	}
	// 改成已取消 → 回滚
	if err := svc.SetGroupOrderStatus(ctx, id3, model.GroupCancelled, admin); err != nil {
		t.Fatal(err)
	}
	if got := stock(); got != 100 {
		t.Errorf("改成已取消应回滚到 100，实际 %.2f", got)
	}
}

// TestDashboardIncludesSystemStockGroupOrders 看板只把"动用本系统库存"的团单计入。
//
// 用户要求：跟本系统库存相关的，都要算销售和利润。
// 所以团单里只有 stock_source=system 的进首页的销售额/净利润，
// 大仓发货的不进。
func TestDashboardIncludesSystemStockGroupOrders(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	admin := adminUser(t, svc)

	pid, err := svc.Store.CreateProduct(ctx, &model.Product{
		SKU: "DS-P1", Name: "看板测试品", Unit: "瓶", IsActive: true, IsWine: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AdjustStock(ctx, AdjustInput{
		ProductID: pid, Qty: model.MustQty("100"), Reason: model.ReasonOpening,
		OccurredOn: "2026-12-01",
	}, admin); err != nil {
		t.Fatal(err)
	}

	today := todayDate()
	mk := func(name, source string, qty, unitCost string, price string) int64 {
		id, err := svc.SaveGroupOrder(ctx, 0, GroupOrderInput{
			CustomerName: name, OrderDate: today.Format("2006-01-02"), StockSource: source,
			Items: []GroupItemInput{{
				ProductID: &pid, ProductName: "看板测试品",
				Qty: model.MustQty(qty), UnitPrice: model.MustMoney(price),
				UnitCost: model.MustMoney(unitCost),
			}},
		}, admin)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// 本系统仓库：10 件 × 100 = 1000，成本 60/件 → 毛利 400
	_ = mk("系统仓客户", model.GroupStockSystem, "10", "60", "100")
	// 大仓：5 件 × 100 = 500 → 不进看板
	_ = mk("大仓客户", model.GroupStockTransit, "5", "60", "100")

	d, err := svc.Dashboard(ctx, 12)
	if err != nil {
		t.Fatal(err)
	}
	if d.Stats.MonthGroupAmount != model.MustMoney("1000") {
		t.Errorf("看板团单销售额应只含本系统仓库的 1000，实际 %s", d.Stats.MonthGroupAmount)
	}
	if d.Stats.MonthGroupProfit != model.MustMoney("400") {
		t.Errorf("看板团单利润应为 400（1000−600），实际 %s", d.Stats.MonthGroupProfit)
	}
	// 本月销售额/净利润（全渠道）应包含它
	if got := d.Stats.TotalRevenue(true); got != model.MustMoney("1000") {
		t.Errorf("本月销售额应含团单 1000，实际 %s", got)
	}
	if got := d.Stats.TotalProfitMonthly(); got != model.MustMoney("400") {
		t.Errorf("本月净利润应含团单利润 400，实际 %s", got)
	}
}

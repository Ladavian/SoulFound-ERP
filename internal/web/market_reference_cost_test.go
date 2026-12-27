package web

import (
	"net/url"
	"strings"
	"testing"

	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
	"icewine-erp/internal/store"
)

func TestMarketReferenceCost(t *testing.T) {
	h, s, cfg := testApp(t)
	ctx := t.Context()
	admin := mustUser(t, s, "admin")
	c := doLogin(t, h, cfg, "admin", "admin123")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	M, Q := model.MustMoney, model.QtyFromInt
	pid, err := s.Store.CreateProduct(ctx, &model.Product{SKU: "REF123", Name: "参考价测试", Unit: "瓶", IsActive: true, SalePrice: M("359"), CostPrice: M("88.1234"), EcCost: M("155")})
	must(err)
	must(s.AdjustStock(ctx, service.AdjustInput{ProductID: pid, Qty: Q(20), UnitCost: M("40"), Reason: model.ReasonOpening, OccurredOn: "2026-12-01"}, admin))
	mid, err := s.SaveMarket(ctx, service.MarketInput{Name: "成本核对", StartDate: "2026-12-25", EndDate: "2026-12-27"}, admin)
	must(err)
	path := "/markets/" + itoa(mid)
	must(s.SetMarketStatus(ctx, mid, model.MarketOngoing, admin))
	checkPage := func(page, mark string) {
		t.Helper()
		code, body := get(t, h, page, c)
		if code != 200 || !strings.Contains(body, mark) {
			t.Errorf("%s %d 未找到 %s", page, code, mark)
		}
	}
	checkPage(path+"/pos", "88.1234")
	iid, err := s.AddMarketProduct(ctx, mid, pid, admin)
	must(err)
	_, err = s.ScanMarket(ctx, mid, "REF123", "sale", "online", "ref-scan", 0, admin)
	must(err)
	for _, kind := range []string{model.RecordTasting, model.RecordGift, model.RecordLoss} {
		_, err = s.AddMarketRecord(ctx, mid, service.MarketRecordInput{ProductID: pid, Kind: kind, Qty: Q(1)}, admin)
		must(err)
	}
	product := func() *model.Product { p, e := s.Store.ProductByID(ctx, pid); must(e); return p }
	check := func(price string, locked bool) {
		t.Helper()
		m, e := s.Store.MarketByID(ctx, mid)
		must(e)
		cost := M(price)
		if len(m.Records) != 4 || m.Items[0].CostBasis() != cost || m.Items[0].HasSnapshot() != locked {
			t.Fatalf("明细不一致 %+v", m.Items)
		}
		for _, r := range m.Records {
			if r.CostBasis() != cost || r.HasSnapshot() != locked {
				t.Fatal(r)
			}
		}
		want := M("359") - 4*cost
		if m.NetProfit != want || m.Totals().NetProfit != want || m.ProductProfits().Rows[0].NetProfit() != want {
			t.Fatalf("预期 %v 得到 %+v / %v", want, m.Totals(), m.NetProfit)
		}
		list, e := s.Store.ListMarkets(ctx, store.MarketFilter{})
		must(e)
		for _, v := range list {
			if v.ID == mid && v.Totals().NetProfit != want {
				t.Fatal("列表成本不一致")
			}
		}
	}
	check("88.1234", false)
	checkPage(path, "88.1234")
	checkPage(path+"/pos", "88.1234")
	set := func(price string) { p := product(); p.CostPrice = M(price); must(s.Store.UpdateProduct(ctx, p)) }
	set("75.1234")
	check("75.1234", false)
	must(s.SettleMarket(ctx, mid, admin))
	set("60")
	check("75.1234", true)
	checkPage(path, "按参考价校正")
	if s.CorrectMarketCost(ctx, mid, iid, M("75.1234"), M("65"), admin) == nil {
		t.Fatal("陈旧价格不应通过")
	}
	post(t, h, path+"/reference-cost", url.Values{"item_id": {itoa(iid)}, "previous": {"75.1234"}, "reference": {"60"}}, c)
	check("60", true)
	p := product()
	if p.StockQty != Q(16) || p.AvgCost != M("40") || p.StockValue != M("640") || p.EcCost != M("155") {
		t.Fatal("库存或电商成本受影响", p)
	}
	set("0")
	must(s.UnsettleMarket(ctx, mid, admin))
	check("40", false)
	checkPage(path, "暂用库存均价")
	if product().StockQty != Q(20) {
		t.Fatal("撤销库存不一致")
	}
}

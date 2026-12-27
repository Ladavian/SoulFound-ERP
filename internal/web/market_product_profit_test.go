package web

import (
	"bytes"
	"github.com/xuri/excelize/v2"
	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
	"net/url"
	"strings"
	"testing"
)

func TestMarketCustomPriceAndProfit(t *testing.T) {
	h, s, cfg := testApp(t)
	ctx := t.Context()
	admin := mustUser(t, s, "admin")
	c := doLogin(t, h, cfg, "admin", "admin123")
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	M, Q := model.MustMoney, model.QtyFromInt
	pid, err := s.Store.CreateProduct(ctx, &model.Product{SKU: "PRICE123", Name: "报价测试", IsActive: true, SalePrice: M("359"), Unit: "瓶"})
	must(err)
	stock := func(n int64, price string) {
		must(s.AdjustStock(ctx, service.AdjustInput{ProductID: pid, Qty: Q(n), UnitCost: M(price), Reason: model.ReasonOpening, OccurredOn: "2026-12-01"}, admin))
	}
	stock(20, "40")
	mid, err := s.SaveMarket(ctx, service.MarketInput{Name: "单品自定售价", StartDate: "2026-12-25", EndDate: "2026-12-27"}, admin)
	must(err)
	path := "/markets/" + itoa(mid)
	read := func() *model.Market { m, e := s.Store.MarketByID(ctx, mid); must(e); return m }
	postHTMX(t, h, path+"/items", url.Values{"product_id": {itoa(pid)}, "unit_price": {"260"}}, c)
	if len(read().Items) != 1 || read().Items[0].UnitPrice != M("260") {
		t.Fatal("自定义售价未生效")
	}
	must(s.SetMarketStatus(ctx, mid, model.MarketOngoing, admin))
	sale := func(price, payment, save string) {
		t.Helper()
		_, body := postHTMX(t, h, path+"/records", url.Values{"kind": {"sale"}, "product_id": {itoa(pid)}, "qty": {"1"}, "unit_price": {price}, "payment": {payment}, "save_price": {save}}, c)
		if !strings.Contains(body, "已记录") {
			t.Fatal(firstChars(body, 400))
		}
	}
	sale("", "online", "")
	sale("210", "cash", "")
	if read().Items[0].UnitPrice != M("260") {
		t.Fatal("临时单价污染本场价格")
	}
	sale("180", "online", "1")
	rec, err := s.ScanMarket(ctx, mid, "PRICE123", "sale", "online", "check-price", 0, admin)
	must(err)
	r, err := s.Store.MarketRecordByID(ctx, rec.ID)
	must(err)
	if r == nil || r.UnitPrice != M("180") {
		t.Fatal("扫码未使用本场价格")
	}
	_, body := postHTMX(t, h, path+"/records/"+itoa(r.ID)+"/correct", url.Values{"revision": {r.Revision()}, "unit_price": {"160"}}, c)
	if !strings.Contains(body, "已调整原流水") {
		t.Fatal("无法更正原单")
	}
	if s.CorrectSalePrice(ctx, mid, r.ID, r.Revision(), M("200"), admin) == nil {
		t.Fatal("过期更正")
	}
	_, err = s.AddMarketRecord(ctx, mid, service.MarketRecordInput{ProductID: pid, Kind: model.RecordTasting, Qty: Q(1)}, admin)
	must(err)
	must(s.SaveMarketExpenses(ctx, mid, []model.MarketExpense{{Category: "booth", Calc: "percent", Rate: 1000}, {Category: "other", Amount: M("50")}}, admin))
	check := func(locked bool) {
		t.Helper()
		m := read()
		ps := m.ProductProfits()
		p := ps.Rows[0]
		if p.HasSnapshot() != locked || p.CostBasis() != M("40") || p.Revenue() != M("810") || p.Cogs() != M("160") || p.GrossProfit() != M("650") || p.Fees != M("60") || p.NetProfit() != M("550") || ps.Contribution-ps.Fixed != m.Totals().NetProfit || m.Totals().NetProfit != M("500") {
			t.Fatalf("%+v %+v", p, m.Totals())
		}
		for _, page := range []string{path, path + "/pos"} {
			code, body := get(t, h, page, c)
			for _, mark := range []string{"单位成本", "单品利润", "550.00", "810.00", "40.00"} {
				if code != 200 || !strings.Contains(body, mark) {
					t.Errorf("%s %d 缺少 %s", page, code, mark)
				}
			}
			if page == path {
				for _, label := range []string{"产品明细 · 1 款", "销售成本 ¥160.00", "试饮成本 ¥40.00", "销售平台成本<b>¥60.00", "其他成本<b>¥50.00", "总成本 <b>¥310.00", "单品利润合计 <b>¥550.00", "本场净利润 <b>¥500.00", "线上应结 <b>¥540.00"} {
					if !strings.Contains(body, label) {
						t.Errorf("结算状态 %v，详情缺少 %s", locked, label)
					}
				}
			}
			checkControls(t, page, body)
		}
	}
	check(false)
	must(s.SettleMarket(ctx, mid, admin))
	stock(10, "100")
	check(true)
	r, err = s.Store.MarketRecordByID(ctx, rec.ID)
	must(err)
	if s.CorrectSalePrice(ctx, mid, r.ID, r.Revision(), M("999"), admin) == nil {
		t.Fatal("结算后仍可改价")
	}
	data, _, err := s.ExportMarketDetail(ctx, mid)
	must(err)
	f, err := excelize.OpenReader(bytes.NewReader(data))
	must(err)
	defer f.Close()
	for k, want := range map[string]string{"K2": "810", "L2": "40", "P2": "550", "R2": "60", "A3": "合计", "K3": "810", "M3": "160", "N3": "40", "P3": "550", "R3": "60", "X3": "200", "Y3": "5"} {
		got, e := f.GetCellValue("产品销售明细", k, excelize.Options{RawCellValue: true})
		must(e)
		if got != want {
			t.Errorf("%s %s !=%s", k, got, want)
		}
	}
	_, err = s.CreateUser(ctx, "staffprice", "staff123", "店员", model.RoleStaff, nil, admin)
	must(err)
	sc := doLogin(t, h, cfg, "staffprice", "staff123")
	for _, p := range []string{path, path + "/pos"} {
		_, b := get(t, h, p, sc)
		if strings.Contains(b, "单品利润") || strings.Contains(b, "单位成本") {
			t.Error("成本权限泄漏")
		}
	}
}

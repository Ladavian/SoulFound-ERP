package web

import (
	"bytes"
	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
	"icewine-erp/internal/store"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImportNumericColumns(t *testing.T) {
	sh := importSheet{Headers: []string{"SKU", "金额", "日期", "订单号"}}
	row := []string{"46304", "45000.50", "46304.6574074", "3.73983898797674368E+17"}
	for k, want := range map[string]string{"SKU": "46304", "金额": "45000.50", "日期": "2026-10-09 15:46:40", "订单号": "373983898797674368"} {
		if got := sh.cell(row, k); got != want {
			t.Errorf("%s got %s want %s", k, got, want)
		}
	}
}

func TestImportDailyStock(t *testing.T) {
	h, svc, cfg := testApp(t)
	ctx := t.Context()
	cookie := doLogin(t, h, cfg, "admin", "admin123")
	send := func(kind, data string) string {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		f, err := m.CreateFormFile("file", "test.csv")
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(data))
		m.Close()
		req := httptest.NewRequest("POST", "/import/"+kind, &body)
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != 200 {
			t.Fatal(rr.Code)
		}
		return rr.Body.String()
	}
	send("products", "产品编码,产品名称,参考成本,售价,单位\nBTEST,测试,55,130,盒")
	send("products", "产品编码,产品名称\nBTEST,改名")
	lookup := func() *model.Product {
		p, e := svc.Store.ProductBySKU(ctx, "BTEST")
		if e != nil || p == nil {
			t.Fatal("missing product", e)
		}
		return p
	}
	if p := lookup(); p.CostPrice != model.MustMoney("55") || p.SalePrice != model.MustMoney("130") || p.Unit != "盒" {
		t.Error("empty fields overwritten")
	}
	data := "日期,供应商,产品编码,数量,单价,运费,关税\n46304,TEST,BTEST,5,,10,5\n46304,TEST,BTEST,5,0,10,5"
	send("purchases", data)
	if !strings.Contains(send("purchases", data), "重复") {
		t.Error("missing duplicate warning")
	}
	ps, err := svc.Store.ListPurchases(ctx, store.PurchaseFilter{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range ps {
		if p.Notes == "由表格导入" {
			n++
			if p.GoodsAmount != model.MustMoney("275") || p.ShippingCost != model.MustMoney("10") || p.TariffCost != model.MustMoney("5") {
				t.Errorf("wrong purchase totals %+v", p)
			}
		}
	}
	if n != 1 || lookup().StockQty != model.QtyFromInt(10) {
		t.Errorf("orders %d stock %v", n, lookup().StockQty)
	}
	out := "日期,产品编码,市集名称,类型,数量\n2026/10/10,BTEST,同名活动,调拨,2"
	send("outbound", out)
	send("outbound", out)
	if p := lookup(); p.StockQty != model.QtyFromInt(8) {
		t.Errorf("stock %v", p.StockQty)
	}
	_, err = svc.ImportOutbound(ctx, []service.OutboundImportRow{{SKU: "BTEST", Market: "同名活动", Kind: "销售", Qty: "1", Date: "2026-10-11"}, {SKU: "BTEST", Market: "同名活动", Kind: "销售", Qty: "1", Date: "2026-10-18"}}, mustUser(t, svc, "admin"))
	if err != nil {
		t.Fatal(err)
	}
	ms, err := svc.Store.ListMarkets(ctx, store.MarketFilter{Keyword: "同名活动"})
	if err != nil || len(ms) != 2 {
		t.Errorf("markets %d %v", len(ms), err)
	}
}

func TestMonthFormats(t *testing.T) {
	for _, v := range []string{"2026-09-10", "2026/9/4", "20260901", "2026年9月"} {
		if got := periodFromTime(v); got != "202609" {
			t.Errorf("%s => %s", v, got)
		}
	}
}

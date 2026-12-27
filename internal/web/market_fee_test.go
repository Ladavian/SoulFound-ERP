package web

import (
	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
	"icewine-erp/internal/store"
	"net/url"
	"strings"
	"testing"
)

func TestMarketChangeRateForm(t *testing.T) {
	h, svc, cfg := testApp(t)
	ctx := t.Context()
	c := doLogin(t, h, cfg, "admin", "admin123")
	u := mustUser(t, svc, "admin")
	id, err := svc.SaveMarket(ctx, service.MarketInput{Name: "费率表单", StartDate: "2026-12-25", EndDate: "2026-12-26"}, u)
	if err != nil {
		t.Fatal(err)
	}
	path := "/markets/" + itoa(id)
	products, err := svc.Store.ListProducts(ctx, store.ProductFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []string{"2026-12-25T20:00", "2026-12-26T09:00"} {
		code, body := postHTMX(t, h, path+"/records", url.Values{"product_id": {itoa(products[0].ID)}, "unit_price": {"100"}, "qty": {"1"}, "kind": {"sale"}, "occurred_at": {at}}, c)
		if code != 200 || !strings.Contains(body, "已记录") {
			t.Fatalf("%d %s", code, firstChars(body, 160))
		}
	}
	form := url.Values{"category": {"booth", "meal", "other"}, "fee_key": {"new1", "new3", "new4"}, "calc": {"timed", "fixed", "percent"}, "amount": {"", "10", ""}, "note": {"摊位", "餐饮", "手续费"}, "rate": {"20", "", "1"}, "start_new1": {"2026-12-26T00:00"}, "pct_new1": {"10"}, "fee_version": {"empty"}}
	code, body := postHTMX(t, h, path+"/expenses", form, c)
	if code != 200 || !strings.Contains(body, "每日结算明细") {
		t.Fatalf("保存失败 %d %s", code, firstChars(body, 200))
	}
	m, err := svc.Store.MarketByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.ExpenseTotal != model.MustMoney("42") || m.FeeReport().Due != model.MustMoney("168") {
		t.Fatalf("%+v", m.FeeReport())
	}
	for _, mark := range []string{"name=\"start_0\"", "value=\"2026-12-26T00:00\"", "name=\"pct_0\"", "data-mode=\"timed\"", model.FeeVersion(m.Expenses)} {
		if !strings.Contains(body, mark) {
			t.Error("未回填", mark)
		}
	}
	_, body = postHTMX(t, h, path+"/expenses", form, c)
	if !strings.Contains(body, "其他页面") {
		t.Error("旧页面未报错")
	}
	form.Set("fee_version", model.FeeVersion(m.Expenses))
	for _, v := range []string{"", "-1", "100.01", "1.222", "NaN"} {
		form.Set("pct_new1", v)
		_, body = postHTMX(t, h, path+"/expenses", form, c)
		if !strings.Contains(body, "不正确") {
			t.Errorf("无效扣点 %s 未报告", v)
		}
	}
	for _, p := range []string{path, path + "/pos?history=all"} {
		code, body = get(t, h, p, c)
		if code != 200 || !strings.Contains(body, "</html>") {
			t.Error(p, code)
		}
		checkControls(t, p, body)
	}
}

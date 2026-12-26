package web

import (
	"context"
	"fmt"
	"golang.org/x/net/html"
	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
	"icewine-erp/internal/store"
	"net/url"
	"strings"
	"testing"
)

func TestDailyPermissions(t *testing.T) {
	h, svc, cfg := testApp(t)
	ctx := context.Background()
	for name, perms := range map[string][]string{"salesonly": {PermMarketView}, "readreports": {PermReportView, PermInventoryView}, "onlyexport": {PermReportExport}} {
		if _, err := svc.CreateUser(ctx, name, "staff123", name, model.RoleStaff, perms, mustUser(t, svc, "admin")); err != nil {
			t.Fatal(err)
		}
		c := doLogin(t, h, cfg, name, "staff123")
		if code, _ := get(t, h, "/", c); code != 303 {
			t.Errorf("%s landing %d", name, code)
		}
		code, body := get(t, h, "/more", c)
		if code != 200 || strings.Contains(body, "总对账单") != (name == "readreports") {
			t.Errorf("%s more %d", name, code)
		}
		for _, path := range []string{"/ecommerce", "/ecommerce/reconcile", "/ecommerce/summary", "/ecommerce/settlement", "/reports/inventory", "/inventory/movements"} {
			code, body := get(t, h, path, c)
			if name == "readreports" {
				if code != 200 || strings.Contains(body, "导入新订单") || strings.Contains(body, "导出 Excel") || strings.Contains(body, "导出 CSV") || strings.Contains(body, "/ecommerce/reconcile/import") {
					t.Errorf("%s read view %d", path, code)
				}
			} else if code != 403 {
				t.Errorf("%s %s %d", name, path, code)
			}
		}
		for _, path := range []string{"/ecommerce/summary/export", "/ecommerce/settlement/export", "/export/inventory.xlsx", "/export/markets.xlsx", "/export/market.xlsx", "/export/products.xlsx", "/export/group-orders.xlsx", "/export/movements.csv"} {
			if code, _ := get(t, h, path, c); code != 403 {
				t.Errorf("%s %s %d", name, path, code)
			}
		}
	}
}

func TestDailyOrderPages(t *testing.T) {
	h, svc, cfg := testApp(t)
	ctx := context.Background()
	cookie := doLogin(t, h, cfg, "admin", "admin123")
	rows := make([]service.EcOrderRow, 52)
	for j := range rows {
		id := fmt.Sprintf("123456789%05d", j)
		rows[j] = service.EcOrderRow{OrderNo: id, SubOrderNo: id, Title: "测试商品", Qty: "1", PaidAmt: "100", CreatedAt: "2026-10-01 14:30:00", EcProductID: "123456"}
	}
	rows[0].RefundStatus = "退款成功"
	rows[0].RefundAmt = "20"
	rows[1].RefundAmt = "100"
	rows[2].CreatedAt = "2026-09-01 12:00:00"
	if _, err := svc.ImportEcOrders(ctx, model.EcTaobao, rows, mustUser(t, svc, "admin")); err != nil {
		t.Fatal(err)
	}
	f := store.EcOrderFilter{Platform: model.EcTaobao, Months: []string{"2026-10"}, Keyword: "测试", Limit: 50, Offset: 50}
	v, err := svc.Store.EcOrderTotals(ctx, f)
	if err != nil || v.Lines != 50 || v.Revenue != model.MoneyFromFloat(4980) || v.Missing != v.Revenue {
		t.Fatalf("%+v %v", v, err)
	}
	orders, err := svc.Store.ListEcOrders(ctx, f)
	if err != nil || len(orders) != 1 {
		t.Fatalf("%d %v", len(orders), err)
	}
	back := "/ecommerce?month=2026-10&page=2"
	for _, path := range []string{back, "/ecommerce?page=999999", "/ecommerce/reconcile", "/ecommerce/summary", "/ecommerce/settlement", "/import", "/group-orders", "/group-orders/new", fmt.Sprintf("/ecommerce/orders/%d?back=%s", orders[0].ID, url.QueryEscape(back))} {
		code, body := get(t, h, path, cookie)
		if code != 200 || !strings.Contains(body, "</html>") {
			t.Errorf("%s %d %s", path, code, firstChars(body, 150))
		}
		if strings.Contains(path, "/orders/") && !strings.Contains(body, "month=2026-10&amp;page=2") {
			t.Error("返回丢失筛选")
		}
		checkControls(t, path, body)
	}
}

func checkControls(t *testing.T, path, body string) {
	t.Helper()
	z := html.NewTokenizer(strings.NewReader(body))
	ids := map[string]bool{}
	var labels []string
	inForm := false
	for {
		k := z.Next()
		if k == html.ErrorToken {
			break
		}
		if k != html.StartTagToken && k != html.SelfClosingTagToken && k != html.EndTagToken {
			continue
		}
		n := z.Token()
		if n.Data == "form" {
			if inForm && k == html.StartTagToken {
				t.Errorf("%s nested form", path)
			}
			inForm = k == html.StartTagToken
		}
		for _, a := range n.Attr {
			if a.Key == "id" {
				if ids[a.Val] {
					t.Errorf("%s duplicate id %s", path, a.Val)
				}
				ids[a.Val] = true
			}
			if n.Data == "label" && a.Key == "for" {
				labels = append(labels, a.Val)
			}
		}
	}
	for _, id := range labels {
		if !ids[id] {
			t.Errorf("%s missing control %s", path, id)
		}
	}
}

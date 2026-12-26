package web

import (
	"net/url"
	"strconv"
	"strings"
	"testing"

	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
)

func TestPOSPanelRetry(t *testing.T) {
	h, svc, cfg := testApp(t)
	ctx := t.Context()
	cookie := doLogin(t, h, cfg, "admin", "admin123")
	pid, err := svc.Store.CreateProduct(ctx, &model.Product{SKU: "POS-KEY", Name: "扫码出库测试", IsActive: true, Unit: "瓶", SalePrice: model.MustMoney("100")})
	if err != nil {
		t.Fatal(err)
	}
	mid, err := svc.SaveMarket(ctx, service.MarketInput{Name: "测试扫码回执", StartDate: "2026-10-02", EndDate: "2026-10-02"}, mustUser(t, svc, "admin"))
	if err != nil {
		t.Fatal(err)
	}
	path := "/markets/" + strconv.FormatInt(mid, 10)
	_, page := get(t, h, path+"/pos", cookie)
	if strings.Count(page, `id="pos-panel"`) != 1 || strings.Contains(page, `hx-target="#pos-panel" hx-swap="outerHTML"`) {
		t.Fatal("收银台容器会在首笔后丢失")
	}
	data := url.Values{"code": {"BIND-XYZ"}, "request_id": {"scan-001"}, "kind": {"sale"}, "payment": {"cash"}}
	_, body := postHTMX(t, h, path+"/scan", data, cookie)
	if !strings.Contains(body, `name="request_id" value="scan-001"`) {
		t.Fatal("绑定表单丢失请求号")
	}
	data.Set("product_id", strconv.FormatInt(pid, 10))
	for _, want := range []string{"已绑定条码并出库", "未重复记账"} {
		_, body = postHTMX(t, h, path+"/scan/bind", data, cookie)
		if !strings.Contains(body, want) || !strings.Contains(body, "流水 #") || !strings.Contains(body, "data-scan-result") {
			t.Fatalf("missing receipt %s", want)
		}
	}
	data.Del("product_id")
	data.Set("request_id", "scan-002")
	data.Set("kind", "tasting")
	_, body = postHTMX(t, h, path+"/scan", data, cookie)
	records, err := svc.Store.MarketRecords(ctx, mid, 0)
	if err != nil || len(records) != 2 || records[0].Kind != "tasting" || records[1].Payment != "cash" {
		t.Fatalf("wrong records %+v %v", records, err)
	}
}

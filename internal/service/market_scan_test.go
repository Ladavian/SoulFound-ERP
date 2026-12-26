package service

import (
	"sync"
	"testing"

	"icewine-erp/internal/model"
)

func TestScanRetryAndSettlement(t *testing.T) {
	svc := newTestService(t)
	ctx := t.Context()
	admin := adminUser(t, svc)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	pid, e := svc.Store.CreateProduct(ctx, &model.Product{SKU: "CAM-123", Name: "扫码酒", IsActive: true, Unit: "瓶", SalePrice: model.MustMoney("88")})
	must(e)
	must(svc.AdjustStock(ctx, AdjustInput{ProductID: pid, Qty: model.QtyFromInt(10), Reason: model.ReasonOpening, OccurredOn: "2026-10-01"}, admin))
	mid, e := svc.SaveMarket(ctx, MarketInput{Name: "现场", StartDate: "2026-10-02", EndDate: "2026-10-02"}, admin)
	must(e)
	iid, e := svc.AddMarketProduct(ctx, mid, pid, admin)
	must(e)
	must(svc.UpdateMarketItemRow(ctx, mid, iid, MarketItemUpdate{CarriedQty: model.QtyFromInt(6), UnitPrice: model.MustMoney("70")}, admin))
	must(svc.SetMarketStatus(ctx, mid, model.MarketOngoing, admin))
	check := func(n int64) {
		t.Helper()
		p, e := svc.Store.ProductByID(ctx, pid)
		must(e)
		if p.StockQty != model.QtyFromInt(n) {
			t.Fatalf("库存 %v want %d", p.StockQty, n)
		}
	}
	check(4)
	scan := func(code, key string, bind int64) (ScanReceipt, error) {
		return svc.ScanMarket(ctx, mid, code, "sale", "cash", key, bind, admin)
	}
	r, e := scan("CAM-123", "printed", 0)
	must(e)
	if r.ID == 0 {
		t.Fatal("SKU label missing")
	}
	must(svc.DeleteMarketRecordRow(ctx, mid, r.ID, admin))
	if _, e = scan("CAM-123", "printed", 0); e == nil {
		t.Fatal("撤销后重新入账")
	}
	r, e = scan("036000291452", "bind", 0)
	must(e)
	if r.ID != 0 {
		t.Fatal("unknown barcode wrote a record")
	}
	r, e = scan("036000291452", "bind", pid)
	must(e)
	if r.ID == 0 {
		t.Fatal("bind failed")
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			got, e := scan("036000291452", "bind", pid)
			if e != nil || got.ID != r.ID || !got.Replayed {
				t.Errorf("retry %+v %v", got, e)
			}
		})
	}
	wg.Wait()
	next, e := scan("0036000291452", "second", 0)
	must(e)
	if next.ID == 0 || next.ID == r.ID {
		t.Fatal("second bottle missing")
	}
	if _, e := scan("DIFFERENT", "wrong", pid); e == nil {
		t.Fatal("rebound existing barcode")
	}
	records, e := svc.Store.MarketRecords(ctx, mid, 0)
	must(e)
	if len(records) != 2 || records[0].Payment != "cash" || records[0].UnitPrice != model.MustMoney("70") {
		t.Fatalf("wrong records %+v", records)
	}
	check(4)
	must(svc.SettleMarket(ctx, mid, admin))
	check(8)
	if _, e := scan("036000291452", "late", 0); e == nil {
		t.Fatal("closed market accepted scan")
	}
	must(svc.UnsettleMarket(ctx, mid, admin))
	must(svc.SettleMarket(ctx, mid, admin))
	check(8)
}

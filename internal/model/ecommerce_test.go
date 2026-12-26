package model

import "testing"

func TestOrderRefundAndCost(t *testing.T) {
	id := int64(1)
	a := EcOrderItem{ProductID: &id, Qty: QtyFromInt(2), PaidAmount: MustMoney("100"), RefundAmount: MustMoney("20"), RefundStatus: "退款成功", EcCost: MustMoney("30")}
	b := a
	b.RefundAmount = b.PaidAmount
	b.RefundStatus = ""
	c := a
	c.ItemStatus = "交易关闭"
	c.ProductID = nil
	o := EcOrder{RefundStatus: "退款成功", Items: []EcOrderItem{a, b, c}}
	if o.NetTotal() != MustMoney("80") || o.CostTotal() != MustMoney("60") || o.Profit() != MustMoney("20") || o.IsRefunded() || o.HasMissingCost() {
		t.Fatalf("混合订单计算错误 %+v", o)
	}
	d := a
	d.ProductID = nil
	d.EcCost = 0
	o.Items = append(o.Items, d)
	if !o.HasMissingCost() || o.Profit() != MustMoney("20") {
		t.Error("未绑定收入不应计入毛利")
	}
}

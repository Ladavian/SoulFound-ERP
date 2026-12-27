package model

// MarketProductProfit 按实际成交流水核算，固定费用留在整场损益中。
type MarketProductProfit struct {
	MarketItem
	Sales, SoldCost, SampleCost, GiftCost, DamageCost, Fees Money
}

func (p MarketProductProfit) Revenue() Money        { return p.Sales }
func (p MarketProductProfit) Cogs() Money           { return p.SoldCost }
func (p MarketProductProfit) TastingCost() Money    { return p.SampleCost }
func (p MarketProductProfit) LossCost() Money       { return p.GiftCost + p.DamageCost }
func (p MarketProductProfit) Consumption() Money    { return p.SoldCost + p.SampleCost + p.LossCost() }
func (p MarketProductProfit) GrossProfit() Money    { return p.Sales - p.SoldCost }
func (p MarketProductProfit) NetProfit() Money      { return p.Sales - p.Consumption() - p.Fees }
func (p MarketProductProfit) Margin() float64       { return Ratio(p.NetProfit(), p.Sales) }
func (p MarketProductProfit) EffectivePrice() Money { return DivByQty(p.Sales, p.SoldQty) }

type MarketProfits struct {
	Rows                []MarketProductProfit
	Total               MarketProductProfit
	Contribution, Fixed Money
}

func (m Market) ProductProfits() MarketProfits {
	out := MarketProfits{Rows: make([]MarketProductProfit, len(m.Items))}
	index := make(map[int64]int, len(m.Items))
	for i, it := range m.Items {
		index[it.ProductID] = i
		p := &out.Rows[i]
		p.MarketItem = it
		if len(m.Records) == 0 {
			p.Sales, p.SoldCost, p.SampleCost = it.Revenue(), it.Cogs(), it.TastingCost()
			// 历史汇总按赠送与损耗的合计计价，保留原来的舍入结果。
			p.GiftCost = MulQty(it.GiftQty, it.CostBasis())
			p.DamageCost = it.LossCost() - p.GiftCost
		} else {
			p.DiscountAmt = 0
			p.SoldQty, p.TastingQty, p.GiftQty, p.LossQty = 0, 0, 0, 0
		}
	}
	for _, r := range m.Records {
		i, ok := index[r.ProductID]
		if !ok {
			continue
		}
		p := &out.Rows[i]
		switch r.Kind {
		case RecordSale:
			p.SoldQty += r.Qty
			p.Sales += r.Amount()
			p.SoldCost += r.Cost()
			p.DiscountAmt += r.Discount
		case RecordTasting:
			p.TastingQty += r.Qty
			p.SampleCost += r.Cost()
		case RecordGift:
			p.GiftQty += r.Qty
			p.GiftCost += r.Cost()
		case RecordLoss:
			p.LossQty += r.Qty
			p.DamageCost += r.Cost()
		}
	}
	// 分段累计同一产品的线上实收，再按产品顺序分配舍入尾差，保证与整场扣点相等。
	for _, e := range m.Expenses {
		if !e.IsPercent() {
			out.Fixed += e.Amount
			continue
		}
		bases := make([]map[int]Money, len(m.Items))
		if len(m.Records) == 0 {
			for i, p := range out.Rows {
				bases[i] = map[int]Money{0: p.Sales}
			}
		} else {
			for _, r := range m.Records {
				i, ok := index[r.ProductID]
				if !ok || !r.IsSale() || !r.ChargesFee() {
					continue
				}
				interval := 0
				if e.Timed() {
					interval = e.Interval(r.LocalMinute())
				}
				if bases[i] == nil {
					bases[i] = map[int]Money{}
				}
				bases[i][interval] += r.Amount()
			}
		}
		sums := make([]Money, len(e.Changes)+1)
		for i, parts := range bases {
			for k, v := range parts {
				rate := e.RateAt(k)
				out.Rows[i].Fees += PctOf(sums[k]+v, rate) - PctOf(sums[k], rate)
				sums[k] += v
			}
		}
	}
	for _, p := range out.Rows {
		out.Total.CarriedQty += p.CarriedQty
		out.Total.SoldQty += p.SoldQty
		out.Total.TastingQty += p.TastingQty
		out.Total.GiftQty += p.GiftQty
		out.Total.LossQty += p.LossQty
		out.Total.DiscountAmt += p.DiscountAmt
		out.Total.Sales += p.Sales
		out.Total.SoldCost += p.SoldCost
		out.Total.SampleCost += p.SampleCost
		out.Total.GiftCost += p.GiftCost
		out.Total.DamageCost += p.DamageCost
		out.Total.Fees += p.Fees
	}
	out.Contribution = out.Total.NetProfit()
	return out
}

func (i MarketItem) CostSource() string {
	if i.HasSnapshot() {
		return "结算快照"
	}
	return Product{CostPrice: i.CostPrice, AvgCost: i.AvgCost}.MarketCostSource()
}

func (p Product) MarketCostSource() string {
	if p.CostPrice > 0 {
		return "参考成本价"
	}
	if p.AvgCost > 0 {
		return "未填参考价，暂用库存均价"
	}
	return "成本缺失，请补参考价"
}

func (i MarketItem) ReferenceDiffers() bool {
	return i.UnitCost != nil && i.CostPrice > 0 && i.CostPrice != *i.UnitCost
}

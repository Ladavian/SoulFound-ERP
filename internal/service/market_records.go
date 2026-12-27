package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"icewine-erp/internal/model"
	"icewine-erp/internal/store"
)

// MarketRecordInput 现场记录一笔的输入。
type MarketRecordInput struct {
	PriceSpecified, SavePrice bool
	OccurredAt                string
	ProductID                 int64
	Kind                      string
	Qty                       model.Qty
	UnitPrice                 model.Money
	Discount                  model.Money
	Channel                   string // manual / scan
	Payment                   string // online 线上（扣点）/ cash 现金（不扣点）；空按线上
	Barcode                   string
	Note                      string
}

// normalizePayment 空值按线上算（兼容老调用，默认有扣点）。
func normalizePayment(v string) string {
	if v == model.PaymentCash {
		return model.PaymentCash
	}
	return model.PaymentOnline
}

// Validate 校验类型与数量。
func (in MarketRecordInput) Validate() error {
	if _, ok := model.RecordKindLabels[in.Kind]; !ok {
		return UserErrf("记录类型不正确")
	}
	if in.ProductID <= 0 {
		return UserErrf("请选择产品")
	}
	if in.Qty <= 0 {
		return UserErrf("数量必须大于 0")
	}
	if in.UnitPrice < 0 || in.Discount < 0 {
		return UserErrf("价格与优惠不能为负数")
	}
	if in.Qty > model.MustQty("100000") {
		return UserErrf("单笔数量过大，请检查是否输错")
	}
	return nil
}

// AddMarketRecord 记一笔现场流水：卖出一单、试饮一瓶、赠送或损耗一瓶。
//
// 这是市集模块的主入口。产品若还没上架到本场市集，会自动补一条明细行，
// 避免现场"扫了却记不上"——数量为 0 时收银台会提示，补填带去数量即可。
func (s *Service) AddMarketRecord(ctx context.Context, marketID int64, in MarketRecordInput, user *model.User) (int64, error) {
	if err := in.Validate(); err != nil {
		return 0, err
	}
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return 0, err
	}
	if m == nil {
		return 0, UserErrf("市集不存在")
	}
	if m.IsSettled() {
		return 0, UserErrf("该市集已结算，不能再记账。如需修改请先「撤销结算」")
	}

	occurred := store.Now()
	if in.OccurredAt != "" {
		t, err := model.MarketTime(in.OccurredAt)
		if err != nil || t.Format("2006-01-02") < m.StartDate || (m.EndDate != "" && t.Format("2006-01-02") > m.EndDate) {
			return 0, UserErrf("补录时间应在市集日期范围内")
		}
		occurred = t.Format("2006-01-02T15:04:05Z07:00")
	}
	product, err := s.Store.ProductByID(ctx, in.ProductID)
	if err != nil {
		return 0, err
	}
	if product == nil {
		return 0, UserErrf("产品不存在")
	}

	if in.SavePrice && (!in.PriceSpecified || in.Kind != model.RecordSale) {
		return 0, UserErrf("设为本场售价时，请选择销售并填写单价")
	}
	var userID *int64
	if user != nil {
		uid := user.ID
		userID = &uid
	}

	channel := in.Channel
	if channel == "" {
		channel = "manual"
	}

	var newID int64
	err = s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("该市集已结算，不能再记账")
		}
		// 与扫码使用相同的本场价格；读价和写流水在同一事务内。
		var price model.Money
		err = tx.QueryRowContext(ctx, "SELECT unit_price FROM market_items WHERE market_id=? AND product_id=?", marketID, in.ProductID).Scan(&price)
		if errors.Is(err, sql.ErrNoRows) {
			price = product.SalePrice
			order, e := s.Store.MaxMarketItemSort(ctx, tx, marketID)
			if e != nil {
				return e
			}
			_, err = s.Store.AddMarketItem(ctx, tx, &model.MarketItem{MarketID: marketID, ProductID: in.ProductID, UnitPrice: price, SortOrder: order + 1})
		}
		if err != nil {
			return err
		}
		if in.PriceSpecified || in.UnitPrice != 0 {
			price = in.UnitPrice
		}
		if in.Discount > model.MulQty(in.Qty, price) {
			return UserErrf("优惠不能超过实际成交金额")
		}
		if in.SavePrice {
			if _, err = tx.ExecContext(ctx, "UPDATE market_items SET unit_price=? WHERE market_id=? AND product_id=?", price, marketID, in.ProductID); err != nil {
				return err
			}
		}
		id, err := s.Store.InsertMarketRecord(ctx, tx, &model.MarketRecord{
			MarketID:   marketID,
			ProductID:  in.ProductID,
			Kind:       in.Kind,
			Qty:        in.Qty,
			UnitPrice:  price,
			Discount:   in.Discount,
			Channel:    channel,
			Payment:    normalizePayment(in.Payment),
			Barcode:    strings.TrimSpace(in.Barcode),
			Note:       strings.TrimSpace(in.Note),
			OccurredAt: occurred,
			CreatedBy:  userID,
		})
		if err != nil {
			return err
		}
		newID = id
		if err := s.Store.RecomputeMarketItemAggregates(ctx, tx, marketID); err != nil {
			return err
		}
		return s.refreshFeesTx(ctx, tx, marketID)
	})
	if err != nil {
		return 0, err
	}
	return newID, nil
}

// UpdateMarketRecordRow 修改一笔记录（改数量、成交价、优惠或备注）。
func (s *Service) UpdateMarketRecordRow(ctx context.Context, marketID, recordID int64, up MarketRecordInput, user *model.User) error {
	rec, err := s.Store.MarketRecordByID(ctx, recordID)
	if err != nil {
		return err
	}
	if rec == nil || rec.MarketID != marketID {
		return UserErrf("记录不存在")
	}
	if up.Kind != "" {
		rec.Kind = up.Kind
	}
	if err := (MarketRecordInput{
		ProductID: rec.ProductID, Kind: rec.Kind,
		Qty: up.Qty, UnitPrice: up.UnitPrice, Discount: up.Discount,
	}).Validate(); err != nil {
		return err
	}
	rec.Qty = up.Qty
	rec.UnitPrice = up.UnitPrice
	rec.Discount = up.Discount
	rec.Note = strings.TrimSpace(up.Note)
	if up.Payment != "" {
		rec.Payment = normalizePayment(up.Payment)
	}

	err = s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("该市集已结算，不能修改记录")
		}
		if err := s.Store.UpdateMarketRecord(ctx, tx, rec); err != nil {
			return err
		}
		return s.Store.RecomputeMarketItemAggregates(ctx, tx, marketID)
	})
	if err != nil {
		return err
	}
	return s.RefreshMarketTotals(ctx, marketID)
}

// DeleteMarketRecordRow 撤销一笔记录（记错了就删掉）。
func (s *Service) DeleteMarketRecordRow(ctx context.Context, marketID, recordID int64, user *model.User) error {
	rec, err := s.Store.MarketRecordByID(ctx, recordID)
	if err != nil {
		return err
	}
	if rec == nil || rec.MarketID != marketID {
		return UserErrf("记录不存在")
	}
	err = s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("该市集已结算，不能撤销记录")
		}
		if err := s.Store.DeleteMarketRecord(ctx, tx, recordID); err != nil {
			return err
		}
		return s.Store.RecomputeMarketItemAggregates(ctx, tx, marketID)
	})
	if err != nil {
		return err
	}
	return s.RefreshMarketTotals(ctx, marketID)
}

// ScanResult 扫码结果。
type ScanResult struct {
	Product *model.Product
	Code    string
}

// LookupBarcode 按条码找产品。
func (s *Service) LookupBarcode(ctx context.Context, code string) (*ScanResult, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, UserErrf("没有读到条码内容")
	}
	p, err := s.Store.ProductByBarcode(ctx, code)
	if err != nil {
		return nil, err
	}
	return &ScanResult{Product: p, Code: code}, nil
}

// BindProductBarcode 把条码绑定到产品。
//
// 现场扫到没录过的瓶子时，确认是哪个产品后直接绑定，
// 下次再扫就能自动识别。已绑到别的产品时会报错，避免互相覆盖。
func (s *Service) BindProductBarcode(ctx context.Context, productID int64, barcode string, user *model.User) error {
	code := strings.TrimSpace(barcode)
	if code == "" {
		return UserErrf("条码不能为空")
	}
	if len(code) > 64 {
		return UserErrf("条码过长")
	}
	product, err := s.Store.ProductByID(ctx, productID)
	if err != nil {
		return err
	}
	if product == nil {
		return UserErrf("产品不存在")
	}
	owner, err := s.Store.ProductByBarcode(ctx, code)
	if err != nil {
		return err
	}
	if owner != nil && owner.ID != productID {
		return UserErrf("该条码已经绑给了「%s」，请先到产品档案里解除", owner.Name)
	}
	updated := *product
	updated.Barcode = code
	return s.Store.UpdateProduct(ctx, &updated)
}

// MarketRecordSummary 收银台顶部与按产品的小结。
type MarketRecordSummary struct {
	Orders     int                       // 销售笔数
	SoldQty    model.Qty                 // 售出瓶数
	TastingQty model.Qty                 // 试饮瓶数
	GiftQty    model.Qty                 // 赠送瓶数
	LossQty    model.Qty                 // 损耗瓶数
	Revenue    model.Money               // 销售额
	ByProduct  []MarketRecordSummaryLine // 按产品汇总
}

// MarketRecordSummaryLine 按产品汇总的一行。
type MarketRecordSummaryLine struct {
	ProductID   int64
	ProductName string
	SoldQty     model.Qty
	TastingQty  model.Qty
	GiftQty     model.Qty
	LossQty     model.Qty
	Orders      int
	Revenue     model.Money
}

// SummarizeMarketRecords 汇总现场流水。
func SummarizeMarketRecords(records []model.MarketRecord) MarketRecordSummary {
	var out MarketRecordSummary
	index := map[int64]int{}
	for _, r := range records {
		i, ok := index[r.ProductID]
		if !ok {
			out.ByProduct = append(out.ByProduct, MarketRecordSummaryLine{
				ProductID: r.ProductID, ProductName: r.ProductName,
			})
			i = len(out.ByProduct) - 1
			index[r.ProductID] = i
		}
		line := &out.ByProduct[i]
		switch r.Kind {
		case model.RecordSale:
			out.Orders++
			out.SoldQty += r.Qty
			out.Revenue += r.Amount()
			line.Orders++
			line.SoldQty += r.Qty
			line.Revenue += r.Amount()
		case model.RecordTasting:
			out.TastingQty += r.Qty
			line.TastingQty += r.Qty
		case model.RecordGift:
			out.GiftQty += r.Qty
			line.GiftQty += r.Qty
		case model.RecordLoss:
			out.LossQty += r.Qty
			line.LossQty += r.Qty
		}
	}
	return out
}

// OutQtyOf 某产品在本场已出库的数量（销售 + 试饮 + 赠送 + 损耗）。
func OutQtyOf(records []model.MarketRecord, productID int64) model.Qty {
	var q model.Qty
	for _, r := range records {
		if r.ProductID == productID {
			q += r.Qty
		}
	}
	return q
}

// StockWarning 判断某产品是否已经超出带去数量，用于收银台提示。
func StockWarning(item model.MarketItem, records []model.MarketRecord) string {
	out := OutQtyOf(records, item.ProductID)
	// 没填带去数量是正常用法（现场直接卖），不提示；
	// 只有填了计划数量又超出时才提醒。
	if item.CarriedQty <= 0 {
		return ""
	}
	if out > item.CarriedQty {
		return fmt.Sprintf("已超出带去数量 %s", (out - item.CarriedQty).String())
	}
	return ""
}

// CorrectSale 只调整原单时间、拆分汇总销售或记录原单仅退款。版本不匹配时拒绝重放。
func (s *Service) CorrectSale(ctx context.Context, mid, rid int64, version, at string, split model.Qty, refund model.Money, user *model.User) error {
	return s.correctSale(ctx, mid, rid, version, at, split, refund, nil, user)
}

// CorrectSalePrice 仅更正指定流水的成交价，不改其他流水、库存或产品档案。
func (s *Service) CorrectSalePrice(ctx context.Context, mid, rid int64, version string, price model.Money, user *model.User) error {
	return s.correctSale(ctx, mid, rid, version, "", 0, 0, &price, user)
}

func (s *Service) correctSale(ctx context.Context, mid, rid int64, version, at string, split model.Qty, refund model.Money, price *model.Money, user *model.User) error {
	return s.Store.Tx(ctx, func(tx *sql.Tx) error {
		var status, start, end string
		if err := tx.QueryRowContext(ctx, "SELECT status,start_date,end_date FROM markets WHERE id=?", mid).Scan(&status, &start, &end); err != nil {
			return err
		}
		if status == model.MarketSettled {
			return UserErrf("请先撤销结算")
		}
		records, err := s.Store.MarketRecordsTx(ctx, tx, mid)
		if err != nil {
			return err
		}
		var r model.MarketRecord
		for _, it := range records {
			if it.ID == rid {
				r = it
				break
			}
		}
		if !r.IsSale() || version != r.Revision() {
			return UserErrf("销售流水已变化或已撤销，请刷新后核对")
		}
		if price != nil {
			if r.IsSummary() {
				return UserErrf("汇总流水请在市集明细中更正售价")
			}
			if r.Qty <= 0 || *price < 0 || model.MulQty(r.Qty, *price) < r.Discount {
				return UserErrf("单价无效，或成交金额低于原优惠与退款")
			}
			if _, err := tx.ExecContext(ctx, "UPDATE market_records SET unit_price=? WHERE market_id=? AND id=?", *price, mid, rid); err != nil {
				return err
			}
			if err := s.refreshFeesTx(ctx, tx, mid); err != nil {
				return err
			}
			return s.Store.Log(ctx, tx, user, "更正成交价", "market", &mid, fmt.Sprintf("流水 #%d 从 %s 改为 %s", rid, r.UnitPrice.String4(), price.String4()))
		}
		old := r
		if split < 0 || refund < 0 || refund > r.Amount() {
			return UserErrf("拆分数量或退款金额超出范围")
		}
		if refund > 0 {
			if split != 0 || at != "" {
				return UserErrf("退款请单独保存，按原销售时间扣减")
			}
			r.Discount += refund
		} else {
			t, err := model.MarketTime(at)
			if err != nil || t.Format("2006-01-02") < start || (end != "" && t.Format("2006-01-02") > end) {
				return UserErrf("请填写市集日期范围内的实际销售时间")
			}
			when := t.Format("2006-01-02T15:04:05Z07:00")
			if split == 0 {
				r.OccurredAt = when
			} else {
				if !r.IsSummary() || split >= r.Qty || t.Format(model.MarketMinute) == r.LocalMinute() {
					return UserErrf("请拆出小于原数量的部分，并选择不同的成交时间")
				}
				part := r
				part.Channel = "manual"
				part.OccurredAt = when
				part.Qty = split
				part.Note = fmt.Sprintf("由汇总流水 #%d 拆分", rid)
				part.Discount = r.Discount.MulRatio(float64(split) / float64(r.Qty))
				r.Qty -= split
				r.Discount = model.MulQty(r.Qty, r.UnitPrice) + part.Amount() - old.Amount()
				if r.Discount < 0 || r.Amount() < 0 || part.Amount() < 0 || r.Amount()+part.Amount() != old.Amount() {
					return UserErrf("拆分存在金额差异，请核对原单优惠和数量")
				}
				if _, err := s.Store.InsertMarketRecord(ctx, tx, &part); err != nil {
					return err
				}
			}
		}
		if r.IsSummary() && refund > 0 {
			r.Channel = "manual"
		}
		if _, err := tx.ExecContext(ctx, "UPDATE market_records SET qty=?,discount=?,occurred_at=?,channel=? WHERE market_id=? AND id=?", r.Qty, r.Discount, r.OccurredAt, r.Channel, mid, rid); err != nil {
			return err
		}
		if refund > 0 {
			if _, err := tx.ExecContext(ctx, "UPDATE market_items SET discount_amt=discount_amt+? WHERE market_id=? AND product_id=?", refund, mid, r.ProductID); err != nil {
				return err
			}
		}
		if err := s.refreshFeesTx(ctx, tx, mid); err != nil {
			return err
		}
		return s.Store.Log(ctx, tx, user, "调整市集流水", "market", &mid, fmt.Sprintf("#%d 原时间 %s，调整时间 %s，拆分 %s，仅退款 %s", rid, old.OccurredAt, at, split, refund))
	})
}

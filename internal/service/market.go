package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"icewine-erp/internal/model"
	"icewine-erp/internal/store"
)

// MarketInput 市集基本信息输入。
type MarketInput struct {
	ID        int64
	Name      string
	Venue     string
	City      string
	Organizer string
	StartDate string
	EndDate   string
	Notes     string
}

// ComputeMarketTotals 依据明细、费用与逐笔记录计算损益。
//
// 计算口径（与界面展示的公式一致）：
//
//	销售额   = Σ(每笔销售的数量 × 成交价 − 该笔优惠)
//	售出成本 = Σ(每笔销售的数量 × 单位成本)
//	试饮成本 = Σ(每笔试饮的数量 × 单位成本)
//	赠送损耗 = Σ(每笔赠送/损耗的数量 × 单位成本)
//	净利润   = 销售额 − 售出成本 − 试饮成本 − 赠送损耗 − 活动费用
//
// 已结算的市集使用结算时的成本快照，未结算的优先按产品参考成本价估算；
// 没有任何逐笔记录时（历史数据）退回按汇总数量计算。
func ComputeMarketTotals(items []model.MarketItem, expenses []model.MarketExpense, records []model.MarketRecord) model.MarketTotals {
	return model.ComputeTotals(items, expenses, records)
}

// liveRecords 复制逐笔记录并清空成本快照（用于估算态计算）。
func liveRecords(records []model.MarketRecord) []model.MarketRecord {
	out := make([]model.MarketRecord, len(records))
	copy(out, records)
	for i := range out {
		out[i].UnitCost = nil
	}
	return out
}

// liveItems 复制明细并清空成本快照（用于估算态计算）。
func liveItems(items []model.MarketItem) []model.MarketItem {
	out := make([]model.MarketItem, len(items))
	copy(out, items)
	for i := range out {
		out[i].UnitCost = nil
	}
	return out
}

// SaveMarket 新建或修改市集。
func (s *Service) SaveMarket(ctx context.Context, in MarketInput, user *model.User) (int64, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return 0, UserErrf("请填写市集名称，例如「多伦多圣诞市集」")
	}
	start := strings.TrimSpace(in.StartDate)
	end := strings.TrimSpace(in.EndDate)
	if start == "" {
		start = store.Today()
	}
	if end == "" {
		end = start
	}
	startDate, err := time.Parse("2006-01-02", start)
	if err != nil {
		return 0, UserErrf("开始日期格式不正确")
	}
	endDate, err := time.Parse("2006-01-02", end)
	if err != nil {
		return 0, UserErrf("结束日期格式不正确")
	}
	if endDate.Before(startDate) {
		return 0, UserErrf("结束日期不能早于开始日期")
	}

	m := &model.Market{
		ID:        in.ID,
		Name:      name,
		Venue:     strings.TrimSpace(in.Venue),
		City:      strings.TrimSpace(in.City),
		Organizer: strings.TrimSpace(in.Organizer),
		StartDate: start,
		EndDate:   end,
		Notes:     strings.TrimSpace(in.Notes),
	}
	if user != nil {
		id := user.ID
		m.CreatedBy = &id
	}

	var newID int64
	err = s.Store.Tx(ctx, func(tx *sql.Tx) error {
		if m.ID > 0 {
			st, err := s.Store.MarketStatusTx(ctx, tx, m.ID)
			if errors.Is(err, store.ErrNotFound) {
				return UserErrf("市集不存在")
			}
			if err != nil {
				return err
			}
			if st == model.MarketSettled {
				return UserErrf("已结算的市集不能修改，请先「撤销结算」")
			}
			m.Status = st
			if err := s.Store.UpdateMarket(ctx, tx, m); err != nil {
				return err
			}
			newID = m.ID
		} else {
			code, err := s.Store.NextCode(ctx, tx, "MK", "MK", time.Now())
			if err != nil {
				return err
			}
			m.Code = code
			m.Status = model.MarketPlanned
			id, err := s.Store.CreateMarket(ctx, tx, m)
			if err != nil {
				return err
			}
			newID = id
		}
		return s.Store.Log(ctx, tx, user, "保存市集", "market", &newID, m.Name)
	})
	if err != nil {
		return newID, err
	}
	// 备货量可能改了：进行中的市集要同步库存（按差额补，不会重复扣）
	if m.Status == model.MarketOngoing {
		if err := s.PostMarketCarry(ctx, newID, user); err != nil {
			return newID, err
		}
	}
	return newID, nil
}

// SetMarketStatus 切换计划中 / 进行中。
func (s *Service) SetMarketStatus(ctx context.Context, marketID int64, status string, user *model.User) error {
	if status != model.MarketPlanned && status != model.MarketOngoing {
		return UserErrf("不支持的状态")
	}
	err := s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("已结算的市集不能改状态，请先「撤销结算」")
		}
		return s.Store.SetMarketStatus(ctx, tx, marketID, status)
	})
	if err != nil {
		return err
	}
	// 状态改完再记备货库存：进入「进行中」= 货带走 → 出库；
	// 退回「计划中」= 货还在仓库 → 取消出库。
	return s.PostMarketCarry(ctx, marketID, user)
}

// AddMarketProduct 往市集里添加一个产品（单价默认取当前售价）。
func (s *Service) AddMarketProduct(ctx context.Context, marketID, productID int64, user *model.User) (int64, error) {
	return s.AddMarketProductAtPrice(ctx, marketID, productID, nil, user)
}

func (s *Service) AddMarketProductAtPrice(ctx context.Context, marketID, productID int64, price *model.Money, user *model.User) (int64, error) {
	if price != nil && *price < 0 {
		return 0, UserErrf("本场售价不能为负数")
	}
	if productID <= 0 {
		return 0, UserErrf("请选择要添加的产品")
	}
	product, err := s.Store.ProductByID(ctx, productID)
	if err != nil {
		return 0, err
	}
	if product == nil {
		return 0, UserErrf("产品不存在")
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
			return UserErrf("已结算的市集不能修改明细，请先「撤销结算」")
		}
		sortOrder, err := s.Store.MaxMarketItemSort(ctx, tx, marketID)
		if err != nil {
			return err
		}
		unit := product.SalePrice
		if price != nil {
			unit = *price
		}
		id, err := s.Store.AddMarketItem(ctx, tx, &model.MarketItem{
			MarketID:  marketID,
			ProductID: productID,
			UnitPrice: unit,
			SortOrder: sortOrder + 1,
		})
		if err != nil {
			return err
		}
		newID = id
		return nil
	})
	if err != nil {
		return 0, err
	}
	return newID, s.RefreshMarketTotals(ctx, marketID)
}

// CopyLastMarketItems 把最近一场有明细的市集的产品清单复制到本场。
//
// 市集往往卖的还是那几款，逐场重新勾选很繁琐。
// 复制的是"带了哪些产品、计划带多少、卖多少钱"，不含任何销售记录。
func (s *Service) CopyLastMarketItems(ctx context.Context, marketID int64, user *model.User) (int, error) {
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return 0, err
	}
	if m == nil {
		return 0, UserErrf("市集不存在")
	}
	if m.IsSettled() {
		return 0, UserErrf("已结算的市集不能修改明细")
	}

	markets, err := s.Store.ListMarkets(ctx, store.MarketFilter{Limit: 30})
	if err != nil {
		return 0, err
	}
	var src *model.Market
	for i := range markets {
		if markets[i].ID == marketID || len(markets[i].Items) == 0 {
			continue
		}
		src = &markets[i]
		break
	}
	if src == nil {
		return 0, UserErrf("没有找到可沿用的历史市集，先手动添加一次产品即可")
	}

	have := map[int64]bool{}
	for _, it := range m.Items {
		have[it.ProductID] = true
	}
	copied := 0
	for _, it := range src.Items {
		if have[it.ProductID] {
			continue
		}
		p, err := s.Store.ProductByID(ctx, it.ProductID)
		if err != nil {
			return copied, err
		}
		if p == nil || !p.IsActive {
			continue // 已停用或已删除的产品不再带过来
		}
		if _, err := s.AddMarketProductAtPrice(ctx, marketID, it.ProductID, &it.UnitPrice, user); err != nil {
			return copied, err
		}
		copied++
		have[it.ProductID] = true
	}
	if copied == 0 {
		return 0, UserErrf("「%s」里的产品都已经在本场了", src.Name)
	}
	return copied, nil
}

// AddAllActiveProducts 把全部在售产品加入本场，适合产品不多的情况。
func (s *Service) AddAllActiveProducts(ctx context.Context, marketID int64, user *model.User) (int, error) {
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return 0, err
	}
	if m == nil {
		return 0, UserErrf("市集不存在")
	}
	if m.IsSettled() {
		return 0, UserErrf("已结算的市集不能修改明细")
	}
	all, err := s.Store.ListProducts(ctx, store.ProductFilter{})
	if err != nil {
		return 0, err
	}
	have := map[int64]bool{}
	for _, it := range m.Items {
		have[it.ProductID] = true
	}
	added := 0
	for _, p := range all {
		if !p.IsActive || have[p.ID] {
			continue
		}
		if _, err := s.AddMarketProduct(ctx, marketID, p.ID, user); err != nil {
			return added, err
		}
		added++
	}
	if added == 0 {
		return 0, UserErrf("全部在售产品都已经在本场了")
	}
	return added, nil
}

// MarketItemUpdate 单行明细的修改内容。
type MarketItemUpdate struct {
	CarriedQty  model.Qty
	TastingQty  model.Qty
	SoldQty     model.Qty
	GiftQty     model.Qty
	LossQty     model.Qty
	UnitPrice   model.Money
	DiscountAmt model.Money
	Note        string
}

// Validate 校验数量与金额。
func (u MarketItemUpdate) Validate() error {
	if u.CarriedQty < 0 || u.TastingQty < 0 || u.SoldQty < 0 || u.GiftQty < 0 || u.LossQty < 0 {
		return UserErrf("数量不能为负数")
	}
	if u.UnitPrice < 0 {
		return UserErrf("售价不能为负数")
	}
	if u.DiscountAmt < 0 {
		return UserErrf("优惠金额不能为负数")
	}
	if u.DiscountAmt > model.MulQty(u.SoldQty, u.UnitPrice) {
		return UserErrf("优惠金额不能超过该行销售额")
	}
	if u.CarriedQty > 0 && u.OutQty() > u.CarriedQty {
		return UserErrf("试饮 + 销售 + 赠送 + 损耗（%s）超过了带去的数量（%s）", u.OutQty(), u.CarriedQty)
	}
	return nil
}

// OutQty 总出库量。
func (u MarketItemUpdate) OutQty() model.Qty {
	return u.TastingQty + u.SoldQty + u.GiftQty + u.LossQty
}

// UpdateMarketItemRow 更新一行市集明细。
func (s *Service) UpdateMarketItemRow(ctx context.Context, marketID, itemID int64, up MarketItemUpdate, user *model.User) error {
	if err := up.Validate(); err != nil {
		return err
	}
	item, err := s.Store.MarketItemByID(ctx, itemID)
	if err != nil {
		return err
	}
	if item == nil || item.MarketID != marketID {
		return UserErrf("明细行不存在")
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
			return UserErrf("已结算的市集不能修改，请先「撤销结算」")
		}
		if err := s.Store.UpdateMarketItem(ctx, tx, &model.MarketItem{
			ID:          itemID,
			CarriedQty:  up.CarriedQty,
			TastingQty:  up.TastingQty,
			SoldQty:     up.SoldQty,
			GiftQty:     up.GiftQty,
			LossQty:     up.LossQty,
			UnitPrice:   up.UnitPrice,
			DiscountAmt: up.DiscountAmt,
			Note:        strings.TrimSpace(up.Note),
		}); err != nil {
			return err
		}
		// 汇总数量由逐笔记录推导，直接改汇总会与记录打架。
		// 因此这里把"填写值 − 记录合计"的差额补成一条调整记录，
		// 既保留了快速补录整场数量的能力，又保证两边永远一致。
		return s.reconcileItemQuantities(ctx, tx, marketID, item.ProductID, up)
	})
	if err != nil {
		return err
	}
	if err := s.RefreshMarketTotals(ctx, marketID); err != nil {
		return err
	}
	// 备货量可能改了：进行中的市集同步库存（按差额补，幂等）
	return s.syncCarryIfOngoing(ctx, marketID, user)
}

// reconcileItemQuantities 让明细行的汇总数量与逐笔记录保持一致。
//
// 设计：现场扫码/点按钮产生的记录是"事实"，明细行上填的数字是"目标"。
// 目标与事实的差额，每个类型（销售/试饮/赠送/损耗）各落成一条
// 来源为 summary 的调整记录，收银台流水里因此始终能看到完整账目，
// 后台也仍然可以一次性补录整场数量。
//
// 填写的目标小于现场已记录数量时直接报错，避免写出负数记录——
// 那通常意味着填错了。
func (s *Service) reconcileItemQuantities(ctx context.Context, tx *sql.Tx, marketID, productID int64, up MarketItemUpdate) error {
	records, err := s.Store.MarketRecordsTx(ctx, tx, marketID)
	if err != nil {
		return err
	}

	// 现场记录（非汇总调整）的合计，以及每个类型最新的那条汇总记录
	sumQty := map[string]model.Qty{}
	summaries := map[string][]model.MarketRecord{}
	sumDiscount := model.Money(0)
	for _, r := range records {
		if r.ProductID != productID {
			continue
		}
		if r.Channel == "summary" {
			summaries[r.Kind] = append(summaries[r.Kind], r)
			continue
		}
		sumQty[r.Kind] += r.Qty
		if r.Kind == model.RecordSale {
			sumDiscount += r.Discount
		}
	}

	targets := []struct {
		kind   string
		target model.Qty
		price  model.Money
		disc   model.Money
	}{
		{model.RecordSale, up.SoldQty, up.UnitPrice, up.DiscountAmt - sumDiscount},
		{model.RecordTasting, up.TastingQty, 0, 0},
		{model.RecordGift, up.GiftQty, 0, 0},
		{model.RecordLoss, up.LossQty, 0, 0},
	}

	for _, t := range targets {
		label := model.RecordKindLabel(t.kind)
		gap := t.target - sumQty[t.kind]
		if gap < 0 {
			return UserErrf("「%s」现场已经记录了 %s，这里填的数量不能小于它；要减少请到收银台撤销对应记录",
				label, sumQty[t.kind])
		}

		list := summaries[t.kind]
		var keep *model.MarketRecord
		for i := range list {
			if keep == nil || list[i].ID > keep.ID {
				keep = &list[i]
			}
		}

		// 销售还需要承载优惠差额，所以即使数量没变也要留一条
		needRecord := gap > 0 || (t.kind == model.RecordSale && t.disc != 0)
		if !needRecord {
			for i := range list {
				if err := s.Store.DeleteMarketRecord(ctx, tx, list[i].ID); err != nil {
					return err
				}
			}
			continue
		}

		adjust := &model.MarketRecord{
			MarketID:   marketID,
			ProductID:  productID,
			Kind:       t.kind,
			Qty:        gap,
			UnitPrice:  t.price,
			Discount:   t.disc,
			Channel:    "summary",
			Note:       "汇总补录调整",
			OccurredAt: store.Now(),
		}
		if keep != nil {
			adjust.ID = keep.ID
			if err := s.Store.UpdateMarketRecord(ctx, tx, adjust); err != nil {
				return err
			}
			for i := range list {
				if list[i].ID == keep.ID {
					continue
				}
				if err := s.Store.DeleteMarketRecord(ctx, tx, list[i].ID); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := s.Store.InsertMarketRecord(ctx, tx, adjust); err != nil {
			return err
		}
	}
	return s.Store.RecomputeMarketItemAggregates(ctx, tx, marketID)
}

// DeleteMarketItemRow 删除一行市集明细，连同该产品在本场的现场记录。
// syncCarryIfOngoing 进行中的市集改了明细/备货量后同步库存。
//
// PostMarketCarry 是按差额补的，重复调用不会重复扣，可以放心调。
func (s *Service) syncCarryIfOngoing(ctx context.Context, marketID int64, user *model.User) error {
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return err
	}
	if m == nil || m.Status != model.MarketOngoing {
		return nil
	}
	return s.PostMarketCarry(ctx, marketID, user)
}

func (s *Service) DeleteMarketItemRow(ctx context.Context, marketID, itemID int64, user *model.User) error {
	item, err := s.Store.MarketItemByID(ctx, itemID)
	if err != nil {
		return err
	}
	if item == nil || item.MarketID != marketID {
		return UserErrf("明细行不存在")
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
			return UserErrf("已结算的市集不能修改，请先「撤销结算」")
		}
		if err := s.Store.DeleteMarketRecordsOfProduct(ctx, tx, marketID, item.ProductID); err != nil {
			return err
		}
		return s.Store.DeleteMarketItem(ctx, tx, itemID)
	})
	if err != nil {
		return err
	}
	if err := s.RefreshMarketTotals(ctx, marketID); err != nil {
		return err
	}
	// 备货量可能改了：进行中的市集同步库存（按差额补，幂等）
	return s.syncCarryIfOngoing(ctx, marketID, user)
}

// SaveMarketExpenses 覆盖保存市集费用。
func (s *Service) SaveMarketExpenses(ctx context.Context, marketID int64, expenses []model.MarketExpense, user *model.User) error {
	return s.SaveMarketExpensesVersion(ctx, marketID, expenses, user, "")
}
func (s *Service) SaveMarketExpensesVersion(ctx context.Context, marketID int64, expenses []model.MarketExpense, user *model.User, version string) error {
	clean := make([]model.MarketExpense, 0, len(expenses))
	for _, e := range expenses {
		// 计算方式要先规整：扣点类费用的 Amount 本来就是 0，
		// 不能因为"金额为 0 且没备注"被当成空行丢掉。
		calc := e.Calc
		switch calc {
		case "", model.ExpenseCalcFixed:
			calc = model.ExpenseCalcFixed
			if e.Amount == 0 && strings.TrimSpace(e.Note) == "" {
				continue
			}
			if e.Amount < 0 {
				return UserErrf("费用金额不能为负数")
			}
			e.Rate = 0
		case model.ExpenseCalcPercent, model.ExpenseCalcTimed:
			if e.Rate < 0 || e.Rate > 10000 || (!e.Timed() && e.Rate == 0) {
				return UserErrf("请填写有效的扣点比例")
			}
			if e.Timed() {
				if len(e.Changes) == 0 {
					return UserErrf("请添加调点时间和新比例，或改用统一扣点")
				}
				e.Changes = append([]model.FeeChange(nil), e.Changes...)
				sort.Slice(e.Changes, func(i, j int) bool { return e.Changes[i].Start < e.Changes[j].Start })
				for i, c := range e.Changes {
					if _, err := time.Parse(model.MarketMinute, c.Start); err != nil || c.Rate < 0 || c.Rate > 10000 {
						return UserErrf("调点时间或比例不正确")
					}
					if i > 0 && e.Changes[i-1].Start == c.Start {
						return UserErrf("同一笔费用不能在同一时间设置两次扣点")
					}
				}
			}
		default:
			return UserErrf("不支持的费用计算方式")
		}
		if !e.Timed() {
			e.Changes = nil
		}
		if _, ok := model.ExpenseCategoryLabels[e.Category]; !ok {
			e.Category = model.ExpenseOther
		}
		amount := e.Amount
		if e.IsPercent() {
			amount = 0 // 扣点金额由销售额算出，不存固定值
		}
		clean = append(clean, model.MarketExpense{
			Category: e.Category,
			Amount:   amount,
			Calc:     calc,
			Rate:     e.Rate,
			Changes:  e.Changes,
			Note:     strings.TrimSpace(e.Note),
		})
	}
	err := s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("已结算的市集不能修改费用，请先「撤销结算」")
		}
		var dateStart, dateEnd string
		if err := tx.QueryRowContext(ctx, "SELECT start_date,end_date FROM markets WHERE id=?", marketID).Scan(&dateStart, &dateEnd); err != nil {
			return err
		}
		for _, e := range clean {
			for _, c := range e.Changes {
				if c.Start[:10] < dateStart || c.Start[:10] > dateEnd {
					return UserErrf("调点日期应在市集期间（%s 至 %s），如活动延期请先修改结束日期", dateStart, dateEnd)
				}
			}
		}
		if version != "" {
			current, err := s.Store.MarketExpensesTx(ctx, tx, marketID)
			if err != nil {
				return err
			}
			if version == "legacy" {
				for _, e := range current {
					if e.Timed() {
						return UserErrf("该市集已有分时段扣点，请刷新页面后再编辑")
					}
				}
			} else if version != model.FeeVersion(current) {
				return UserErrf("费用已在其他页面修改，请刷新后核对再保存")
			}
		}
		if err := s.Store.ReplaceMarketExpenses(ctx, tx, marketID, clean); err != nil {
			return err
		}
		if err := s.refreshFeesTx(ctx, tx, marketID); err != nil {
			return err
		}
		var rules []string
		for _, e := range clean {
			if e.IsPercent() {
				rules = append(rules, e.CategoryLabel()+" "+e.Breakdown())
			}
		}
		return s.Store.Log(ctx, tx, user, "修改市集费用", "market", &marketID, strings.Join(rules, "；"))
	})
	return err
}

func (s *Service) refreshFeesTx(ctx context.Context, tx *sql.Tx, marketID int64) error {
	items, err := s.Store.MarketItemsTx(ctx, tx, marketID)
	if err != nil {
		return err
	}
	expenses, err := s.Store.MarketExpensesTx(ctx, tx, marketID)
	if err != nil {
		return err
	}
	records, err := s.Store.MarketRecordsTx(ctx, tx, marketID)
	if err != nil {
		return err
	}
	if err := model.ValidateFeeHistory(expenses, items, records); err != nil {
		return UserErrf("%s", err)
	}
	return s.Store.SaveMarketTotals(ctx, tx, marketID, model.ComputeTotals(items, expenses, records))
}

func (s *Service) RefreshMarketTotals(ctx context.Context, marketID int64) error {
	return s.Store.Tx(ctx, func(tx *sql.Tx) error { return s.refreshFeesTx(ctx, tx, marketID) })
}

// PostMarketCarry 市集备货出库：把带走的货从仓库扣掉。
//
// 用户反馈：总库存没有减去市集消耗的货。
// 原因是库存只在**结算时**才按 sold/tasting/gift/loss 扣减，
// 市集还在进行中时，带去的货已经离开仓库，账上却还是满的。
//
// 这里在备货/进行中就把 carried_qty 扣掉；结算时再把这部分
// **全额对冲回库**，然后按实际消耗（销售/试饮/赠送/损耗）扣减。
// 净结果与原来完全一致，但进行中的库存是对的。
func (s *Service) PostMarketCarry(ctx context.Context, marketID int64, user *model.User) error {
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return err
	}
	if m == nil {
		return UserErrf("市集不存在")
	}
	if m.IsSettled() {
		return nil // 已结算的市集由结算逻辑负责
	}
	cfg, err := s.Store.Settings(ctx)
	if err != nil {
		return err
	}
	var userID *int64
	if user != nil {
		uid := user.ID
		userID = &uid
	}
	occurred := m.StartDate
	if occurred == "" {
		occurred = m.EndDate
	}
	return s.Store.Tx(ctx, func(tx *sql.Tx) error {
		// 备货量可能被改过：只补差额，不删流水。
		// 库存缓存值由 Poster 增量维护，删流水会把它算错。
		posted, err := s.Store.MarketCarryPosted(ctx, tx, marketID)
		if err != nil {
			return err
		}
		poster := s.NewPoster(ctx, tx, cfg.AllowNegative)
		ref := marketID
		for i := range m.Items {
			it := &m.Items[i]
			delta := -it.CarriedQty - posted[it.ProductID]
			if delta == 0 {
				continue
			}
			if _, err := poster.Post(PostRequest{
				ProductID:  it.ProductID,
				Qty:        delta,
				OccurredOn: occurred,
				Reason:     model.ReasonMarketCarry,
				RefType:    "market",
				RefID:      &ref,
				RefCode:    m.Code,
				Note:       m.Name + " 备货出库",
				UserID:     userID,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// SettleMarket 结算市集：扣减库存、锁定成本快照、固化损益。
func (s *Service) SettleMarket(ctx context.Context, marketID int64, user *model.User) error {
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return err
	}
	if m == nil {
		return UserErrf("市集不存在")
	}
	if m.IsSettled() {
		return UserErrf("该市集已经结算过了")
	}
	cfg, err := s.Store.Settings(ctx)
	if err != nil {
		return err
	}
	var userID *int64
	if user != nil {
		uid := user.ID
		userID = &uid
	}

	occurred := m.EndDate
	if occurred == "" {
		occurred = m.StartDate
	}

	return s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("该市集已经结算过了，请刷新页面")
		}

		// 结算必须读取拿到写锁后的流水，防止漏掉另一台收银设备刚提交的扫码。
		m.Items, err = s.Store.MarketItemsTx(ctx, tx, marketID)
		if err != nil {
			return err
		}
		m.Expenses, err = s.Store.MarketExpensesTx(ctx, tx, marketID)
		if err != nil {
			return err
		}
		if len(m.Items) == 0 {
			return UserErrf("请先添加产品并填写试饮/销售数量，然后再结算")
		}
		active := false
		for _, it := range m.Items {
			if it.OutQty() != 0 {
				active = true
				break
			}
		}
		if !active {
			return UserErrf("所有产品的数量都是 0，没有需要扣减的库存")
		}

		poster := s.NewPoster(ctx, tx, cfg.AllowNegative)
		ref := marketID
		items := make([]model.MarketItem, len(m.Items))
		copy(items, m.Items)
		carryPosted, err := s.Store.MarketCarryPosted(ctx, tx, marketID)
		if err != nil {
			return err
		}

		for i := range items {
			it := &items[i]
			// 市集锁定经营成本，库存流水仍由 Poster 按库存均价计价。
			cost := it.CostBasis()
			it.UnitCost = &cost

			base := PostRequest{
				ProductID:  it.ProductID,
				OccurredOn: occurred,
				RefType:    "market",
				RefID:      &ref,
				RefCode:    m.Code,
				Note:       m.Name,
				UserID:     userID,
			}
			type line struct {
				qty    model.Qty
				reason string
			}
			// 备货已经带离仓库：把**实际记过的那部分**对冲回库，
			// 再按真实消耗扣减。
			// 用已记数（而不是 carried_qty）是为了兼容
			// "计划中 → 直接结算"这种从没记过备货的情况——
			// 那时若按 carried_qty 回库，库存会凭空变多。
			if posted, ok := carryPosted[it.ProductID]; ok && posted != 0 {
				req := base
				req.Qty = -posted
				req.Reason = model.ReasonMarketCarry
				req.Note = m.Name + " 备货对冲"
				if _, err := poster.Post(req); err != nil {
					return err
				}
			}
			lines := []line{
				{it.SoldQty, model.ReasonMarketSale},
				{it.TastingQty, model.ReasonMarketTasting},
				{it.GiftQty, model.ReasonMarketGift},
				{it.LossQty, model.ReasonMarketLoss},
			}
			for _, ln := range lines {
				if ln.qty == 0 {
					continue
				}
				req := base
				req.Qty = -ln.qty
				req.Reason = ln.reason
				if _, err := poster.Post(req); err != nil {
					return err
				}
			}
			if err := s.Store.SetMarketItemCost(ctx, tx, it.ID, cost); err != nil {
				return err
			}
			// 逐笔记录也锁定同一成本，保证撤销结算前后损益口径一致
			if err := s.Store.SetMarketRecordCost(ctx, tx, marketID, it.ProductID, cost); err != nil {
				return err
			}
		}

		records, err := s.Store.MarketRecordsTx(ctx, tx, marketID)
		if err != nil {
			return err
		}
		if err := model.ValidateFeeHistory(m.Expenses, items, records); err != nil {
			return UserErrf("%s", err)
		}
		totals := model.ComputeTotals(items, m.Expenses, records)
		if err := s.Store.MarkMarketSettled(ctx, tx, marketID, store.Now(), userID, totals); err != nil {
			return err
		}
		return s.Store.Log(ctx, tx, user, "市集结算", "market", &marketID,
			m.Name+" 净利润 "+totals.NetProfit.String())
	})
}

// UnsettleMarket 撤销结算：回滚库存并恢复为可编辑状态。
func (s *Service) UnsettleMarket(ctx context.Context, marketID int64, user *model.User) error {
	m, err := s.Store.MarketByID(ctx, marketID)
	if err != nil {
		return err
	}
	if m == nil {
		return UserErrf("市集不存在")
	}
	if !m.IsSettled() {
		return UserErrf("该市集尚未结算，无需撤销")
	}
	err = s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st != model.MarketSettled {
			return UserErrf("该市集状态已变化，请刷新页面后重试")
		}
		moves, err := s.Store.MovementsByRef(ctx, tx, "market", marketID)
		if err != nil {
			return err
		}
		affected := make(map[int64]bool, len(moves))
		for _, mv := range moves {
			affected[mv.ProductID] = true
		}
		if err := s.Store.DeleteMovementsByRef(ctx, tx, "market", marketID); err != nil {
			return err
		}
		if err := s.Store.ClearMarketItemCosts(ctx, tx, marketID); err != nil {
			return err
		}
		if err := s.Store.ClearMarketRecordCosts(ctx, tx, marketID); err != nil {
			return err
		}
		if err := s.RebuildAffected(ctx, tx, affected); err != nil {
			return err
		}
		totals := model.ComputeTotals(liveItems(m.Items), m.Expenses, liveRecords(m.Records))
		if err := s.Store.MarkMarketUnsettled(ctx, tx, marketID, totals); err != nil {
			return err
		}
		return s.Store.Log(ctx, tx, user, "撤销市集结算", "market", &marketID, m.Name)
	})
	if err != nil {
		return err
	}
	// 撤销后状态回到「进行中」，而刚才把该市集的流水（含备货）全删了，
	// 货其实还在市集上，所以要把备货出库重新记上。
	return s.PostMarketCarry(ctx, marketID, user)
}

// DeleteMarket 删除市集（已结算需先撤销）。
func (s *Service) DeleteMarket(ctx context.Context, marketID int64, user *model.User) error {
	return s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if errors.Is(err, store.ErrNotFound) {
			return UserErrf("市集不存在")
		}
		if err != nil {
			return err
		}
		if st == model.MarketSettled {
			return UserErrf("已结算的市集不能删除，请先「撤销结算」")
		}
		if err := s.Store.DeleteMarket(ctx, tx, marketID); err != nil {
			return err
		}
		return s.Store.Log(ctx, tx, user, "删除市集", "market", &marketID, "")
	})
}

// CorrectMarketCost 只修正选中单品的损益快照，保留库存流水和原结算时间。
func (s *Service) CorrectMarketCost(ctx context.Context, mid, itemID int64, previous, reference model.Money, user *model.User) error {
	return s.Store.Tx(ctx, func(tx *sql.Tx) error {
		st, err := s.Store.MarketStatusTx(ctx, tx, mid)
		if err != nil {
			return err
		}
		if st != model.MarketSettled {
			return UserErrf("仅已结算市集可校正成本")
		}
		items, err := s.Store.MarketItemsTx(ctx, tx, mid)
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.ID != itemID {
				continue
			}
			if !it.ReferenceDiffers() || it.CostBasis() != previous || it.CostPrice != reference {
				return UserErrf("成本已变化，请刷新后核对")
			}
			if err := s.Store.SetMarketItemCost(ctx, tx, it.ID, it.CostPrice); err != nil {
				return err
			}
			if err := s.Store.SetMarketRecordCost(ctx, tx, mid, it.ProductID, it.CostPrice); err != nil {
				return err
			}
			if err := s.refreshFeesTx(ctx, tx, mid); err != nil {
				return err
			}
			return s.Store.Log(ctx, tx, user, "校正市集成本", "market", &mid, fmt.Sprintf("%s (#%d) %s → %s", it.ProductSKU, it.ProductID, previous.Plain4(), reference.Plain4()))
		}
		return UserErrf("未找到本场单品")
	})
}

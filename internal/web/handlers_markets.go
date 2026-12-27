package web

import (
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"

	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
	"icewine-erp/internal/store"
)

// marketRow 市集列表行（含实时损益）。
type marketRow struct {
	Market model.Market
	Totals model.MarketTotals
}

// ---------------------------------------------------------------- 市集列表

func (s *Server) handleMarketList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := newFormReader(r)
	filter := store.MarketFilter{
		Keyword: f.Str("q"),
		Status:  f.Str("status"),
		From:    f.Str("from"),
		To:      f.Str("to"),
		Sort:    f.Str("sort"),
	}
	markets, err := s.svc.Store.ListMarkets(ctx, filter)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	rows := make([]marketRow, 0, len(markets))
	var summary model.MarketTotals
	var totalSold, totalTasting model.Qty
	for _, m := range markets {
		t := m.Totals()
		rows = append(rows, marketRow{Market: m, Totals: t})
		summary.Revenue += t.Revenue
		summary.CogsSold += t.CogsSold
		summary.TastingCost += t.TastingCost
		summary.LossCost += t.LossCost
		summary.ExpenseCost += t.ExpenseCost
		summary.NetProfit += t.NetProfit
		totalSold += m.SoldQty()
		totalTasting += m.TastingQty()
	}
	// 带动倍数是倍数不是百分比（同样踩过 ×100 的坑）
	conversion := 0.0
	if totalTasting != 0 {
		conversion = float64(totalSold) / float64(totalTasting)
	}

	// 正在进行的那场放到最上面，方便现场一键进收银台
	var (
		ongoing        *model.Market
		ongoingRevenue model.Money
		ongoingOrders  int
	)
	for i := range rows {
		if rows[i].Market.Status == model.MarketOngoing {
			ongoing = &rows[i].Market
			ongoingRevenue = rows[i].Totals.Revenue
			ongoingOrders = rows[i].Market.SaleCount()
			break
		}
	}

	noCache(w)
	page := s.newPage(r, "市集活动", "markets")
	page["Rows"] = rows
	page["Ongoing"] = ongoing
	page["OngoingRevenue"] = ongoingRevenue
	page["OngoingSaleCount"] = ongoingOrders
	page["Summary"] = summary
	page["Count"] = len(rows)
	page["TotalSold"] = totalSold
	page["TotalTasting"] = totalTasting
	page["Conversion"] = conversion
	page["StatusOptions"] = model.MarketStatusFilterOptions
	page["Keyword"] = filter.Keyword
	page["Status"] = filter.Status
	page["From"] = filter.From
	page["To"] = filter.To
	page["Sort"] = filter.Sort
	page["ShowCost"] = canEdit(r, PermReportView)
	page["CanManage"] = canEdit(r, PermMarketManage)
	page["CanSettle"] = canEdit(r, PermMarketSettle)
	if err := s.rnd.Render(w, "markets/list", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ---------------------------------------------------------------- 市集表单

func (s *Server) handleMarketForm(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := pathID(r, "id")
	isNew := id == 0

	var market *model.Market
	if !isNew {
		var err error
		market, err = s.svc.Store.MarketByID(ctx, id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if market == nil {
			s.notFound(w, r, "市集不存在")
			return
		}
	} else {
		market = &model.Market{StartDate: store.Today(), EndDate: store.Today()}
	}

	noCache(w)
	page := s.newPage(r, "市集活动", "markets")
	page["Market"] = market
	page["PlannedStatus"] = model.MarketPlanned
	page["OngoingStatus"] = model.MarketOngoing
	page["IsNew"] = isNew
	page["Today"] = store.Today()
	page["FormAction"] = "/markets/new"
	if !isNew {
		page["FormAction"] = "/markets/" + strconv.FormatInt(id, 10) + "/edit"
		page["Totals"] = market.Totals()
	}
	if err := s.rnd.Render(w, "markets/form", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) handleMarketSave(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := pathID(r, "id")
	f := newFormReader(r)
	in := service.MarketInput{
		ID:        id,
		Name:      f.Required("name", "市集名称"),
		Venue:     f.Str("venue"),
		City:      f.Str("city"),
		Organizer: f.Str("organizer"),
		StartDate: f.Str("start_date"),
		EndDate:   f.Str("end_date"),
		Notes:     f.Str("notes"),
	}
	fallback := "/markets"
	if id > 0 {
		fallback = "/markets/" + strconv.FormatInt(id, 10) + "/edit"
	}
	if err := f.Err(); err != nil {
		s.fail(w, r, fallback, err)
		return
	}
	newID, err := s.svc.SaveMarket(ctx, in, userFrom(r))
	if err != nil {
		s.fail(w, r, fallback, err)
		return
	}
	target := "/markets/" + strconv.FormatInt(newID, 10)
	if id > 0 {
		s.ok(w, r, target, "市集信息已更新")
		return
	}
	s.ok(w, r, target, "市集已创建，接下来添加产品并填写试饮与销售数量")
}

// ---------------------------------------------------------------- 市集详情

// marketPanelData 组装市集面板数据（明细 + 费用 + 损益 + 可选产品）。
func (s *Server) marketPanelData(r *http.Request, marketID int64) (map[string]any, error) {
	m, err := s.svc.Store.MarketByID(r.Context(), marketID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, service.UserErrf("市集不存在")
	}

	all, err := s.productOptions(r)
	if err != nil {
		return nil, err
	}
	added := make(map[int64]bool, len(m.Items))
	for _, it := range m.Items {
		added[it.ProductID] = true
	}
	available := make([]ProductOption, 0, len(all))
	for _, o := range all {
		if !added[o.ID] {
			available = append(available, o)
		}
	}

	// 未结算时才检查库存是否够
	var shortages []string
	if !m.IsSettled() {
		for _, it := range m.Items {
			if it.OutQty() > it.StockQty {
				shortages = append(shortages, fmt.Sprintf("%s：需要 %s %s，当前库存仅 %s",
					it.ProductName, it.OutQty(), it.UnitOrDefault(), it.StockQty))
			}
		}
	}

	return map[string]any{
		"Market":            m,
		"Profits":           m.ProductProfits(),
		"EntryOpen":         strings.Contains(r.URL.Path, "/items"),
		"FeesOpen":          strings.HasSuffix(r.URL.Path, "/expenses"),
		"Totals":            m.Totals(),
		"AvailableProducts": available,
		"Shortages":         shortages,
		"ExpenseCategories": model.ExpenseCategoryOptions,
		"FeeVersion":        model.FeeVersion(m.Expenses),
		"ExpenseCalcs":      model.ExpenseCalcOptions,
		"Fees":              m.FeeReport(),
		"EmptyExpense":      model.MarketExpense{Calc: model.ExpenseCalcFixed},
		"ShowCost":          canEdit(r, PermReportView),
		"CanManage":         canEdit(r, PermMarketManage),
		"CanSettle":         canEdit(r, PermMarketSettle),
		"RowError":          "",
		"RowErrorID":        int64(0),
		// 现场状态「开始 / 改回计划中」两个按钮的 hidden 值。
		// 之前只有表单页 handleMarketForm 传了这两个键，
		// 详情页（以及 HTMX 重渲染 market_panel）没有 → value="" →
		// 提交空 status → SetMarketStatus 报「不支持的状态」，点了没反应。
		"PlannedStatus": model.MarketPlanned,
		"OngoingStatus": model.MarketOngoing,
	}, nil
}

func (s *Server) handleMarketDetail(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	panel, err := s.marketPanelData(r, id)
	if err != nil {
		if _, ok := service.AsUserError(err); ok {
			s.notFound(w, r, "市集不存在或已被删除")
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	noCache(w)
	page := s.newPage(r, "市集活动", "markets")
	for k, v := range panel {
		page[k] = v
	}
	if err := s.rnd.Render(w, "markets/detail", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// renderMarketPanel 重新渲染面板片段（HTMX 局部刷新）。
func (s *Server) renderMarketPanel(w http.ResponseWriter, r *http.Request, marketID int64) {
	// 兜底：不是 HTMX 请求（普通表单提交 / 没有 JS）时，
	// 不能把这个片段当整页回给浏览器（会没有 CSS，页面错乱）。
	// 整页跳回市集详情。
	if !isHTMX(r) {
		s.redirect(w, r, "/markets/"+strconv.FormatInt(marketID, 10))
		return
	}
	panel, err := s.marketPanelData(r, marketID)
	if err != nil {
		s.failPartial(w, r, "markets/detail", "market_panel", nil, err)
		return
	}
	if err := s.rnd.RenderPartial(w, "markets/detail", "market_panel", panel); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ---------------------------------------------------------------- 明细维护

func (s *Server) handleMarketStatus(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	target := "/markets/" + strconv.FormatInt(id, 10)
	f := newFormReader(r)
	status := f.Str("status")
	if err := s.svc.SetMarketStatus(r.Context(), id, status, userFrom(r)); err != nil {
		s.fail(w, r, target, err)
		return
	}
	s.ok(w, r, target, "市集状态已更新为「"+model.MarketStatusLabels[status]+"」")
}

func (s *Server) handleMarketItemAdd(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	f := newFormReader(r)
	productID := f.ID("product_id", "产品")
	var price *model.Money
	if f.Str("unit_price") != "" {
		v := f.Money("unit_price", "本场售价")
		price = &v
	}
	err := f.Err()
	if err == nil {
		_, err = s.svc.AddMarketProductAtPrice(r.Context(), id, productID, price, userFrom(r))
	}
	if err != nil {
		panel, e := s.marketPanelData(r, id)
		if e != nil {
			http.Error(w, userMessage(e), 400)
			return
		}
		panel["RowError"] = userMessage(err)
		if e = s.rnd.RenderPartial(w, "markets/detail", "market_panel", panel); e != nil {
			http.Error(w, e.Error(), 500)
		}
		return
	}
	s.renderMarketPanel(w, r, id)
}

func (s *Server) handleMarketItemUpdate(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	itemID := pathID(r, "itemID")
	f := newFormReader(r)
	up := service.MarketItemUpdate{
		CarriedQty:  f.Qty("carried_qty", "带去数量"),
		TastingQty:  f.Qty("tasting_qty", "试饮数量"),
		SoldQty:     f.Qty("sold_qty", "销售数量"),
		GiftQty:     f.Qty("gift_qty", "赠送数量"),
		LossQty:     f.Qty("loss_qty", "损耗数量"),
		UnitPrice:   f.Money("unit_price", "售价"),
		DiscountAmt: f.Money("discount_amt", "优惠金额"),
		Note:        f.Str("note"),
	}

	err := f.Err()
	if err == nil {
		err = s.svc.UpdateMarketItemRow(r.Context(), id, itemID, up, userFrom(r))
	}
	if err == nil {
		s.renderMarketPanel(w, r, id)
		return
	}

	// 保存失败：保留用户刚输入的内容并提示原因
	msg, ok := service.AsUserError(err)
	if !ok {
		msg = "保存失败，请重试"
	}
	panel, perr := s.marketPanelData(r, id)
	if perr != nil {
		s.failPartial(w, r, "markets/detail", "market_panel", nil, perr)
		return
	}
	if m, ok := panel["Market"].(*model.Market); ok {
		for i := range m.Items {
			if m.Items[i].ID == itemID {
				m.Items[i].CarriedQty = up.CarriedQty
				m.Items[i].TastingQty = up.TastingQty
				m.Items[i].SoldQty = up.SoldQty
				m.Items[i].GiftQty = up.GiftQty
				m.Items[i].LossQty = up.LossQty
				m.Items[i].UnitPrice = up.UnitPrice
				m.Items[i].DiscountAmt = up.DiscountAmt
				m.Items[i].Note = up.Note
			}
		}
		// 录入失败时保留草稿，不让未保存的数量改变损益汇总。
	}
	panel["RowError"] = msg
	panel["RowErrorID"] = itemID
	if err := s.rnd.RenderPartial(w, "markets/detail", "market_panel", panel); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (s *Server) handleMarketItemDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	itemID := pathID(r, "itemID")
	target := "/markets/" + strconv.FormatInt(id, 10)
	if err := s.svc.DeleteMarketItemRow(r.Context(), id, itemID, userFrom(r)); err != nil {
		if isHTMX(r) {
			s.failPartial(w, r, "markets/detail", "market_panel", nil, err)
		} else {
			s.fail(w, r, target, err)
		}
		return
	}
	if !isHTMX(r) {
		// 普通表单提交（没有 JS）：整页跳回详情，不能把 market_panel
		// 片段当整页回给浏览器（那会没有 CSS，图标被放大成一片乱码）。
		s.ok(w, r, target, "已删除该产品行")
		return
	}
	s.renderMarketPanel(w, r, id)
}

// ---------------------------------------------------------------- 费用

func (s *Server) handleMarketExpenses(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	fail := func(err error) {
		if !isHTMX(r) {
			s.fail(w, r, "/markets/"+itoa(id)+"#market-fees", err)
			return
		}
		w.Header().Set("HX-Retarget", "#fee-error")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, html.EscapeString(userMessage(err)))
	}
	if err := r.ParseForm(); err != nil {
		fail(service.UserErrf("费用表单不完整，请刷新后重试"))
		return
	}
	f := newFormReader(r)
	categories := f.List("category")
	amounts := f.List("amount")
	calcs := f.List("calc")
	rates := f.List("rate")
	notes := f.List("note")

	if len(categories) == 0 && f.Str("fee_version") == "" {
		fail(service.UserErrf("未收到费用数据"))
		return
	}
	// 旧版纯固定金额表单不含计算方式与比例。
	if len(calcs) == 0 && len(rates) == 0 && f.Str("fee_version") == "" {
		calcs = make([]string, len(categories))
		rates = make([]string, len(categories))
	}
	if len(categories) != len(calcs) || len(amounts) != len(categories) || len(rates) != len(categories) {
		fail(service.UserErrf("费用字段不完整，请刷新后重试"))
		return
	}
	// 说明：表单里的「金额」和「比例」输入框是按计算方式只读（不是 disabled）。
	// 以前用 :disabled：浏览器不会提交被禁用的输入 → amount[] / rate[] 两个
	// 并列数组有的行少一个 → 按位置对不上（比如「第 2 行请填写比例」→ 存不进去）。
	// 现在两个字段都会提交，由这里把用不到的那个规整掉。
	expenses := make([]model.MarketExpense, 0, len(categories))
	for i := range categories {
		calc := at(calcs, i)
		var amount model.Money
		var rate int
		var changes []model.FeeChange
		if calc == model.ExpenseCalcTimed || calc == model.ExpenseCalcPercent {
			rate = parseRatePercent(at(rates, i))
			if rate < 0 || rate > 10000 || (rate == 0 && calc == model.ExpenseCalcPercent) {
				f.AddError("第 %d 行请填写有效的扣点比例，最多两位小数", i+1)
				continue
			}
			if calc == model.ExpenseCalcTimed {
				key := at(f.List("fee_key"), i)
				starts, values := f.List("start_"+key), f.List("pct_"+key)
				if key == "" || len(starts) == 0 || len(starts) != len(values) {
					f.AddError("第 %d 行请完整填写分时段扣点", i+1)
					continue
				}
				for j, start := range starts {
					changes = append(changes, model.FeeChange{Start: start, Rate: parseRatePercent(values[j])})
				}
			}
		} else {
			var err error
			amount, err = model.ParseMoney(at(amounts, i))
			if err != nil {
				f.AddError("第 %d 行费用金额格式不正确", i+1)
				continue
			}
		}
		expenses = append(expenses, model.MarketExpense{
			Category: at(categories, i),
			Amount:   amount,
			Calc:     calc,
			Rate:     rate,
			Changes:  changes,
			Note:     at(notes, i),
		})
	}
	if err := f.Err(); err != nil {
		fail(err)
		return
	}
	version := f.Str("fee_version")
	if version == "" {
		version = "legacy"
	}
	if err := s.svc.SaveMarketExpensesVersion(r.Context(), id, expenses, userFrom(r), version); err != nil {
		fail(err)
		return
	}
	s.renderMarketPanel(w, r, id)
}

// ---------------------------------------------------------------- 结算

func (s *Server) handleMarketSettle(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	target := "/markets/" + strconv.FormatInt(id, 10)
	if err := s.svc.SettleMarket(r.Context(), id, userFrom(r)); err != nil {
		s.fail(w, r, target, err)
		return
	}
	s.ok(w, r, target, "已结算：库存已扣减，成本与利润已锁定")
}

func (s *Server) handleMarketUnsettle(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	target := "/markets/" + strconv.FormatInt(id, 10)
	if err := s.svc.UnsettleMarket(r.Context(), id, userFrom(r)); err != nil {
		s.fail(w, r, target, err)
		return
	}
	s.ok(w, r, target, "已撤销结算，库存已回滚，可继续修改明细")
}

func (s *Server) handleMarketDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if err := s.svc.DeleteMarket(r.Context(), id, userFrom(r)); err != nil {
		s.fail(w, r, "/markets/"+strconv.FormatInt(id, 10), err)
		return
	}
	s.ok(w, r, "/markets", "市集已删除")
}

// handleMarketItemsCopyLast 一键沿用上一场市集的产品清单。
func (s *Server) handleMarketItemsCopyLast(w http.ResponseWriter, r *http.Request) {
	marketID := pathID(r, "id")
	n, err := s.svc.CopyLastMarketItems(r.Context(), marketID, userFrom(r))
	if err != nil {
		s.failPartial(w, r, "markets/detail", "market_panel", nil, err)
		return
	}
	s.setFlash(w, "success", fmt.Sprintf("已沿用上一场的 %d 个产品，记得核对带去数量", n))
	s.renderMarketPanel(w, r, marketID)
}

// handleMarketItemsAddAll 把全部在售产品加入本场。
func (s *Server) handleMarketItemsAddAll(w http.ResponseWriter, r *http.Request) {
	marketID := pathID(r, "id")
	n, err := s.svc.AddAllActiveProducts(r.Context(), marketID, userFrom(r))
	if err != nil {
		s.failPartial(w, r, "markets/detail", "market_panel", nil, err)
		return
	}
	s.setFlash(w, "success", fmt.Sprintf("已加入 %d 个在售产品", n))
	s.renderMarketPanel(w, r, marketID)
}

// parseRatePercent 把「3」「2.5」「3%」转成万分比（300 / 250）。
func parseRatePercent(raw string) int {
	v := strings.TrimSpace(raw)
	v = strings.TrimSuffix(v, "%")
	v = strings.TrimSpace(v)
	parts := strings.Split(v, ".")
	if len(parts) > 2 || parts[0] == "" {
		return -1
	}
	for _, p := range parts {
		for _, c := range p {
			if c < '0' || c > '9' {
				return -1
			}
		}
	}
	n, err := strconv.Atoi(parts[0])
	if err != nil || n > 100 {
		return -1
	}
	frac := 0
	if len(parts) == 2 {
		if len(parts[1]) > 2 || parts[1] == "" {
			return -1
		}
		frac, _ = strconv.Atoi((parts[1] + "00")[:2])
	}
	return n*100 + frac
}

func (s *Server) handleMarketReferenceCost(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	target := "/markets/" + strconv.FormatInt(id, 10) + "#product-profits"
	item, err := strconv.ParseInt(r.PostFormValue("item_id"), 10, 64)
	old, e1 := model.ParseMoney(r.PostFormValue("previous"))
	price, e2 := model.ParseMoney(r.PostFormValue("reference"))
	if err != nil || e1 != nil || e2 != nil || r.PostFormValue("previous") == "" {
		s.fail(w, r, target, service.UserErrf("请刷新页面后重新核对成本"))
		return
	}
	if err := s.svc.CorrectMarketCost(r.Context(), id, item, old, price, userFrom(r)); err != nil {
		s.fail(w, r, target, err)
		return
	}
	s.ok(w, r, target, "已按参考成本价更新该单品及整场利润，库存未变")
}

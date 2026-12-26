package web

import (
	"net/http"
	"net/url"
	"sort"
	"strings"

	"icewine-erp/internal/model"
	"icewine-erp/internal/store"
)

const ecPageSize = 50

// handleEcommerce 电商平台账单首页：导入入口 + 待绑定商品 + 订单列表。
func (s *Server) handleEcommerce(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	platform := s.ecPlatform(r)

	fr := newFormReader(r)
	pageNo := fr.Int("page", "页码")
	if pageNo < 1 {
		pageNo = 1
	}
	// 下单月份多选：订单列表按平台 + 月份筛选
	months, _ := s.svc.Store.EcOrderMonths(ctx, platform)
	monthCounts, _ := s.svc.Store.EcOrderMonthCounts(ctx, platform)
	selMonths := selectedValues(r, "month", nil)
	base := store.EcOrderFilter{
		Platform:  platform,
		Status:    fr.Str("status"),
		Keyword:   fr.Str("q"),
		From:      fr.Str("from"),
		To:        fr.Str("to"),
		Unmatched: fr.Str("unmatched") == "1",
		Months:    selMonths,
		Limit:     ecPageSize,
	}
	total, err := s.svc.Store.CountEcOrders(ctx, base)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if pageNo > 1 && pageNo > (total+ecPageSize-1)/ecPageSize {
		pageNo = max(1, (total+ecPageSize-1)/ecPageSize)
	}
	f := base
	f.Offset = (pageNo - 1) * ecPageSize
	orders, err := s.svc.Store.ListEcOrders(ctx, f)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	unmatched, _ := s.svc.Store.EcUnmatched(ctx, platform, 100)
	unmatchedLines, _ := s.svc.Store.CountEcUnmatched(ctx, platform)
	statuses, _ := s.svc.Store.EcOrderStatusCounts(ctx, platform)

	// 绑定用的产品候选（顺带把已有电商商品ID 带上，方便显示"已绑定"）
	products, _ := s.svc.Store.ListProducts(ctx, store.ProductFilter{Sort: "name"})
	links, _ := s.svc.Store.AllProductLinks(ctx)
	opts := make([]map[string]any, 0, len(products))
	for _, p := range products {
		opts = append(opts, map[string]any{
			"id":    p.ID,
			"label": p.Name + " · " + p.SKU,
			"links": len(links[p.ID]),
		})
	}

	var flat []model.ProductEcLink
	for _, list := range links {
		for _, link := range list {
			if link.Platform == platform {
				flat = append(flat, link)
			}
		}
	}
	sort.Slice(flat, func(i, j int) bool { return flat[i].ID < flat[j].ID })

	totals, err := s.svc.Store.EcOrderTotals(ctx, base)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	revenue, cost, missing, lines := totals.Revenue, totals.Cost, totals.Missing, totals.Lines
	noCache(w)
	page := s.newPage(r, "电商平台账单", "ecommerce")
	page["Platform"] = platform
	page["PlatformLabel"] = model.EcPlatformLabel(platform)
	page["PlatformOptions"] = model.EcPlatformOptions()
	page["Orders"] = orders
	page["MissingLines"] = totals.MissingLines
	page["ReturnURL"] = r.URL.RequestURI()
	page["Total"] = total
	page["Page"] = pageNo
	page["PageSize"] = ecPageSize
	page["HasPrev"] = pageNo > 1
	page["HasNext"] = pageNo*ecPageSize < total
	page["PrevURL"] = withPage(r, pageNo-1)
	page["NextURL"] = withPage(r, pageNo+1)
	page["TotalPages"] = (total + ecPageSize - 1) / ecPageSize
	// 月份 chips（多选）
	monthChips := FilterBar{Title: "下单月份", Multi: true,
		Hint: "可多选；不选则显示全部月份"}
	for _, m := range months {
		active := false
		for _, x := range selMonths {
			if x == m {
				active = true
			}
		}
		monthChips.Chips = append(monthChips.Chips, FilterChip{
			Value: m, Label: m, Active: active,
			Count: monthCounts[m],
		})
	}
	page["MonthCount"] = len(selMonths)
	page["OrderResetURL"] = "/ecommerce?" + url.Values{"platform": {platform}}.Encode()
	page["UnmatchedURL"] = setQuery(r, "unmatched", []string{"1"}, "msg")
	page["MonthChips"] = monthChips
	page["Status"] = f.Status
	page["Keyword"] = f.Keyword
	page["From"] = f.From
	page["To"] = f.To
	page["UnmatchedOnly"] = f.Unmatched
	// 待绑定的商品ID 里，有些可能已经在别的产品上绑过了——
	// 直接标出来，省得用户试一次才知道。
	for i := range unmatched {
		for _, l := range flat {
			if l.Platform == platform && l.EcProductID == unmatched[i].EcProductID {
				unmatched[i].BoundTo = l.ProductName
				unmatched[i].BoundID = l.ProductID
				break
			}
		}
	}
	page["Unmatched"] = unmatched
	page["UnmatchedLines"] = unmatchedLines
	page["Statuses"] = statuses
	page["ProductOptions"] = opts
	page["Links"] = flat
	page["Revenue"] = revenue
	page["Cost"] = cost
	page["Profit"] = revenue - missing - cost
	page["KnownRevenue"] = revenue - missing
	page["MissingCostAmount"] = missing
	page["LineCount"] = lines
	if msg := fr.Str("msg"); msg != "" {
		page["Flash"] = []Flash{{Level: "info", Text: msg}}
	}
	if err := s.rnd.Render(w, "ecommerce", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// handleEcOrderDetail 单张平台订单。
func (s *Server) handleEcOrderDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := pathID(r, "id")
	order, err := s.svc.Store.EcOrderByID(ctx, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if order == nil {
		s.notFound(w, r, "订单不存在")
		return
	}
	products, _ := s.svc.Store.ListProducts(ctx, store.ProductFilter{Sort: "name"})
	noCache(w)
	page := s.newPage(r, "订单详情", "ecommerce")
	page["Order"] = order
	page["BackURL"] = "/ecommerce?platform=" + url.QueryEscape(order.Platform)
	if u, e := url.Parse(r.URL.Query().Get("back")); e == nil && !u.IsAbs() && u.Host == "" && u.Path == "/ecommerce" {
		page["BackURL"] = "/ecommerce?" + u.Query().Encode()
	}
	page["PlatformLabel"] = model.EcPlatformLabel(order.Platform)
	page["Products"] = products
	if err := s.rnd.Render(w, "ecommerce_order", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ecPlatform 当前查看的平台，默认淘宝。
func (s *Server) ecPlatform(r *http.Request) string {
	p := strings.TrimSpace(r.URL.Query().Get("platform"))
	if p == "" {
		return model.EcTaobao
	}
	return p
}

// handleOrderSettleMode 把订单标记为线下结算 / 恢复平台结算。
func (s *Server) handleOrderSettleMode(w http.ResponseWriter, r *http.Request) {
	fr := newFormReader(r)
	platform := s.ecPlatform(r)
	orderNo := fr.Str("order_no")
	mode := fr.Str("mode")
	if mode == "" {
		mode = model.SettleModeOffline
	}
	periods, hasPeriod := r.URL.Query()["period"]
	if !hasPeriod && fr.Str("period") != "" {
		periods = []string{fr.Str("period")}
		hasPeriod = true
	}
	q := url.Values{"platform": {platform}}
	if hasPeriod {
		q["period"] = periods
	}
	back := "/ecommerce/reconcile?" + q.Encode()
	if fr.Str("from") == "orders" {
		back = "/ecommerce?platform=" + platform
	}
	if err := s.svc.SetOrderSettleMode(r.Context(), platform, orderNo, mode, userFrom(r)); err != nil {
		s.fail(w, r, back, err)
		return
	}
	msg := "已标记为线下结算，这一单不再参与平台结算"
	if mode == model.SettleModePlatform {
		msg = "已恢复为平台结算"
	}
	s.ok(w, r, back, msg)
}

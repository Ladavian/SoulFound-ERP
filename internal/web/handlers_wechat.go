package web

import (
	"strings"

	"icewine-erp/internal/model"
	"icewine-erp/internal/service"
)

// ---------------------------------------------------------------- 微信小店
//
// 微信小店导出两份文件，结构与淘宝/京东都不同：
//   订单列表  快递订单表，一行一单；商品列在后面（商品名称 / 商品编码(平台) /
//             商品数量 / 商品实际价格），金额列是 订单实际支付金额 / 实际收款金额
//   资金流水  一行一笔动账：动帐类型（订单支付 / 平台优惠补贴 / 技术服务费…）
//             + 收支类型（收入/支出）+ 收支金额 + 关联订单号 + 记账时间
// 结算口径与淘宝、京东一致：只承担平台费用与增值税。

// isWechatOrders 微信小店订单列表。
func isWechatOrders(sh importSheet) bool {
	j := strings.Join(sh.Headers, " ")
	return strings.Contains(j, "订单实际支付金额") && strings.Contains(j, "商品编码(平台)")
}

// isWechatFunds 微信小店资金流水。
func isWechatFunds(sh importSheet) bool {
	j := strings.Join(sh.Headers, " ")
	return strings.Contains(j, "动帐类型") && strings.Contains(j, "收支类型") &&
		strings.Contains(j, "收支金额")
}

// wechatOrderRow 微信小店订单 → 订单行。
func wechatOrderRow(sh importSheet, row []string) service.EcOrderRow {
	orderNo := sh.cell(row, "订单号")
	// 商品编码(平台) 是平台商品ID；SKU编码(自定义)/商品属性 是规格
	ecID := sh.cell(row, "商品编码(平台)")
	sku := sh.cell(row, "SKU编码(自定义)", "商品属性")
	return service.EcOrderRow{
		OrderNo:      orderNo,
		SubOrderNo:   orderNo,
		Title:        sh.cell(row, "商品名称"),
		EcProductID:  ecID,
		MerchantCode: sh.cell(row, "商品编码(自定义)"),
		EcSKU:        sku,
		Qty:          sh.cell(row, "商品数量"),
		UnitPrice:    sh.cell(row, "商品价格(单件)", "商品实际价格(单件)"),
		PaidAmt:      sh.cell(row, "订单实际支付金额", "订单实际收款金额"),
		ItemStatus:   sh.cell(row, "订单状态"),
		CreatedAt:    sh.cell(row, "订单下单时间"),
		ShippedAt:    sh.cell(row, "订单发货时间"),
		LogisticsNo:  sh.cell(row, "快递单号"),
		SellerNote:   sh.cell(row, "商家备注"),
	}
}

// wechatKind 微信小店的动帐类型 → 账单类型。
//
// 「订单支付」就是货款，沿用「交易货款」，收入口径与淘宝/京东一致；
// 其余按平台原名加前缀（微信·技术服务费 / 微信·平台优惠补贴…），
// 平台以后加新费用项不用改代码。
func wechatKind(typ string) string {
	name := strings.TrimSpace(typ)
	switch name {
	case "订单支付", "货款", "订单收入":
		return model.StmtGoodsPayment
	}
	if name == "" {
		return "微信·其它"
	}
	return "微信·" + name
}

// wechatStatementRows 解析微信小店资金流水。
func wechatStatementRows(sh importSheet) (period string, source string, items []model.EcStatementItem) {
	source = model.StmtSourceBill
	for _, row := range sh.Rows {
		typ := strings.TrimSpace(sh.cell(row, "动帐类型"))
		if typ == "" {
			continue
		}
		kind := wechatKind(typ)
		direction := strings.TrimSpace(sh.cell(row, "收支类型"))
		switch direction {
		case "收入":
			direction = "income"
		case "支出":
			direction = "expense"
		default:
			direction = model.StmtDirection(kind)
		}
		amount := parseMoneyLoose(sh.cell(row, "收支金额"))
		if amount < 0 {
			amount = -amount
		}
		// 账期：记账时间 → YYYYMM
		p := periodFromTime(sh.cell(row, "记账时间"))
		if period == "" && p != "" {
			period = p
		}
		orderNo := sh.cell(row, "关联订单号")
		it := model.EcStatementItem{
			Period:     p,
			Kind:       kind,
			Direction:  direction,
			OrderNo:    orderNo,
			SubOrderNo: orderNo,
			Amount:     amount,
			OccurredAt: sh.cell(row, "记账时间"),
			PayTime:    sh.cell(row, "记账时间"),
		}
		items = append(items, it)
	}
	// 同一订单的各笔动账统一归到「技术服务费」所在的月份。
	//
	// 微信的货款在订单月（如 10 月）入账，技术服务费/佣金要到
	// 确认收货后的结算日（如 11 月 2 日）才扣。若各按自己的记账时间，
	// 同一订单会被拆到两个月的账单里，看不出这单的真实利润。
	// 所以按订单整体归到技术服务费的月份；没有技术服务费的，
	// 取该订单最晚的那笔。
	feePeriod := map[string]string{}
	maxPeriod := map[string]string{}
	for _, it := range items {
		if it.OrderNo == "" {
			continue
		}
		if it.Kind == "微信·技术服务费" && feePeriod[it.OrderNo] == "" {
			feePeriod[it.OrderNo] = it.Period
		}
		if it.Period > maxPeriod[it.OrderNo] {
			maxPeriod[it.OrderNo] = it.Period
		}
	}
	for i := range items {
		o := items[i].OrderNo
		if o == "" {
			continue
		}
		if p := feePeriod[o]; p != "" {
			items[i].Period = p
		} else if p := maxPeriod[o]; p != "" {
			items[i].Period = p
		}
	}
	// 整份文件的默认账期取最早的一个（只在调用方兜底用）
	if period == "" {
		for _, it := range items {
			if it.Period != "" && (period == "" || it.Period < period) {
				period = it.Period
			}
		}
	}
	return period, source, items
}

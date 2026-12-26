package web

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"icewine-erp/internal/model"
	"icewine-erp/internal/service"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// maxImportSize 上传文件大小上限。
const maxImportSize = 12 << 20

// importSheet 读进来的表格内容。
type importSheet struct {
	Headers []string
	Rows    [][]string
	Name    string // 工作表名（Excel 多表时用于区分）
}

// cell 按列名取值，支持多个别名，找不到返回空串。
func (s importSheet) cell(row []string, aliases ...string) string {
	for _, alias := range aliases {
		key := normalizeHeader(alias)
		for i, h := range s.Headers {
			if normalizeHeader(h) == key {
				if i < len(row) {
					v := cleanCell(row[i])
					if strings.HasSuffix(key, "时间") || strings.HasSuffix(key, "日期") || key == "账期" {
						if d, ok := excelSerialToTime(v); ok {
							return d
						}
					}
					return v
				}
				return ""
			}
		}
	}
	return ""
}

// normalizeHeader 表头归一化：去掉空格与常见标点，便于宽松匹配。
func normalizeHeader(s string) string {
	v := strings.TrimSpace(s)
	v = strings.ReplaceAll(v, " ", "")
	v = strings.ReplaceAll(v, "\u3000", "")
	v = strings.ReplaceAll(v, "*", "")
	v = strings.ReplaceAll(v, "（", "(")
	v = strings.ReplaceAll(v, "）", ")")
	return strings.ToLower(v)
}

var scientificCell = regexp.MustCompile(`^[+-]?([0-9]+[.]?[0-9]*|[.][0-9]+)[eE][+-]?[0-9]{1,2}$`)

// cleanCell 清洗单元格：去掉首尾空白与全角空格。
func cleanCell(s string) string {
	v := strings.TrimSpace(s)
	v = strings.Trim(v, "\u3000") // 全角空格
	v = strings.TrimSpace(v)
	// 京东导出的 CSV 用 Excel 文本格式包裹：="3600482011154052"。
	// 不去掉的话订单号会带着引号，永远匹配不上订单。
	if strings.HasPrefix(v, `="`) && strings.HasSuffix(v, `"`) && len(v) > 2 {
		v = strings.TrimSpace(v[2 : len(v)-1])
	}
	// 避免用 float64 中转长订单号。只展开有限长度的十进制科学计数法。
	if len(v) <= 80 && strings.ContainsAny(v, "eE") && scientificCell.MatchString(v) {
		if n, ok := new(big.Rat).SetString(v); ok {
			if n.IsInt() {
				return n.Num().String()
			}
			return strings.TrimRight(strings.TrimRight(n.FloatString(180), "0"), ".")
		}
	}
	return v
}

// excelSerialToTime Excel 日期序列号 → "2006-01-02 15:04:05"。
//
// 只认 30000~80000 之间的数字（对应 1982~2119 年），
// 避免把价格、数量这类普通数字误当日期。
func excelSerialToTime(v string) (string, bool) {
	if v == "" {
		return "", false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || f < 30000 || f > 80000 {
		return "", false
	}
	// Excel 的日期原点（1900 系统的历史 bug 使 1899-12-30 为第 0 天）
	base := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
	secs := int64(math.Round((f - math.Floor(f)) * 86400))
	ts := base.AddDate(0, 0, int(math.Floor(f))).Add(time.Duration(secs) * time.Second)
	// 序列号都是纯日期或日期时间，按时间格式化
	return ts.Format("2006-01-02 15:04:05"), true
}

// readImportFile 读取上传的 xlsx / csv，返回第一个工作表的内容。
func readImportFile(file io.Reader, filename string) (importSheet, error) {
	var sh importSheet
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".csv"), strings.HasSuffix(lower, ".txt"):
		// 电商平台导出的账单多为 GBK 编码，直接按 UTF-8 读会全是乱码。
		// 先整体读进来判断：合法 UTF-8 就原样用，否则按 GBK 转码。
		raw, err := io.ReadAll(file)
		if err != nil {
			return sh, fmt.Errorf("读取文件失败：%w", err)
		}
		decoded, err := decodeTextFile(raw)
		if err != nil {
			return sh, err
		}
		cr := csv.NewReader(bytes.NewReader(decoded))
		cr.FieldsPerRecord = -1
		cr.LazyQuotes = true
		records, err := cr.ReadAll()
		if err != nil {
			return sh, fmt.Errorf("读取 CSV 失败：%w", err)
		}
		rows := make([][]string, 0, len(records))
		for _, r := range records {
			rows = append(rows, r)
		}
		return buildSheet(rows), nil
	case strings.HasSuffix(lower, ".xlsx"), strings.HasSuffix(lower, ".xlsm"):
		all, err := readXlsxSheets(file)
		if err != nil {
			return sh, err
		}
		return pickSheet(all), nil
	default:
		return sh, fmt.Errorf("只支持 .xlsx 或 .csv 文件")
	}
}

// readXlsxSheets 读取 Excel 的所有工作表。
//
// 平台的账单常把「交易汇总」放第一个 Sheet、真正要用的
// 「费用明细」放第二个，只读第一个会漏掉关键数据。
func readXlsxSheets(file io.Reader) ([]importSheet, error) {
	f, err := excelize.OpenReader(file)
	if err != nil {
		return nil, fmt.Errorf("读取 Excel 失败：%w", err)
	}
	defer f.Close()
	names := f.GetSheetList()
	if len(names) == 0 {
		return nil, fmt.Errorf("文件里没有工作表")
	}
	var out []importSheet
	for _, name := range names {
		// RawCellValue：直接取单元格里存的原始字符串。
		// 微信小店的订单号有 19 位，按浮点读会被四舍五入
		// （373983898797674368 变成 …3680）。
		// 代价是日期会读成序列号，仅对日期列转换。
		rows, err := f.GetRows(name, excelize.Options{RawCellValue: true})
		if err != nil {
			continue
		}
		// 表头不一定在第一行（京东对账中心是两行表头），
		// 在前几行里挑最像表头的一行。
		var nonEmpty [][]string
		for _, r := range rows {
			if !isEmptyRow(r) {
				nonEmpty = append(nonEmpty, r)
			}
		}
		if len(nonEmpty) < 2 {
			continue
		}
		at := pickHeaderRow(nonEmpty)
		sh := buildSheetFrom(nonEmpty, at)
		if len(sh.Headers) == 0 || len(sh.Rows) == 0 {
			continue
		}
		sh.Name = name
		out = append(out, sh)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("文件里没有可用的数据行")
	}
	return out, nil
}

// knownImportColumns 导入时要认的列名。
//
// 京东对账中心的表头是两行（第一行是大类，第二行才是列名），
// 所以不能想当然用第一行当表头——要在前几行里挑"最像表头"的那行。
var knownImportColumns = []string{
	"费用名称", "费用项", "费用分类", "商品标题", "商品ID", "商品名称",
	"订单号", "订单编号", "子订单编号", "订购数量", "商家应收", "商家SKU",
	"订单实际金额", "产品编码", "条形码", "账期", "收支方向", "金额",
	"商品编号", "费用结算时间", "费用发生时间", "商户订单号", "京东价",
	"商品数量", "结算金额", "收入金额", "支出金额",
}

// pickHeaderRow 在前几行里挑最像表头的一行，返回行号。
func pickHeaderRow(rows [][]string) int {
	// 评分 = 命中的已知列名 × 100 + 该行的去重单元格数。
	//
	// 后半截是关键：京东对账中心第一行是"大类行"
	// （平台承担金额/商家承担金额…里也含"金额"字样，能混到几分），
	// 但它重复列多；真正表头那行的列名几乎都不重复。
	// 加上去重数就能稳定挑中真正的表头行。
	best, bestScore := 0, -1
	for i := 0; i < len(rows) && i < 4; i++ {
		hits := 0
		seen := map[string]bool{}
		for _, cell := range rows[i] {
			v := cleanCell(cell)
			if v == "" {
				continue
			}
			seen[v] = true
			// 必须精确等于已知列名。
			// 用 Contains 会误判：京东对账中心的大类行里
			// 「平台承担金额 / 商家承担金额 / 政府承担金额」都含"金额"，
			// 会把大类行当成表头，真正的列名就读不到了。
			for _, k := range knownImportColumns {
				if v == k {
					hits++
					break
				}
			}
		}
		score := hits*100 + len(seen)
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// buildSheetFrom 从指定表头行开始构造工作表。
func buildSheetFrom(rows [][]string, headerAt int) importSheet {
	var sh importSheet
	sh.Headers = rows[headerAt]
	for _, r := range rows[headerAt+1:] {
		if isEmptyRow(r) {
			continue
		}
		sh.Rows = append(sh.Rows, r)
	}
	return sh
}

// pickSheet 从多个工作表里挑最像"要导入的那张"。
//
// 表头里出现已知字段的优先；都认不出来就用第一张。
func pickSheet(all []importSheet) importSheet {
	known := []string{"费用名称", "费用项", "商品标题", "商品ID", "订单号", "产品编码",
		"子订单编号", "订购数量", "商家应收", "订单实际金额"}
	best, bestScore := all[0], -1
	for _, sh := range all {
		j := strings.Join(sh.Headers, " ")
		score := 0
		for _, k := range known {
			if strings.Contains(j, k) {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = sh, score
		}
	}
	return best
}

// readImportSheets 读取上传文件里的全部工作表（CSV 只有一张）。
func readImportSheets(file io.Reader, filename string) ([]importSheet, error) {
	lower := strings.ToLower(filename)
	if strings.HasSuffix(lower, ".xlsx") || strings.HasSuffix(lower, ".xlsm") {
		return readXlsxSheets(file)
	}
	sh, err := readImportFile(file, filename)
	if err != nil {
		return nil, err
	}
	return []importSheet{sh}, nil
}

// decodeTextFile 把上传的文本文件解成 UTF-8。
//
// 平台账单常见 GBK；也见过带 BOM 的 UTF-8。判断顺序：
//  1. 去掉 UTF-8 BOM；
//  2. 是合法 UTF-8 就直接用；
//  3. 否则按 GBK 解码（解不出来再退回原文，至少不会整份失败）。
func decodeTextFile(raw []byte) ([]byte, error) {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(raw) {
		return raw, nil
	}
	out, _, err := transform.Bytes(simplifiedchinese.GBK.NewDecoder(), raw)
	if err != nil {
		return raw, nil
	}
	return out, nil
}

// buildSheet 找到表头行（第一行非空），其余作为数据行。
func buildSheet(rows [][]string) importSheet {
	var sh importSheet
	for _, r := range rows {
		if isEmptyRow(r) {
			continue
		}
		sh.Headers = r
		rows = rows[1:]
		break
	}
	for _, r := range rows {
		if isEmptyRow(r) {
			continue
		}
		sh.Rows = append(sh.Rows, r)
	}
	return sh
}

func isEmptyRow(r []string) bool {
	for _, c := range r {
		if cleanCell(c) != "" {
			return false
		}
	}
	return true
}

// importUpload 读取上传的文件并返回表格内容。
func importUpload(w http.ResponseWriter, r *http.Request) (importSheet, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxImportSize)
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "请选择要导入的文件（.xlsx 或 .csv）", http.StatusBadRequest)
		return importSheet{}, false
	}
	defer file.Close()
	sh, err := readImportFile(file, header.Filename)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return importSheet{}, false
	}
	if len(sh.Headers) == 0 || len(sh.Rows) == 0 {
		http.Error(w, "文件里没有可导入的数据行", http.StatusBadRequest)
		return importSheet{}, false
	}
	return sh, true
}

// ---------------------------------------------------------------- 页面与导入

func (s *Server) handleImportPage(w http.ResponseWriter, r *http.Request) {
	noCache(w)
	page := s.newPage(r, "数据导入", "import")
	page["EcommercePlatforms"] = model.EcPlatformOptions()
	if msg := strings.TrimSpace(r.URL.Query().Get("msg")); msg != "" {
		page["Flash"] = []Flash{{Level: "info", Text: msg}}
	}
	if err := s.rnd.Render(w, "import", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// handleImportProducts 导入产品档案与期初库存。
func (s *Server) handleImportProducts(w http.ResponseWriter, r *http.Request) {
	sh, ok := importUpload(w, r)
	if !ok {
		return
	}
	rows := make([]service.ProductImportRow, 0, len(sh.Rows))
	for _, row := range sh.Rows {
		rows = append(rows, service.ProductImportRow{
			SKU:        sh.cell(row, "产品编码", "货品编码", "编码", "SKU", "条形码"),
			Barcode:    sh.cell(row, "条形码", "条码", "barcode"),
			Name:       sh.cell(row, "产品名称", "货品名称", "名称", "品名"),
			ShortName:  sh.cell(row, "货品简称", "产品简称", "简称", "别名"),
			Category:   sh.cell(row, "品类", "货品类型", "分类", "类别"),
			Brand:      sh.cell(row, "品牌"),
			Origin:     sh.cell(row, "产地", "产区"),
			Unit:       sh.cell(row, "单位"),
			CostPrice:  sh.cell(row, "参考成本", "货品成本", "成本价", "成本"),
			SalePrice:  sh.cell(row, "建议售价", "货品售价", "售价", "零售价"),
			LowStock:   sh.cell(row, "库存预警线", "预警线", "安全库存"),
			Supplier:   sh.cell(row, "供应商"),
			OpeningQty: sh.cell(row, "期初库存", "初始库存", "库存数量"),
			OpeningOn:  sh.cell(row, "期初日期"),
			Notes:      sh.cell(row, "备注"),
		})
	}
	res, err := s.svc.ImportProducts(r.Context(), rows, userFrom(r))
	if err != nil {
		s.fail(w, r, "/import", err)
		return
	}
	s.importDone(w, r, "产品", res)
}

// handleImportPurchases 导入进货明细。
func (s *Server) handleImportPurchases(w http.ResponseWriter, r *http.Request) {
	sh, ok := importUpload(w, r)
	if !ok {
		return
	}
	rows := make([]service.PurchaseImportRow, 0, len(sh.Rows))
	for _, row := range sh.Rows {
		rows = append(rows, service.PurchaseImportRow{
			Date:        sh.cell(row, "日期", "进货日期", "下单日期", "采购日期"),
			Supplier:    sh.cell(row, "供应商"),
			SKU:         sh.cell(row, "产品编码", "货品编码", "编码", "SKU", "条形码"),
			Product:     sh.cell(row, "产品名称", "货品名称", "下单商品", "产品", "品名", "货品简称", "简称"),
			Qty:         sh.cell(row, "数量", "进货数量"),
			UnitPrice:   sh.cell(row, "单价", "进货单价", "成本价", "单位成本"),
			ShippingFee: sh.cell(row, "运费", "运输费", "运费(元)"),
			TariffFee:   sh.cell(row, "关税", "关税(元)"),
			Note:        sh.cell(row, "备注"),
		})
	}
	res, err := importBatch(r, s.svc, "Purchases", rows, s.svc.ImportPurchases)
	if err != nil {
		s.fail(w, r, "/import", err)
		return
	}
	s.importDone(w, r, "进货", res)
}

// handleImportOutbound 导入出库明细（市集现场记录与手工出库）。
func (s *Server) handleImportOutbound(w http.ResponseWriter, r *http.Request) {
	sh, ok := importUpload(w, r)
	if !ok {
		return
	}
	rows := make([]service.OutboundImportRow, 0, len(sh.Rows))
	for _, row := range sh.Rows {
		rows = append(rows, service.OutboundImportRow{
			Market:  sh.cell(row, "市集名称", "市集", "活动名称", "渠道"),
			Date:    sh.cell(row, "日期", "出货日期", "下单日期"),
			SKU:     sh.cell(row, "产品编码", "货品编码", "编码", "SKU", "条形码"),
			Product: sh.cell(row, "产品名称", "货品名称", "下单商品", "产品", "品名", "货品简称", "简称"),
			Kind:    sh.cell(row, "类型", "出库类型", "客户"),
			Qty:     sh.cell(row, "数量", "出货数量"),
			Price:   sh.cell(row, "单价", "售价", "成交价"),
			Note:    sh.cell(row, "备注"),
		})
	}
	res, err := importBatch(r, s.svc, "Outbound", rows, s.svc.ImportOutbound)
	if err != nil {
		s.fail(w, r, "/import", err)
		return
	}
	s.importDone(w, r, "出库", res)
}

// importDone 导入结束后把结果回显在导入页上。
func (s *Server) importDone(w http.ResponseWriter, r *http.Request, label string, res service.ImportResult) {
	// 导入会批量改数据，必须留痕：谁、什么时候、导了什么、结果如何
	s.logAction(r, "导入"+label, "import", nil, fmt.Sprintf(
		"读取 %d 行，新建 %d 条，更新 %d 条，跳过 %d 行",
		res.Total, res.Created, res.Updated, res.Skipped))
	noCache(w)
	page := s.newPage(r, "数据导入", "import")
	page["EcommercePlatforms"] = model.EcPlatformOptions()
	page["Result"] = res
	page["ResultLabel"] = label
	// Flash 必须是 []Flash（模板里的 flash 组件会 range 它）
	if len(res.Errors) == 0 {
		page["Flash"] = []Flash{{Level: "success", Text: fmt.Sprintf(
			"%s导入完成：读取 %d 行，新建 %d 条，更新 %d 条，跳过 %d 行",
			label, res.Total, res.Created, res.Updated, res.Skipped)}}
	} else {
		page["Flash"] = []Flash{{Level: "error", Text: fmt.Sprintf(
			"%s导入有提示，请核对下方记录后再操作", label)}}
	}
	if err := s.rnd.Render(w, "import", page); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// ---------------------------------------------------------------- 淘宝订单导入

// taobaoOrderRow 把一行表格映射成订单明细。
//
// 列名按淘宝"导出订单列表"的实际表头来，同时留几个常见别名，
// 平台改版或换导出模板时不至于整列读不到。
func taobaoOrderRow(sh importSheet, row []string) service.EcOrderRow {
	return service.EcOrderRow{
		SubOrderNo:   sh.cell(row, "子订单编号", "子订单号"),
		OrderNo:      sh.cell(row, "主订单编号", "主订单号", "订单编号", "订单号"),
		Title:        sh.cell(row, "商品标题", "宝贝标题", "商品名称"),
		EcProductID:  sh.cell(row, "商品ID", "宝贝ID", "商品id"),
		EcSKU:        sh.cell(row, "商品属性", "规格", "销售属性", "SKU属性"),
		MerchantCode: sh.cell(row, "商家编码", "外部系统编号", "商家sku编码", "货号"),
		Qty:          sh.cell(row, "购买数量", "数量", "商品数量"),
		UnitPrice:    sh.cell(row, "商品价格", "单价", "宝贝价格"),
		PayableAmt:   sh.cell(row, "买家应付货款", "应付货款", "应付金额"),
		PaidAmt:      sh.cell(row, "买家实付金额", "实付金额", "买家实付"),
		RefundStatus: sh.cell(row, "退款状态"),
		RefundAmt:    sh.cell(row, "退款金额"),
		ItemStatus:   sh.cell(row, "订单状态", "子订单状态"),
		CreatedAt:    sh.cell(row, "订单创建时间", "创建时间"),
		PaidAt:       sh.cell(row, "订单付款时间", "付款时间"),
		ShippedAt:    sh.cell(row, "发货时间"),
		LogisticsNo:  sh.cell(row, "物流单号", "运单号"),
		LogisticsCo:  sh.cell(row, "物流公司", "快递公司"),
		SellerNote:   sh.cell(row, "商家备注", "卖家备注"),
		BuyerNote:    sh.cell(row, "主订单买家留言", "买家留言", "买家备注"),
	}
}

// handleImportEcOrders 导入平台订单明细。
func (s *Server) handleImportEcOrders(w http.ResponseWriter, r *http.Request) {
	platform := strings.TrimSpace(r.FormValue("platform"))
	if platform == "" {
		platform = model.EcTaobao
	}
	requested := platform // 记下用户选的平台，用于提示"已按文件内容识别"
	sh, ok := importUpload(w, r)
	if !ok {
		return
	}
	// 自动识别订单导出格式：京东的订单明细列名与淘宝不同
	// （商家应收 / 订购数量 / 京东价），用淘宝的映射去读会读不到
	// 数量与金额，导进来只有订单号和商品名。
	detected := ""
	switch {
	case isJDOrders(sh):
		detected = model.EcJD
	case isWechatOrders(sh):
		detected = model.EcWechat
	case isTaobaoOrders(sh):
		detected = model.EcTaobao
	}
	rows := make([]service.EcOrderRow, 0, len(sh.Rows))
	for _, row := range sh.Rows {
		switch detected {
		case model.EcJD:
			rows = append(rows, jdOrderRow(sh, row))
		case model.EcWechat:
			rows = append(rows, wechatOrderRow(sh, row))
		default:
			rows = append(rows, taobaoOrderRow(sh, row))
		}
	}
	if detected != "" {
		platform = detected
	}
	summary, err := s.svc.ImportEcOrders(r.Context(), platform, rows, userFrom(r))
	if err != nil {
		s.fail(w, r, "/ecommerce", err)
		return
	}
	msg := fmt.Sprintf("导入完成：%d 张订单 / %d 行明细", summary.Orders+summary.OrdersUpd, summary.Items)
	if detected != "" && detected != requested {
		msg += fmt.Sprintf("；文件内容是%s订单，已按%s导入", model.EcPlatformLabel(detected), model.EcPlatformLabel(detected))
	}
	if summary.Unmatched > 0 {
		msg += fmt.Sprintf("；还有 %d 种商品没绑定产品，请在下方绑定", len(summary.UnmatchedEc))
	}
	if len(summary.Errors) > 0 {
		msg += fmt.Sprintf("；%d 行有问题（%s）", len(summary.Errors), summary.Errors[0])
	}
	s.ok(w, r, "/ecommerce", msg)
}

// handleEcBind 把电商商品ID 绑到 ERP 产品。
func (s *Server) handleEcBind(w http.ResponseWriter, r *http.Request) {
	ecID := strings.TrimSpace(r.FormValue("ec_product_id"))
	platform := strings.TrimSpace(r.FormValue("platform"))
	productID := formID(r, "product_id")
	if productID <= 0 {
		s.fail(w, r, "/ecommerce", service.UserErrf("请选择要绑定的产品"))
		return
	}
	fixed, err := s.svc.BindEcLink(r.Context(), platform, ecID,
		model.NormalizeEcSKU(r.FormValue("ec_sku_id")),
		strings.TrimSpace(r.FormValue("title")), productID, userFrom(r))
	if err != nil {
		s.fail(w, r, "/ecommerce", err)
		return
	}
	msg := "绑定成功，之后这个商品ID 的订单会自动对上"
	if fixed > 0 {
		msg += fmt.Sprintf("；顺带补齐了 %d 行历史订单明细", fixed)
	}
	s.ok(w, r, "/ecommerce", msg)
}

// handleEcBindItem 单独绑一条订单明细（不回写产品档案）。
func (s *Server) handleEcBindItem(w http.ResponseWriter, r *http.Request) {
	itemID := formID(r, "item_id")
	productID := formID(r, "product_id")
	item, _ := s.svc.Store.EcItemByID(r.Context(), itemID)
	back := "/ecommerce"
	if item != nil {
		back = fmt.Sprintf("/ecommerce/orders/%d", item.OrderID)
	}
	if err := s.svc.BindEcItem(r.Context(), itemID, productID, userFrom(r)); err != nil {
		s.fail(w, r, back, err)
		return
	}
	s.ok(w, r, back, "已绑定这一行（只影响这一行，产品的电商商品ID 未改动）")
}

// handleEcUnbind 解除一条平台商品绑定。
func (s *Server) handleEcUnbind(w http.ResponseWriter, r *http.Request) {
	id := formID(r, "link_id")
	if err := s.svc.UnbindEcLink(r.Context(), id, userFrom(r)); err != nil {
		s.fail(w, r, "/ecommerce", err)
		return
	}
	s.ok(w, r, "/ecommerce", "已解绑，对应订单明细的绑定也一起松开了")
}

// isTaobaoOrders 淘宝订单导出表。
func isTaobaoOrders(sh importSheet) bool {
	j := strings.Join(sh.Headers, " ")
	return strings.Contains(j, "商品标题") || strings.Contains(j, "买家实付金额") ||
		strings.Contains(j, "子订单编号")
}

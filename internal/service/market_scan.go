package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"icewine-erp/internal/model"
	"icewine-erp/internal/store"
)

// UPC-A 和带前导零的 EAN-13 表示同一个零售码。只对校验位正确的条码做转换。
func alternateRetailCode(code string) string {
	digits := code
	if len(code) == 13 && code[0] == '0' {
		digits = code[1:]
	} else if len(code) != 12 {
		return ""
	}
	sum := 0
	for i, c := range digits {
		if c < '0' || c > '9' {
			return ""
		}
		weight := 1
		if i%2 == 0 {
			weight = 3
		}
		sum += int(c-'0') * weight
	}
	if sum%10 != 0 {
		return ""
	}
	if digits == code {
		return "0" + code
	}
	return digits
}

type ScanReceipt struct {
	ID       int64
	Product  string
	Replayed bool
}

// ScanMarket 在同一个写事务中核对条码、绑定、上架、记流水并更新汇总。
// ID 为零且无错误表示未绑定，等待人工选择。撤销记录后保留请求号，避免迟到的重试重新出库。
func (s *Service) ScanMarket(ctx context.Context, marketID int64, code, kind, payment, key string, bindID int64, user *model.User) (ScanReceipt, error) {
	var receipt ScanReceipt
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 128 || len(key) > 80 {
		return receipt, UserErrf("条码或请求编号不正确")
	}
	if _, ok := model.RecordKindLabels[kind]; !ok {
		return receipt, UserErrf("出库类型不正确")
	}
	if payment != model.PaymentCash && payment != model.PaymentOnline {
		return receipt, UserErrf("收款方式不正确")
	}
	err := s.Store.Tx(ctx, func(tx *sql.Tx) error {
		if key != "" {
			var same bool
			err := tx.QueryRowContext(ctx, `SELECT a.record_id,COALESCE(p.name,''),COALESCE(r.barcode=? AND r.kind=? AND r.payment=? AND (?=0 OR r.product_id=?),0)
 FROM market_scan_receipts a LEFT JOIN market_records r ON r.id=a.record_id AND r.market_id=a.market_id
 LEFT JOIN products p ON p.id=r.product_id WHERE a.market_id=? AND a.request_id=?`, code, kind, payment, bindID, bindID, marketID, key).Scan(&receipt.ID, &receipt.Product, &same)
			if err == nil {
				if !same {
					return UserErrf("原扫码记录已变更或撤销，请核对流水，未重复记账")
				}
				receipt.Replayed = true
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		status, err := s.Store.MarketStatusTx(ctx, tx, marketID)
		if err != nil {
			return err
		}
		if status == model.MarketSettled {
			return UserErrf("该市集已结算，不能再记账")
		}
		// 打印标签在没有原厂条码时使用 SKU。若存在不同产品匹配，不猜测归属。
		alt := alternateRetailCode(code)
		rows, err := tx.QueryContext(ctx, `SELECT id FROM products WHERE barcode=? OR (barcode<>'' AND barcode=?) OR (barcode='' AND sku=?) LIMIT 2`, code, alt, code)
		if err != nil {
			return err
		}
		var id int64
		for rows.Next() {
			if id != 0 {
				rows.Close()
				return UserErrf("该条码匹配多个产品，请核对产品档案")
			}
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		if id == 0 && bindID == 0 {
			return nil
		}
		if id != 0 && bindID != 0 && id != bindID {
			return UserErrf("该条码已经绑定其他产品，请核对")
		}
		if id == 0 {
			if len(code) > 64 {
				return UserErrf("条码过长")
			}
			res, err := tx.ExecContext(ctx, "UPDATE products SET barcode=?,updated_at=? WHERE id=? AND is_active=1 AND barcode=''", code, store.Now(), bindID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return UserErrf("产品已停用或已有其他条码，请先到产品档案核对")
			}
			id = bindID
		}
		p, err := s.Store.ProductByIDTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if p == nil || !p.IsActive {
			return UserErrf("该产品已停用，未记账")
		}
		receipt.Product = p.Name
		var price model.Money
		err = tx.QueryRowContext(ctx, "SELECT unit_price FROM market_items WHERE market_id=? AND product_id=?", marketID, id).Scan(&price)
		if errors.Is(err, sql.ErrNoRows) {
			order, e := s.Store.MaxMarketItemSort(ctx, tx, marketID)
			if e != nil {
				return e
			}
			_, err = s.Store.AddMarketItem(ctx, tx, &model.MarketItem{MarketID: marketID, ProductID: id, UnitPrice: p.SalePrice, SortOrder: order + 1})
		}
		if err != nil {
			return err
		}
		if price == 0 {
			price = p.SalePrice
		}
		record := model.MarketRecord{MarketID: marketID, ProductID: id, Kind: kind, Qty: model.QtyFromInt(1), UnitPrice: price, Channel: "scan", Payment: payment, Barcode: code, OccurredAt: store.Now()}
		if user != nil {
			record.CreatedBy = &user.ID
		}
		receipt.ID, err = s.Store.InsertMarketRecord(ctx, tx, &record)
		if err != nil {
			return err
		}
		if key != "" {
			if _, err = tx.ExecContext(ctx, "INSERT INTO market_scan_receipts(market_id,request_id,record_id) VALUES(?,?,?)", marketID, key, receipt.ID); err != nil {
				return err
			}
		}
		if err = s.Store.RecomputeMarketItemAggregates(ctx, tx, marketID); err != nil {
			return err
		}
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
		return s.Store.SaveMarketTotals(ctx, tx, marketID, model.ComputeTotals(items, expenses, records))
	})
	return receipt, err
}

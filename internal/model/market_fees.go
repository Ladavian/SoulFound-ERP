package model

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 市集按中国当地时间划分营业日。带时区的扫码时间先换算，旧的无时区文本按当地时间解释。
var marketZone = time.FixedZone("UTC+8", 8*3600)

const MarketMinute = "2006-01-02T15:04"

func MarketTime(raw string) (time.Time, error) {
	if t, e := time.Parse(time.RFC3339, raw); e == nil {
		return t.In(marketZone), nil
	}
	raw = strings.Replace(raw, " ", "T", 1)
	if len(raw) == 19 {
		return time.ParseInLocation(MarketMinute+":05", raw, marketZone)
	}
	return time.ParseInLocation(MarketMinute, raw, marketZone)
}
func (r MarketRecord) LocalMinute() string {
	t, e := MarketTime(r.OccurredAt)
	if e != nil {
		return ""
	}
	return t.Format(MarketMinute)
}
func (r MarketRecord) DateClock() string { return strings.Replace(r.LocalMinute(), "T", " ", 1) }

type FeeChange struct {
	Start string `json:"start"`
	Rate  int    `json:"rate"`
}

func (c FeeChange) Input() string   { return strconv.FormatFloat(float64(c.Rate)/100, 'f', -1, 64) }
func (c FeeChange) Label() string   { return strings.Replace(c.Start, "T", " ", 1) }
func (e MarketExpense) Timed() bool { return e.Calc == ExpenseCalcTimed }
func (e MarketExpense) Interval(at string) int {
	return sort.Search(len(e.Changes), func(i int) bool { return e.Changes[i].Start > at })
}
func (e MarketExpense) RateAt(i int) int {
	if i == 0 {
		return e.Rate
	}
	return e.Changes[i-1].Rate
}
func (e MarketExpense) Breakdown() string {
	if !e.Timed() {
		return e.RatePercentText()
	}
	out := "初始 " + e.RatePercentText()
	for _, c := range e.Changes {
		out += " / " + c.Label() + " 起 " + c.Input() + "%"
	}
	return out
}
func (e MarketExpense) Charge(base Money, records []MarketRecord) Money {
	if !e.Timed() {
		return e.Actual(base)
	}
	sums := make([]Money, len(e.Changes)+1)
	for _, r := range records {
		if r.IsSale() && r.ChargesFee() {
			sums[e.Interval(r.LocalMinute())] += r.Amount()
		}
	}
	var total Money
	for i, v := range sums {
		total += PctOf(v, e.RateAt(i))
	}
	return total
}

func ValidateFeeHistory(expenses []MarketExpense, items []MarketItem, records []MarketRecord) error {
	for _, e := range expenses {
		if !e.Timed() {
			continue
		}
		if len(records) == 0 {
			for _, it := range items {
				if it.SoldQty > 0 {
					return fmt.Errorf("旧市集只有汇总销量，无法分时扣点，请保留统一扣点")
				}
			}
		}
		for _, r := range records {
			if r.IsSale() && r.ChargesFee() && r.LocalMinute() == "" {
				return fmt.Errorf("流水 #%d 的销售时间不完整，请先在收银台更正", r.ID)
			}
		}
		break
	}
	return nil
}

type FeeDay struct {
	Date                      string
	Sold                      Qty
	Online, Cash, Fees, Costs Money
}

func (d FeeDay) Revenue() Money      { return d.Online + d.Cash }
func (d FeeDay) Due() Money          { return d.Online - d.Fees }
func (d FeeDay) Contribution() Money { return d.Due() + d.Cash - d.Costs }

type FeeLine struct {
	Date, Category, Start, Percent string
	Base, Fee                      Money
}
type MarketFees struct {
	Days       []FeeDay
	Lines      []FeeLine
	Today      FeeDay
	Current    string
	Fees, Due  Money
	HasSummary bool
}

// 按费率区间累计计算，按日分配相邻累计值的差，避免每日四舍五入造成总额偏差。
func (m Market) FeeReport() MarketFees {
	now := time.Now().In(marketZone).Format(MarketMinute)
	out := MarketFees{Today: FeeDay{Date: now[:10]}}
	days := map[string]*FeeDay{}
	type sale struct {
		when   string
		amount Money
	}
	sales := map[string][]sale{}
	var dates []string
	for _, r := range m.Records {
		at := r.LocalMinute()
		date := "时间缺失"
		if at != "" {
			date = at[:10]
		}
		d := days[date]
		if d == nil {
			d = &FeeDay{Date: date}
			days[date] = d
			dates = append(dates, date)
		}
		d.Costs += r.Cost()
		if !r.IsSale() {
			continue
		}
		if r.IsSummary() {
			out.HasSummary = true
		}
		d.Sold += r.Qty
		if r.ChargesFee() {
			d.Online += r.Amount()
			sales[date] = append(sales[date], sale{at, r.Amount()})
		} else {
			d.Cash += r.Amount()
		}
	}
	if len(m.Records) == 0 && m.Totals().Revenue != 0 {
		d := &FeeDay{Date: "历史汇总", Online: m.Totals().Revenue, Sold: m.SoldQty()}
		for _, it := range m.Items {
			d.Costs += it.Cogs() + it.TastingCost() + it.LossCost()
		}
		days[d.Date] = d
		dates = append(dates, d.Date)
		sales[d.Date] = []sale{{"", d.Online}}
	}
	sort.Strings(dates)
	var active []string
	for _, e := range m.Expenses {
		if !e.IsPercent() {
			continue
		}
		active = append(active, FeeChange{Rate: e.RateAt(e.Interval(now))}.Input()+"%")
		sums := make([]Money, len(e.Changes)+1)
		for _, date := range dates {
			part := map[int]Money{}
			for _, s := range sales[date] {
				part[e.Interval(s.when)] += s.amount
			}
			var indices []int
			for i := range part {
				indices = append(indices, i)
			}
			sort.Ints(indices)
			for _, i := range indices {
				v := part[i]
				rate := e.RateAt(i)
				fee := PctOf(sums[i]+v, rate) - PctOf(sums[i], rate)
				sums[i] += v
				days[date].Fees += fee
				start := "初始"
				if i > 0 {
					start = e.Changes[i-1].Label()
				}
				out.Lines = append(out.Lines, FeeLine{date, e.CategoryLabel(), start, FeeChange{Rate: rate}.Input() + "%", v, fee})
			}
		}
	}
	out.Current = strings.Join(active, " + ")
	for _, date := range dates {
		d := *days[date]
		if date == out.Today.Date {
			out.Today = d
		}
		out.Days = append(out.Days, d)
		out.Fees += d.Fees
		out.Due += d.Due()
	}
	return out
}

func FeeVersion(expenses []MarketExpense) string {
	if len(expenses) == 0 {
		return "empty"
	}
	b, _ := json.Marshal(expenses)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func (r MarketRecord) Revision() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%d/%d/%d/%d/%s/%s/%s", r.ID, r.Qty, r.UnitPrice, r.Discount, r.OccurredAt, r.Kind, r.Payment))))
}
func (r MarketRecord) IsSummary() bool { return r.Channel == "summary" || r.Channel == "migrated" }

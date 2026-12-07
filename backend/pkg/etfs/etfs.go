// Package etfs 定义 ETF 轮动 / 择时 / 配置类策略使用的场内基金池（代码、名称、分组）。
// 行情由 market-data 同步入 etf_bars（见 sync.SyncIndexes），策略层按分组取标的池。
// 池子只收流动性好、上市满一年的品种；行业 ETF 用于行业动量轮动，其余用于择时与配置。
package etfs

import (
	"sort"
	"strings"
)

// Info 一只场内基金的基础信息。
type Info struct {
	Code  string // 6 位场内代码
	Name  string
	Group string // GroupBroad 宽基 / GroupOffshore 跨境 / GroupBond 债券 / GroupCommodity 商品 / GroupDividend 红利 / GroupCash 货币 / GroupSector 行业
}

// 标的池分组。
const (
	GroupBroad     = "broad"     // A 股宽基：大小盘轮动、均线择时的对象
	GroupOffshore  = "offshore"  // 跨境 / 海外：纳指、日经
	GroupBond      = "bond"      // 债券：双跌避险与股债配置的对象
	GroupCommodity = "commodity" // 商品：黄金、豆粕
	GroupDividend  = "dividend"  // 红利类：防御配置
	GroupCash      = "cash"      // 货币：现金等价物
	GroupSector    = "sector"    // 行业 ETF：行业动量轮动
)

// GroupLabel 分组中文名（前端展示）。
var GroupLabel = map[string]string{
	GroupBroad: "宽基", GroupOffshore: "跨境", GroupBond: "债券", GroupCommodity: "商品",
	GroupDividend: "红利", GroupCash: "货币", GroupSector: "行业",
}

// List 标的池全量（顺序即展示顺序）。
var List = []Info{
	{Code: "510300", Name: "沪深300ETF", Group: GroupBroad},
	{Code: "510500", Name: "中证500ETF", Group: GroupBroad},
	{Code: "510050", Name: "上证50ETF", Group: GroupBroad},
	{Code: "159915", Name: "创业板ETF", Group: GroupBroad},
	{Code: "159949", Name: "创业板50ETF", Group: GroupBroad},
	{Code: "512100", Name: "中证1000ETF", Group: GroupBroad},
	{Code: "513100", Name: "纳指ETF", Group: GroupOffshore},
	{Code: "513520", Name: "日经ETF", Group: GroupOffshore},
	{Code: "511010", Name: "国债ETF", Group: GroupBond},
	{Code: "511260", Name: "十年国债ETF", Group: GroupBond},
	{Code: "518880", Name: "黄金ETF", Group: GroupCommodity},
	{Code: "159985", Name: "豆粕ETF", Group: GroupCommodity},
	{Code: "510880", Name: "红利ETF", Group: GroupDividend},
	{Code: "512890", Name: "红利低波ETF", Group: GroupDividend},
	{Code: "511380", Name: "可转债ETF", Group: GroupDividend},
	{Code: "511880", Name: "货币ETF", Group: GroupCash},
	{Code: "512800", Name: "银行ETF", Group: GroupSector},
	{Code: "512880", Name: "证券ETF", Group: GroupSector},
	{Code: "512480", Name: "半导体ETF", Group: GroupSector},
	{Code: "512690", Name: "酒ETF", Group: GroupSector},
	{Code: "512170", Name: "医疗ETF", Group: GroupSector},
	{Code: "159928", Name: "消费ETF", Group: GroupSector},
	{Code: "515030", Name: "新能源车ETF", Group: GroupSector},
	{Code: "512660", Name: "军工ETF", Group: GroupSector},
	{Code: "512400", Name: "有色金属ETF", Group: GroupSector},
	{Code: "515220", Name: "煤炭ETF", Group: GroupSector},
	{Code: "512200", Name: "房地产ETF", Group: GroupSector},
	{Code: "515210", Name: "钢铁ETF", Group: GroupSector},
	{Code: "159996", Name: "家电ETF", Group: GroupSector},
	{Code: "512980", Name: "传媒ETF", Group: GroupSector},
	{Code: "512720", Name: "计算机ETF", Group: GroupSector},
	{Code: "515880", Name: "通信ETF", Group: GroupSector},
	{Code: "512010", Name: "医药ETF", Group: GroupSector},
	{Code: "159825", Name: "农业ETF", Group: GroupSector},
	{Code: "515790", Name: "光伏ETF", Group: GroupSector},
	{Code: "159819", Name: "人工智能ETF", Group: GroupSector},
	{Code: "512580", Name: "环保ETF", Group: GroupSector},
	{Code: "159766", Name: "旅游ETF", Group: GroupSector},
	{Code: "516110", Name: "汽车ETF", Group: GroupSector},
	{Code: "512070", Name: "证券保险ETF", Group: GroupSector},
}

var byCode = func() map[string]Info {
	m := make(map[string]Info, len(List))
	for _, e := range List {
		m[e.Code] = e
	}
	return m
}()

// Get 按代码查基础信息。
func Get(code string) (Info, bool) {
	e, ok := byCode[code]
	return e, ok
}

// Name 代码对应的简称；不在池内时原样返回代码。
func Name(code string) string {
	if e, ok := byCode[code]; ok {
		return e.Name
	}
	return code
}

// Codes 取某一分组的全部代码（按 List 顺序）；group 为空返回全部。
func Codes(group string) []string {
	out := make([]string, 0, len(List))
	for _, e := range List {
		if group == "" || e.Group == group {
			out = append(out, e.Code)
		}
	}
	return out
}

// Market 代码对应的东财 / 腾讯市场号：5、6 开头为沪市（1），其余为深市（0）。
// LimitPct ETF 的单日涨跌幅限制：跟踪创业板、科创板、双创指数的 ETF 是 20%，
// 其余（宽基、跨境、债券、商品、行业）是 10%。回测判断"开盘封板能不能成交"用这个名义值。
func LimitPct(code string) float64 {
	if info, ok := Get(code); ok {
		for _, k := range []string{"创业板", "科创", "双创"} {
			if strings.Contains(info.Name, k) {
				return 0.20
			}
		}
	}
	return 0.10
}

// PriceLimit ETF 的单日涨跌停幅度（在 LimitPct 上留出三位小数的舍入余量）。
// 判断日线里的跳变是拆分 / 折算还是正常交易日时要用：中证500ETF 折算那天跌了 12.7%，对创业板 ETF 却只是一个普通交易日。
func PriceLimit(code string) float64 {
	if LimitPct(code) > 0.15 {
		return 0.205
	}
	return 0.105
}

func Market(code string) int {
	if len(code) > 0 && (code[0] == '5' || code[0] == '6') {
		return 1
	}
	return 0
}

// Exchange 代码对应的交易所标识。
func Exchange(code string) string {
	if Market(code) == 1 {
		return "SH"
	}
	return "SZ"
}

// SortedCodes 全部代码的有序视图（测试与展示用）。
func SortedCodes() []string {
	out := make([]string, 0, len(List))
	for _, e := range List {
		out = append(out, e.Code)
	}
	sort.Strings(out)
	return out
}

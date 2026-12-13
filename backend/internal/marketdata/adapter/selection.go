package adapter

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// 东方财富「条件选股」的公开在市股票列表。与行情列表共用限速器，
// 按代码排序，整批校验成功后才返回，不能将两种来源的分页混在一起。
const emSelection = "https://data.eastmoney.com/dataapi/xuangu/list"

type selectionList struct {
	em       *Eastmoney
	endpoint string
}

type selectionPage struct {
	Success bool `json:"success"`
	Result  struct {
		Count int  `json:"count"`
		Page  int  `json:"currentpage"`
		Next  bool `json:"nextpage"`
		Data  []struct {
			Symbol   string `json:"SECUCODE"`
			Code     string `json:"SECURITY_CODE"`
			Name     string `json:"SECURITY_NAME_ABBR"`
			ListDate string `json:"LISTING_DATE"`
			Industry string `json:"INDUSTRY"`
		} `json:"data"`
	} `json:"result"`
}

func (s *selectionList) ListStocks(ctx context.Context) ([]StockInfo, error) {
	var stocks []StockInfo
	total := 0
	markets := make(map[string]bool)
	for page := 1; ; page++ {
		u := fmt.Sprintf("%s?sty=SECUCODE,SECURITY_CODE,SECURITY_NAME_ABBR,LISTING_DATE,INDUSTRY&filter=&p=%d&ps=1000&sr=1&st=SECURITY_CODE", s.endpoint, page)
		var resp selectionPage
		if err := s.em.getJSON(ctx, u, &resp); err != nil {
			return nil, fmt.Errorf("备用股票列表第 %d 页下载中断，请稍后重试", page)
		}
		r := resp.Result
		if page == 1 {
			total = r.Count
		}
		if !resp.Success || r.Page != page || r.Count != total || len(r.Data) == 0 || len(stocks)+len(r.Data) > total {
			return nil, fmt.Errorf("备用股票列表第 %d 页不完整，请稍后重试", page)
		}
		for _, row := range r.Data {
			code, market, _ := strings.Cut(row.Symbol, ".")
			_, err := time.Parse(time.DateOnly, row.ListDate)
			if len(code) != 6 || code != row.Code || strings.Trim(code, "0123456789") != "" ||
				(market != "SH" && market != "SZ" && market != "BJ") ||
				err != nil || row.Name == "" || row.Industry == "" ||
				(len(stocks) > 0 && code <= stocks[len(stocks)-1].Code) {
				return nil, fmt.Errorf("备用股票列表第 %d 页有重复或无效数据，请稍后重试", page)
			}
			markets[market] = true
			info := StockInfo{Code: code, Name: row.Name, ListDate: row.ListDate, Industry: row.Industry, Supplemental: true}
			if market == "SH" {
				info.Market = 1
			}
			stocks = append(stocks, info)
		}
		if !r.Next {
			break
		}
	}
	if len(stocks) != total || len(markets) != 3 {
		return nil, fmt.Errorf("备用股票列表未覆盖完整的沪深北市场，请稍后重试")
	}
	return stocks, nil
}

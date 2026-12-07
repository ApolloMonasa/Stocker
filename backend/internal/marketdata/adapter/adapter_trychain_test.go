package adapter

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var farFuture = time.Now().Add(time.Hour)

// 一条链上多个源各有各的失败原因：全部失败时每个源的来源名和原因都要带出来，
// 否则只剩最后一家的报错，看不出前面几家为什么没顶上（例如 Tushare 超频之后东财又断连）。
func TestTryChainReportsEverySourceError(t *testing.T) {
	tushare := &srcEntry{name: "tushare", impl: fakeKlines{err: true}}
	eastmoney := &srcEntry{name: "eastmoney", impl: fakeKlines{err: true}}
	_, err := tryChain([]*srcEntry{tushare, eastmoney}, func(impl any) ([]KlineRow, bool, error) {
		if _, ok := impl.(klinesProvider); !ok {
			return nil, false, nil
		}
		return nil, true, errBoom
	})
	if err == nil {
		t.Fatal("所有源都失败时应返回错误")
	}
	for _, want := range []string{"tushare: ", "eastmoney: ", errBoom.Error()} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误里缺少 %q：%v", want, err)
		}
	}
	// 外层仍能按原错误值判断（errors.Is / errors.As 穿过拼接）
	if !errors.Is(err, errBoom) {
		t.Fatalf("errors.Is 应能匹配到原始错误：%v", err)
	}
}

// 全部源都在冷却期（或都不具备该能力）时，保持原来的整体错误。
func TestTryChainAllCoolingKeepsSentinel(t *testing.T) {
	cooling := &srcEntry{name: "a", impl: fakeKlines{rows: []KlineRow{{Date: "2026-01-01"}}}, cooldownEnd: farFuture}
	_, err := tryChain([]*srcEntry{cooling}, func(impl any) ([]KlineRow, bool, error) {
		rows, err := impl.(fakeKlines).StockKlines(context.Background(), 0, "", "", "")
		return rows, true, err
	})
	if !errors.Is(err, errAllCooling) {
		t.Fatalf("全部冷却时应返回 errAllCooling，实际为 %v", err)
	}
}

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

// 全部源都在冷却期时，保持原来的整体错误。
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

// 一个源都没去调用时，"被冷却跳过"和"链上没有源实现这项能力"是两回事：
// 后者不是限流，报成"冷却"会让人白等（例如把 BARS_SOURCE 固定成一家不支持这项能力的源）。
func TestTryChainNoSourceIsNotCooling(t *testing.T) {
	capable := func(impl any) ([]KlineRow, bool, error) {
		return nil, true, nil
	}
	unsupported := func(impl any) ([]KlineRow, bool, error) { return nil, false, nil }

	// 链是空的、或可用的源都不实现这项能力：errNoSource
	for name, chain := range map[string][]*srcEntry{
		"空链":  {},
		"不实现": {{name: "a", impl: fakeKlines{}}},
	} {
		if _, err := tryChain(chain, unsupported); !errors.Is(err, errNoSource) {
			t.Fatalf("%s：应返回 errNoSource，实际为 %v", name, err)
		}
	}
	// 可用的源不实现、另有一个在冷却：它可能实现，仍然按冷却报
	mixed := []*srcEntry{
		{name: "cooling", impl: fakeKlines{}, cooldownEnd: farFuture},
		{name: "a", impl: fakeKlines{}},
	}
	if _, err := tryChain(mixed, unsupported); !errors.Is(err, errAllCooling) {
		t.Fatalf("有源被冷却跳过时应返回 errAllCooling，实际为 %v", err)
	}
	// 冷静的源实现了这项能力：照常成功
	if rows, err := tryChain(mixed, capable); err != nil || rows != nil {
		t.Fatalf("有可用的源实现时应成功：%v %v", rows, err)
	}
	if mixed[0].available() || !mixed[1].available() {
		t.Fatal("成功的调用不应改写其它源的冷却状态")
	}
}

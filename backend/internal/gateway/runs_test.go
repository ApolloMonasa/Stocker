package gateway

import "testing"

// 运行状态页的记录是两类（数据同步、策略运行）合在一起的：要按开始时间统一倒序，而不是前面一段同步任务、
// 后面一段策略运行。
func TestNewestRunsMergesByTime(t *testing.T) {
	runs := []runItem{
		{ID: 1, Kind: "indexes", StartedAt: "2026-12-06 17:00:02"},
		{ID: 2, Kind: "incremental", StartedAt: "2026-12-05 17:00:00"},
		{ID: 3, Kind: "basics", StartedAt: "2026-12-06 23:20:00"},
		{ID: 4, Kind: "strategy:low_vol:2026-W49", StartedAt: "2026-12-06 18:00:00"},
		{ID: 5, Kind: "strategy:multi_factor:2026-W49", StartedAt: "2026-12-06 23:19:59"},
	}
	got := newestRuns(runs, 3)
	want := []int64{3, 5, 4}
	if len(got) != len(want) {
		t.Fatalf("应只剩最近的 3 条: %+v", got)
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("应按开始时间倒序 %v，实际 %v", want, idsOf(newestRuns(runs, 3)))
		}
	}
	if all := idsOf(newestRuns(runs, 0)); len(all) != 5 || all[0] != 3 || all[4] != 2 {
		t.Fatalf("limit = 0 表示不截断，仍要倒序: %v", all)
	}
}

func idsOf(runs []runItem) []int64 {
	out := make([]int64, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.ID)
	}
	return out
}

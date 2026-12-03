package packer

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

func b(doc string, seq int, text string, overlap int, score float64) Block {
	return Block{DocID: doc, Seq: seq, Text: text, Overlap: overlap, Score: score}
}

// mainBlocks is the primary acceptance fixture.
func mainBlocks() []Block {
	return []Block{
		b("kb1", 1, "退货须在七天内申请，需保持商品完好。", 0, 0.9),
		b("kb1", 2, "商品完好。运费由买家承担，质量问题除外。", 5, 0.6),
		b("kb1", 5, "发票可在订单页补开，一次为限。", 0, 0.7),
		b("kb2", 7, "客服电话工作日九点至十八点。", 0, 0.8),
		b("kb2", 8, "周末仅提供在线留言，ID为A1B2C3D4E5。", 0, 0.5),
		b("kb3", 1, "发票可在订单页补开，一次为限。", 0, 0.65),
	}
}

func mustPack(t *testing.T, blocks []Block, budget int) ([]Segment, []Skip, int, bool) {
	t.Helper()
	segs, skips, total, truncated, err := Packer{}.Pack(blocks, budget)
	if err != nil {
		t.Fatalf("Pack returned error: %v", err)
	}
	return segs, skips, total, truncated
}

func TestCountTokens(t *testing.T) {
	cases := []struct {
		text string
		want int
	}{
		{"", 0},
		{"你好吗", 3},
		{"退货须在七天内申请，需保持商品完好。", 16},
		{"", 0},
		{"ID为A1B2C3D4E5", 5},
		{"A1B2C3D4E5", 3},
		{"ab", 1},
		{"abcde", 2},
		{"abcd", 1},
		{"a b c d", 4}, // the spaces break the runs
		{"，。！ ", 0},
	}
	for _, c := range cases {
		if got := countTokens(c.text); got != c.want {
			t.Errorf("countTokens(%q) = %d, want %d", c.text, got, c.want)
		}
	}
}

func TestEmptyInput(t *testing.T) {
	segs, skips, total, truncated, err := Packer{}.Pack(nil, -5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(segs) != 0 || len(skips) != 0 || total != 0 || truncated {
		t.Fatalf("empty input: got segs=%v skips=%v total=%d truncated=%v",
			segs, skips, total, truncated)
	}
}

func TestMainBudget200(t *testing.T) {
	segs, skips, total, truncated := mustPack(t, mainBlocks(), 200)
	want := []Segment{
		{"kb1", 1, 2, "退货须在七天内申请，需保持商品完好。运费由买家承担，质量问题除外。", 0.9, 37},
		{"kb1", 5, 5, "发票可在订单页补开，一次为限。", 0.7, 15},
		{"kb2", 7, 8, "客服电话工作日九点至十八点。周末仅提供在线留言，ID为A1B2C3D4E5。", 0.8, 35},
	}
	assertSegments(t, segs, want)
	if total != 87 {
		t.Errorf("total = %d, want 87", total)
	}
	if truncated {
		t.Error("truncated = true, want false")
	}
	if len(skips) != 1 || skips[0].DocID != "kb3" || skips[0].StartSeq != 1 ||
		skips[0].Reason != ReasonDuplicateText {
		t.Fatalf("skips = %+v, want one kb3 duplicate_text", skips)
	}
}

func TestBudget52And60(t *testing.T) {
	for _, budget := range []int{52, 60} {
		segs, skips, total, truncated := mustPack(t, mainBlocks(), budget)
		want := []Segment{
			{"kb1", 1, 2, "退货须在七天内申请，需保持商品完好。运费由买家承担，质量问题除外。", 0.9, 37},
			{"kb1", 5, 5, "发票可在订单页补开，一次为限。", 0.7, 15},
		}
		assertSegments(t, segs, want)
		if total != 52 || truncated {
			t.Errorf("budget %d: total = %d truncated = %v, want 52 false", budget, total, truncated)
		}
		if len(skips) != 2 {
			t.Fatalf("budget %d: skips = %+v, want kb3 duplicate + kb2 over_budget", budget, skips)
		}
		var overBudget int
		for _, s := range skips {
			if s.Reason == ReasonOverBudget {
				overBudget++
			}
		}
		if overBudget != 1 {
			t.Errorf("budget %d: over_budget skips = %d, want 1", budget, overBudget)
		}
	}
}

func TestBudget45(t *testing.T) {
	segs, skips, total, truncated := mustPack(t, mainBlocks(), 45)
	want := []Segment{
		{"kb1", 1, 2, "退货须在七天内申请，需保持商品完好。运费由买家承担，质量问题除外。", 0.9, 37},
	}
	assertSegments(t, segs, want)
	if total != 37 || truncated {
		t.Errorf("total = %d truncated = %v, want 37 false", total, truncated)
	}
	var over []Skip
	for _, s := range skips {
		if s.Reason == ReasonOverBudget {
			over = append(over, s)
		}
	}
	if len(over) != 2 {
		t.Fatalf("over_budget skips = %+v, want kb2 and kb1 seq5", over)
	}
}

func TestTruncation(t *testing.T) {
	cases := []struct {
		budget int
		text   string
		prefix string
	}{
		{30, "退货须在七天内申请，需保持商品完好。运费由买家…", "退货须在七天内申请，需保持商品完好。运费由买家"},
		{20, "退货须在七天内申请，需保…", "退货须在七天内申请，需保"},
		{9, "…", ""},
	}
	for _, c := range cases {
		segs, _, total, truncated := mustPack(t, mainBlocks(), c.budget)
		if !truncated {
			t.Errorf("budget %d: truncated = false, want true", c.budget)
		}
		if len(segs) != 1 {
			t.Fatalf("budget %d: got %d segments, want 1", c.budget, len(segs))
		}
		if segs[0].Text != c.text {
			t.Errorf("budget %d: text = %q, want %q", c.budget, segs[0].Text, c.text)
		}
		if total != c.budget {
			t.Errorf("budget %d: total = %d, want %d", c.budget, total, c.budget)
		}
	}
}

func TestBudgetTooSmall(t *testing.T) {
	_, _, _, _, err := Packer{}.Pack(mainBlocks(), 8)
	if !errors.Is(err, ErrBudgetTooSmall) {
		t.Fatalf("err = %v, want ErrBudgetTooSmall", err)
	}
}

func TestAdjacentJoinTokens(t *testing.T) {
	joined := []Block{
		b("x", 3, "ab", 0, 0.5),
		b("x", 4, "cd", 0, 0.5),
	}
	segs, _, total, _ := mustPack(t, joined, 100)
	if len(segs) != 1 || segs[0].Text != "abcd" || segs[0].StartSeq != 3 ||
		segs[0].EndSeq != 4 || segs[0].Tokens != 9 || total != 9 {
		t.Fatalf("joined = %+v total = %d, want one abcd segment tokens 9", segs, total)
	}

	split := []Block{
		b("x", 3, "ab", 0, 0.5),
		b("x", 5, "cd", 0, 0.5),
	}
	segs, _, total, _ = mustPack(t, split, 100)
	if len(segs) != 2 || total != 12 {
		t.Fatalf("split = %+v total = %d, want two segments total 12", segs, total)
	}
	if segs[0].Tokens != 9 || segs[1].Tokens != 3 {
		t.Errorf("tokens = %d,%d, want 9,3 (second pays the continued header)",
			segs[0].Tokens, segs[1].Tokens)
	}
}

func TestReadingOrderByDocBestScore(t *testing.T) {
	blocks := mainBlocks()
	blocks[5].Score = 0.75
	segs, skips, total, truncated := mustPack(t, blocks, 200)
	want := []Segment{
		{"kb1", 1, 2, "退货须在七天内申请，需保持商品完好。运费由买家承担，质量问题除外。", 0.9, 37},
		{"kb2", 7, 8, "客服电话工作日九点至十八点。周末仅提供在线留言，ID为A1B2C3D4E5。", 0.8, 35},
		{"kb3", 1, 1, "发票可在订单页补开，一次为限。", 0.75, 21},
	}
	assertSegments(t, segs, want)
	if total != 93 || truncated {
		t.Errorf("total = %d truncated = %v, want 93 false", total, truncated)
	}
	if len(skips) != 1 || skips[0].DocID != "kb1" || skips[0].StartSeq != 5 ||
		skips[0].Reason != ReasonDuplicateText {
		t.Fatalf("skips = %+v, want kb1 seq5 duplicate_text", skips)
	}
}

func TestSingleKb1Truncation(t *testing.T) {
	blocks := []Block{b("kb1", 1, "退货须在七天内申请，需保持商品完好。", 0, 0.9)}
	cases := []struct {
		budget int
		text   string
	}{
		{18, "退货须在七天内申请，…"},
		{17, "退货须在七天内申…"},
	}
	for _, c := range cases {
		segs, _, total, truncated := mustPack(t, blocks, c.budget)
		if !truncated || len(segs) != 1 || segs[0].Text != c.text || total != c.budget {
			t.Errorf("budget %d: segs=%+v total=%d truncated=%v, want %q",
				c.budget, segs, total, truncated, c.text)
		}
	}
}

func TestSingleKb2Truncation(t *testing.T) {
	blocks := []Block{
		b("kb2", 1, "ID为A1B2C3D4E5，请核对订单。", 0, 0.9),
	}
	cases := []struct {
		budget int
		text   string
	}{
		{13, "ID为A1B2C3D4…"},
		{12, "ID为A1B2…"},
		{14, "ID为A1B2C3D4E5，…"},
	}
	for _, c := range cases {
		segs, _, total, truncated := mustPack(t, blocks, c.budget)
		if !truncated || len(segs) != 1 || segs[0].Text != c.text || total != c.budget {
			t.Errorf("budget %d: segs=%+v total=%d truncated=%v, want %q",
				c.budget, segs, total, truncated, c.text)
		}
	}
}

func TestRepeatedBlockDoesNotDouble(t *testing.T) {
	blocks := append(mainBlocks()[:2], mainBlocks()...)
	segs, _, total, truncated := mustPack(t, blocks, 200)
	want := []Segment{
		{"kb1", 1, 2, "退货须在七天内申请，需保持商品完好。运费由买家承担，质量问题除外。", 0.9, 37},
		{"kb1", 5, 5, "发票可在订单页补开，一次为限。", 0.7, 15},
		{"kb2", 7, 8, "客服电话工作日九点至十八点。周末仅提供在线留言，ID为A1B2C3D4E5。", 0.8, 35},
	}
	assertSegments(t, segs, want)
	if total != 87 || truncated {
		t.Errorf("total = %d truncated = %v, want 87 false", total, truncated)
	}
}

func TestOverlapMerge(t *testing.T) {
	blocks := []Block{
		b("x", 1, "你好吗", 0, 0.5),
		b("x", 2, "好吗", 2, 0.5),
	}
	segs, _, total, _ := mustPack(t, blocks, 100)
	if len(segs) != 1 || segs[0].Text != "你好吗" || segs[0].StartSeq != 1 ||
		segs[0].EndSeq != 2 || segs[0].Tokens != 11 || total != 11 {
		t.Fatalf("segs = %+v total = %d, want merged 你好吗 seq1-2 tokens 11", segs, total)
	}
}

func TestConflictingDuplicate(t *testing.T) {
	cases := [][2]Block{
		{b("d", 1, "abc", 0, 0.5), b("d", 1, "abd", 0, 0.5)},
		{b("d", 1, "abc", 0, 0.5), b("d", 1, "abc", 1, 0.5)},
	}
	for _, c := range cases {
		_, _, _, _, err := Packer{}.Pack(c[:], 100)
		if !errors.Is(err, ErrDuplicateConflict) {
			t.Fatalf("err = %v, want ErrDuplicateConflict", err)
		}
	}
}

func TestDuplicateKeepsHighestScore(t *testing.T) {
	blocks := []Block{
		b("d", 1, "abc", 0, 0.5),
		b("d", 1, "abc", 0, 0.9),
	}
	segs, _, _, _ := mustPack(t, blocks, 100)
	if len(segs) != 1 || segs[0].Score != 0.9 {
		t.Fatalf("segs = %+v, want one segment with score 0.9", segs)
	}
}

func TestInvalidOverlap(t *testing.T) {
	cases := []Block{
		b("d", 1, "abc", -1, 0.5),
		b("d", 1, "abc", 4, 0.5),
	}
	for _, c := range cases {
		_, _, _, _, err := Packer{}.Pack([]Block{c}, 100)
		if !errors.Is(err, ErrInvalidOverlap) {
			t.Fatalf("overlap %d: err = %v, want ErrInvalidOverlap", c.Overlap, err)
		}
	}
	// Overlap equal to the text length is legal.
	segs, _, _, _ := mustPack(t, []Block{b("d", 1, "abc", 3, 0.5)}, 100)
	if len(segs) != 1 || segs[0].Text != "abc" {
		t.Fatalf("segs = %+v, want text abc unchanged", segs)
	}
}

func TestInputSliceUnchanged(t *testing.T) {
	blocks := mainBlocks()
	snapshot := append([]Block(nil), blocks...)
	_, _, _, _ = mustPack(t, blocks, 200)
	for i := range blocks {
		if blocks[i] != snapshot[i] {
			t.Fatalf("input block %d mutated: %+v, want %+v", i, blocks[i], snapshot[i])
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	var p Packer
	blocks := mainBlocks()
	const workers = 32
	type result struct {
		segs []Segment
		sk   []Skip
		tot  int
		tr   bool
		err  error
	}
	results := make([]result, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, sk, tot, tr, err := p.Pack(blocks, 200)
			results[i] = result{s, sk, tot, tr, err}
		}(i)
	}
	wg.Wait()
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("worker %d: %v", i, r.err)
		}
		if len(r.segs) != 3 || r.tot != 87 || r.tr {
			t.Fatalf("worker %d: got %d segments, total %d, truncated %v",
				i, len(r.segs), r.tot, r.tr)
		}
		for j := range r.segs {
			if r.segs[j] != results[0].segs[j] {
				t.Fatalf("worker %d seg %d differs: %+v vs %+v",
					i, j, r.segs[j], results[0].segs[j])
			}
		}
	}
	for i := range blocks {
		if blocks[i] != mainBlocks()[i] {
			t.Fatalf("input block %d mutated by concurrent use", i)
		}
	}
}

func assertSegments(t *testing.T, got, want []Segment) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d segments %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("segment %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestTieBreaks(t *testing.T) {
	// Same score in different documents: the smaller document id ranks first
	// when scheduling and stays first in reading order.
	blocks := []Block{
		b("kbB", 1, "乙文", 0, 0.5),
		b("kbA", 1, "甲文", 0, 0.5),
	}
	segs, _, _, _ := mustPack(t, blocks, 100)
	want := []Segment{
		{"kbA", 1, 1, "甲文", 0.5, 10},
		{"kbB", 1, 1, "乙文", 0.5, 10},
	}
	assertSegments(t, segs, want)

	// Same score within one document: ordered by starting sequence number.
	blocks = []Block{
		b("d", 5, "后段", 0, 0.5),
		b("d", 1, "前段", 0, 0.5),
	}
	segs, _, _, _ = mustPack(t, blocks, 100)
	if len(segs) != 2 || segs[0].StartSeq != 1 || segs[1].StartSeq != 5 {
		t.Fatalf("segs = %+v, want seq 1 then 5", segs)
	}
}

func TestOverlapDropsWholeBlock(t *testing.T) {
	// Overlap equal to the follower's text contributes no new characters.
	blocks := []Block{
		b("x", 1, "abc", 0, 0.6),
		b("x", 2, "abc", 3, 0.5),
	}
	segs, _, total, _ := mustPack(t, blocks, 100)
	if len(segs) != 1 || segs[0].Text != "abc" || total != 9 {
		t.Fatalf("segs = %+v total = %d, want abc (seq1-2) tokens 9", segs, total)
	}
}

func TestNoNewlineInNormalisedDuplicate(t *testing.T) {
	// Whitespace folding: identical after folding spaces/newlines.
	blocks := []Block{
		b("kbA", 1, "a b\nc", 0, 0.6),
		b("kbB", 1, "a b c", 0, 0.5),
	}
	segs, skips, _, _ := mustPack(t, blocks, 100)
	if len(segs) != 1 || segs[0].DocID != "kbA" {
		t.Fatalf("segs = %+v, want only kbA", segs)
	}
	if len(skips) != 1 || skips[0].DocID != "kbB" || skips[0].Reason != ReasonDuplicateText {
		t.Fatalf("skips = %+v, want kbB duplicate_text", skips)
	}
	if strings.Join(strings.Fields("a b\nc"), " ") != "a b c" {
		t.Fatal("test fixture assumption broken")
	}
}

func TestMergedFragmentTakesMaxScore(t *testing.T) {
	blocks := []Block{
		b("x", 1, "ab", 0, 0.5),
		b("x", 2, "cd", 0, 0.7),
	}
	segs, _, _, _ := mustPack(t, blocks, 100)
	if len(segs) != 1 || segs[0].Score != 0.7 {
		t.Fatalf("segs = %+v, want one merged segment scored 0.7", segs)
	}
}

func TestTruncateWholeText(t *testing.T) {
	// A limit large enough for the whole body returns it unchanged; Pack
	// itself never truncates in this case because the segment would fit.
	text := "退货须在七天内申请，需保持商品完好。"
	prefix, tokens := truncatePrefix(text, countTokens(text))
	if prefix != text || tokens != countTokens(text) {
		t.Fatalf("truncatePrefix(%q) = %q,%d, want whole text", text, prefix, tokens)
	}
	// Trailing punctuation costs nothing, so it stays inside the prefix.
	prefix, tokens = truncatePrefix("ab，", 1)
	if prefix != "ab，" || tokens != 1 {
		t.Fatalf(`truncatePrefix("ab，",1) = %q,%d, want "ab，" 1`, prefix, tokens)
	}
}

func TestNewReturnsUsablePacker(t *testing.T) {
	segs, _, total, _, err := New().Pack(mainBlocks(), 200)
	if err != nil || len(segs) != 3 || total != 87 {
		t.Fatalf("New().Pack: segs=%d total=%d err=%v", len(segs), total, err)
	}
}

func TestSkipListOrdered(t *testing.T) {
	// Budget 45 leaves several skips across two documents; they come out
	// ordered by document id then starting sequence regardless of the score
	// order in which they were rejected.
	_, skips, _, _ := mustPack(t, mainBlocks(), 45)
	if len(skips) != 3 {
		t.Fatalf("skips = %+v, want 3", skips)
	}
	for i := 1; i < len(skips); i++ {
		a, b := skips[i-1], skips[i]
		if a.DocID > b.DocID || (a.DocID == b.DocID && a.StartSeq > b.StartSeq) {
			t.Fatalf("skips not ordered at %d: %+v then %+v", i, a, b)
		}
	}
}

func TestSkipListOrderedSameDoc(t *testing.T) {
	blocks := []Block{
		b("a", 1, "首", 0, 0.9),
		b("a", 3, "末", 0, 0.8),
		b("a", 5, "又", 0, 0.7),
		b("c", 1, "另", 0, 0.6),
	}
	_, skips, _, _ := mustPack(t, blocks, 9)
	want := []Skip{
		{"a", 3, 3, ReasonOverBudget},
		{"a", 5, 5, ReasonOverBudget},
		{"c", 1, 1, ReasonOverBudget},
	}
	if len(skips) != len(want) {
		t.Fatalf("skips = %+v, want %+v", skips, want)
	}
	for i := range want {
		if skips[i] != want[i] {
			t.Fatalf("skip %d = %+v, want %+v", i, skips[i], want[i])
		}
	}
}

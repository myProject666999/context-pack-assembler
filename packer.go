package packer

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Cost of a source header. The first selected segment of a document pays for
// the full header (document id, title and other provenance); later segments
// from the same document contribute to an prompt where that header is
// already present, so they only pay for a short pointer back to it.
const (
	HeaderFirst    = 8
	HeaderContinue = 2
	EllipsisTokens = 1
	Ellipsis       = "…"
)

// Reasons recorded in the skipped list.
const (
	ReasonDuplicateText = "duplicate_text"
	ReasonOverBudget    = "over_budget"
)

// Sentinel errors, comparable through errors.Is even when wrapped with
// additional context.
var (
	// ErrDuplicateConflict reports two entries with the same document id and
	// sequence number whose Text or Overlap disagree.
	ErrDuplicateConflict = errors.New("packer: conflicting duplicate block")
	// ErrInvalidOverlap reports an Overlap that is negative or longer than
	// the block text.
	ErrInvalidOverlap = errors.New("packer: overlap out of range")
	// ErrBudgetTooSmall reports that even a bare source header plus the
	// truncation ellipsis cannot fit in the budget.
	ErrBudgetTooSmall = errors.New("packer: budget too small")
)

// Block is one chunk of a document as supplied by the caller.
type Block struct {
	DocID   string
	Seq     int
	Text    string
	Overlap int
	Score   float64
}

// Segment is one selected fragment of the packed output.
type Segment struct {
	DocID    string
	StartSeq int
	EndSeq   int
	Text     string
	Score    float64
	Tokens   int
}

// Skip records a fragment that was not selected and why.
type Skip struct {
	DocID    string
	StartSeq int
	EndSeq   int
	Reason   string
}

// Packer is stateless: every call works only on its arguments, so a single
// value may be shared by concurrent goroutines. The input slice is never
// modified.
type Packer struct{}

// New returns a ready Packer.
func New() *Packer { return &Packer{} }

type segment struct {
	docID    string
	startSeq int
	endSeq   int
	text     string
	score    float64
}

// Pack assembles the caller's blocks into a list of fragments that fits the
// token budget, together with the skipped fragments, the total token count,
// and whether the highest scoring fragment had to be truncated.
func (Packer) Pack(blocks []Block, budget int) ([]Segment, []Skip, int, bool, error) {
	if len(blocks) == 0 {
		return nil, nil, 0, false, nil
	}
	for _, b := range blocks {
		if b.Overlap < 0 || b.Overlap > utf8.RuneCountInString(b.Text) {
			return nil, nil, 0, false, fmt.Errorf(
				"%w: doc %q seq %d overlap %d",
				ErrInvalidOverlap, b.DocID, b.Seq, b.Overlap)
		}
	}

	unique, err := dedupeBlocks(blocks)
	if err != nil {
		return nil, nil, 0, false, err
	}
	segs := mergeAdjacent(unique)
	sortSegments(segs)

	kept, dupSkips := dropDuplicateText(segs)

	seenDoc := make(map[string]bool, len(kept))
	selected := make([]Segment, 0, len(kept))
	skips := append(make([]Skip, 0, len(kept)+len(dupSkips)), dupSkips...)
	total := 0
	truncated := false

	for i, s := range kept {
		header := HeaderFirst
		if seenDoc[s.docID] {
			header = HeaderContinue
		}
		body := countTokens(s.text)
		cost := header + body
		if total+cost <= budget {
			selected = append(selected, Segment{
				DocID:    s.docID,
				StartSeq: s.startSeq,
				EndSeq:   s.endSeq,
				Text:     s.text,
				Score:    s.score,
				Tokens:   cost,
			})
			seenDoc[s.docID] = true
			total += cost
			continue
		}
		if i == 0 {
			// Only the highest scoring fragment may be truncated.
			limit := budget - header - EllipsisTokens
			if limit < 0 {
				return nil, nil, 0, false, fmt.Errorf(
					"%w: budget %d leaves no room for a header and ellipsis",
					ErrBudgetTooSmall, budget)
			}
			prefix, prefixTokens := truncatePrefix(s.text, limit)
			text := prefix + Ellipsis
			tokens := header + prefixTokens + EllipsisTokens
			selected = append(selected, Segment{
				DocID:    s.docID,
				StartSeq: s.startSeq,
				EndSeq:   s.endSeq,
				Text:     text,
				Score:    s.score,
				Tokens:   tokens,
			})
			total += tokens
			truncated = true
			break
		}
		skips = append(skips, Skip{
			DocID:    s.docID,
			StartSeq: s.startSeq,
			EndSeq:   s.endSeq,
			Reason:   ReasonOverBudget,
		})
	}

	sortReadingOrder(selected)
	// Skip entries are unique per document and starting sequence, so this
	// ordering is total.
	sort.Slice(skips, func(i, j int) bool {
		if skips[i].DocID != skips[j].DocID {
			return skips[i].DocID < skips[j].DocID
		}
		return skips[i].StartSeq < skips[j].StartSeq
	})
	return selected, skips, total, truncated, nil
}

// dedupeBlocks collapses repeated doc/seq pairs, keeping the highest score
// and requiring the text and overlap to agree. Returned blocks are copies, so
// the caller's slice is untouched.
func dedupeBlocks(blocks []Block) ([]Block, error) {
	type key struct {
		docID string
		seq   int
	}
	index := make(map[key]int, len(blocks))
	out := make([]Block, 0, len(blocks))
	for _, b := range blocks {
		k := key{b.DocID, b.Seq}
		if i, ok := index[k]; ok {
			prev := &out[i]
			if prev.Text != b.Text || prev.Overlap != b.Overlap {
				return nil, fmt.Errorf(
					"%w: doc %q seq %d has differing text or overlap",
					ErrDuplicateConflict, b.DocID, b.Seq)
			}
			if b.Score > prev.Score {
				prev.Score = b.Score
			}
			continue
		}
		index[k] = len(out)
		out = append(out, b)
	}
	return out, nil
}

// mergeAdjacent joins blocks of the same document whose sequence numbers
// differ by one, stripping Overlap runes from the start of each follower.
// The fragment takes the maximum member score and its text is the
// concatenation.
func mergeAdjacent(blocks []Block) []segment {
	byDoc := make(map[string][]Block)
	for _, b := range blocks {
		byDoc[b.DocID] = append(byDoc[b.DocID], b)
	}

	segs := make([]segment, 0, len(blocks))
	for _, docBlocks := range byDoc {
		sort.Slice(docBlocks, func(i, j int) bool { return docBlocks[i].Seq < docBlocks[j].Seq })
		cur := segment{
			docID:    docBlocks[0].DocID,
			startSeq: docBlocks[0].Seq,
			endSeq:   docBlocks[0].Seq,
			text:     docBlocks[0].Text,
			score:    docBlocks[0].Score,
		}
		for _, b := range docBlocks[1:] {
			if b.Seq == cur.endSeq+1 {
				cur.text += dropLeadingRunes(b.Text, b.Overlap)
				cur.endSeq = b.Seq
				if b.Score > cur.score {
					cur.score = b.Score
				}
				continue
			}
			segs = append(segs, cur)
			cur = segment{
				docID:    b.DocID,
				startSeq: b.Seq,
				endSeq:   b.Seq,
				text:     b.Text,
				score:    b.Score,
			}
		}
		segs = append(segs, cur)
	}
	return segs
}

// dropLeadingRunes removes the first n runes of s.
func dropLeadingRunes(s string, n int) string {
	if n <= 0 {
		return s
	}
	if n >= utf8.RuneCountInString(s) {
		return ""
	}
	return string([]rune(s)[n:])
}

func sortSegments(segs []segment) {
	sort.Slice(segs, func(i, j int) bool {
		if segs[i].score != segs[j].score {
			return segs[i].score > segs[j].score
		}
		if segs[i].docID != segs[j].docID {
			return segs[i].docID < segs[j].docID
		}
		return segs[i].startSeq < segs[j].startSeq
	})
}

// dropDuplicateText removes, among fragments of different documents whose
// whitespace-normalised text is identical, everything but the best scoring
// one (ties go to the smaller document id).
func dropDuplicateText(segs []segment) ([]segment, []Skip) {
	owner := make(map[string]string, len(segs))
	kept := make([]segment, 0, len(segs))
	var skips []Skip
	for _, s := range segs {
		key := normalizeText(s.text)
		if doc, ok := owner[key]; ok && doc != s.docID {
			skips = append(skips, Skip{
				DocID:    s.docID,
				StartSeq: s.startSeq,
				EndSeq:   s.endSeq,
				Reason:   ReasonDuplicateText,
			})
			continue
		}
		owner[key] = s.docID
		kept = append(kept, s)
	}
	return kept, skips
}

// normalizeText folds runs of whitespace into a single space and trims the
// ends.
func normalizeText(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// sortReadingOrder reorders the selected fragments for presentation: documents
// by their best selected score (descending, then by document id), and within a
// document by starting sequence number.
func sortReadingOrder(segs []Segment) {
	docBest := make(map[string]float64, len(segs))
	for _, s := range segs {
		if best, ok := docBest[s.DocID]; !ok || s.Score > best {
			docBest[s.DocID] = s.Score
		}
	}
	sort.Slice(segs, func(i, j int) bool {
		bi, bj := docBest[segs[i].DocID], docBest[segs[j].DocID]
		if bi != bj {
			return bi > bj
		}
		if segs[i].DocID != segs[j].DocID {
			return segs[i].DocID < segs[j].DocID
		}
		return segs[i].StartSeq < segs[j].StartSeq
	})
}

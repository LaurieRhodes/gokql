package engine

// columnar_topn_parallel.go — columnar top-N over one extent's chunks
// on several workers (chunk_parallel.go). Each worker keeps its own
// bounded heap; the extent's candidates are the best n of their union.
// Rows equal on every sort key are ordered by position (chunk, then
// row), so which tied rows survive does not depend on how chunks were
// shared between workers.

import (
	"container/heap"
	"fmt"
	"sort"

	vortex "github.com/LaurieRhodes/vortex-go"

	"github.com/LaurieRhodes/gokql/pkg/catalog"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

type posRow struct {
	row        types.Row
	chunk, idx int
}

// posBefore orders by the sort spec, then by position.
func posBefore(spec *sortSpec, a, b posRow) bool {
	if spec.less(a.row, b.row) {
		return true
	}
	if spec.less(b.row, a.row) {
		return false
	}
	if a.chunk != b.chunk {
		return a.chunk < b.chunk
	}
	return a.idx < b.idx
}

// posHeap keeps the worst row (last in posBefore order) on top.
type posHeap struct {
	rows []posRow
	spec *sortSpec
}

func (h *posHeap) Len() int           { return len(h.rows) }
func (h *posHeap) Less(i, j int) bool { return posBefore(h.spec, h.rows[j], h.rows[i]) }
func (h *posHeap) Swap(i, j int)      { h.rows[i], h.rows[j] = h.rows[j], h.rows[i] }
func (h *posHeap) Push(x interface{}) { h.rows = append(h.rows, x.(posRow)) }
func (h *posHeap) Pop() interface{} {
	old := h.rows
	x := old[len(old)-1]
	h.rows = old[:len(old)-1]
	return x
}

// vecCmp compares the unboxed row at rowIdx with a boxed row under the
// spec: -1 before, 1 after, 0 equal on every key.
func vecCmp(spec *sortSpec, clauseVecs []*colVec, rowIdx int, other types.Row) int {
	for ci, sc := range spec.cols {
		var a types.Value
		if v := clauseVecs[ci]; v != nil {
			a = v.value(rowIdx)
		}
		cmp := types.CompareValues(a, other[sc.idx], sc.typ)
		if cmp == 0 {
			continue
		}
		if sc.desc {
			cmp = -cmp
		}
		if cmp < 0 {
			return -1
		}
		return 1
	}
	return 0
}

func (e *Engine) topNExtentParallel(tableName string, ext catalog.ExtentEntry, plan *colTopNPlan, schema *types.Schema,
	scanCols []string, colPos map[string]int, spec *sortSpec,
	zoneFilter *vortex.RowFilter, workers int) ([]types.Row, error) {

	clauseVecPos := make([]int, len(plan.clauses))
	for i, clause := range plan.clauses {
		if plan.sim != nil && clause.Column == plan.sim.name {
			clauseVecPos[i] = len(scanCols)
			continue
		}
		clauseVecPos[i] = colPos[clause.Column]
	}
	predColIdx := make([]bool, len(scanCols))
	for _, p := range plan.preds {
		predColIdx[colPos[p.col]] = true
	}
	heaps := make([]*posHeap, workers)
	memos := make([][]strMemo, workers)
	for w := range heaps {
		heaps[w] = &posHeap{spec: spec, rows: make([]posRow, 0, plan.n)}
		memos[w] = make([]strMemo, len(plan.preds))
	}

	iter, f, _, err := e.openExtentChunks(ext.FilePath, scanCols, zoneFilter)
	if err != nil {
		return nil, fmt.Errorf("scan extent %s: %w", ext.ID, err)
	}
	defer f.Close()

	err = scanChunksParallel(iter, workers, func(w, chunkIdx int, chunk *vortex.ScanResult) error {
		h := heaps[w]
		vecs := make([]*colVec, len(scanCols))
		decodeOne := func(i int, name string) error {
			arr, ok := chunk.Columns[name]
			if !ok {
				return nil
			}
			vec, decErr := decodeColumnVec(e, tableName, name, arr, schema.Columns[schema.ColumnIndex(name)].Type)
			if decErr != nil {
				return fmt.Errorf("decode column %q from %s: %w", name, ext.FilePath, decErr)
			}
			vecs[i] = vec
			return nil
		}
		for i, name := range scanCols {
			if predColIdx[i] {
				if err := decodeOne(i, name); err != nil {
					return err
				}
			}
		}
		sel := make([]bool, chunk.RowCount)
		for i := range sel {
			sel[i] = true
		}
		for pi, p := range plan.preds {
			evalExactPred(p, vecs[colPos[p.col]], sel, &memos[w][pi])
		}
		if len(plan.preds) > 0 {
			any := false
			for _, s := range sel {
				if s {
					any = true
					break
				}
			}
			if !any {
				return nil
			}
		}
		for i, name := range scanCols {
			if !predColIdx[i] {
				if err := decodeOne(i, name); err != nil {
					return err
				}
			}
		}
		if plan.sim != nil {
			sv, err := plan.sim.simVec(vecs[colPos[plan.sim.col]], sel)
			if err != nil {
				return err
			}
			vecs = append(vecs, sv)
		}
		clauseVecs := make([]*colVec, len(plan.clauses))
		for i, pos := range clauseVecPos {
			clauseVecs[i] = vecs[pos]
		}
		for row := 0; row < chunk.RowCount; row++ {
			if !sel[row] {
				continue
			}
			if int64(len(h.rows)) < plan.n {
				h.rows = append(h.rows, posRow{rowFromVecs(vecs, row), chunkIdx, row})
				if int64(len(h.rows)) == plan.n {
					heap.Init(h)
				}
				continue
			}
			worst := h.rows[0]
			c := vecCmp(spec, clauseVecs, row, worst.row)
			if c < 0 || (c == 0 && (chunkIdx < worst.chunk || (chunkIdx == worst.chunk && row < worst.idx))) {
				h.rows[0] = posRow{rowFromVecs(vecs, row), chunkIdx, row}
				heap.Fix(h, 0)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", ext.FilePath, err)
	}

	var all []posRow
	for _, h := range heaps {
		all = append(all, h.rows...)
	}
	sort.Slice(all, func(i, j int) bool { return posBefore(spec, all[i], all[j]) })
	if int64(len(all)) > plan.n {
		all = all[:plan.n]
	}
	out := make([]types.Row, len(all))
	for i, r := range all {
		out[i] = r.row
	}
	return out, nil
}

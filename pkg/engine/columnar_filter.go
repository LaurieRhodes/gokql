package engine

// columnar_filter.go — leading where clauses evaluated on column vectors.
//
// A pipeline T | where P1 | where P2 | ... | rest whose where conjuncts
// are all exactly evaluable on vectors (collectExactPreds) scans each
// chunk's predicate columns first, and boxes only the rows that
// survive; the rest of the pipeline then runs on those rows in the row
// engine. Without this, the row engine boxes every row of the table
// before the first where discards most of them, which dominates the
// cost of selective filters on large tables (a term lookup in a
// postings table, say). Output rows, their order (extent order, then
// chunk order) and the projected schema are the row path's.

import (
	"fmt"
	"os"
	"runtime"
	"sync"

	vortex "github.com/LaurieRhodes/vortex-go"

	"github.com/LaurieRhodes/gokql/pkg/catalog"
	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

// collectInPred plans a case-sensitive x in (...) / x !in (...) over a
// string column whose values are a list of literals or a let-bound
// table: the values become a set, looked up once per dictionary code.
// A missing cell is the row engine's nil operand, which is false for
// both in and !in. Anything else is left to the row engine.
func collectInPred(eng *Engine, in *parser.InExpr, schema *types.Schema, out *[]exactPred) bool {
	if in.CaseInsensitive || in.SubqueryText != "" {
		return false
	}
	col, ok := in.Column.(*parser.ColumnRef)
	if !ok {
		return false
	}
	idx := schema.ColumnIndex(col.Name)
	if idx < 0 || schema.Columns[idx].Type != types.TypeString {
		return false
	}
	set := map[string]struct{}{}
	if in.TableRef != "" {
		if len(in.Values) > 0 {
			return false
		}
		tbl, ok := eng.lets().LookupTable(in.TableRef)
		if !ok {
			return false
		}
		for _, row := range tbl.Rows {
			if len(row) > 0 {
				set[fmtV(row[0])] = struct{}{}
			}
		}
	} else {
		if len(in.Values) == 0 {
			return false
		}
		for _, v := range in.Values {
			lit, ok := v.(*parser.Literal)
			if !ok || inferExprType(eng, v, schema) == types.TypeDynamic {
				return false
			}
			val, err := evalExpr(eng, lit, schema, nil)
			if err != nil {
				return false
			}
			set[fmtV(val)] = struct{}{}
		}
	}
	negated := in.Negated
	*out = append(*out, exactPred{col: col.Name, op: parser.OpEQ, nullAsEmpty: false,
		match: func(s string) bool {
			_, found := set[s]
			return found != negated
		}})
	return true
}

// planColumnarFilter returns the predicates of the leading where
// clauses and how many operators they span, or ok false when there is
// no leading where or any conjunct needs the row engine.
func planColumnarFilter(eng *Engine, ops []parser.Operator, schema *types.Schema) (preds []exactPred, consumed int, ok bool) {
	for consumed < len(ops) {
		where, isWhere := ops[consumed].(*parser.WhereOp)
		if !isWhere {
			break
		}
		if !collectExactPreds(eng, where.Predicate, schema, &preds) {
			return nil, 0, false
		}
		consumed++
	}
	return preds, consumed, consumed > 0 && len(preds) > 0
}

// runColumnarFilter scans tableDef's extents in parallel, keeping the
// rows that satisfy preds, merged in extent order.
func (e *Engine) runColumnarFilter(tableDef *catalog.Table, preds []exactPred, allOps []parser.Operator) (*types.Table, error) {
	schema := &tableDef.Schema
	scanCols := RequiredColumns(schema, allOps)
	if scanCols == nil {
		scanCols = schema.ColumnNames()
	}
	for _, p := range preds {
		if _, ok := colPosOf(scanCols, p.col); !ok {
			return nil, fmt.Errorf("columnar filter: predicate column %q not scanned", p.col)
		}
	}
	projectedSchema := buildProjectedSchema(schema, scanCols)

	var zonePreds []vortex.ColumnPredicate
	for _, p := range preds {
		if p.op == parser.OpNEQ || p.match != nil {
			continue
		}
		switch {
		case p.i64Val != nil:
			zonePreds = append(zonePreds, vortex.ColumnPredicate{Column: p.col, Op: kqlToVortexOp(p.op), Value: *p.i64Val})
		case p.f64Val != nil:
			zonePreds = append(zonePreds, vortex.ColumnPredicate{Column: p.col, Op: kqlToVortexOp(p.op), Value: *p.f64Val})
		}
	}
	var zoneFilter *vortex.RowFilter
	if len(zonePreds) > 0 {
		zoneFilter = vortex.NewRowFilter(zonePreds...)
	}
	colPos := map[string]int{}
	for i, c := range scanCols {
		colPos[c] = i
	}

	parts := make([][]types.Row, len(tableDef.Extents))
	errs := make([]error, len(tableDef.Extents))
	workers := runtime.NumCPU()
	if workers > len(tableDef.Extents) {
		workers = len(tableDef.Extents)
	}
	semCh := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := range tableDef.Extents {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			semCh <- struct{}{}
			defer func() { <-semCh }()
			parts[i], errs[i] = e.filterExtent(tableDef.Name, tableDef.Extents[i], preds, schema, scanCols, colPos, zoneFilter,
				chunkWorkersFor(workers))
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	result := types.NewTable(tableDef.Name, projectedSchema)
	for _, p := range parts {
		result.Rows = append(result.Rows, p...)
	}
	if e.Verbose {
		fmt.Fprintf(os.Stderr, "[scan] columnar filter: %d predicates, %d extents, %d rows kept\n",
			len(preds), len(tableDef.Extents), len(result.Rows))
	}
	return result, nil
}

func (e *Engine) filterExtent(tableName string, ext catalog.ExtentEntry, preds []exactPred, schema *types.Schema,
	scanCols []string, colPos map[string]int, zoneFilter *vortex.RowFilter, chunkWorkers int) ([]types.Row, error) {

	predColIdx := make([]bool, len(scanCols))
	for _, p := range preds {
		predColIdx[colPos[p.col]] = true
	}
	iter, f, _, err := e.openExtentChunks(ext.FilePath, scanCols, zoneFilter)
	if err != nil {
		return nil, fmt.Errorf("scan extent %s: %w", ext.ID, err)
	}
	defer f.Close()

	// One chunk: predicate columns first, the rest only when a row
	// survives, and the surviving rows boxed.
	filterChunk := func(chunk *vortex.ScanResult, memos []strMemo) ([]types.Row, error) {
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
					return nil, err
				}
			}
		}
		sel := make([]bool, chunk.RowCount)
		for i := range sel {
			sel[i] = true
		}
		for pi, p := range preds {
			evalExactPred(p, vecs[colPos[p.col]], sel, &memos[pi])
		}
		any := false
		for _, s := range sel {
			if s {
				any = true
				break
			}
		}
		if !any {
			return nil, nil
		}
		for i, name := range scanCols {
			if !predColIdx[i] {
				if err := decodeOne(i, name); err != nil {
					return nil, err
				}
			}
		}
		var rows []types.Row
		for row := 0; row < chunk.RowCount; row++ {
			if sel[row] {
				rows = append(rows, rowFromVecs(vecs, row))
			}
		}
		return rows, nil
	}

	if chunkWorkers <= 1 {
		memos := make([]strMemo, len(preds))
		var rows []types.Row
		for iter.Next() {
			r, err := filterChunk(iter.Result(), memos)
			if err != nil {
				return nil, err
			}
			rows = append(rows, r...)
		}
		if err := iter.Err(); err != nil {
			return nil, fmt.Errorf("scan iteration %s: %w", ext.FilePath, err)
		}
		return rows, nil
	}

	workerMemos := make([][]strMemo, chunkWorkers)
	for w := range workerMemos {
		workerMemos[w] = make([]strMemo, len(preds))
	}
	var mu sync.Mutex
	byChunk := map[int][]types.Row{}
	maxIdx := -1
	err = scanChunksParallel(iter, chunkWorkers, func(w, idx int, chunk *vortex.ScanResult) error {
		r, err := filterChunk(chunk, workerMemos[w])
		if err != nil {
			return err
		}
		mu.Lock()
		byChunk[idx] = r
		if idx > maxIdx {
			maxIdx = idx
		}
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan %s: %w", ext.FilePath, err)
	}
	var rows []types.Row
	for i := 0; i <= maxIdx; i++ {
		rows = append(rows, byChunk[i]...)
	}
	return rows, nil
}

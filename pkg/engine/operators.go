package engine

import (
	"fmt"
	"math"
	"math/rand"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

// --- Operator Implementations ---

func (e *Engine) applyWhere(input *types.Table, op *parser.WhereOp) (*types.Table, error) {
	// substituteToScalars runs ONCE here, before the per-row loop, not
	// per row inside it — see its own doc comment (eval.go) for why:
	// this is what makes `T | where X > toscalar(Y | summarize max(Z))`
	// both correct (evaluated once, matching real ADX's own semantics)
	// and safe (a real *Engine already in scope here, never shared
	// package state).
	predicate, err := substituteToScalars(e, op.Predicate)
	if err != nil {
		return nil, fmt.Errorf("where: %w", err)
	}

	result := types.NewTable(input.Name, input.Schema)
	re := newRowEvaluator(&input.Schema, input.Rows, predicate)

	for ri, row := range input.Rows {
		val, err := re.eval(e, predicate, ri, row)
		if err != nil {
			return nil, fmt.Errorf("where: %w", err)
		}
		if b, ok := val.(bool); ok && b {
			result.AddRow(row)
		}
	}
	return result, nil
}

func (e *Engine) applyProject(input *types.Table, op *parser.ProjectOp) (*types.Table, error) {
	// substituteToScalars runs ONCE per computed item here, before both
	// the type-inference pass below AND the per-row loop further down
	// — same reasoning, same position in the flow, as applyExtend's own
	// identical wiring immediately above this function.
	items := make([]parser.ProjectItem, len(op.Items))
	for i, item := range op.Items {
		if item.Expr == nil {
			items[i] = item
			continue
		}
		rewritten, err := substituteToScalars(e, item.Expr)
		if err != nil {
			return nil, fmt.Errorf("project %q: %w", item.Name, err)
		}
		items[i] = parser.ProjectItem{Name: item.Name, Expr: rewritten, Unnamed: item.Unnamed}
	}
	// Unnamed computed items: ColumnN when no name derives, and a
	// generated name that collides with another output column gets a
	// numeric suffix (project Column1 = 5, 6 gives Column1, Column11).
	gen := newColumnNamer(&input.Schema)
	written := map[string]bool{}
	for _, it := range items {
		if !it.Unnamed {
			written[it.Name] = true
		}
	}
	for i := range items {
		if !items[i].Unnamed || items[i].Expr == nil {
			continue
		}
		n := autoColumnName(items[i].Name, items[i].Expr, &input.Schema)
		if n == "" {
			n = gen.next()
		}
		n = parser.UniqueName(n, func(x string) bool { return written[x] })
		written[n] = true
		items[i].Name = n
	}

	// Build new schema: passthrough columns keep their type, computed
	// columns infer type from the expression (like extend).
	newSchema := types.Schema{}
	srcIdx := make([]int, len(items)) // -1 for computed items

	for i, item := range items {
		if item.Expr == nil {
			idx := input.Schema.ColumnIndex(item.Name)
			if idx < 0 {
				return nil, fmt.Errorf("project: column %q not found", item.Name)
			}
			newSchema.Columns = append(newSchema.Columns, input.Schema.Columns[idx])
			srcIdx[i] = idx
			continue
		}
		newSchema.Columns = append(newSchema.Columns, types.Column{
			Name: autoColumnName(item.Name, item.Expr, &input.Schema),
			Type: inferExprType(e, item.Expr, &input.Schema),
		})
		srcIdx[i] = -1
	}

	result := types.NewTable(input.Name, newSchema)
	exprs := make([]parser.Expr, len(items))
	for i, item := range items {
		exprs[i] = item.Expr
	}
	re := newRowEvaluator(&input.Schema, input.Rows, exprs...)
	for ri, row := range input.Rows {
		newRow := make(types.Row, len(items))
		for i, item := range items {
			if srcIdx[i] >= 0 {
				newRow[i] = row[srcIdx[i]]
				continue
			}
			val, err := re.eval(e, item.Expr, ri, row)
			if err != nil {
				return nil, fmt.Errorf("project %q: %w", item.Name, err)
			}
			newRow[i] = val
		}
		result.AddRow(newRow)
	}
	return result, nil
}

func (e *Engine) applyExtend(input *types.Table, op *parser.ExtendOp) (*types.Table, error) {
	// Standard KQL semantics: extend Col = expr REPLACES Col in place if
	// it already exists in the input schema, rather than appending a
	// second, same-named column. Previously this always appended,
	// silently producing a duplicate column name — any later reference
	// to that name (project, another extend, output) resolved to the
	// FIRST match, which was the untouched original, so
	// `extend X = case(X == "old", "new", X)` silently kept "old"
	// forever with no error anywhere. Confirmed live via getschema
	// before fixing: the naive implementation produced two columns
	// both literally named X.
	//
	// substituteToScalars runs ONCE per assignment here, before both
	// the type-inference pass below AND the per-row loop further down
	// — see its own doc comment (eval.go) for why. Each assign.Expr is
	// replaced with its substituted form (a plain, real Literal in
	// place of any ToScalarExpr) so inferExprType sees the toscalar()
	// result's OWN real, now-known type, not an inaccurate fallback
	// from an expression type it has no case for at all.
	// A later assignment may use a column an earlier one in the same
	// extend defines (extend a = x + 1, b = a * 2): ADX applies the
	// assignments in order. Split at the first such reference and apply
	// the parts in sequence; replace-in-place and column order come out
	// the same as a single pass.
	if split := extendSplitPoint(op.Assignments); split > 0 {
		mid, err := e.applyExtend(input, &parser.ExtendOp{Assignments: op.Assignments[:split]})
		if err != nil {
			return nil, err
		}
		return e.applyExtend(mid, &parser.ExtendOp{Assignments: op.Assignments[split:]})
	}

	assignments := make([]parser.Assignment, len(op.Assignments))
	for i, assign := range op.Assignments {
		rewritten, err := substituteToScalars(e, assign.Expr)
		if err != nil {
			return nil, fmt.Errorf("extend %q: %w", assign.Name, err)
		}
		assignments[i] = parser.Assignment{Name: autoColumnName(assign.Name, rewritten, &input.Schema), Expr: rewritten}
	}
	gen := newColumnNamer(&input.Schema)
	for i := range assignments {
		if assignments[i].Name == "" {
			assignments[i].Name = gen.next()
		}
	}

	// existingIdx maps each assignment to the input-schema column index
	// it replaces, or -1 if it's a genuinely new column appended at the
	// end (matching the previous, still-correct behavior for that case).
	newSchema := types.Schema{Columns: make([]types.Column, len(input.Schema.Columns))}
	copy(newSchema.Columns, input.Schema.Columns)

	existingIdx := make([]int, len(assignments))
	appendCount := 0
	for i, assign := range assignments {
		if idx := newSchema.ColumnIndex(assign.Name); idx >= 0 {
			existingIdx[i] = idx
			newSchema.Columns[idx].Type = inferExprType(e, assign.Expr, &input.Schema)
		} else {
			existingIdx[i] = -1
			newSchema.Columns = append(newSchema.Columns, types.Column{
				Name: assign.Name,
				Type: inferExprType(e, assign.Expr, &input.Schema),
			})
			appendCount++
		}
	}

	result := types.NewTable(input.Name, newSchema)
	exprs := make([]parser.Expr, len(assignments))
	for i, a := range assignments {
		exprs[i] = a.Expr
	}
	re := newRowEvaluator(&input.Schema, input.Rows, exprs...)
	if len(input.Rows) >= parallelExtendMinRows && parallelExtendable(exprs) {
		rows, err := e.extendParallel(input, assignments, existingIdx, appendCount, re)
		if err != nil {
			return nil, err
		}
		result.Rows = rows
		return result, nil
	}
	for ri, row := range input.Rows {
		newRow := make(types.Row, len(input.Schema.Columns)+appendCount)
		copy(newRow, row)

		appendPos := len(input.Schema.Columns)
		for i, assign := range assignments {
			// Evaluated against the ORIGINAL row throughout, matching
			// the previous behavior: assignments in the same extend
			// clause see each other's inputs as they were before this
			// extend ran, not sequentially updated mid-clause. This
			// means self-reference (`X = case(X == ..., ..., X)`) reads
			// the pre-extend value of X, which is exactly what's needed
			// for a replace-in-place semantics to make sense.
			val, err := re.eval(e, assign.Expr, ri, row)
			if err != nil {
				return nil, fmt.Errorf("extend %q: %w", assign.Name, err)
			}
			if existingIdx[i] >= 0 {
				newRow[existingIdx[i]] = val
			} else {
				newRow[appendPos] = val
				appendPos++
			}
		}
		result.AddRow(newRow)
	}
	return result, nil
}

// parallelExtendMinRows is the input size from which an extend worth
// parallelising (see parallelExtendable) is split across CPUs.
const parallelExtendMinRows = 4096

// parallelPureFuncs are functions safe to evaluate concurrently: pure
// functions of their arguments with no engine or row-order state.
var parallelPureFuncs = map[string]bool{
	"series_cosine_similarity": true, "series_dot_product": true,
	"todouble": true, "toreal": true, "tolong": true, "toint": true, "tostring": true,
	"round": true, "abs": true, "sqrt": true, "exp": true, "log": true, "strlen": true,
	"array_length": true, "iff": true, "iif": true, "isnull": true, "isnotnull": true,
}

// parallelExtendable reports whether an extend's expressions are worth
// and safe to evaluate in parallel: built only from columns, literals,
// operators and parallelPureFuncs, with at least one vector function
// (per-row cost high enough to pay for the split).
func parallelExtendable(exprs []parser.Expr) bool {
	expensive := false
	var ok func(x parser.Expr) bool
	ok = func(x parser.Expr) bool {
		switch v := x.(type) {
		case nil:
			return true
		case *parser.ColumnRef, *parser.Literal:
			return true
		case *parser.BinaryExpr:
			return ok(v.Left) && ok(v.Right)
		case *parser.UnaryExpr:
			return ok(v.Expr)
		case *parser.FuncCall:
			if !parallelPureFuncs[v.Name] {
				return false
			}
			if v.Name == "series_cosine_similarity" || v.Name == "series_dot_product" {
				expensive = true
			}
			for _, a := range v.Args {
				if !ok(a) {
					return false
				}
			}
			return true
		}
		return false
	}
	for _, x := range exprs {
		if !ok(x) {
			return false
		}
	}
	return expensive
}

// extendParallel is applyExtend's row loop split across CPUs; row
// order is preserved.
func (e *Engine) extendParallel(input *types.Table, assignments []parser.Assignment, existingIdx []int,
	appendCount int, re *rowEvaluator) ([]types.Row, error) {
	n := len(input.Rows)
	out := make([]types.Row, n)
	workers := runtime.NumCPU()
	chunk := (n + workers - 1) / workers
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		lo, hi := w*chunk, (w+1)*chunk
		if hi > n {
			hi = n
		}
		if lo >= hi {
			break
		}
		wg.Add(1)
		go func(w, lo, hi int) {
			defer wg.Done()
			width := len(input.Schema.Columns)
			for ri := lo; ri < hi; ri++ {
				row := input.Rows[ri]
				newRow := make(types.Row, width+appendCount)
				copy(newRow, row)
				appendPos := width
				for i, assign := range assignments {
					val, err := re.eval(e, assign.Expr, ri, row)
					if err != nil {
						errs[w] = fmt.Errorf("extend %q: %w", assign.Name, err)
						return
					}
					if existingIdx[i] >= 0 {
						newRow[existingIdx[i]] = val
					} else {
						newRow[appendPos] = val
						appendPos++
					}
				}
				out[ri] = newRow
			}
		}(w, lo, hi)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// columnNamer hands out ColumnN names for unnamed expressions: N counts
// up from 1 and skips names the operator's input already has.
type columnNamer struct {
	schema *types.Schema
	n      int
}

func newColumnNamer(s *types.Schema) *columnNamer { return &columnNamer{schema: s} }

func (c *columnNamer) next() string {
	for {
		c.n++
		name := fmt.Sprintf("Column%d", c.n)
		if c.schema.ColumnIndex(name) < 0 {
			return name
		}
	}
}

// extendSplitPoint is the index of the first assignment that refers to
// a column defined by an earlier assignment of the same extend, or 0.
func extendSplitPoint(as []parser.Assignment) int {
	defined := map[string]bool{}
	for i, a := range as {
		if i > 0 && len(defined) > 0 {
			refs := map[string]bool{}
			collectColumnRefs(a.Expr, refs)
			for r := range refs {
				if defined[strings.ToLower(r)] {
					return i
				}
			}
		}
		defined[strings.ToLower(a.Name)] = true
	}
	return 0
}

func (e *Engine) applyTake(input *types.Table, op *parser.TakeOp) (*types.Table, error) {
	count := op.Count
	if op.CountExpr != nil {
		n, err := e.evalCount("take", op.CountExpr)
		if err != nil {
			return nil, err
		}
		count = n
	}
	result := types.NewTable(input.Name, input.Schema)
	for i, row := range input.Rows {
		if int64(i) >= count {
			break
		}
		result.AddRow(row)
	}
	return result, nil
}

func (e *Engine) applySample(input *types.Table, op *parser.SampleOp) (*types.Table, error) {
	result := types.NewTable(input.Name, input.Schema)
	n := int(op.Count)
	if n >= len(input.Rows) {
		result.Rows = append(result.Rows, input.Rows...)
		return result, nil
	}
	// Fisher-Yates shuffle on indices, take first n
	indices := make([]int, len(input.Rows))
	for i := range indices {
		indices[i] = i
	}
	for i := len(indices) - 1; i > 0; i-- {
		j := randInt(i + 1)
		indices[i], indices[j] = indices[j], indices[i]
	}
	for _, idx := range indices[:n] {
		result.AddRow(input.Rows[idx])
	}
	return result, nil
}

func (e *Engine) applyCount(input *types.Table) (*types.Table, error) {
	result := types.NewTable("", types.Schema{
		Columns: []types.Column{{Name: "Count", Type: types.TypeLong}},
	})
	result.AddRow(types.Row{int64(len(input.Rows))})
	return result, nil
}

func (e *Engine) applyDistinct(input *types.Table, op *parser.DistinctOp) (*types.Table, error) {
	// Build projection indices; "distinct *" keeps every column.
	cols := op.Columns
	if len(cols) == 1 && strings.TrimSpace(cols[0]) == "*" {
		cols = nil
		for _, c := range input.Schema.Columns {
			cols = append(cols, c.Name)
		}
	}
	colIndices := make([]int, len(cols))
	newSchema := types.Schema{}
	for i, colName := range cols {
		idx := input.Schema.ColumnIndex(colName)
		if idx < 0 {
			return nil, fmt.Errorf("distinct: column %q not found", colName)
		}
		colIndices[i] = idx
		newSchema.Columns = append(newSchema.Columns, input.Schema.Columns[idx])
	}

	result := types.NewTable(input.Name, newSchema)
	seen := make(map[string]bool)

	for _, row := range input.Rows {
		// Build key from projected values
		key := rowKey(row, colIndices, &input.Schema)
		if !seen[key] {
			seen[key] = true
			newRow := make(types.Row, len(colIndices))
			for i, idx := range colIndices {
				newRow[i] = row[idx]
			}
			result.AddRow(newRow)
		}
	}
	return result, nil
}

// applySampleDistinct implements | sample-distinct NumberOfValues of
// ColumnName — see SampleDistinctOp's own doc comment (ast.go) for
// exactly what "up to N distinct values" means here (a deterministic
// first-N-encountered scan, stopping early once N distinct values are
// found — real ADX itself only documents "biased, not fair," not any
// specific distribution to match).
func (e *Engine) applySampleDistinct(input *types.Table, op *parser.SampleDistinctOp) (*types.Table, error) {
	colIdx := input.Schema.ColumnIndex(op.Column)
	if colIdx < 0 {
		return nil, fmt.Errorf("sample-distinct: column %q not found", op.Column)
	}
	col := input.Schema.Columns[colIdx]

	emptySchema := types.Schema{}
	emptyRow := types.Row{}
	countVal, err := evalExpr(e, op.Count, &emptySchema, emptyRow)
	if err != nil {
		return nil, fmt.Errorf("sample-distinct: %w", err)
	}
	n := types.ToInt64(countVal)
	if n < 0 {
		return nil, fmt.Errorf("sample-distinct: NumberOfValues must be non-negative, got %d", n)
	}

	outSchema := types.Schema{Columns: []types.Column{col}}
	output := types.NewTable(input.Name, outSchema)
	if n == 0 {
		return output, nil
	}

	seen := make(map[string]bool)
	for _, row := range input.Rows {
		if int64(len(seen)) >= n {
			break // early exit — the whole point of "distinct" over
			// "fair": once N distinct values are found, stop scanning.
		}
		val := row[colIdx]
		key := types.FormatValue(val, col.Type)
		if seen[key] {
			continue
		}
		seen[key] = true
		output.AddRow(types.Row{val})
	}
	return output, nil
}

func (e *Engine) applyOrderBy(input *types.Table, op *parser.OrderByOp) (*types.Table, error) {
	orig := input.Schema
	input, op, width, err := e.withOrderKeys(input, op)
	if err != nil {
		return nil, err
	}
	t, err := e.applyOrderByKeys(input, op)
	if err != nil {
		return nil, err
	}
	return dropOrderKeys(t, width, orig), nil
}

// applyOrderByKeys sorts by clauses that all name columns.
func (e *Engine) applyOrderByKeys(input *types.Table, op *parser.OrderByOp) (*types.Table, error) {
	spec, err := buildSortSpec(&input.Schema, op)
	if err != nil {
		return nil, err
	}
	result := types.NewTable(input.Name, input.Schema)
	result.Rows = make([]types.Row, len(input.Rows))
	copy(result.Rows, input.Rows)
	sort.SliceStable(result.Rows, func(i, j int) bool { return spec.less(result.Rows[i], result.Rows[j]) })
	return result, nil
}

func (e *Engine) applyTop(input *types.Table, op *parser.TopOp) (*types.Table, error) {
	count := op.Count
	if op.CountExpr != nil {
		n, err := e.evalCount("top", op.CountExpr)
		if err != nil {
			return nil, err
		}
		count = n
	}
	// Bounded top-N heap instead of full sort + take.
	return e.applyTopN(input, &parser.OrderByOp{
		Clauses: []parser.OrderClause{{Column: op.By, Expr: op.ByExpr, Desc: op.Desc, Nulls: op.Nulls}},
	}, count)
}

// evalCount evaluates the scalar count of take/top.
func (e *Engine) evalCount(op string, x parser.Expr) (int64, error) {
	v, err := evalExpr(e, x, &types.Schema{}, types.Row{})
	if err != nil {
		return 0, fmt.Errorf("%s: %w", op, err)
	}
	switch n := v.(type) {
	case int64:
		return n, nil
	case int32:
		return int64(n), nil
	case float64:
		return int64(n), nil
	}
	return 0, fmt.Errorf("%s: count must be a number, got %v", op, v)
}

// byColumnsFirst moves the trailing nBy group-by columns of a
// summarize result to the front, giving ADX's output order: group-by
// columns, then aggregates. Both summarize paths build aggregates
// first internally; this is the single place the order is fixed.
func byColumnsFirst(t *types.Table, nBy int) *types.Table {
	n := len(t.Schema.Columns)
	if nBy == 0 || nBy >= n {
		return t
	}
	split := n - nBy
	cols := make([]types.Column, 0, n)
	cols = append(cols, t.Schema.Columns[split:]...)
	cols = append(cols, t.Schema.Columns[:split]...)
	t.Schema.Columns = cols
	for i, row := range t.Rows {
		r := make(types.Row, 0, len(row))
		r = append(r, row[split:]...)
		r = append(r, row[:split]...)
		t.Rows[i] = r
	}
	return t
}

func (e *Engine) applySummarize(input *types.Table, op *parser.SummarizeOp) (*types.Table, error) {
	if hasPostAggregation(op) {
		return e.applySummarizePost(input, op)
	}
	// Build output schema: aggregation columns + group-by columns.
	// percentiles() is special — one call expands to N output columns.
	// arg_max(expr, *)/arg_min(expr, *) are the same shape, expanding
	// to every source column instead of a fixed count — see the
	// dedicated branch below.
	type aggSlot struct {
		agg         parser.Aggregation
		pctValues   []float64 // non-nil only for percentiles() expansion
		argStarCols []string  // non-nil only for arg_max/arg_min(expr, *) — source column names, in output order, matching colIndices positionally
		argWantMax  bool      // only meaningful when argStarCols != nil
		pick        *pickRow  // arg_max/arg_min/take_any: columns read from one chosen row
		colIndices  []int     // output column indices for this aggregation
	}
	outSchema := types.Schema{}
	var slots []aggSlot

	// Group-by names, computed up front so the star-expansion below
	// knows which source columns to EXCLUDE (avoiding a duplicate
	// column when a group-by key is also one of the source table's
	// own columns) — verified against a real, documented example
	// before relying on this exclusion rule: summarize arg_max(Version,
	// *) by Fruit produces columns Fruit, Version, Color -- Fruit
	// appears exactly once, not duplicated, even though Fruit is also
	// one of the source table's own columns that "*" would otherwise
	// include.
	byNames := make(map[string]bool, len(op.ByExprs))
	for _, byExpr := range op.ByExprs {
		byNames[byExpr.Name] = true
	}

	gen := newColumnNamer(&input.Schema)
	byExprs := make([]parser.ByExpr, len(op.ByExprs))
	copy(byExprs, op.ByExprs)
	for i := range byExprs {
		if byExprs[i].Name == "" {
			byExprs[i].Name = gen.next()
		}
		byNames[byExprs[i].Name] = true
	}
	op = &parser.SummarizeOp{Aggregations: op.Aggregations, ByExprs: byExprs}

	for _, agg := range op.Aggregations {
		if pick := pickRowColumns(agg, input, byNames, gen); pick != nil {
			var indices []int
			for i, ex := range pick.exprs {
				indices = append(indices, len(outSchema.Columns))
				outSchema.Columns = append(outSchema.Columns, types.Column{Name: pick.names[i], Type: inferExprType(e, ex, &input.Schema)})
			}
			slots = append(slots, aggSlot{agg: agg, pick: pick, colIndices: indices})
			continue
		}
		if first := percentileFirstPct(agg.Function); first > 0 && len(agg.Args) > first+1 {
			// percentiles(expr, p1, ..., pN) / percentilesw(expr, w, p1, ..., pN)
			// → N columns; a written name applies to the first only.
			var pctVals []float64
			var indices []int
			colType := percentileResultType(e, agg.Args, &input.Schema)
			var written []string // (a, b) = percentiles(...) names each column
			if !agg.AutoNamed && strings.HasPrefix(agg.Name, "(") && strings.HasSuffix(agg.Name, ")") {
				for _, n := range strings.Split(agg.Name[1:len(agg.Name)-1], ",") {
					written = append(written, strings.TrimSpace(n))
				}
			} else if !agg.AutoNamed && agg.Name != "" {
				written = []string{agg.Name}
			}
			for i, pArg := range agg.Args[first:] {
				pVal, _ := evalExpr(e, pArg, &input.Schema, types.Row{})
				pctVals = append(pctVals, types.ToFloat64(pVal))
				colName := parser.PercentileAutoName(&agg, i)
				if i < len(written) && written[i] != "" {
					colName = written[i]
				}
				indices = append(indices, len(outSchema.Columns))
				outSchema.Columns = append(outSchema.Columns, types.Column{Name: colName, Type: colType})
			}
			slots = append(slots, aggSlot{agg: agg, pctValues: pctVals, colIndices: indices})
		} else {
			outType := inferAggType(e, agg.Function, agg.Args, &input.Schema)
			idx := len(outSchema.Columns)
			outSchema.Columns = append(outSchema.Columns, types.Column{Name: agg.Name, Type: outType})
			slots = append(slots, aggSlot{agg: agg, colIndices: []int{idx}})
		}
	}
	// Aggregate columns whose names repeat a group-by column or an
	// earlier aggregate column get a numeric suffix (count_, count_1).
	taken := map[string]bool{}
	for n := range byNames {
		taken[n] = true
	}
	for i := range outSchema.Columns {
		n := parser.UniqueName(outSchema.Columns[i].Name, func(x string) bool { return taken[x] })
		taken[n] = true
		outSchema.Columns[i].Name = n
	}
	byOffset := len(outSchema.Columns)
	for _, byExpr := range op.ByExprs {
		byType := inferExprType(e, byExpr.Expr, &input.Schema)
		outSchema.Columns = append(outSchema.Columns, types.Column{Name: byExpr.Name, Type: byType})
	}

	// Group rows by evaluating by-expressions
	type groupEntry struct {
		key    string
		byVals []types.Value // evaluated by-expression values for first row in group
		rows   []types.Row
		counts []int64 // per slot, when countOnly
	}
	groups := make(map[string]*groupEntry)
	groupOrder := make([]string, 0)

	// A summarize of count() and countif() only keeps a counter per
	// group instead of the group's rows.
	countOnly := true
	for _, slot := range slots {
		if slot.pick != nil || slot.pctValues != nil || slot.argStarCols != nil ||
			!(slot.agg.Function == "count" || slot.agg.Function == "countif" && len(slot.agg.Args) == 1) {
			countOnly = false
			break
		}
	}

	byVals := make([]types.Value, len(op.ByExprs))
	keyParts := make([]string, len(op.ByExprs))
	for _, row := range input.Rows {
		// Evaluate all by-expressions for this row
		for i, byExpr := range op.ByExprs {
			val, err := evalExpr(e, byExpr.Expr, &input.Schema, row)
			if err != nil {
				return nil, fmt.Errorf("summarize by %s: %w", byExpr.Name, err)
			}
			byVals[i] = val
			keyParts[i] = groupKeyPart(val)
		}
		var key string
		if len(keyParts) == 1 {
			key = keyParts[0]
		} else {
			key = strings.Join(keyParts, "\x00")
		}

		g, exists := groups[key]
		if !exists {
			groupOrder = append(groupOrder, key)
			g = &groupEntry{key: key, byVals: append([]types.Value(nil), byVals...)}
			if countOnly {
				g.counts = make([]int64, len(slots))
			}
			groups[key] = g
		}
		if !countOnly {
			g.rows = append(g.rows, row)
			continue
		}
		for k, slot := range slots {
			if slot.agg.Function == "count" {
				g.counts[k]++
			} else if v, err := evalExpr(e, slot.agg.Args[0], &input.Schema, row); err == nil {
				if b, ok := v.(bool); ok && b {
					g.counts[k]++
				}
			}
		}
	}

	// An ungrouped summarize always yields one row: over no input, the
	// aggregates' defaults (count 0, avg NaN, make_list [], max null).
	if len(op.ByExprs) == 0 && len(groupOrder) == 0 {
		groupOrder = append(groupOrder, "")
		groups[""] = &groupEntry{}
	}

	// Compute aggregations per group
	result := types.NewTable("", outSchema)
	for _, key := range groupOrder {
		g := groups[key]
		outRow := make(types.Row, len(outSchema.Columns))

		// Aggregation values
		for k, slot := range slots {
			if countOnly {
				if g.counts != nil {
					outRow[slot.colIndices[0]] = g.counts[k]
				} else {
					outRow[slot.colIndices[0]] = int64(0) // ungrouped, no input
				}
				continue
			}
			if slot.pick != nil {
				var best types.Row
				switch slot.agg.Function {
				case "arg_max", "arg_min":
					var err error
					best, err = findArgBestRow(e, slot.agg.Args[0], g.rows, &input.Schema, slot.agg.Function == "arg_max")
					if err != nil {
						return nil, fmt.Errorf("summarize %s: %w", slot.agg.Function, err)
					}
				default: // take_any: the first row whose first value is not null
					for _, r := range g.rows {
						if v, err := evalExpr(e, slot.pick.exprs[0], &input.Schema, r); err == nil && v != nil {
							best = r
							break
						}
					}
					if best == nil && len(g.rows) > 0 {
						best = g.rows[0]
					}
				}
				if best != nil {
					for i, ex := range slot.pick.exprs {
						v, err := evalExpr(e, ex, &input.Schema, best)
						if err != nil {
							return nil, fmt.Errorf("summarize %s: %w", slot.agg.Function, err)
						}
						outRow[slot.colIndices[i]] = v
					}
				}
				continue
			}
			if slot.argStarCols != nil {
				// arg_max/arg_min(expr, *) — find the best row once,
				// then pull every star-expanded column's value from
				// it. Null handling (a group where every candidate
				// exprToMax is null still produces a row, via the
				// first row encountered) lives in findArgBestRow
				// itself, shared with the explicit-column form in
				// computeAgg — see that function's doc comment for
				// why, verified against a real documented example.
				bestRow, err := findArgBestRow(e, slot.agg.Args[0], g.rows, &input.Schema, slot.argWantMax)
				if err != nil {
					return nil, fmt.Errorf("summarize %s: %w", slot.agg.Function, err)
				}
				for i, colName := range slot.argStarCols {
					if bestRow == nil {
						continue
					}
					srcIdx := input.Schema.ColumnIndex(colName)
					if srcIdx >= 0 {
						outRow[slot.colIndices[i]] = bestRow[srcIdx]
					}
				}
			} else if slot.pctValues != nil {
				// percentiles() — compute all requested percentiles
				vals, err := computePercentileValues(e, slot.agg, slot.pctValues, g.rows, &input.Schema)
				if err != nil {
					return nil, fmt.Errorf("summarize percentiles: %w", err)
				}
				for i, idx := range slot.colIndices {
					if i < len(vals) {
						outRow[idx] = vals[i]
					}
				}
			} else {
				val, err := computeAgg(e, slot.agg, g.rows, &input.Schema)
				if err != nil {
					return nil, fmt.Errorf("summarize %s: %w", slot.agg.Function, err)
				}
				if len(g.rows) == 0 {
					val = emptyAggregateValue(slot.agg.Function, outSchema.Columns[slot.colIndices[0]].Type)
				}
				outRow[slot.colIndices[0]] = val
			}
		}

		// Group-by values (evaluated from first row)
		for i := range op.ByExprs {
			outRow[byOffset+i] = g.byVals[i]
		}

		result.AddRow(outRow)
	}

	return byColumnsFirst(result, len(op.ByExprs)), nil
}

// groupKeyPart is fmt.Sprintf("%v", v), with fast paths.
func groupKeyPart(v types.Value) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return "<nil>"
	}
	return fmt.Sprintf("%v", v)
}

// --- Aggregation ---

// applyUnion stacks rows from additional sources onto the input table.
// Schema is the superset of all input schemas — missing columns filled with nil.
// pickRow is an aggregate whose columns are all read from one row of
// the group: arg_max/arg_min(Expr, Return... | *) — Expr itself, then
// the returned expressions — and take_any(Expr... | *).
type pickRow struct {
	exprs []parser.Expr
	names []string
}

// pickRowColumns lays out a row-picking aggregate's columns, or
// returns nil for any other aggregate. Names follow Kusto.Language: a
// written name (or tuple of names) applies in order; otherwise the
// expression's derived name, "max_"/"min_" for an arg_max/arg_min
// expression without one, ColumnN for others; * expands to the input
// columns not already present and not grouped by.
func pickRowColumns(agg parser.Aggregation, input *types.Table, byNames map[string]bool, gen *columnNamer) *pickRow {
	isArg := agg.Function == "arg_max" || agg.Function == "arg_min"
	isAny := agg.Function == "take_any" || (agg.Function == "any" && len(agg.Args) > 1)
	if !(isArg && len(agg.Args) >= 2) && !isAny {
		return nil
	}
	if isAny && len(agg.Args) == 1 {
		if _, star := agg.Args[0].(*parser.StarExpr); !star && !agg.AutoNamed {
			return nil // take_any(x) with a written name: the ordinary path
		}
	}
	var written []string
	if !agg.AutoNamed && agg.Name != "" {
		if strings.HasPrefix(agg.Name, "(") && strings.HasSuffix(agg.Name, ")") {
			for _, n := range strings.Split(agg.Name[1:len(agg.Name)-1], ",") {
				written = append(written, strings.TrimSpace(n))
			}
		} else {
			written = []string{agg.Name}
		}
	}
	p := &pickRow{}
	present := map[string]bool{}
	add := func(ex parser.Expr, fallback string) {
		i := len(p.exprs)
		name := ""
		if i < len(written) {
			name = written[i]
		}
		if name == "" {
			if n, ok := parser.ExprResultName(ex); ok {
				name = n
			} else if fallback != "" {
				name = fallback
			} else {
				name = gen.next()
			}
		}
		if ref, ok := ex.(*parser.ColumnRef); ok {
			present[ref.Name] = true
		}
		p.exprs = append(p.exprs, ex)
		p.names = append(p.names, name)
	}
	args := agg.Args
	if isArg {
		add(args[0], strings.TrimPrefix(agg.Function, "arg_")+"_")
		args = args[1:]
	}
	for _, a := range args {
		if _, star := a.(*parser.StarExpr); star {
			for _, c := range input.Schema.Columns {
				if !present[c.Name] && !byNames[c.Name] {
					add(&parser.ColumnRef{Name: c.Name}, "")
				}
			}
			continue
		}
		add(a, "")
	}
	return p
}

// percentileFirstPct is the index of the first percentile argument of
// a multi-valued percentiles call, 0 for any other aggregate.
func percentileFirstPct(f string) int {
	switch f {
	case "percentiles":
		return 1
	case "percentilesw":
		return 2
	}
	return 0
}

// aggExprName extracts a name for an expression (for auto-naming percentile columns).
func aggExprName(expr parser.Expr) string {
	switch e := expr.(type) {
	case *parser.ColumnRef:
		return e.Name
	default:
		return "expr"
	}
}

func randInt(n int) int {
	return rand.Intn(n)
}

// unionLeg is one input of a union with the name withsource reports.
type unionLeg struct {
	name  string
	table *types.Table
}

// applyUnion implements union. input is nil for the standalone form,
// where every leg is in op.Sources.
//
// Leg names (the withsource value) are the table or let name; a
// parenthesised subquery reports the name of the table it reads (or
// its "as" name); the piped input reports its own table name.
//
// isfuzzy=true drops a leg whose source cannot be resolved (an unknown
// table or let name, or a wildcard matching nothing) and fails only if
// no leg resolves. As documented for ADX, it covers resolution only:
// a leg that resolves and then fails during execution still fails the
// query.
func (e *Engine) applyUnion(input *types.Table, op *parser.UnionOp) (*types.Table, error) {
	var legs []unionLeg
	if input != nil {
		legs = append(legs, unionLeg{name: input.Name, table: input})
	}
	resolved := input != nil

	qualified := false
	for _, src := range op.Sources {
		// database('x').T, database('*').T*, cluster('c').database(...)...
		if names, ok, err := e.expandQualified(src.Source); ok && src.SourceDB == nil {
			if err != nil {
				if op.IsFuzzy {
					continue
				}
				return nil, fmt.Errorf("union: %w", err)
			}
			if len(names) == 0 && !op.IsFuzzy {
				return nil, fmt.Errorf("union: no tables match %q", src.Source)
			}
			qualified = true
			for _, n := range names {
				t, err := e.executeQuery(&parser.Query{Source: n, Operators: src.Operators})
				if err != nil {
					if op.IsFuzzy {
						continue
					}
					return nil, fmt.Errorf("union source %q: %w", n, err)
				}
				legs = append(legs, unionLeg{name: n, table: t})
				resolved = true
			}
			continue
		}
		if src.SourceDB != nil {
			qualified = true
		}
		// Wildcard: union T*, matching catalog tables and view lambdas.
		if len(src.Operators) == 0 && strings.Contains(src.Source, "*") {
			names := e.unionWildcardNames(src.Source)
			if len(names) == 0 {
				if op.IsFuzzy {
					continue
				}
				return nil, fmt.Errorf("union: no tables match %q", src.Source)
			}
			for _, n := range names {
				t, err := e.executeQuery(&parser.Query{Source: n})
				if err != nil {
					return nil, fmt.Errorf("union source %q: %w", n, err)
				}
				legs = append(legs, unionLeg{name: n, table: t})
				resolved = true
			}
			continue
		}
		if op.IsFuzzy && !e.unionSourceResolvable(src) {
			continue
		}
		var t *types.Table
		if letTable, ok := e.letContext.LookupTable(src.Source); ok && len(src.Operators) == 0 {
			t = letTable
		} else {
			r, err := e.executeQuery(src)
			if err != nil {
				return nil, fmt.Errorf("union source %q: %w", src.Source, err)
			}
			t = r
		}
		name := src.Source
		if name == "" {
			name = t.Name
		}
		// A leg ending in "| as Name" reports that name.
		for _, o := range src.Operators {
			if as, ok := o.(*parser.AsOp); ok {
				name = as.Name
			}
		}
		legs = append(legs, unionLeg{name: name, table: t})
		resolved = true
	}
	if !resolved {
		return nil, fmt.Errorf("union: none of the sources could be resolved")
	}
	if qualified {
		// Across databases every leg names its database, as in ADX.
		for i := range legs {
			if i == 0 && input != nil {
				continue
			}
			legs[i].name = e.labelFor(legs[i].name, true)
		}
	}

	tables := make([]*types.Table, len(legs))
	for i, l := range legs {
		tables[i] = l.table
	}
	schema, colMaps := buildUnionSchema(tables, op.Kind)
	if op.WithSource != "" {
		schema.Columns = append([]types.Column{{Name: op.WithSource, Type: types.TypeString}}, schema.Columns...)
	}

	outName := ""
	if input != nil {
		outName = input.Name
	}
	output := types.NewTable(outName, schema)
	offset := 0
	if op.WithSource != "" {
		offset = 1
	}
	for li, l := range legs {
		colMap := colMaps[li]
		for _, row := range l.table.Rows {
			newRow := make(types.Row, len(schema.Columns))
			if offset == 1 {
				newRow[0] = l.name
			}
			for i, srcIdx := range colMap {
				if srcIdx >= 0 && srcIdx < len(row) {
					newRow[i+offset] = row[srcIdx]
				}
			}
			output.AddRow(newRow)
		}
	}
	return output, nil
}

// unionSourceResolvable reports whether a union leg's source exists:
// a let-bound table, a catalog table, a UDF/stored-function call, a
// table-valued function, a federated table, or a source-less leg
// (print, datatable, range).
func (e *Engine) unionSourceResolvable(src *parser.Query) bool {
	if src.Source == "" || src.SourceFunc != nil || src.SourceDB != nil || src.SourceFuncCall != nil {
		return true
	}
	if _, ok := e.letContext.LookupTable(src.Source); ok {
		return true
	}
	return e.Catalog != nil && e.Catalog.GetTable(src.Source) != nil
}

// unionWildcardNames expands a "*" pattern over catalog tables and
// view lambdas (plain tabular lets are not in scope, as in ADX).
func (e *Engine) unionWildcardNames(pattern string) []string {
	var cands []string
	if e.Catalog != nil {
		cands = append(cands, e.Catalog.ListTables()...)
	}
	cands = append(cands, e.letContext.ViewNames()...)
	var out []string
	seen := map[string]bool{}
	for _, n := range cands {
		if !seen[n] && wildcardMatch(pattern, n) {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// wildcardMatch matches name against a pattern in which "*" stands
// for any run of characters (case-sensitive, like table names).
func wildcardMatch(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	pos := len(parts[0])
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(name[pos:], mid)
		if i < 0 {
			return false
		}
		pos += i + len(mid)
	}
	last := parts[len(parts)-1]
	return len(name)-pos >= len(last) && strings.HasSuffix(name, last)
}

// buildUnionSchema merges leg schemas and returns, per leg, the source
// column index for each output column (-1 where the leg lacks it).
//
// kind=outer: every distinct (name, type) pair, in first-seen order. A
// name that occurs with more than one type yields one column per type,
// named name_type; a suffixed name that collides with a genuine column
// name gets a numeric suffix (x_long1), as in the ADX reference
// examples.
//
// kind=inner: only (name, type) pairs present in every leg, in the
// first leg's order.
func buildUnionSchema(tables []*types.Table, kind string) (types.Schema, [][]int) {
	type key struct {
		name string
		typ  types.KQLType
	}
	var order []key
	seen := map[key]bool{}
	typesByName := map[string]map[types.KQLType]bool{}
	count := map[key]int{}
	for _, t := range tables {
		local := map[key]bool{}
		for _, c := range t.Schema.Columns {
			k := key{c.Name, c.Type}
			if !seen[k] {
				seen[k] = true
				order = append(order, k)
			}
			if typesByName[c.Name] == nil {
				typesByName[c.Name] = map[types.KQLType]bool{}
			}
			typesByName[c.Name][c.Type] = true
			if !local[k] {
				local[k] = true
				count[k]++
			}
		}
	}
	if kind == "inner" {
		var kept []key
		for _, k := range order {
			if count[k] == len(tables) {
				kept = append(kept, k)
			}
		}
		order = kept
	} else {
		// A name's typed variants (b_long, b_string) sit together at
		// the name's first-seen position, types in first-seen order:
		// Kusto.Language's union schema for T1(a, b:long, n) and
		// T2(a, c, b:string) is a, b_long, b_string, n, c.
		var grouped []key
		placed := map[string]bool{}
		for _, k := range order {
			if placed[k.name] {
				continue
			}
			placed[k.name] = true
			for _, k2 := range order {
				if k2.name == k.name {
					grouped = append(grouped, k2)
				}
			}
		}
		order = grouped
	}

	genuine := map[string]bool{}
	for _, k := range order {
		if len(typesByName[k.name]) == 1 {
			genuine[k.name] = true
		}
	}
	used := map[string]bool{}
	for n := range genuine {
		used[n] = true
	}
	cols := make([]types.Column, len(order))
	for i, k := range order {
		name := k.name
		if len(typesByName[k.name]) > 1 {
			base := k.name + "_" + k.typ.String()
			name = base
			for n := 1; used[name]; n++ {
				name = fmt.Sprintf("%s%d", base, n)
			}
			used[name] = true
		}
		cols[i] = types.Column{Name: name, Type: k.typ}
	}

	maps := make([][]int, len(tables))
	for ti, t := range tables {
		m := make([]int, len(order))
		for i, k := range order {
			m[i] = -1
			for ci, c := range t.Schema.Columns {
				if c.Name == k.name && c.Type == k.typ {
					m[i] = ci
					break
				}
			}
		}
		maps[ti] = m
	}
	return types.Schema{Columns: cols}, maps
}

// parseJSONArray attempts to parse a value as a JSON array.

// applyProjectAway removes specified columns from the output.

func (e *Engine) applyProjectAway(input *types.Table, op *parser.ProjectAwayOp) (*types.Table, error) {
	// Names are case-sensitive and may hold * wildcards; a plain name
	// that matches no column is an error (as in ADX).
	for _, p := range op.Columns {
		if !strings.Contains(p, "*") && input.Schema.ColumnIndex(p) < 0 && !hasColumnExact(&input.Schema, p) {
			return nil, fmt.Errorf("project-away: column %q not found", p)
		}
	}
	var newCols []types.Column
	var keepIndices []int
	for i, col := range input.Schema.Columns {
		removed := false
		for _, p := range op.Columns {
			if wildcardMatch(p, col.Name) {
				removed = true
				break
			}
		}
		if !removed {
			newCols = append(newCols, col)
			keepIndices = append(keepIndices, i)
		}
	}

	if len(newCols) == 0 {
		return nil, fmt.Errorf("project-away: cannot remove all columns")
	}

	outSchema := types.Schema{Columns: newCols}
	output := types.NewTable(input.Name, outSchema)

	for _, row := range input.Rows {
		newRow := make(types.Row, len(keepIndices))
		for j, idx := range keepIndices {
			if idx < len(row) {
				newRow[j] = row[idx]
			}
		}
		output.AddRow(newRow)
	}
	return output, nil
}

// applyProjectRename renames specified columns.
func (e *Engine) applyProjectRename(input *types.Table, op *parser.ProjectRenameOp) (*types.Table, error) {
	// Build rename map
	renameMap := make(map[string]string) // oldName -> newName
	for _, r := range op.Renames {
		renameMap[r.OldName] = r.NewName
	}

	// Build new schema with renames applied
	newCols := make([]types.Column, len(input.Schema.Columns))
	for i, col := range input.Schema.Columns {
		newCols[i] = col
		if newName, ok := renameMap[col.Name]; ok {
			newCols[i].Name = newName
		}
	}

	outSchema := types.Schema{Columns: newCols}
	output := types.NewTable(input.Name, outSchema)
	output.Rows = input.Rows // Rows unchanged, just schema
	return output, nil
}

// applyProjectReorder reorders columns: specified columns first, then remaining in original order.
func (e *Engine) applyProjectReorder(input *types.Table, op *parser.ProjectReorderOp) (*types.Table, error) {
	// Track which columns were explicitly listed
	used := make(map[string]bool)
	var newCols []types.Column
	var colMap []int // maps new index → old index

	// First: add requested columns in order. A wildcard takes every
	// matching column not yet placed, in input order unless asc/desc
	// (or granny_asc/granny_desc, natural order) sorts them by name.
	add := func(i int) {
		newCols = append(newCols, input.Schema.Columns[i])
		colMap = append(colMap, i)
		used[input.Schema.Columns[i].Name] = true
	}
	for _, item := range op.Columns {
		name := strings.TrimSpace(item)
		order := ""
		if f := strings.Fields(name); len(f) == 2 {
			switch strings.ToLower(f[1]) {
			case "asc", "desc", "granny_asc", "granny_desc":
				name, order = f[0], strings.ToLower(f[1])
			}
		}
		if !strings.Contains(name, "*") {
			for i, col := range input.Schema.Columns {
				if !used[col.Name] && strings.EqualFold(col.Name, name) {
					add(i)
					break
				}
			}
			continue
		}
		var matched []int
		for i, col := range input.Schema.Columns {
			if !used[col.Name] && matchesAnyPattern(col.Name, []string{name}) {
				matched = append(matched, i)
			}
		}
		if order != "" {
			cols := input.Schema.Columns
			sort.SliceStable(matched, func(x, y int) bool {
				a, b := cols[matched[x]].Name, cols[matched[y]].Name
				var c int
				if strings.HasPrefix(order, "granny") {
					c = naturalCompare(a, b)
				} else {
					c = strings.Compare(a, b)
				}
				if strings.HasSuffix(order, "desc") {
					return c > 0
				}
				return c < 0
			})
		}
		for _, i := range matched {
			add(i)
		}
	}

	// Then: append remaining columns in original order
	for i, col := range input.Schema.Columns {
		if !used[col.Name] {
			newCols = append(newCols, col)
			colMap = append(colMap, i)
		}
	}

	outSchema := types.Schema{Columns: newCols}
	output := types.NewTable(input.Name, outSchema)
	for _, row := range input.Rows {
		newRow := make(types.Row, len(colMap))
		for j, oldIdx := range colMap {
			if oldIdx < len(row) {
				newRow[j] = row[oldIdx]
			}
		}
		output.AddRow(newRow)
	}
	return output, nil
}

// applyProjectKeep keeps only columns matching the given patterns (supports * wildcard).
func (e *Engine) applyProjectKeep(input *types.Table, op *parser.ProjectKeepOp) (*types.Table, error) {
	var newCols []types.Column
	var colMap []int

	for i, col := range input.Schema.Columns {
		if matchesAnyPattern(col.Name, op.Patterns) {
			newCols = append(newCols, col)
			colMap = append(colMap, i)
		}
	}

	if len(newCols) == 0 {
		return types.NewTable(input.Name, types.Schema{}), nil
	}

	outSchema := types.Schema{Columns: newCols}
	output := types.NewTable(input.Name, outSchema)
	for _, row := range input.Rows {
		newRow := make(types.Row, len(colMap))
		for j, oldIdx := range colMap {
			if oldIdx < len(row) {
				newRow[j] = row[oldIdx]
			}
		}
		output.AddRow(newRow)
	}
	return output, nil
}

// matchesAnyPattern checks if a column name matches any of the given patterns.
// Supports * as wildcard at start, end, or both.
func matchesAnyPattern(name string, patterns []string) bool {
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		lower := strings.ToLower(name)
		lowerPat := strings.ToLower(pattern)

		if lowerPat == "*" {
			return true
		}
		if strings.HasPrefix(lowerPat, "*") && strings.HasSuffix(lowerPat, "*") {
			if strings.Contains(lower, strings.Trim(lowerPat, "*")) {
				return true
			}
		} else if strings.HasSuffix(lowerPat, "*") {
			if strings.HasPrefix(lower, strings.TrimSuffix(lowerPat, "*")) {
				return true
			}
		} else if strings.HasPrefix(lowerPat, "*") {
			if strings.HasSuffix(lower, strings.TrimPrefix(lowerPat, "*")) {
				return true
			}
		} else if strings.EqualFold(name, pattern) {
			return true
		}
	}
	return false
}

// applySerialize materializes row order and optionally adds window-function columns.
// This enables row_number(), prev(), and next() in the computed columns.
func (e *Engine) applySerialize(input *types.Table, op *parser.SerializeOp) (*types.Table, error) {
	if len(op.Columns) == 0 {
		// Plain serialize — just pass through (rows are already ordered)
		return input, nil
	}

	// Build output schema: input columns + new computed columns
	outSchema := types.Schema{Columns: append([]types.Column(nil), input.Schema.Columns...)}
	exprs := make([]parser.Expr, len(op.Columns))
	for i, a := range op.Columns {
		exprs[i] = a.Expr
		outSchema.Columns = append(outSchema.Columns, types.Column{
			Name: a.Name,
			Type: inferExprType(e, a.Expr, &input.Schema),
		})
	}
	re := newRowEvaluator(&input.Schema, input.Rows, exprs...)

	output := types.NewTable(input.Name, outSchema)
	inputColCount := len(input.Schema.Columns)

	for rowIdx, row := range input.Rows {
		outRow := make(types.Row, len(outSchema.Columns))
		copy(outRow, row)

		// Evaluate each computed column with window context
		for i, a := range op.Columns {
			val, err := re.eval(e, a.Expr, rowIdx, row)
			if err != nil {
				return nil, fmt.Errorf("serialize %s: %w", a.Name, err)
			}
			outRow[inputColCount+i] = val
		}
		output.AddRow(outRow)
	}
	return output, nil
}

// applyPrint evaluates expressions and returns a single-row result.
func (e *Engine) applyPrint(op *parser.PrintOp) (*types.Table, error) {
	// Build schema from expression names
	var cols []types.Column
	for _, assign := range op.Expressions {
		name := assign.Name
		if name == "" {
			name = fmt.Sprintf("print_%d", len(cols))
		}
		cols = append(cols, types.Column{Name: name, Type: types.TypeDynamic})
	}

	outSchema := types.Schema{Columns: cols}
	output := types.NewTable("", outSchema)

	row := make(types.Row, len(op.Expressions))
	emptySchema := types.Schema{}
	emptyRow := types.Row{}
	for i, assign := range op.Expressions {
		// substituteToScalars runs first (see its own doc comment,
		// eval.go) so `print result = toscalar(...)` works directly,
		// not just indirectly via a let binding — found live, via this
		// exact test case, that print had its own, separate evalExpr
		// call path never wired for this at all (applyWhere,
		// applyExtend, applyProject, and the let-scalar-binding path
		// were fixed first; print's own, distinct path was missed
		// until a direct test of it specifically caught the gap).
		rewritten, err := substituteToScalars(e, assign.Expr)
		if err != nil {
			return nil, fmt.Errorf("print: %w", err)
		}
		val, err := evalExpr(e, rewritten, &emptySchema, emptyRow)
		if err != nil {
			return nil, fmt.Errorf("print: %w", err)
		}
		row[i] = val
		// Infer type from the EXPRESSION, via the same inferExprType
		// project/extend/summarize's by-clause already use — not from
		// the runtime Go value's type, which an earlier version of
		// this code did instead. That distinction matters concretely
		// for datetime and timespan: both are represented internally
		// as a plain int64 (UnixNano / 100ns ticks respectively), so a
		// switch on the Go value alone can never tell "this int64 is a
		// date" from "this int64 is a long" -- it's genuinely
		// ambiguous at the value level, only recoverable from the
		// expression that produced it. Found live: print d =
		// datetime(2026-08-10T15:30:00) was typed as long instead of
		// datetime, so the RFC3339Nano/"Z"-suffixed display formatting
		// (types.go's FormatValue, itself correctly UTC throughout)
		// never even ran -- the value shown was the raw UnixNano
		// number, not a date at all, while the UNDERLYING value was
		// already correct (verified via a round trip through
		// todatetime()). This was a type-inference gap specific to
		// print, not a UTC-handling bug -- every other datetime path
		// in this codebase (literal parsing, now()/ago(), display
		// formatting) was already correctly UTC throughout, checked
		// directly rather than assumed, before concluding this was the
		// one real gap.
		// Uses rewritten, not assign.Expr — the substituted form (a
		// real Literal in place of any ToScalarExpr, with its own
		// actual, now-known type) rather than the original, which
		// inferExprType has no case for at all and would fall back to
		// an inaccurate default type for.
		cols[i].Type = inferExprType(e, rewritten, &emptySchema)
	}
	output.Schema = types.Schema{Columns: cols}
	output.AddRow(row)
	return output, nil
}

// applyRange generates range's output table — verified against real
// ADX's own range operator docs before implementing this: "start,
// start + step, ... up to and until stop." The output column's type
// matches start's own inferred type (int, long, real, datetime, or
// timespan — the five types real ADX documents as valid here), and
// step is converted to matching units when start/stop are
// datetime/timespan (both stored as int64 -- nanoseconds and 100ns
// ticks respectively, DIFFERENT scales -- via the same toNanos helper
// datetime+timespan arithmetic already uses elsewhere in this engine,
// not a separate, second conversion built for this operator alone).
//
// Both step directions are supported via a single loop condition
// (step > 0 walking up to stop, step < 0 walking down to stop) rather
// than two separate loops -- step == 0 is rejected outright as an
// error, since neither direction would ever terminate.
func (e *Engine) applyRange(op *parser.RangeOp) (*types.Table, error) {
	emptySchema := types.Schema{}
	emptyRow := types.Row{}

	colType := inferExprType(e, op.Start, &emptySchema)
	if !colType.IsNumeric() {
		return nil, fmt.Errorf("range %s: start must be int, long, real, datetime, or timespan, got %s", op.ColumnName, colType)
	}

	startVal, err := evalExpr(e, op.Start, &emptySchema, emptyRow)
	if err != nil {
		return nil, fmt.Errorf("range %s: start: %w", op.ColumnName, err)
	}
	stopVal, err := evalExpr(e, op.Stop, &emptySchema, emptyRow)
	if err != nil {
		return nil, fmt.Errorf("range %s: stop: %w", op.ColumnName, err)
	}
	stepVal, err := evalExpr(e, op.Step, &emptySchema, emptyRow)
	if err != nil {
		return nil, fmt.Errorf("range %s: step: %w", op.ColumnName, err)
	}

	output := types.NewTable("range", types.Schema{Columns: []types.Column{{Name: op.ColumnName, Type: colType}}})

	if colType == types.TypeReal {
		start := types.ToFloat64(startVal)
		stop := types.ToFloat64(stopVal)
		step := types.ToFloat64(stepVal)
		if step == 0 {
			return nil, fmt.Errorf("range %s: step must not be zero", op.ColumnName)
		}
		for v := start; (step > 0 && v <= stop) || (step < 0 && v >= stop); v += step {
			output.AddRow(types.Row{v})
		}
		return output, nil
	}

	// int, long, datetime, timespan — all int64-backed internally.
	start := types.ToInt64(startVal)
	stop := types.ToInt64(stopVal)
	stepType := inferExprType(e, op.Step, &emptySchema)
	step := types.ToInt64(stepVal)
	if colType == types.TypeDatetime || colType == types.TypeTimespan {
		// Normalize step to the SAME units as start/stop (nanoseconds)
		// before stepping — start/stop are already in that form for
		// both datetime and timespan columns (see toNanos' own doc
		// comment), but step's OWN inferred type determines whether it
		// needs the *100 tick->nano conversion or is already
		// nanosecond-scaled.
		step = toNanos(step, stepType)
	}
	if step == 0 {
		return nil, fmt.Errorf("range %s: step must not be zero", op.ColumnName)
	}
	for v := start; (step > 0 && v <= stop) || (step < 0 && v >= stop); v += step {
		output.AddRow(types.Row{v})
	}
	return output, nil
}

func (e *Engine) applyDataTable(op *parser.DataTableOp) (*types.Table, error) {
	numCols := len(op.Schema.Columns)
	output := types.NewTable("datatable", op.Schema)

	// Values fill rows left-to-right
	for i := 0; i < len(op.Values); i += numCols {
		row := make(types.Row, numCols)
		for j := 0; j < numCols && i+j < len(op.Values); j++ {
			val, err := convertDataTableValue(e, op.Values[i+j], op.Schema.Columns[j].Type)
			if err != nil {
				return nil, fmt.Errorf("datatable row %d, col %q: %w",
					i/numCols+1, op.Schema.Columns[j].Name, err)
			}
			row[j] = val
		}
		output.AddRow(row)
	}
	return output, nil
}

// convertDataTableValue converts a raw string token to a typed Go value.
//
// Delegates to types.ParseValue (the same conversion CSV ingest uses)
// after stripping datatable's own quote/escape syntax, rather than
// maintaining a second, parallel per-type conversion table. That
// second implementation had drifted from ParseValue in three ways,
// found while investigating an unrelated schema-design question and
// verified against real behavior before fixing, not assumed:
//   - TypeDatetime returned a raw time.Time instead of ParseValue's
//     UnixNano int64 — every other datetime value in this codebase
//     (CSV ingest, buildI64Array, decodeColumnVec) is an int64, so a
//     time.Time reaching types.ToInt64 hit its untyped default case
//     and silently returned 0. Confirmed live: every datatable literal
//     datetime column silently wrote 1970-01-01 (Unix epoch), with no
//     error anywhere in the pipeline — real data corruption, not a
//     display issue.
//   - TypeTimespan had no case at all, falling to the default branch,
//     which returned the raw, unparsed string instead of ParseValue's
//     correct int64 tick count.
//   - TypeInt was parsed identically to TypeLong (strconv.ParseInt
//     with a 64-bit width) rather than ParseValue's 32-bit-clamped
//     parse — a real but narrower divergence (only manifests on
//     values that overflow int32) than the two silent-corruption bugs
//     above, fixed here as a side effect of removing the duplication
//     rather than patched in isolation.
//
// isQuotedLiteral reports whether raw is a string literal token,
// optionally @- (verbatim) or h- (obfuscated) prefixed.
func isQuotedLiteral(raw string) bool {
	r := raw
	if len(r) > 0 && (r[0] == '@' || r[0] == 'h' || r[0] == 'H') {
		r = r[1:]
	}
	return len(r) >= 2 && (r[0] == '"' || r[0] == '\'') && r[len(r)-1] == r[0]
}

// dataTableCallToken matches a value written as a function call,
// name(...), as opposed to JSON, a quoted string or a bare word.
var dataTableCallToken = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*\(.*\)$`)

func convertDataTableValue(eng *Engine, raw string, kt types.KQLType) (interface{}, error) {
	// Try ParseExpr + evalExpr first for a function-call-shaped literal
	// -- datetime(...), timespan(...), dynamic({...}), ago(1h), and
	// similar -- the same parse-and-evaluate-as-a-constant pattern
	// evaluate.go's own evalConstExpr already uses for plugin
	// arguments. Deliberately NOT attempted for a plain quoted string
	// token (raw starting with '"' or '\''): a quoted string in a
	// non-string column (e.g. datatable(D:datetime) ["2026-08-01"]) is
	// meant to be COERCED by types.ParseValue below, not evaluated as
	// a bare string-literal expression -- ParseExpr(`"2026-08-01"`)
	// would succeed and return the Go string "2026-08-01" unchanged,
	// silently skipping the datetime coercion entirely. Found and
	// fixed 2026-08-15 in two passes: first broadened unconditionally
	// from the original TypeDynamic-only check to fix a real, separate
	// bug (datetime(...) literals in a datatable failing outright, see
	// below) — that broadening then caused exactly the quoted-string
	// regression just described, caught by TestDatatableDatetimeNotEpochZero
	// failing immediately. This function-call-shape check is the
	// actual fix: narrow enough to leave every quoted-string and bare-
	// numeric/bool case (already handled correctly by ParseValue,
	// unchanged below) alone, while still catching the real gap this
	// was meant to fix — a TypeDatetime column given a real, standard,
	// documented KQL literal that isn't bare text at all. Confirmed
	// directly against Microsoft's own datatable-operator.md worked
	// example, which uses exactly this form
	// (datatable(Date:datetime, ...) [datetime(1910-06-11), ...]):
	// previously, any non-TypeDynamic column skipped straight to the
	// raw-string path below, handing types.ParseValue the literal,
	// still-wrapped text "datetime(2016-12-31T06:00)" -- not a valid
	// datetime string on its own -- instead of evaluating it first.
	// A string token in any of KQL's literal forms ('...', "...",
	// @'...', @"...", h'...'): unquote it with the expression parser's
	// own literal rules, then use it as is for a string column or
	// coerce it below for any other type.
	if isQuotedLiteral(raw) {
		if expr, err := parser.ParseExpr(raw); err == nil {
			if lit, ok := expr.(*parser.Literal); ok {
				if str, ok := lit.Value.(string); ok {
					if kt == types.TypeString {
						return str, nil
					}
					return types.ParseValue(str, kt)
				}
			}
		}
	}
	looksLikeQuotedString := len(raw) > 0 && (raw[0] == '"' || raw[0] == '\'')
	looksLikeFuncCall := strings.Contains(raw, "(")
	isCallToken := dataTableCallToken.MatchString(raw)
	if kt == types.TypeDynamic || (!looksLikeQuotedString && looksLikeFuncCall) {
		expr, perr := parser.ParseExpr(raw)
		if perr == nil {
			val, eerr := evalExpr(eng, expr, &types.Schema{}, types.Row{})
			if eerr == nil {
				return val, nil
			}
			// A token written as a call -- name(...) -- that does not
			// evaluate must fail here. Falling through to ParseValue
			// stored the call's own text: in a dynamic column,
			// pack_json("method","x") became the string
			// "pack_json(\"method\",\"x\")" with no error anywhere,
			// found 2026-12-12 when small models wrote Validations.Way
			// that way and every Way.method lookup came back empty.
			// JSON and bare words keep the fall-through below.
			if isCallToken {
				return nil, fmt.Errorf("%s is not a constant: %w (use a literal such as dynamic({...}))", raw, eerr)
			}
		} else if isCallToken {
			return nil, fmt.Errorf("%s is not a constant: %w", raw, perr)
		}
	}

	// Strip surrounding quotes for strings
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
		// Unescape
		raw = strings.ReplaceAll(raw, `\"`, `"`)
		raw = strings.ReplaceAll(raw, `\\`, `\`)
	}
	return types.ParseValue(raw, kt)
}

// applyParse extracts fields from a string column using pattern matching.
// Supports kind=simple (default), kind=relaxed, and kind=regex.
func (e *Engine) applyParse(input *types.Table, op *parser.ParseOp) (*types.Table, error) {
	return e.applyParseSource(input, op.Column, op.Kind, op.Flags, op.Patterns, false)
}

// applyParseSource runs applyParseCore on a column or, as ADX allows,
// on any expression: an expression source is evaluated into a
// temporary column, which is removed from the result.
func (e *Engine) applyParseSource(input *types.Table, source, kind, flags string, patterns []parser.ParseFragment, dropUnmatched bool) (*types.Table, error) {
	if input.Schema.ColumnIndex(source) >= 0 {
		return applyParseCore(input, source, kind, flags, patterns, dropUnmatched)
	}
	expr, err := parser.ParseExpr(source)
	if err != nil {
		return nil, fmt.Errorf("parse: column %q not found", source)
	}
	if ref, ok := expr.(*parser.ColumnRef); ok {
		if input.Schema.ColumnIndex(ref.Name) < 0 {
			return nil, fmt.Errorf("parse: column %q not found", ref.Name)
		}
		return applyParseCore(input, ref.Name, kind, flags, patterns, dropUnmatched)
	}
	const tmp = "__gokql_parse_source"
	n := len(input.Schema.Columns)
	cols := append(append([]types.Column(nil), input.Schema.Columns...), types.Column{Name: tmp, Type: types.TypeString})
	staged := types.NewTable(input.Name, types.Schema{Columns: cols})
	for _, row := range input.Rows {
		v, _, err := exprToString(e, expr, &input.Schema, row)
		if err != nil {
			return nil, err
		}
		r := make(types.Row, n+1)
		copy(r, row)
		r[n] = v
		staged.AddRow(r)
	}
	out, err := applyParseCore(staged, tmp, kind, flags, patterns, dropUnmatched)
	if err != nil {
		return nil, err
	}
	outCols := append(append([]types.Column(nil), out.Schema.Columns[:n]...), out.Schema.Columns[n+1:]...)
	res := types.NewTable(input.Name, types.Schema{Columns: outCols})
	for _, row := range out.Rows {
		r := make(types.Row, 0, len(row)-1)
		r = append(append(r, row[:n]...), row[n+1:]...)
		res.AddRow(r)
	}
	return res, nil
}

// applyParseWhere implements | parse-where — identical pattern-matching
// to applyParse, but ALWAYS drops a row whose Column value didn't match
// (dropUnmatched=true), for every kind, matching real ADX's own
// documented behavior ("Only successfully parsed strings will be in the
// output").
func (e *Engine) applyParseWhere(input *types.Table, op *parser.ParseWhereOp) (*types.Table, error) {
	return e.applyParseSource(input, op.Column, op.Kind, op.Flags, op.Patterns, true)
}

// applyParseCore is the shared implementation behind both applyParse and
// applyParseWhere — factored out so the two operators' matching logic
// can't silently drift apart; dropUnmatched is the only behavioral knob.
//
// kind=regex was substantially rewritten 2026-08-18 after finding it
// implemented the wrong matching model entirely: it previously expected
// a single, separately hand-written regex with NAMED capture groups
// ((?P<name>...)), which is not real KQL syntax at all. Real ADX's own
// parse-operator.md documents kind=regex as using the EXACT SAME
// fragment pattern syntax as kind=simple (`with * "str1" col1 "str2"
// col2:type ...`) — the only difference is that each literal fragment
// is interpreted AS a regex snippet (not escaped/literal), stitched
// together into one combined regex with POSITIONAL capture groups per
// field, verified against real ADX's own multiple worked examples
// (including one using @"..." verbatim strings directly inside a
// kind=regex pattern, and two demonstrating flags=U/flags=Ui/flags=s
// changing the DEFAULT greediness of untyped fields and wildcards from
// greedy to non-greedy — confirmed live against real ADX's own docs
// that the default, with no flags, is GREEDY, contradicting an
// abbreviated, unverifiable snippet elsewhere on the same page that
// claimed non-greedy `.*?`; the fully worked, checkable example was
// trusted over the ambiguous one, per this project's own established
// discipline).
//
// Column type annotations (col:long, col:date) are also now actually
// applied (real bug found and fixed in the same pass, affecting
// kind=simple/relaxed/regex alike): the parser previously read and
// discarded them entirely, so every extracted field became a plain
// string column regardless of its declared type. Fixed via
// types.ParseValue, the shared conversion helper already trusted
// elsewhere in this engine (e.g. datatable literal parsing) — a failed
// conversion yields null for that field, per real ADX's own documented
// "extended columns that didn't match the required types get the value
// null" contract, applied uniformly here rather than only in relaxed
// mode (this engine's own pre-existing, deliberate "follow relaxed
// semantics for both simple and relaxed, to avoid data loss" choice —
// see the git history for that decision — is left unchanged by this
// fix, since it wasn't part of what this pass was scoped to touch).
func applyParseCore(input *types.Table, column, kind, flags string, patterns []parser.ParseFragment, dropUnmatched bool) (*types.Table, error) {
	// Collect field names + declared type names, in pattern order,
	// skipping "*" (wildcard fragments never produce a column) — the
	// same extraction logic now works identically for every kind,
	// since kind=regex uses the same fragment format as simple/relaxed.
	var newCols []string
	var newTypeNames []string
	for _, frag := range patterns {
		if frag.Field != "" && frag.Field != "*" {
			newCols = append(newCols, frag.Field)
			newTypeNames = append(newTypeNames, frag.Type)
		}
	}

	var regex *regexp.Regexp
	var regexFieldGroupNames []string // kind=regex only: named group per field, in field order
	if kind == "regex" {
		var sb strings.Builder
		if flags != "" {
			// Go's RE2 inline-flag group syntax (?flags) accepts
			// exactly the same letters real ADX documents for this
			// parameter (i, m, s, U) with identical meanings, so no
			// translation is needed — verified this is genuinely the
			// same flag vocabulary, not assumed from the letters
			// merely looking similar.
			sb.WriteString("(?")
			sb.WriteString(flags)
			sb.WriteString(")")
		}
		fieldCounter := 0
		for _, frag := range patterns {
			switch {
			case frag.Literal != "":
				// Literal fragments are regex snippets in this mode,
				// inserted verbatim/uncompiled-as-literal — this is
				// the crux of what real kind=regex actually does.
				sb.WriteString(frag.Literal)
			case frag.Field == "*":
				sb.WriteString(".*")
			case frag.Field != "":
				// Every field gets a NAMED capture group regardless
				// of declared type — verified against the one fully-
				// worked real example available (see this function's
				// own doc comment above); type conversion happens
				// post-match, uniformly with simple/relaxed.
				//
				// Named, not positional (real bug found and fixed
				// 2026-08-18): a literal fragment is raw, user-
				// supplied regex text in this mode, and real ADX's
				// own "Regex mode" worked example itself writes
				// literal fragments containing their OWN unnamed
				// capture groups (e.g. `"(.*?)totalSlices="`) purely
				// as part of the user's own pattern, with no
				// intention of producing an output column from them.
				// Assigning capture groups to fields by raw
				// POSITIONAL index (match[1], match[2], ...) breaks
				// the moment any literal fragment contains its own
				// group, silently shifting every field after it out
				// of alignment — reproduced live against exactly that
				// real worked example before fixing (resourceName
				// captured far past its own boundary, swallowing
				// totalSlices' and sliceNumber's text too). Fixed by
				// giving each field its own uniquely-named group and
				// looking it up by name via re.SubexpNames() instead,
				// which is immune to however many extra (named or
				// unnamed) groups a literal fragment's own regex text
				// happens to introduce.
				groupName := fmt.Sprintf("gokqlfield%d", fieldCounter)
				regexFieldGroupNames = append(regexFieldGroupNames, groupName)
				sb.WriteString("(?P<")
				sb.WriteString(groupName)
				sb.WriteString(">")
				// Numeric character classes for long/int/real fields
				// — same reasoning and same fix as
				// buildSimpleRelaxedRegex's own numeric fields
				// (added 2026-08-18 here too, after finding the
				// identical ambiguity in kind=regex specifically):
				// a generic ".*" capture immediately followed by a
				// literal fragment that itself contains its own
				// non-greedy/optional groups (real ADX's own "Regex
				// mode" worked example does exactly this — its
				// literal fragment after sliceNumber is
				// ".*?(previous)?lockTime="  ) lets the field's own
				// greediness swallow past the intended boundary
				// entirely, since Go tries to satisfy the LEFTMOST
				// (the field's) greediness before ever giving ground
				// to a LATER non-greedy/optional group. Reproduced
				// live: sliceNumber's raw capture extended all the
				// way to just before the string's LAST "lockTime="
				// occurrence, and only *looked* like a clean null
				// because failed strconv conversion on that garbage
				// text produces the same visible null a correctly-
				// unmatched field would. A precise numeric character
				// class sidesteps the ambiguity entirely, the same
				// way it did for buildSimpleRelaxedRegex.
				switch strings.ToLower(frag.Type) {
				case "long", "int", "int64", "int32":
					sb.WriteString(`[-+]?\d+`)
				case "real", "double", "float":
					sb.WriteString(`[-+]?\d+(?:\.\d+)?`)
				default:
					sb.WriteString(".*")
				}
				sb.WriteString(")")
				fieldCounter++
			}
		}
		var err error
		regex, err = regexp.Compile(sb.String())
		if err != nil {
			return nil, fmt.Errorf("parse kind=regex: %w", err)
		}
	} else {
		var err error
		regex, err = buildSimpleRelaxedRegex(patterns, kind == "relaxed")
		if err != nil {
			return nil, fmt.Errorf("parse kind=%s: %w", kind, err)
		}
	}

	// Build output schema: input columns + new columns, each with its
	// own real declared type (not always string, per the fix above).
	outCols := make([]types.Column, len(input.Schema.Columns))
	copy(outCols, input.Schema.Columns)
	colTypes := make([]types.KQLType, len(newCols))
	for i, tn := range newTypeNames {
		kt := types.TypeString
		if tn != "" {
			if parsed, perr := types.ParseType(tn); perr == nil {
				kt = parsed
			}
		}
		colTypes[i] = kt
		outCols = append(outCols, types.Column{Name: newCols[i], Type: kt})
	}
	outSchema := types.Schema{Columns: outCols}
	output := types.NewTable(input.Name, outSchema)

	// Find source column index
	srcIdx := -1
	for i, col := range input.Schema.Columns {
		if col.Name == column {
			srcIdx = i
			break
		}
	}
	if srcIdx < 0 {
		return nil, fmt.Errorf("parse: column %q not found", column)
	}

	for _, row := range input.Rows {
		srcVal := ""
		if row[srcIdx] != nil {
			srcVal = fmt.Sprintf("%v", row[srcIdx])
		}

		var extracted []string
		if kind == "regex" {
			match := regex.FindStringSubmatch(srcVal)
			if match != nil {
				names := regex.SubexpNames()
				extracted = make([]string, 0, len(regexFieldGroupNames))
				for _, wantName := range regexFieldGroupNames {
					val := ""
					for gi, n := range names {
						if n == wantName && gi < len(match) {
							val = match[gi]
							break
						}
					}
					extracted = append(extracted, val)
				}
			}
		} else if match := regex.FindStringSubmatch(srcVal); match != nil {
			extracted = match[1:] // skip full match
		}

		if extracted == nil {
			if !dropUnmatched {
				// Real ADX's own docs: "The calculated columns return
				// null values for unsuccessfully parsed strings" —
				// applies to every kind for the plain parse operator
				// (parse-where always drops instead, dropUnmatched=true).
				outRow := make(types.Row, len(outCols))
				copy(outRow, row)
				// new columns remain nil
				output.AddRow(outRow)
			}
			continue
		}

		outRow := make(types.Row, len(outCols))
		copy(outRow, row)
		fieldIdx := 0
		failed := false
		for i, val := range extracted {
			if i < len(newCols) {
				var outVal types.Value
				if colTypes[i] == types.TypeString {
					outVal = val
				} else if converted, cerr := types.ParseValue(val, colTypes[i]); cerr == nil {
					outVal = converted
				} else {
					failed = true // relaxed: this column null
				}
				outRow[len(input.Schema.Columns)+fieldIdx] = outVal
				fieldIdx++
			}
		}
		if failed && !strings.EqualFold(kind, "relaxed") {
			// Outside relaxed mode a failed conversion fails the
			// whole match (the emulator): every new column null, or
			// the row dropped by parse-where.
			if dropUnmatched {
				continue
			}
			for i := len(input.Schema.Columns); i < len(outRow); i++ {
				outRow[i] = nil
			}
		}
		output.AddRow(outRow)
	}

	return output, nil
}

// parseSimpleMatch matches a string against alternating literal/field
// patterns.
//
// Rewritten 2026-08-18 as a real, pre-existing structural bug fix: the
// previous index-based-loop design only ever captured a field's value
// when that field was IMMEDIATELY followed by a LITERAL fragment. Any
// field followed directly by ANOTHER field fragment — overwhelmingly
// the common "typed field then a '*' wildcard then the next literal"
// idiom real ADX's own worked examples use throughout (e.g. `with *
// "resourceName=" resourceName ", totalSlices=" totalSlices: long *
// "sliceNumber=" ...`) — silently lost that field's value entirely,
// with no error, shifting every subsequent field-to-column assignment
// out of alignment. Reproduced live before rewriting: totalSlices came
// out empty, and every field after it was similarly misaligned or
// empty, against real ADX's own "Parse and extend results" worked
// example.
//
// This version instead scans FORWARD from each real field to find the
// next LITERAL fragment (skipping over any intervening "*" wildcard
// fragments, which don't carve out a separate skip-zone of their own
// when they sit directly between a field and its boundary-defining
// literal — the field's own capture subsumes them), and uses that
// literal's position in the remaining source text as the field's
// value boundary. A field with no further literal ahead of it at all
// captures the rest of the source string, the same as before.
// Verified against real ADX's own full 6-field "Parse and extend
// results" worked example end-to-end, not just this one previously-
// broken case in isolation.
// buildSimpleRelaxedRegex compiles patterns (kind=simple or kind=relaxed)
// into ONE combined regex, mirroring the same "stitch fragments into a
// single regex" strategy verified for kind=regex, but with rules
// appropriate to simple/relaxed's own documented semantics instead:
// literal fragments are escaped (regexp.QuoteMeta) since real ADX
// documents stringConstant here as "a regular string value" (exact
// text), not a regex snippet; "*" wildcards and untyped/string fields
// use non-greedy ".*?"; long/int/real fields use a type-appropriate
// numeric character class instead of a generic capture.
//
// Rewritten 2026-08-18, replacing an ad-hoc substring-scanning
// algorithm (parseSimpleMatch) that had two real, deep, pre-existing
// bugs (documented in git history: a "*" wildcard's skipped text
// getting mistakenly captured as a real field value, and a field
// followed directly by another field losing its value entirely) plus
// a third issue found while fixing those: even a corrected substring-
// scan approach still can't disambiguate "27" from "27, " when a
// generic, un-typed boundary sits between a numeric field and a
// following wildcard/literal — reproduced live: totalSlices captured
// "27, " (including the separator) instead of "27" under a first
// attempt at a fix using entirely generic non-greedy captures, which
// turned out to have the identical ambiguity problem even via a real
// regex engine's own non-greedy backtracking (traced by hand: RE2
// grows the FIRST non-greedy capture in a pattern before trying to
// grow a LATER one, so a generic ".*?" field immediately followed by
// a generic ".*?" wildcard will absorb the wildcard's rightful
// separator text into the field's own capture, every time). A
// type-appropriate character class for numeric fields is what
// actually resolves this, matching the one piece of ADX's own parse-
// operator docs this project could NOT otherwise reconcile with a
// fully worked example (the abbreviated, unverifiable "long was
// translated to \-\d+" snippet) — it turns out to describe genuine,
// necessary behavior after all, just not one this project could
// confirm from that snippet alone; it's confirmed here structurally,
// by the fact that no other design correctly resolves the ambiguity.
// buildSimpleRelaxedRegex compiles patterns (kind=simple or kind=relaxed)
// into ONE combined regex, mirroring the same "stitch fragments into a
// single regex" strategy verified for kind=regex, but with rules
// appropriate to simple/relaxed's own documented semantics instead:
// literal fragments are escaped (regexp.QuoteMeta) since real ADX
// documents stringConstant here as "a regular string value" (exact
// text), not a regex snippet; long/int/real fields use a type-
// appropriate numeric character class instead of a generic capture;
// every other generic capture (untyped/string fields, wildcards) is
// non-greedy EXCEPT the very last fragment in the whole pattern, which
// is greedy.
//
// That last-fragment exception is itself a real, reproduced fix
// (2026-08-18): a genuine tension exists between two real, reproduced
// bugs found while getting this right —
//   - non-greedy ".*?" resolves to EMPTY whenever nothing follows it
//     (no later literal to force it to expand), reproduced live:
//     `... "sliceNumber=" sliceNumber` with sliceNumber as the very
//     last fragment captured "" instead of "15";
//   - greedy ".*"/"(.*)" everywhere instead over-captures whenever the
//     literal that should bound it is short/common and appears more
//     than once later in the string, reproduced live: `"Error: " Code
//     " " *` against "Error: 404 Not Found" greedily matched Code
//     against the LAST space in the remainder ("404 Not") instead of
//     the first ("404"), since greedy backtracking finds the
//     rightmost position where the rest of the pattern can still
//     match.
//
// Non-greedy-except-the-final-fragment resolves both: every field or
// wildcard that has ANY fragment after it anywhere in the pattern
// stays non-greedy (correctly finds the FIRST/nearest boundary,
// matching real-world delimiter-bounded fields), and only the true
// tail of the whole pattern — which has no boundary to anchor
// against at all — is greedy, capturing the remainder as intended.
// Rewritten as a real, deep pre-existing bug fix; replaces an earlier
// substring-scanning algorithm (parseSimpleMatch, removed) that had
// two separate, reproduced bugs of its own (a "*" wildcard's skipped
// text getting mistakenly captured as a field value, and a field
// followed directly by another field losing its value entirely) —
// see this repository's git history for those.
//
// Type-appropriate numeric character classes for long/int/real were
// themselves a real finding: they turn out to be structurally
// necessary, not merely a documented nicety — no purely generic
// (non-)greedy-capture design can disambiguate "27" from "27, " when
// a numeric field sits directly before a wildcard/separator (traced by
// hand through RE2's own backtracking order to confirm this before
// concluding it, not assumed) — this happens to also reconcile the
// one piece of real ADX's own parse-operator docs this project could
// NOT otherwise verify (an abbreviated, unverifiable "long was
// translated to \-\d+" snippet, contradicted-looking against a
// separate, fully worked kind=regex example that used only generic
// captures) — it turns out to describe genuine, real behavior after
// all, just specific to simple/relaxed rather than regex mode.
//
// relaxed: a typed numeric field tries its strict form first and falls
// back to a generic capture, so a value that does not convert (later
// null) doesn't fail the whole match — "in relaxed mode, extended
// columns can be partially matched" (parse reference).
func buildSimpleRelaxedRegex(patterns []parser.ParseFragment, relaxed bool) (*regexp.Regexp, error) {
	var sb strings.Builder
	n := len(patterns)
	for i, frag := range patterns {
		isLast := i == n-1
		switch {
		case frag.Literal != "":
			sb.WriteString(regexp.QuoteMeta(frag.Literal))
		case frag.Field == "*":
			if isLast {
				sb.WriteString(".*")
			} else {
				sb.WriteString(".*?")
			}
		case frag.Field != "":
			switch strings.ToLower(frag.Type) {
			case "long", "int", "int64", "int32":
				if relaxed {
					sb.WriteString(`([-+]?\d+|.*?)`)
				} else {
					sb.WriteString(`([-+]?\d+)`)
				}
			case "real", "double", "float":
				if relaxed {
					sb.WriteString(`([-+]?\d+(?:\.\d+)?|.*?)`)
				} else {
					sb.WriteString(`([-+]?\d+(?:\.\d+)?)`)
				}
			default:
				// string (default), datetime/date, timespan, guid,
				// bool, dynamic: too varied to usefully constrain via
				// a character class, so captured generically and left
				// to post-match type conversion (applyParseCore) to
				// enforce strictness / null-on-failure, exactly as
				// already established for kind=regex.
				if isLast {
					sb.WriteString("(.*)")
				} else {
					sb.WriteString("(.*?)")
				}
			}
		}
	}
	return regexp.Compile(sb.String())
}

// applyAs implements | as Name -- verified against real ADX docs
// (as-operator.md) before scoping this deliberately narrower than the
// full real-ADX behavior. Binds op.Name to the CURRENT pipeline's
// intermediate result (the table as it stands at this point in the
// pipeline, a pass-through -- as doesn't itself filter, add, or remove
// any rows or columns), registered into e.letContext.Tables exactly
// like a `let Name = (...)` tabular binding would be -- source
// resolution (executeQueryRaw's own "check let context first" step)
// doesn't distinguish how a name got into that map, so a later
// subquery within the SAME query (a join's right side, a union
// source) that references Name by name resolves to this table,
// matching real ADX's own stated purpose ("allows the query to
// reference the value of the tabular expression multiple times").
//
// Deliberately NOT supported, verified as genuinely out of scope
// rather than merely unimplemented:
//   - Cross-statement (semicolon-separated) reference: this engine's
//     CompoundStatement shape is "a list of let bindings then one
//     final statement", not a general list of arbitrary top-level
//     statements, so there's no LATER top-level statement for a name
//     bound mid-pipeline to ever be visible to in the first place.
//   - Real ADX's own withsource=/source_/$table column-naming
//     integration for union/find/search -- a separate, additive piece
//     of real ADX's own `as` behavior that would need wiring through
//     each of those three operators' own already-built machinery.
//
// e.letContext is created lazily here if nil (the common case: a
// one-shot query using `as` with no `let` statements at all) --
// executeQuery's own save/restore wrapper (engine.go) exists
// specifically so this lazy creation can't leak into a later,
// unrelated query run against the same long-lived Engine instance.
func (e *Engine) applyAs(input *types.Table, op *parser.AsOp) (*types.Table, error) {
	if e.letContext == nil {
		e.setLetContext(&LetContext{
			Scalars:     make(map[string]types.Value),
			ScalarTypes: make(map[string]types.KQLType),
			Functions:   make(map[string]*parser.FunctionDef),
			Tables:      make(map[string]*types.Table),
		})
	}
	// The result carries the name, which union withsource reports.
	named := &types.Table{Name: op.Name, Schema: input.Schema, Rows: input.Rows}
	e.letContext.Tables[op.Name] = named
	return named, nil
}

// applyGetSchema returns a table describing the schema of the input.
func (e *Engine) applyGetSchema(input *types.Table) (*types.Table, error) {
	outSchema := types.Schema{
		Columns: []types.Column{
			{Name: "ColumnName", Type: types.TypeString},
			{Name: "ColumnOrdinal", Type: types.TypeInt},
			{Name: "DataType", Type: types.TypeString},
			{Name: "ColumnType", Type: types.TypeString},
		},
	}
	output := types.NewTable(input.Name, outSchema)

	// _TimeReceived (see timereceived.go) is unconditionally excluded
	// here, not filtered afterward by executeQuery's own
	// hideTimeReceivedUnlessExplicit wrapper -- that wrapper strips a
	// matching COLUMN from a result, but getschema's own output has no
	// column literally named _TimeReceived at all; the name instead
	// appears as a ColumnName VALUE within one of getschema's own rows.
	// Real Log Analytics/ADX's own documented rule ("won't show in the
	// schema view") applies unconditionally here too -- getschema has
	// no operand to "explicitly reference" a specific column's schema
	// row with in the first place, unlike where/project/summarize.
	//
	// Known, stated limitation, not silently glossed over: this hides
	// _TimeReceived from getschema even in the unusual case where an
	// EARLIER stage already explicitly projected it in
	// (T | project _TimeReceived | getschema would still hide it here,
	// even though the actual row DATA from that same pipeline would
	// correctly show it, per hideTimeReceivedUnlessExplicit). Distinguishing
	// "this is the source table's own default _TimeReceived" from
	// "this is a deliberately carried-through _TimeReceived from an
	// explicit project earlier in the pipeline" would need input's
	// schema to carry that provenance, which it doesn't today.
	// Deferred -- functionality first, this exact edge case is rare in
	// practice.
	ordinal := int32(0)
	for _, col := range input.Schema.Columns {
		if col.Name == timeReceivedColumnName {
			continue
		}
		output.AddRow(types.Row{col.Name, ordinal, col.Type.DotNetTypeName(), col.Type.String()})
		ordinal++
	}

	return output, nil
}

func hasPostAggregation(op *parser.SummarizeOp) bool {
	for _, a := range op.Aggregations {
		if a.Function == parser.PostAggregation {
			return true
		}
	}
	return false
}

// applySummarizePost runs a summarize whose items include scalar
// expressions over aggregates: the inner aggregates are computed as
// hidden columns, each expression is evaluated per group over them,
// and the result keeps the written order (group-by columns, then the
// items) without the hidden columns.
func (e *Engine) applySummarizePost(input *types.Table, op *parser.SummarizeOp) (*types.Table, error) {
	base := &parser.SummarizeOp{ByExprs: op.ByExprs}
	for _, a := range op.Aggregations {
		if a.Function == parser.PostAggregation {
			base.Aggregations = append(base.Aggregations, a.Inner...)
		} else {
			base.Aggregations = append(base.Aggregations, a)
		}
	}
	inner, err := e.applySummarize(input, base)
	if err != nil {
		return nil, err
	}
	nBy := len(op.ByExprs)
	// Columns of a plain item, in inner's order after the group-by
	// columns (percentiles() and arg_max(*, ...) expand to several).
	var schema types.Schema
	schema.Columns = append(schema.Columns, inner.Schema.Columns[:nBy]...)
	type part struct {
		cols []int       // inner columns copied as they are
		post parser.Expr // or one evaluated column
	}
	var parts []part
	used := map[string]bool{}
	for _, c := range schema.Columns {
		used[c.Name] = true
	}
	namer := newColumnNamer(&inner.Schema)
	pos := nBy
	for _, a := range op.Aggregations {
		if a.Function == parser.PostAggregation {
			pos += len(a.Inner)
			name := a.Name
			if name == "" {
				name = namer.next()
			}
			name = parser.UniqueName(name, func(n string) bool { return used[n] })
			used[name] = true
			schema.Columns = append(schema.Columns, types.Column{Name: name, Type: inferExprType(e, a.Post, &inner.Schema)})
			parts = append(parts, part{post: a.Post})
			continue
		}
		// A plain item: the inner columns up to the next item's.
		var cols []int
		for pos < len(inner.Schema.Columns) && !strings.HasPrefix(inner.Schema.Columns[pos].Name, "\x00agg:") {
			cols = append(cols, pos)
			schema.Columns = append(schema.Columns, inner.Schema.Columns[pos])
			used[inner.Schema.Columns[pos].Name] = true
			pos++
			if !aggregationExpands(a) {
				break
			}
		}
		parts = append(parts, part{cols: cols})
	}
	out := types.NewTable(inner.Name, schema)
	for _, row := range inner.Rows {
		nr := make(types.Row, 0, len(schema.Columns))
		nr = append(nr, row[:nBy]...)
		for _, p := range parts {
			if p.post == nil {
				for _, c := range p.cols {
					nr = append(nr, row[c])
				}
				continue
			}
			v, err := evalExpr(e, p.post, &inner.Schema, row)
			if err != nil {
				return nil, fmt.Errorf("summarize: %w", err)
			}
			nr = append(nr, v)
		}
		out.AddRow(nr)
	}
	return out, nil
}

// aggregationExpands reports whether an aggregation can produce more
// than one output column (percentiles, arg_max/arg_min with several or
// * outputs).
func aggregationExpands(a parser.Aggregation) bool {
	switch a.Function {
	case "percentiles", "percentilesw", "arg_max", "arg_min", "take_any", "take_anyif":
		return true
	}
	return false
}

// emptyAggregateValue is an aggregate's value over no rows, per the
// summarize reference ("Default values of aggregations"): 0 for the
// count, distinct-count, sum, stdev and variance families, NaN for
// avg, empty arrays and bags for make_*, null for everything else.
func emptyAggregateValue(fn string, t types.KQLType) types.Value {
	switch fn {
	case "count", "countif", "dcount", "dcountif", "count_distinct", "count_distinctif":
		return int64(0)
	case "sum", "sumif", "stdev", "stdevif", "stdevp", "variance", "varianceif", "variancep", "variancepif":
		switch t {
		case types.TypeReal:
			return float64(0)
		case types.TypeInt:
			return int32(0)
		case types.TypeDecimal:
			return types.Decimal{}
		case types.TypeTimespan, types.TypeLong:
			return int64(0)
		}
		return int64(0)
	case "avg", "avgif":
		return math.NaN()
	case "make_set", "make_set_if", "make_list", "make_list_if", "make_list_with_nulls":
		return "[]"
	case "make_bag", "make_bag_if":
		return "{}"
	}
	return nil
}

// naturalCompare orders strings with embedded numbers by value:
// a2 < a10.
func naturalCompare(a, b string) int {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		ca, cb := a[i], b[j]
		if ca >= '0' && ca <= '9' && cb >= '0' && cb <= '9' {
			si := i
			for i < len(a) && a[i] >= '0' && a[i] <= '9' {
				i++
			}
			sj := j
			for j < len(b) && b[j] >= '0' && b[j] <= '9' {
				j++
			}
			na := strings.TrimLeft(a[si:i], "0")
			nb := strings.TrimLeft(b[sj:j], "0")
			if len(na) != len(nb) {
				if len(na) < len(nb) {
					return -1
				}
				return 1
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
			continue
		}
		if ca != cb {
			if ca < cb {
				return -1
			}
			return 1
		}
		i++
		j++
	}
	switch {
	case len(a)-i < len(b)-j:
		return -1
	case len(a)-i > len(b)-j:
		return 1
	}
	return 0
}

func hasColumnExact(s *types.Schema, name string) bool {
	for _, c := range s.Columns {
		if c.Name == name {
			return true
		}
	}
	return false
}

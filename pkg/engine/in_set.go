package engine

import (
	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

// precomputeInSets returns pred with each case-sensitive `x in (...)`
// whose values are known before the rows are read replaced by a copy
// carrying those values as a set, so a where clause looks each row up
// once instead of re-evaluating and re-formatting every value for every
// row. Two forms qualify: a list of plain literals, and a let-bound
// table (its first column, as the value-by-value path reads it). The
// AST is copied, never changed in place: stored functions share theirs.
// Anything else (in~, dynamic arrays, scalar lets, expressions in the
// list) is left as it was and evaluated value by value.
func precomputeInSets(eng *Engine, pred parser.Expr, schema *types.Schema) parser.Expr {
	switch x := pred.(type) {
	case *parser.BinaryExpr:
		l, r := precomputeInSets(eng, x.Left, schema), precomputeInSets(eng, x.Right, schema)
		if l == x.Left && r == x.Right {
			return x
		}
		c := *x
		c.Left, c.Right = l, r
		return &c
	case *parser.UnaryExpr:
		in := precomputeInSets(eng, x.Expr, schema)
		if in == x.Expr {
			return x
		}
		c := *x
		c.Expr = in
		return &c
	case *parser.InExpr:
		if x.CaseInsensitive || x.Set != nil || x.SubqueryText != "" {
			return x
		}
		set := map[string]struct{}{}
		if x.TableRef != "" {
			if len(x.Values) > 0 {
				return x
			}
			tbl, ok := eng.lets().LookupTable(x.TableRef)
			if !ok {
				return x // a scalar let: evaluated value by value
			}
			for _, row := range tbl.Rows {
				if len(row) > 0 {
					set[fmtV(row[0])] = struct{}{}
				}
			}
		} else {
			if len(x.Values) == 0 {
				return x
			}
			for _, v := range x.Values {
				lit, ok := v.(*parser.Literal)
				if !ok || inferExprType(eng, v, schema) == types.TypeDynamic {
					return x
				}
				val, err := evalExpr(eng, lit, schema, nil)
				if err != nil {
					return x
				}
				set[fmtV(val)] = struct{}{}
			}
		}
		c := *x
		c.Set = set
		return &c
	}
	return pred
}

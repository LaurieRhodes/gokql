package engine

// column_encoding.go — column encoding policies, as ADX's
// `.alter column T.C policy encoding type='Vector16'`.
//
// The one encoding type with an effect is Vector16: new data written
// into the column (ingest, .set-or-append, .append, .set-or-replace,
// .embed-into) stores numeric arrays in the 16-bit kql.vec16 form
// (bfloat16, as ADX's Vector16), half the bytes of the default compact
// form to read and decode in a similarity search. Values that are not
// numeric arrays are stored unchanged. type='Null' returns the column
// to the default for later writes.
//
// One deliberate difference from ADX: maintenance never changes a
// stored value. ADX re-encodes extents as it merges them, invisibly,
// since a Vector16 column still reads back as numbers; in gokql the
// stored form is visible, and .compact, .merge and .delete records
// copy every row exactly as stored. Rows written before the policy keep
// their form until .compact table T with (vectors=vector16) converts
// them, explicitly: the conversion is lossy and cannot be undone.
//
// Policies are rows in the reserved _ColumnEncodings table, latest per
// table and column winning, like _UpdatePolicies.

import (
	"fmt"
	"strings"
	"time"

	"github.com/LaurieRhodes/gokql/pkg/catalog"
	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

const columnEncodingsTableName = "_ColumnEncodings"

func columnEncodingsSchema() types.Schema {
	return types.Schema{Columns: []types.Column{
		{Name: "Table", Type: types.TypeString},
		{Name: "Column", Type: types.TypeString},
		{Name: "Type", Type: types.TypeString}, // "Vector16"; "" once reset
		{Name: "CreatedAt", Type: types.TypeDatetime},
	}}
}

// columnEncodings returns table -> column -> encoding type for every
// column with a policy in effect.
func (e *Engine) columnEncodings() (map[string]map[string]string, error) {
	if e.Catalog.GetTable(columnEncodingsTableName) == nil {
		return nil, nil
	}
	all, err := e.executeQuery(&parser.Query{Source: columnEncodingsTableName})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", columnEncodingsTableName, err)
	}
	ti, ci, yi, ai := all.Schema.ColumnIndex("Table"), all.Schema.ColumnIndex("Column"),
		all.Schema.ColumnIndex("Type"), all.Schema.ColumnIndex("CreatedAt")
	type latest struct {
		at  int64
		typ string
	}
	by := map[[2]string]latest{}
	for _, r := range all.Rows {
		k := [2]string{fmt.Sprintf("%v", r[ti]), fmt.Sprintf("%v", r[ci])}
		at, _ := r[ai].(int64)
		if l, ok := by[k]; !ok || at >= l.at {
			typ, _ := r[yi].(string)
			by[k] = latest{at, typ}
		}
	}
	out := map[string]map[string]string{}
	for k, l := range by {
		if l.typ == "" {
			continue
		}
		if out[k[0]] == nil {
			out[k[0]] = map[string]string{}
		}
		out[k[0]][k[1]] = l.typ
	}
	return out, nil
}

func (e *Engine) applyEncodingPolicyCmd(cmd *parser.EncodingPolicyCmd) (*types.Table, error) {
	def := e.Catalog.GetTable(cmd.Table)
	if def == nil {
		return nil, fmt.Errorf("table %q not found", cmd.Table)
	}
	if cmd.Column != "" {
		ci := def.Schema.ColumnIndex(cmd.Column)
		if ci < 0 {
			return nil, fmt.Errorf("column %q not found in table %q", cmd.Column, cmd.Table)
		}
		if cmd.Action == "alter" && strings.EqualFold(cmd.Type, "Vector16") && def.Schema.Columns[ci].Type != types.TypeDynamic {
			return nil, fmt.Errorf(".alter column %s.%s policy encoding: Vector16 applies to dynamic columns; %s is %s",
				cmd.Table, cmd.Column, cmd.Column, def.Schema.Columns[ci].Type)
		}
	}
	if cmd.Action == "show" {
		all, err := e.columnEncodings()
		if err != nil {
			return nil, err
		}
		out := types.NewTable("", types.Schema{Columns: []types.Column{
			{Name: "PolicyName", Type: types.TypeString},
			{Name: "EntityName", Type: types.TypeString},
			{Name: "Policy", Type: types.TypeString},
		}})
		for _, col := range def.Schema.Columns {
			if cmd.Column != "" && col.Name != cmd.Column {
				continue
			}
			policy := "null"
			if t, ok := all[cmd.Table][col.Name]; ok {
				policy = fmt.Sprintf(`{"EncodingPolicyType":%q}`, t)
			}
			if cmd.Column == "" && policy == "null" {
				continue
			}
			out.AddRow(types.Row{"EncodingPolicy", cmd.Table + "." + col.Name, policy})
		}
		return out, nil
	}
	var typ string
	switch strings.ToLower(cmd.Type) {
	case "vector16":
		typ = "Vector16"
	case "null":
		typ = ""
	default:
		return nil, fmt.Errorf(".alter column %s.%s policy encoding: type %q is not supported; gokql supports 'Vector16' and 'Null'",
			cmd.Table, cmd.Column, cmd.Type)
	}
	if e.Catalog.GetTable(columnEncodingsTableName) == nil {
		if err := e.Catalog.CreateTable(columnEncodingsTableName, columnEncodingsSchema()); err != nil {
			return nil, err
		}
		if err := e.persistDiscoverySchema(columnEncodingsTableName, columnEncodingsSchema()); err != nil {
			return nil, err
		}
	}
	row := types.Row{cmd.Table, cmd.Column, typ, time.Now().UTC().UnixNano()}
	if _, err := e.flushBatch(columnEncodingsTableName, e.Catalog.GetTable(columnEncodingsTableName), []types.Row{row}); err != nil {
		return nil, err
	}
	return okResult("OK"), nil
}

// applyColumnEncodings returns data with its Vector16 columns'
// numeric arrays re-encoded, copying only the rows it changes; data
// itself is not modified. Reserved tables are never encoded.
func (e *Engine) applyColumnEncodings(data *types.Table) (*types.Table, error) {
	if strings.HasPrefix(data.Name, "_") || e.Catalog.GetTable(columnEncodingsTableName) == nil {
		return data, nil
	}
	all, err := e.columnEncodings()
	if err != nil {
		return nil, err
	}
	var cols []int
	for name, typ := range all[data.Name] {
		if typ != "Vector16" {
			continue
		}
		if ci := data.Schema.ColumnIndex(name); ci >= 0 && data.Schema.Columns[ci].Type == types.TypeDynamic {
			cols = append(cols, ci)
		}
	}
	if len(cols) == 0 {
		return data, nil
	}
	out := &types.Table{Name: data.Name, Schema: data.Schema, Rows: make([]types.Row, len(data.Rows))}
	for ri, row := range data.Rows {
		out.Rows[ri] = row
		var copied types.Row
		for _, ci := range cols {
			if ci >= len(row) || row[ci] == nil {
				continue
			}
			if s, ok := row[ci].(string); ok && strings.HasPrefix(s, vector16Prefix) {
				continue
			}
			v, ok := parseFloatArray(row[ci])
			if !ok || len(v) == 0 {
				continue // not a numeric array: stored unchanged
			}
			enc, err := encodeVector16(v)
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", data.Schema.Columns[ci].Name, err)
			}
			if copied == nil {
				copied = append(types.Row(nil), row...)
				out.Rows[ri] = copied
			}
			copied[ci] = enc
		}
	}
	return out, nil
}

// encodeStoredRows applies tableName's Vector16 policies to rows
// already stored (.compact with vectors=vector16), returning the new
// rows and the columns that have the policy. An error if none has.
func (e *Engine) encodeStoredRows(tableName string, tableDef *catalog.Table, rows []types.Row) ([]types.Row, []string, error) {
	all, err := e.columnEncodings()
	if err != nil {
		return nil, nil, err
	}
	var cols []string
	for _, c := range tableDef.Schema.Columns {
		if all[tableName][c.Name] == "Vector16" {
			cols = append(cols, c.Name)
		}
	}
	if len(cols) == 0 {
		return nil, nil, fmt.Errorf("no column of %s has encoding policy Vector16 (.alter column %s.C policy encoding type='Vector16')",
			tableName, tableName)
	}
	out, err := e.applyColumnEncodings(&types.Table{Name: tableName, Schema: tableDef.Schema, Rows: rows})
	if err != nil {
		return nil, nil, err
	}
	return out.Rows, cols, nil
}

package parser

import (
	"fmt"
	"strings"
)

// EncodingPolicyCmd: .alter column T.C policy encoding type='Vector16'
// and .show column T.C policy encoding / .show table T policy encoding,
// as ADX's column encoding policy. Type is the encoding type as given.
type EncodingPolicyCmd struct {
	Action string // "alter" or "show"
	Table  string
	Column string // "" for .show table T policy encoding
	Type   string
}

func (*EncodingPolicyCmd) statementNode() {}

// parseEncodingPolicyCommand recognises the column encoding policy
// commands.
func parseEncodingPolicyCommand(input string) (Statement, bool, error) {
	lower := keywordFold(input)
	var action, rest string
	switch {
	case strings.HasPrefix(lower, ".alter column "):
		action, rest = "alter", input[len(".alter column "):]
	case strings.HasPrefix(lower, ".show column "):
		action, rest = "show", input[len(".show column "):]
	case strings.HasPrefix(lower, ".show table "):
		r := input[len(".show table "):]
		i := findKeyword(" "+r, " policy encoding")
		if i < 0 {
			return nil, false, nil
		}
		table := unquoteIdent(strings.TrimSpace(r[:max(i-1, 0)]))
		if table == "" || strings.ContainsAny(table, " \t") || strings.TrimSpace(r[i-1+len(" policy encoding"):]) != "" {
			return nil, true, fmt.Errorf(".show table: expected .show table T policy encoding")
		}
		return &EncodingPolicyCmd{Action: "show", Table: table}, true, nil
	default:
		return nil, false, nil
	}
	i := findKeyword(" "+rest, " policy encoding")
	if i < 0 {
		return nil, false, nil
	}
	target := strings.TrimSpace(rest[:max(i-1, 0)])
	dot := strings.LastIndex(target, ".")
	if dot <= 0 || dot == len(target)-1 {
		return nil, true, fmt.Errorf(".%s column: expected TableName.ColumnName before policy encoding", action)
	}
	cmd := &EncodingPolicyCmd{Action: action, Table: unquoteIdent(target[:dot]), Column: unquoteIdent(target[dot+1:])}
	value := strings.TrimSpace(rest[i-1+len(" policy encoding"):])
	if action == "show" {
		if value != "" {
			return nil, true, fmt.Errorf(".show column %s.%s policy encoding: unexpected %q", cmd.Table, cmd.Column, value)
		}
		return cmd, true, nil
	}
	lv := strings.ToLower(value)
	if !strings.HasPrefix(lv, "type") {
		return nil, true, fmt.Errorf(".alter column %s.%s policy encoding: expected type='Vector16' (or type='Null')", cmd.Table, cmd.Column)
	}
	v := strings.TrimSpace(value[len("type"):])
	if !strings.HasPrefix(v, "=") {
		return nil, true, fmt.Errorf(".alter column %s.%s policy encoding: expected type='...'", cmd.Table, cmd.Column)
	}
	v = strings.TrimSpace(v[1:])
	x, err := ParseExpr(v)
	lit, ok := x.(*Literal)
	s, isStr := "", false
	if ok && err == nil {
		s, isStr = lit.Value.(string)
	}
	if !isStr {
		return nil, true, fmt.Errorf(".alter column %s.%s policy encoding: the type must be a string literal, e.g. type='Vector16'", cmd.Table, cmd.Column)
	}
	cmd.Type = s
	return cmd, true, nil
}

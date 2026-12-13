package main

// json_request.go — structured requests on piped stdin.
//
// Pipe mode reads a KQL script from stdin. When the whole input is
// instead a JSON request -- {"csl": "..."} or an array of such objects
// -- each command runs in order and the reply is one JSON document:
// an object for an object request, an array for an array request.
// The check is strict so no KQL script is mistaken for a request: the
// input must parse completely as JSON, and every element must be an
// object with a non-empty string "csl". ['My Table'] | take 1 fails the
// parse and ["T"] has no csl objects, so both still run as KQL.
//
// Each reply carries ok, error, elapsedMs and the result tables with
// typed columns and rows keyed by column name (the same value encoding
// as -mode json). rowsAppended totals any RowsAppended column, so a
// writer can check that every row it sent was stored. A failed command
// does not stop the commands after it; the exit status is 1 if any
// failed. Used by the gokql MCP tool, which passes the command as a
// JSON string and so needs no shell quoting.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/LaurieRhodes/gokql/pkg/parser"
	"github.com/LaurieRhodes/gokql/pkg/types"
)

type jsonRequest struct {
	ID  json.RawMessage `json:"id,omitempty"`
	Csl string          `json:"csl"`
}

// parseJSONRequests reports whether data is a JSON request and, if so,
// returns its commands and whether it was a single object.
func parseJSONRequests(data []byte) (reqs []jsonRequest, single bool, ok bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') || !json.Valid(trimmed) {
		return nil, false, false
	}
	var raws []json.RawMessage
	if trimmed[0] == '{' {
		single = true
		raws = []json.RawMessage{trimmed}
	} else if err := json.Unmarshal(trimmed, &raws); err != nil || len(raws) == 0 {
		return nil, false, false
	}
	for _, raw := range raws {
		var probe map[string]json.RawMessage
		if json.Unmarshal(raw, &probe) != nil {
			return nil, false, false
		}
		if _, has := probe["csl"]; !has {
			return nil, false, false
		}
		var r jsonRequest
		if json.Unmarshal(raw, &r) != nil || strings.TrimSpace(r.Csl) == "" {
			return nil, false, false
		}
		reqs = append(reqs, r)
	}
	return reqs, single, true
}

// runJSONRequests executes the requests, writes the reply to w and
// reports whether every command succeeded.
func (st *replState) runJSONRequests(reqs []jsonRequest, single bool, w io.Writer) bool {
	var b bytes.Buffer
	allOK := true
	if !single {
		b.WriteString("[\n")
	}
	for i, r := range reqs {
		if i > 0 {
			b.WriteString(",\n")
		}
		if !st.appendJSONReply(&b, r) {
			allOK = false
		}
	}
	if !single {
		b.WriteString("\n]")
	}
	b.WriteByte('\n')
	_, _ = w.Write(b.Bytes())
	return allOK
}

func (st *replState) appendJSONReply(b *bytes.Buffer, r jsonRequest) bool {
	start := time.Now()
	var results []*types.Table
	stmt, err := parser.Parse(r.Csl)
	if err != nil {
		err = fmt.Errorf("parse: %w", err)
	} else {
		results, err = st.eng.ExecuteAll(stmt)
	}
	b.WriteByte('{')
	if len(r.ID) > 0 {
		b.WriteString(`"id":`)
		b.Write(r.ID)
		b.WriteByte(',')
	}
	b.WriteString(`"ok":`)
	b.WriteString(strconv.FormatBool(err == nil))
	if err != nil {
		b.WriteString(`,"error":`)
		appendJSONString(b, err.Error())
	}
	b.WriteString(`,"elapsedMs":`)
	b.WriteString(strconv.FormatFloat(float64(time.Since(start).Microseconds())/1000, 'f', 1, 64))
	if err == nil {
		appended, hasAppended := int64(0), false
		b.WriteString(`,"tables":[`)
		for ti, t := range results {
			if ti > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"name":`)
			appendJSONString(b, t.Name)
			b.WriteString(`,"columns":[`)
			for ci, c := range t.Schema.Columns {
				if ci > 0 {
					b.WriteByte(',')
				}
				b.WriteString(`{"name":`)
				appendJSONString(b, c.Name)
				b.WriteString(`,"type":`)
				appendJSONString(b, c.Type.String())
				b.WriteByte('}')
			}
			b.WriteString(`],"rowCount":`)
			b.WriteString(strconv.Itoa(len(t.Rows)))
			b.WriteString(`,"rows":[`)
			for ri, row := range t.Rows {
				if ri > 0 {
					b.WriteByte(',')
				}
				appendJSONRow(b, t.Schema.Columns, row)
			}
			b.WriteString(`]}`)
			if idx := t.Schema.ColumnIndex("RowsAppended"); idx >= 0 {
				for _, row := range t.Rows {
					if idx < len(row) {
						appended += types.ToInt64(row[idx])
						hasAppended = true
					}
				}
			}
		}
		b.WriteByte(']')
		if hasAppended {
			b.WriteString(`,"rowsAppended":`)
			b.WriteString(strconv.FormatInt(appended, 10))
		}
	}
	b.WriteByte('}')
	return err == nil
}

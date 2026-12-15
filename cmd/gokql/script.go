package main

// script.go — splitting piped input and .read files into statements.
//
// A statement may span lines. A line continues the statement before it
// when that statement has an open bracket or ``` block, ends with "|",
// "<|", "," or ";" (let statements and batches; a trailing // comment
// does not count), or when the line itself starts with "|", "[", "(",
// ",", ")", "]" or "}", or with a word no statement can begin with
// (continuationWords: by, on, and, ...). A blank line, or any other
// line, ends it. A statement that starts with #crp lines
// (GQL, openCypher) runs to the next blank line.
// Whole-line // comments are dropped.

import "strings"

func scriptStatements(text string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimRight(raw, "\r")
		t := strings.TrimSpace(line)
		// #crp request properties (a GQL or openCypher query) hold the
		// statement open until a blank line
		crp := strings.HasPrefix(strings.TrimSpace(cur.String()), "#crp")
		open := cur.Len() > 0 && (crp && t != "" || statementOpen(cur.String()))
		if strings.HasPrefix(t, "//") && !open {
			continue
		}
		if t == "" {
			if !open {
				flush()
			} else {
				cur.WriteString("\n")
			}
			continue
		}
		if cur.Len() > 0 && (open || strings.IndexByte("|[(,)]}", t[0]) >= 0 || startsWithContinuationWord(t)) {
			cur.WriteString("\n")
			cur.WriteString(line)
			continue
		}
		flush()
		cur.WriteString(line)
	}
	flush()
	return out
}

// statementOpen reports whether s cannot end here: an unclosed bracket,
// string or ``` block, or a trailing |, <|, , or ;.
func statementOpen(s string) bool {
	depth := 0
	inFence := false
	var last byte // last character outside comments and whitespace
	for i := 0; i < len(s); i++ {
		if strings.HasPrefix(s[i:], "```") {
			inFence = !inFence
			i += 2
			continue
		}
		if inFence {
			continue
		}
		switch c := s[i]; c {
		case '"', '\'':
			j := i + 1
			for j < len(s) && s[j] != c {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(s) {
				return true
			}
			i = j
			last = c
		case '/':
			if i+1 < len(s) && s[i+1] == '/' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
			last = c
		case '(', '[', '{':
			depth++
			last = c
		case ')', ']', '}':
			depth--
			last = c
		case ' ', '\t', '\n', '\r':
		default:
			last = c
		}
	}
	if depth > 0 || inFence {
		return true
	}
	return last == '|' || last == ',' || last == ';'
}

// continuationWords are KQL words that continue an operator and can
// never begin a statement: summarize ... by, join ... on, a predicate
// split before and/or, order by ... asc, range ... from/to/step, a
// join's kind= or hint.* on a line of its own.
var continuationWords = map[string]bool{
	"by": true, "on": true, "and": true, "or": true, "with": true,
	"asc": true, "desc": true, "nulls": true, "from": true, "to": true,
	"step": true, "kind": true, "hint": true,
}

// startsWithContinuationWord reports whether line (trimmed) begins with
// one of continuationWords as a whole word.
func startsWithContinuationWord(line string) bool {
	i := 0
	for i < len(line) && (line[i] >= 'a' && line[i] <= 'z' || line[i] >= 'A' && line[i] <= 'Z' || line[i] == '_') {
		i++
	}
	if i == 0 || !continuationWords[strings.ToLower(line[:i])] {
		return false
	}
	if i == len(line) {
		return true
	}
	switch line[i] {
	case ' ', '\t', '=', '(', '.':
		return true
	}
	return false
}

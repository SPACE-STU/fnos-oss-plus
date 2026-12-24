package s3

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strconv"
	"strings"
)

type selectCSVInput struct {
	FileHeaderInfo             string `xml:"FileHeaderInfo"`
	FieldDelimiter             string `xml:"FieldDelimiter"`
	RecordDelimiter            string `xml:"RecordDelimiter"`
	QuoteCharacter             string `xml:"QuoteCharacter"`
	QuoteEscapeCharacter       string `xml:"QuoteEscapeCharacter"`
	AllowQuotedRecordDelimiter bool   `xml:"AllowQuotedRecordDelimiter"`
}

type selectJSONInput struct {
	Type string `xml:"Type"`
}

type selectCSVOutput struct {
	FieldDelimiter       string `xml:"FieldDelimiter"`
	RecordDelimiter      string `xml:"RecordDelimiter"`
	QuoteCharacter       string `xml:"QuoteCharacter"`
	QuoteEscapeCharacter string `xml:"QuoteEscapeCharacter"`
	QuoteFields          string `xml:"QuoteFields"`
}

type selectJSONOutput struct {
	RecordDelimiter string `xml:"RecordDelimiter"`
}

type selectRequest struct {
	XMLName        xml.Name `xml:"SelectObjectContentRequest"`
	Expression     string   `xml:"Expression"`
	ExpressionType string   `xml:"ExpressionType"`
	Input          struct {
		CSV         *selectCSVInput  `xml:"CSV"`
		JSON        *selectJSONInput `xml:"JSON"`
		Compression string           `xml:"CompressionType"`
	} `xml:"InputSerialization"`
	Output struct {
		CSV  *selectCSVOutput  `xml:"CSV"`
		JSON *selectJSONOutput `xml:"JSON"`
	} `xml:"OutputSerialization"`
	ScanRange *struct {
		Start *int64 `xml:"Start"`
		End   *int64 `xml:"End"`
	} `xml:"ScanRange"`
}

// eventStreamMessage encodes one AWS event-stream message.
func eventStreamMessage(headers [][2]string, payload []byte) []byte {
	var hb bytes.Buffer
	for _, h := range headers {
		hb.WriteByte(byte(len(h[0])))
		hb.WriteString(h[0])
		hb.WriteByte(7) // string
		_ = binary.Write(&hb, binary.BigEndian, uint16(len(h[1])))
		hb.WriteString(h[1])
	}
	total := 12 + hb.Len() + len(payload) + 4
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(total))
	_ = binary.Write(&buf, binary.BigEndian, uint32(hb.Len()))
	prelude := crc32.ChecksumIEEE(buf.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, prelude)
	buf.Write(hb.Bytes())
	buf.Write(payload)
	sum := crc32.ChecksumIEEE(buf.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, sum)
	return buf.Bytes()
}

func writeSelectEvent(w io.Writer, eventType, contentType string, payload []byte) error {
	_, err := w.Write(eventStreamMessage([][2]string{
		{":message-type", "event"},
		{":event-type", eventType},
		{":content-type", contentType},
	}, payload))
	return err
}

func writeSelectErrorEvent(w io.Writer, code, message string) {
	_, _ = w.Write(eventStreamMessage([][2]string{
		{":message-type", "error"},
		{":error-code", code},
		{":error-message", message},
	}, nil))
}

// ------------------------------------------------------------------ SQL lexer

type sqlTokKind int

const (
	tokEOF sqlTokKind = iota
	tokIdent
	tokNumber
	tokString
	tokOp
	tokPunct
)

type sqlTok struct {
	kind sqlTokKind
	text string
}

func lexSQL(src string) ([]sqlTok, error) {
	var out []sqlTok
	i := 0
	for i < len(src) {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '-' && i+1 < len(src) && src[i+1] == '-' {
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '\'' {
			i++
			var sb strings.Builder
			for i < len(src) {
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						sb.WriteByte('\'')
						i += 2
						continue
					}
					i++
					break
				}
				sb.WriteByte(src[i])
				i++
			}
			out = append(out, sqlTok{tokString, sb.String()})
			continue
		}
		if c == '"' || c == '`' {
			quote := c
			i++
			start := i
			for i < len(src) && src[i] != quote {
				i++
			}
			if i >= len(src) {
				return nil, fmt.Errorf("unterminated quoted identifier")
			}
			out = append(out, sqlTok{tokIdent, src[start:i]})
			i++
			continue
		}
		if (c >= '0' && c <= '9') || (c == '.' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9') {
			start := i
			for i < len(src) && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
				i++
			}
			out = append(out, sqlTok{tokNumber, src[start:i]})
			continue
		}
		if isIdentStart(c) {
			start := i
			for i < len(src) && isIdentPart(src[i]) {
				i++
			}
			out = append(out, sqlTok{tokIdent, src[start:i]})
			continue
		}
		if strings.ContainsRune("=<>!+|", rune(c)) {
			if i+1 < len(src) && (src[i:i+2] == "<=" || src[i:i+2] == ">=" || src[i:i+2] == "<>" || src[i:i+2] == "!=") {
				out = append(out, sqlTok{tokOp, src[i : i+2]})
				i += 2
			} else {
				out = append(out, sqlTok{tokOp, string(c)})
				i++
			}
			continue
		}
		if strings.ContainsRune("(),.*", rune(c)) {
			out = append(out, sqlTok{tokPunct, string(c)})
			i++
			continue
		}
		return nil, fmt.Errorf("unexpected character %q in expression", c)
	}
	out = append(out, sqlTok{kind: tokEOF})
	return out, nil
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}
func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// ------------------------------------------------------------- expression AST

type sqlExpr interface {
	eval(row *selectRow, alias string, agg *aggState) (any, error)
	isAgg() bool
}

type litExpr struct{ v any }

func (e *litExpr) eval(*selectRow, string, *aggState) (any, error) { return e.v, nil }
func (e *litExpr) isAgg() bool                                     { return false }

type colExpr struct{ path []string }

func (e *colExpr) eval(row *selectRow, alias string, _ *aggState) (any, error) {
	parts := e.path
	if len(parts) > 1 && (strings.EqualFold(parts[0], alias) || strings.EqualFold(parts[0], "s3object") || strings.EqualFold(parts[0], "s")) {
		parts = parts[1:]
	}
	return row.get(parts)
}
func (e *colExpr) isAgg() bool { return false }

type unaryExpr struct {
	op string
	x  sqlExpr
}

func (e *unaryExpr) eval(row *selectRow, alias string, agg *aggState) (any, error) {
	v, err := e.x.eval(row, alias, agg)
	if err != nil {
		return nil, err
	}
	switch e.op {
	case "NOT":
		return !truthy(v), nil
	case "-":
		return -toNum(v), nil
	case "IS NULL":
		return v == nil, nil
	case "IS NOT NULL":
		return v != nil, nil
	}
	return nil, fmt.Errorf("unsupported unary operator")
}
func (e *unaryExpr) isAgg() bool { return e.x.isAgg() }

type binaryExpr struct {
	op    string
	left  sqlExpr
	right sqlExpr
}

func (e *binaryExpr) isAgg() bool { return e.left.isAgg() || e.right.isAgg() }

func (e *binaryExpr) eval(row *selectRow, alias string, agg *aggState) (any, error) {
	switch e.op {
	case "AND":
		l, err := e.left.eval(row, alias, agg)
		if err != nil {
			return nil, err
		}
		if !truthy(l) {
			return false, nil
		}
		r, err := e.right.eval(row, alias, agg)
		if err != nil {
			return nil, err
		}
		return truthy(r), nil
	case "OR":
		l, err := e.left.eval(row, alias, agg)
		if err != nil {
			return nil, err
		}
		if truthy(l) {
			return true, nil
		}
		r, err := e.right.eval(row, alias, agg)
		if err != nil {
			return nil, err
		}
		return truthy(r), nil
	}
	l, err := e.left.eval(row, alias, agg)
	if err != nil {
		return nil, err
	}
	r, err := e.right.eval(row, alias, agg)
	if err != nil {
		return nil, err
	}
	switch e.op {
	case "=", "!=", "<>", "<", "<=", ">", ">=":
		cmp, isNum := compareValues(l, r)
		switch e.op {
		case "=":
			return cmp == 0, nil
		case "!=", "<>":
			return cmp != 0, nil
		case "<":
			return cmp < 0, nil
		case "<=":
			return cmp <= 0, nil
		case ">":
			return cmp > 0, nil
		case ">=":
			return cmp >= 0, nil
		}
		_ = isNum
	case "LIKE":
		return likeMatch(fmt.Sprint(l), fmt.Sprint(r)), nil
	case "+":
		return toNum(l) + toNum(r), nil
	case "-":
		return toNum(l) - toNum(r), nil
	case "*":
		return toNum(l) * toNum(r), nil
	case "/":
		return toNum(l) / toNum(r), nil
	}
	return nil, fmt.Errorf("unsupported operator %s", e.op)
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

func toNum(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

func compareValues(a, b any) (int, bool) {
	if a == nil && b == nil {
		return 0, false
	}
	if a == nil {
		return -1, false
	}
	if b == nil {
		return 1, false
	}
	an, aok := a.(float64)
	bn, bok := b.(float64)
	if aok && bok {
		switch {
		case an < bn:
			return -1, true
		case an > bn:
			return 1, true
		}
		return 0, true
	}
	as, aIsS := a.(string)
	bs, bIsS := b.(string)
	if aIsS && bIsS {
		return strings.Compare(as, bs), false
	}
	if aIsS {
		if f, err := strconv.ParseFloat(strings.TrimSpace(as), 64); err == nil {
			return compareValues(f, b)
		}
	}
	if bIsS {
		if f, err := strconv.ParseFloat(strings.TrimSpace(bs), 64); err == nil {
			return compareValues(a, f)
		}
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)), false
}

func likeMatch(s, pattern string) bool {
	s = strings.ToLower(s)
	pattern = strings.ToLower(pattern)
	var match func(si, pi int) bool
	match = func(si, pi int) bool {
		for pi < len(pattern) {
			switch pattern[pi] {
			case '%':
				for pi < len(pattern) && pattern[pi] == '%' {
					pi++
				}
				if pi == len(pattern) {
					return true
				}
				for k := si; k <= len(s); k++ {
					if match(k, pi) {
						return true
					}
				}
				return false
			case '_':
				if si >= len(s) {
					return false
				}
				si++
				pi++
			default:
				if si >= len(s) || s[si] != pattern[pi] {
					return false
				}
				si++
				pi++
			}
		}
		return si == len(s)
	}
	return match(0, 0)
}

type aggState struct {
	counts map[*funcExpr]float64
	sums   map[*funcExpr]float64
	nonNil map[*funcExpr]float64
	mins   map[*funcExpr]any
	maxs   map[*funcExpr]any
}

func newAggState() *aggState {
	return &aggState{counts: map[*funcExpr]float64{}, sums: map[*funcExpr]float64{}, nonNil: map[*funcExpr]float64{}, mins: map[*funcExpr]any{}, maxs: map[*funcExpr]any{}}
}

var aggFuncs = map[string]bool{"COUNT": true, "SUM": true, "AVG": true, "MIN": true, "MAX": true}

type funcExpr struct {
	name string
	arg  sqlExpr
	star bool
}

func (e *funcExpr) isAgg() bool { return aggFuncs[e.name] }

func (e *funcExpr) eval(row *selectRow, alias string, agg *aggState) (any, error) {
	if !aggFuncs[e.name] {
		v, err := e.arg.eval(row, alias, agg)
		if err != nil {
			return nil, err
		}
		switch e.name {
		case "LOWER":
			return strings.ToLower(fmt.Sprint(v)), nil
		case "UPPER":
			return strings.ToUpper(fmt.Sprint(v)), nil
		case "COALESCE":
			if v == nil {
				return e.arg.eval(row, alias, agg)
			}
			return v, nil
		}
		return nil, fmt.Errorf("unsupported function %s", e.name)
	}
	if agg == nil {
		return nil, fmt.Errorf("aggregate function %s used without grouped evaluation", e.name)
	}
	if e.name == "COUNT" {
		if e.star {
			agg.counts[e]++
		} else {
			v, err := e.arg.eval(row, alias, agg)
			if err != nil {
				return nil, err
			}
			if v != nil {
				agg.counts[e]++
			}
		}
		return agg.counts[e], nil
	}
	v, err := e.arg.eval(row, alias, agg)
	if err != nil {
		return nil, err
	}
	if v != nil {
		agg.nonNil[e]++
		agg.sums[e] += toNum(v)
		switch e.name {
		case "MIN":
			if cur, ok := agg.mins[e]; !ok || cur == nil {
				agg.mins[e] = v
			} else if c, _ := compareValues(v, cur); c < 0 {
				agg.mins[e] = v
			}
		case "MAX":
			if cur, ok := agg.maxs[e]; !ok || cur == nil {
				agg.maxs[e] = v
			} else if c, _ := compareValues(v, cur); c > 0 {
				agg.maxs[e] = v
			}
		}
	}
	switch e.name {
	case "SUM":
		return agg.sums[e], nil
	case "AVG":
		if agg.nonNil[e] == 0 {
			return nil, nil
		}
		return agg.sums[e] / agg.nonNil[e], nil
	case "MIN":
		return agg.mins[e], nil
	case "MAX":
		return agg.maxs[e], nil
	}
	return nil, fmt.Errorf("unsupported aggregate %s", e.name)
}

// ------------------------------------------------------------------- parser

type sqlParser struct {
	toks  []sqlTok
	pos   int
	alias string
}

func (p *sqlParser) peek() sqlTok { return p.toks[p.pos] }
func (p *sqlParser) next() sqlTok {
	t := p.toks[p.pos]
	if t.kind != tokEOF {
		p.pos++
	}
	return t
}
func (p *sqlParser) isKw(kw string) bool {
	t := p.peek()
	return t.kind == tokIdent && strings.EqualFold(t.text, kw)
}
func (p *sqlParser) acceptKw(kw string) bool {
	if p.isKw(kw) {
		p.next()
		return true
	}
	return false
}
func (p *sqlParser) expectPunct(s string) error {
	t := p.next()
	if t.kind != tokPunct || t.text != s {
		return fmt.Errorf("expected %q, got %q", s, t.text)
	}
	return nil
}

func (p *sqlParser) parseExpr() (sqlExpr, error) { return p.parseOr() }

func (p *sqlParser) parseOr() (sqlExpr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.acceptKw("OR") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: "OR", left: left, right: right}
	}
	return left, nil
}

func (p *sqlParser) parseAnd() (sqlExpr, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.acceptKw("AND") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &binaryExpr{op: "AND", left: left, right: right}
	}
	return left, nil
}

func (p *sqlParser) parseNot() (sqlExpr, error) {
	if p.acceptKw("NOT") {
		x, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &unaryExpr{op: "NOT", x: x}, nil
	}
	return p.parseComparison()
}

func (p *sqlParser) parseComparison() (sqlExpr, error) {
	left, err := p.parseAdd()
	if err != nil {
		return nil, err
	}
	for {
		if p.acceptKw("IS") {
			if p.acceptKw("NOT") {
				if !p.acceptKw("NULL") {
					return nil, fmt.Errorf("expected NULL")
				}
				left = &unaryExpr{op: "IS NOT NULL", x: left}
			} else {
				if !p.acceptKw("NULL") {
					return nil, fmt.Errorf("expected NULL")
				}
				left = &unaryExpr{op: "IS NULL", x: left}
			}
			continue
		}
		if p.acceptKw("LIKE") {
			right, err := p.parseAdd()
			if err != nil {
				return nil, err
			}
			left = &binaryExpr{op: "LIKE", left: left, right: right}
			continue
		}
		t := p.peek()
		if t.kind == tokOp && (t.text == "=" || t.text == "!=" || t.text == "<>" || t.text == "<" || t.text == "<=" || t.text == ">" || t.text == ">=") {
			p.next()
			right, err := p.parseAdd()
			if err != nil {
				return nil, err
			}
			left = &binaryExpr{op: t.text, left: left, right: right}
			continue
		}
		break
	}
	return left, nil
}

func (p *sqlParser) parseAdd() (sqlExpr, error) {
	left, err := p.parseMul()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind == tokOp && (t.text == "+" || t.text == "-") {
			p.next()
			right, err := p.parseMul()
			if err != nil {
				return nil, err
			}
			left = &binaryExpr{op: t.text, left: left, right: right}
			continue
		}
		break
	}
	return left, nil
}

func (p *sqlParser) parseMul() (sqlExpr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind == tokPunct && t.text == "*" {
			p.next()
			right, err := p.parseUnary()
			if err != nil {
				return nil, err
			}
			left = &binaryExpr{op: "*", left: left, right: right}
			continue
		}
		if t.kind == tokOp && t.text == "/" {
			p.next()
			right, err := p.parseUnary()
			if err != nil {
				return nil, err
			}
			left = &binaryExpr{op: "/", left: left, right: right}
			continue
		}
		break
	}
	return left, nil
}

func (p *sqlParser) parseUnary() (sqlExpr, error) {
	t := p.peek()
	if t.kind == tokOp && t.text == "-" {
		p.next()
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &unaryExpr{op: "-", x: x}, nil
	}
	if t.kind == tokIdent && strings.EqualFold(t.text, "NULL") {
		p.next()
		return &litExpr{v: nil}, nil
	}
	if t.kind == tokIdent && strings.EqualFold(t.text, "TRUE") {
		p.next()
		return &litExpr{v: true}, nil
	}
	if t.kind == tokIdent && strings.EqualFold(t.text, "FALSE") {
		p.next()
		return &litExpr{v: false}, nil
	}
	if t.kind == tokNumber {
		p.next()
		f, err := strconv.ParseFloat(t.text, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid number %q", t.text)
		}
		return &litExpr{v: f}, nil
	}
	if t.kind == tokString {
		p.next()
		return &litExpr{v: t.text}, nil
	}
	if t.kind == tokPunct && t.text == "(" {
		p.next()
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.expectPunct(")"); err != nil {
			return nil, err
		}
		return e, nil
	}
	if t.kind == tokIdent {
		p.next()
		name := t.text
		if p.peek().kind == tokPunct && p.peek().text == "(" {
			p.next()
			fn := &funcExpr{name: strings.ToUpper(name)}
			if p.peek().kind == tokPunct && p.peek().text == "*" {
				p.next()
				fn.star = true
			} else if !(p.peek().kind == tokPunct && p.peek().text == ")") {
				arg, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				fn.arg = arg
			}
			if err := p.expectPunct(")"); err != nil {
				return nil, err
			}
			return fn, nil
		}
		cols := []string{name}
		for p.peek().kind == tokPunct && p.peek().text == "." {
			p.next()
			n := p.next()
			if n.kind != tokIdent && n.kind != tokPunct {
				return nil, fmt.Errorf("invalid column path")
			}
			if n.kind == tokPunct && n.text == "*" {
				cols = append(cols, "*")
				break
			}
			cols = append(cols, n.text)
		}
		return &colExpr{path: cols}, nil
	}
	return nil, fmt.Errorf("unexpected token %q", t.text)
}

type selectItem struct {
	expr  sqlExpr
	alias string
	star  bool
}

type selectPlan struct {
	items  []selectItem
	star   bool
	where  sqlExpr
	limit  int
	alias  string
	aggAll bool
}

func parseSelectSQL(src string, alias string) (*selectPlan, error) {
	toks, err := lexSQL(src)
	if err != nil {
		return nil, err
	}
	p := &sqlParser{toks: toks}
	if !p.acceptKw("SELECT") {
		return nil, fmt.Errorf("only SELECT queries are supported")
	}
	plan := &selectPlan{limit: -1, alias: alias}
	if p.peek().kind == tokPunct && p.peek().text == "*" {
		p.next()
		plan.star = true
	} else {
		for {
			if p.peek().kind == tokPunct && p.peek().text == "*" {
				p.next()
				if p.acceptKw("AS") {
					a := p.next()
					plan.items = append(plan.items, selectItem{star: true, alias: a.text})
					plan.star = true
				} else if p.peek().kind == tokIdent && !p.isKw("FROM") {
					a := p.next()
					plan.items = append(plan.items, selectItem{star: true, alias: a.text})
					plan.star = true
				} else {
					plan.star = true
				}
			} else {
				e, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				item := selectItem{expr: e}
				if p.acceptKw("AS") {
					a := p.next()
					item.alias = a.text
				} else if p.peek().kind == tokIdent && !p.isKw("FROM") && !p.isKw("WHERE") && !p.isKw("LIMIT") && !isClauseKeyword(p.peek().text) {
					a := p.next()
					item.alias = a.text
				}
				if item.alias == "" {
					if c, ok := e.(*colExpr); ok {
						item.alias = c.path[len(c.path)-1]
					} else {
						item.alias = fmt.Sprintf("_%d", len(plan.items)+1)
					}
				}
				if e.isAgg() {
					plan.aggAll = true
				}
				plan.items = append(plan.items, item)
			}
			if p.peek().kind == tokPunct && p.peek().text == "," {
				p.next()
				continue
			}
			break
		}
	}
	if !p.acceptKw("FROM") {
		return nil, fmt.Errorf("missing FROM clause")
	}
	if t := p.next(); t.kind != tokIdent || !strings.EqualFold(t.text, "S3Object") {
		return nil, fmt.Errorf("only FROM S3Object is supported")
	}
	if p.acceptKw("AS") {
		p.next()
	} else if p.peek().kind == tokIdent && !p.isKw("WHERE") && !p.isKw("LIMIT") {
		p.next()
	}
	if p.acceptKw("WHERE") {
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		plan.where = w
	}
	if p.acceptKw("LIMIT") {
		t := p.next()
		n, err := strconv.Atoi(t.text)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid LIMIT")
		}
		plan.limit = n
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("unexpected token near %q", p.peek().text)
	}
	// Mixed aggregates and plain columns are evaluated per-row by evaluating
	// aggregates on the accumulated state; require every projection to be an
	// aggregate when any aggregate is present to keep semantics predictable.
	if plan.aggAll {
		for _, it := range plan.items {
			if !it.star && !it.expr.isAgg() {
				return nil, fmt.Errorf("cannot mix aggregate and non-aggregate projections")
			}
		}
	}
	return plan, nil
}

func isClauseKeyword(s string) bool {
	switch strings.ToUpper(s) {
	case "AND", "OR", "NOT", "LIKE", "IS", "NULL", "AS":
		return true
	}
	return false
}

// --------------------------------------------------------------------- row

type selectRow struct {
	names []string
	vals  []any
	index map[string]int
	doc   map[string]any
	isDoc bool
}

func (r *selectRow) get(path []string) (any, error) {
	if len(path) == 0 {
		return nil, nil
	}
	if r.isDoc {
		var cur any = r.doc
		for _, p := range path {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, nil
			}
			cur, ok = m[p]
			if !ok {
				return nil, nil
			}
		}
		return cur, nil
	}
	name := path[0]
	if idx, ok := r.index[name]; ok {
		return r.vals[idx], nil
	}
	// Positional references: 1-based (_1) or alias S3Object._1 path handled above.
	if n := strings.TrimPrefix(name, "_"); n != name {
		if i, err := strconv.Atoi(n); err == nil && i >= 1 && i <= len(r.vals) {
			return r.vals[i-1], nil
		}
	}
	if i, err := strconv.Atoi(name); err == nil && i >= 1 && i <= len(r.vals) {
		return r.vals[i-1], nil
	}
	return nil, nil
}

func (r *selectRow) all() map[string]any {
	out := map[string]any{}
	if r.isDoc {
		for k, v := range r.doc {
			out[k] = v
		}
		return out
	}
	for i, n := range r.names {
		if i < len(r.vals) {
			out[n] = r.vals[i]
		}
	}
	return out
}

func csvDelimiter(s string) rune {
	if s == "" {
		return ','
	}
	r := []rune(s)[0]
	return r
}

func decodeInput(src io.Reader, req *selectRequest) ([]*selectRow, []string, error) {
	comp := strings.ToUpper(req.Input.Compression)
	switch comp {
	case "", "NONE":
	case "GZIP":
		zr, err := gzip.NewReader(src)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid gzip input: %w", err)
		}
		defer zr.Close()
		src = zr
	default:
		return nil, nil, fmt.Errorf("unsupported compression %q", comp)
	}
	if req.Input.JSON != nil {
		dec := json.NewDecoder(src)
		dec.UseNumber()
		var rows []*selectRow
		for {
			var v any
			if err := dec.Decode(&v); err != nil {
				if err == io.EOF {
					break
				}
				return nil, nil, fmt.Errorf("invalid JSON input: %w", err)
			}
			if arr, ok := v.([]any); ok {
				for _, el := range arr {
					rows = append(rows, jsonRow(el))
				}
				continue
			}
			rows = append(rows, jsonRow(v))
		}
		return rows, nil, nil
	}
	cfg := selectCSVInput{}
	if req.Input.CSV != nil {
		cfg = *req.Input.CSV
	}
	rd := csv.NewReader(src)
	rd.Comma = csvDelimiter(cfg.FieldDelimiter)
	rd.FieldsPerRecord = -1
	rd.LazyQuotes = true
	rd.ReuseRecord = false
	recs, err := rd.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("invalid CSV input: %w", err)
	}
	headerMode := strings.ToUpper(cfg.FileHeaderInfo)
	var names []string
	if len(recs) > 0 && headerMode == "USE" {
		names = append([]string{}, recs[0]...)
		recs = recs[1:]
	} else if len(recs) > 0 && headerMode == "IGNORE" {
		recs = recs[1:]
	}
	if names == nil {
		max := 0
		for _, rec := range recs {
			if len(rec) > max {
				max = len(rec)
			}
		}
		for i := 1; i <= max; i++ {
			names = append(names, fmt.Sprintf("_%d", i))
		}
	}
	var rows []*selectRow
	for _, rec := range recs {
		index := map[string]int{}
		for i, n := range names {
			index[n] = i
		}
		vals := make([]any, len(names))
		for i := range names {
			if i < len(rec) {
				vals[i] = rec[i]
			}
		}
		rows = append(rows, &selectRow{names: names, vals: vals, index: index})
	}
	return rows, names, nil
}

func jsonRow(v any) *selectRow {
	if m, ok := v.(map[string]any); ok {
		return &selectRow{doc: normalizeJSON(m).(map[string]any), isDoc: true}
	}
	return &selectRow{doc: map[string]any{"_1": normalizeJSON(v)}, isDoc: true}
}

func normalizeJSON(v any) any {
	switch x := v.(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case map[string]any:
		for k, vv := range x {
			x[k] = normalizeJSON(vv)
		}
		return x
	case []any:
		for i, vv := range x {
			x[i] = normalizeJSON(vv)
		}
		return x
	}
	return v
}

// ------------------------------------------------------------------- handler

func (s *Server) handleSelectObjectContent(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	f, _, err := s.Store.OpenObjectVersion(bucket, key, "")
	if err != nil {
		return errNoSuchKey
	}
	defer f.Close()
	var req selectRequest
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	if !strings.EqualFold(req.ExpressionType, "SQL") {
		return newError("InvalidExpressionType", "ExpressionType must be SQL.", http.StatusBadRequest)
	}
	alias := "s"
	plan, perr := parseSelectSQL(req.Expression, alias)
	if perr != nil {
		return newError("ParseUnexpectedToken", "SQL parse error: "+perr.Error(), http.StatusBadRequest)
	}
	if req.Input.CSV == nil && req.Input.JSON == nil {
		return newError("InvalidRequestParameter", "InputSerialization must specify CSV or JSON.", http.StatusBadRequest)
	}
	if req.Output.CSV == nil && req.Output.JSON == nil {
		return newError("InvalidRequestParameter", "OutputSerialization must specify CSV or JSON.", http.StatusBadRequest)
	}
	rows, _, derr := decodeInput(f, &req)
	if derr != nil {
		return newError("InvalidRequestParameter", derr.Error(), http.StatusBadRequest)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("x-amz-request-id", newRequestID())
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	var out bytes.Buffer
	scanned := int64(0)
	matched := int64(0)
	written := int64(0)
	emit := func(payload []byte) error {
		if len(payload) == 0 {
			return nil
		}
		written += int64(len(payload))
		if err := writeSelectEvent(w, "Records", "application/octet-stream", payload); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	var filtered []*selectRow
	for _, row := range rows {
		scanned++
		if plan.where != nil {
			v, eerr := plan.where.eval(row, alias, nil)
			if eerr != nil {
				writeSelectErrorEvent(w, "SQLException", eerr.Error())
				return nil
			}
			if !truthy(v) {
				continue
			}
		}
		filtered = append(filtered, row)
		if plan.limit >= 0 && !plan.aggAll && len(filtered) >= plan.limit {
			break
		}
	}
	if plan.aggAll {
		agg := newAggState()
		for _, row := range filtered {
			for _, it := range plan.items {
				if it.expr != nil {
					if _, eerr := it.expr.eval(row, alias, agg); eerr != nil {
						writeSelectErrorEvent(w, "SQLException", eerr.Error())
						return nil
					}
				}
			}
		}
		empty := &selectRow{index: map[string]int{}}
		vals := make([]any, 0, len(plan.items))
		keys := make([]string, 0, len(plan.items))
		for _, it := range plan.items {
			v, eerr := it.expr.eval(empty, alias, agg)
			if eerr != nil {
				writeSelectErrorEvent(w, "SQLException", eerr.Error())
				return nil
			}
			vals = append(vals, v)
			keys = append(keys, it.alias)
		}
		matched++
		payload, eerr := encodeSelectOutput(keys, [][]any{vals}, &req)
		if eerr != nil {
			writeSelectErrorEvent(w, "SQLException", eerr.Error())
			return nil
		}
		if err := emit(payload); err != nil {
			return nil
		}
	} else if plan.star && len(plan.items) == 0 {
		for _, row := range filtered {
			matched++
			keys := row.names
			vals := row.vals
			if row.isDoc {
				keys = nil
				vals = nil
				for k := range row.doc {
					keys = append(keys, k)
				}
				sortStrings(keys)
				for _, k := range keys {
					vals = append(vals, row.doc[k])
				}
			}
			payload, eerr := encodeSelectOutput(keys, [][]any{vals}, &req)
			if eerr != nil {
				writeSelectErrorEvent(w, "SQLException", eerr.Error())
				return nil
			}
			if err := emit(payload); err != nil {
				return nil
			}
		}
	} else {
		keys := make([]string, 0, len(plan.items))
		for _, it := range plan.items {
			keys = append(keys, it.alias)
		}
		for _, row := range filtered {
			matched++
			vals := make([]any, 0, len(plan.items))
			for _, it := range plan.items {
				if it.star {
					for k, v := range row.all() {
						keys = append(keys, k)
						vals = append(vals, v)
					}
					continue
				}
				v, eerr := it.expr.eval(row, alias, nil)
				if eerr != nil {
					writeSelectErrorEvent(w, "SQLException", eerr.Error())
					return nil
				}
				vals = append(vals, v)
			}
			payload, eerr := encodeSelectOutput(keys, [][]any{vals}, &req)
			if eerr != nil {
				writeSelectErrorEvent(w, "SQLException", eerr.Error())
				return nil
			}
			if err := emit(payload); err != nil {
				return nil
			}
		}
	}
	stats := fmt.Sprintf("<Stats><BytesScanned>%d</BytesScanned><BytesProcessed>%d</BytesProcessed><BytesReturned>%d</BytesReturned></Stats>", scanned, scanned, written)
	_ = writeSelectEvent(w, "Stats", "text/xml", []byte(stats))
	_ = writeSelectEvent(w, "End", "text/xml", nil)
	_ = out
	return nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func csvField(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	case map[string]any, []any:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
	return fmt.Sprint(v)
}

func encodeSelectOutput(keys []string, rows [][]any, req *selectRequest) ([]byte, error) {
	var buf bytes.Buffer
	if req.Output.JSON != nil {
		for _, vals := range rows {
			m := map[string]any{}
			for i, k := range keys {
				if i < len(vals) {
					m[k] = vals[i]
				}
			}
			raw, err := json.Marshal(m)
			if err != nil {
				return nil, err
			}
			buf.Write(raw)
			buf.WriteByte('\n')
		}
		return buf.Bytes(), nil
	}
	cfg := selectCSVOutput{}
	if req.Output.CSV != nil {
		cfg = *req.Output.CSV
	}
	delim := ','
	if cfg.FieldDelimiter != "" {
		delim = []rune(cfg.FieldDelimiter)[0]
	}
	quoteAlways := strings.EqualFold(cfg.QuoteFields, "ALWAYS")
	for _, vals := range rows {
		for i, v := range vals {
			if i > 0 {
				buf.WriteRune(delim)
			}
			s := csvField(v)
			needQuote := quoteAlways || strings.ContainsAny(s, string(delim)+string([]rune{'"', '\n', '\r'}))
			if needQuote {
				buf.WriteByte('"')
				buf.WriteString(strings.ReplaceAll(s, "\"", "\"\""))
				buf.WriteByte('"')
			} else {
				buf.WriteString(s)
			}
		}
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

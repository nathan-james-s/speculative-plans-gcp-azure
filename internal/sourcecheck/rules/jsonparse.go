package rules

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/hashicorp/hcl/v2"
)

// The HCL JSON library does not expose its syntax tree, and the standard JSON
// decoder drops duplicate keys, which HCL JSON treats as repeated blocks. This small
// parser keeps every key in order with its position, so nothing can hide behind a
// duplicate key.

type jsonKind int

const (
	jsonString jsonKind = iota
	jsonNumber
	jsonBool
	jsonNull
	jsonArray
	jsonObject
)

type jsonValue struct {
	kind  jsonKind
	str   string // string value, or the number's literal text
	bool  bool
	items []*jsonValue
	props []jsonProp
	rng   hcl.Range
}

type jsonProp struct {
	key    string
	keyRng hcl.Range
	value  *jsonValue
}

type jsonParser struct {
	src      []byte
	pos      int
	line     int
	col      int
	filename string
	depth    int
}

const maxJSONDepth = 200

func parseJSON(filename string, src []byte) (*jsonValue, error) {
	p := &jsonParser{src: src, line: 1, col: 1, filename: filename}
	p.skipSpace()
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos != len(p.src) {
		return nil, p.errorf("unexpected data after the top-level value")
	}
	return v, nil
}

func (p *jsonParser) here() hcl.Pos { return hcl.Pos{Line: p.line, Column: p.col, Byte: p.pos} }

func (p *jsonParser) errorf(format string, args ...any) error {
	return fmt.Errorf("%s:%d,%d: %s", p.filename, p.line, p.col, fmt.Sprintf(format, args...))
}

func (p *jsonParser) advance(n int) {
	for i := 0; i < n && p.pos < len(p.src); i++ {
		if p.src[p.pos] == '\n' {
			p.line++
			p.col = 1
		} else if p.src[p.pos]&0xC0 != 0x80 {
			p.col++
		}
		p.pos++
	}
}

func (p *jsonParser) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\r', '\n':
			p.advance(1)
		default:
			return
		}
	}
}

func (p *jsonParser) rangeFrom(start hcl.Pos) hcl.Range {
	return hcl.Range{Filename: p.filename, Start: start, End: p.here()}
}

func (p *jsonParser) value() (*jsonValue, error) {
	if p.pos >= len(p.src) {
		return nil, p.errorf("unexpected end of file")
	}
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxJSONDepth {
		return nil, p.errorf("nesting is too deep")
	}
	start := p.here()
	switch c := p.src[p.pos]; {
	case c == '{':
		return p.object(start)
	case c == '[':
		return p.array(start)
	case c == '"':
		s, err := p.string()
		if err != nil {
			return nil, err
		}
		return &jsonValue{kind: jsonString, str: s, rng: p.rangeFrom(start)}, nil
	case c == 't' || c == 'f' || c == 'n':
		for _, lit := range []string{"true", "false", "null"} {
			if p.pos+len(lit) <= len(p.src) && string(p.src[p.pos:p.pos+len(lit)]) == lit {
				p.advance(len(lit))
				v := &jsonValue{kind: jsonBool, bool: lit == "true", rng: p.rangeFrom(start)}
				if lit == "null" {
					v.kind = jsonNull
				}
				return v, nil
			}
		}
		return nil, p.errorf("invalid literal")
	case c == '-' || (c >= '0' && c <= '9'):
		end := p.pos
		for end < len(p.src) && isNumberByte(p.src[end]) {
			end++
		}
		text := string(p.src[p.pos:end])
		var n json.Number
		if err := json.Unmarshal([]byte(text), &n); err != nil {
			return nil, p.errorf("invalid number %q", text)
		}
		p.advance(end - p.pos)
		return &jsonValue{kind: jsonNumber, str: text, rng: p.rangeFrom(start)}, nil
	default:
		return nil, p.errorf("unexpected character %q", c)
	}
}

func isNumberByte(c byte) bool {
	return c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' || (c >= '0' && c <= '9')
}

func (p *jsonParser) string() (string, error) {
	start := p.pos
	i := p.pos + 1
	for {
		if i >= len(p.src) {
			return "", p.errorf("unterminated string")
		}
		c := p.src[i]
		if c == '\\' {
			i += 2
			continue
		}
		if c < 0x20 {
			return "", p.errorf("control character in string")
		}
		if c == '"' {
			break
		}
		i++
	}
	raw := p.src[start : i+1]
	if !utf8.Valid(raw) {
		return "", p.errorf("string is not valid UTF-8")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", p.errorf("invalid string: %v", err)
	}
	p.advance(i + 1 - start)
	return s, nil
}

func (p *jsonParser) object(start hcl.Pos) (*jsonValue, error) {
	p.advance(1)
	v := &jsonValue{kind: jsonObject}
	p.skipSpace()
	if p.pos < len(p.src) && p.src[p.pos] == '}' {
		p.advance(1)
		v.rng = p.rangeFrom(start)
		return v, nil
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != '"' {
			return nil, p.errorf("expected a property name")
		}
		kStart := p.here()
		k, err := p.string()
		if err != nil {
			return nil, err
		}
		kRng := p.rangeFrom(kStart)
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return nil, p.errorf("expected ':'")
		}
		p.advance(1)
		p.skipSpace()
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		v.props = append(v.props, jsonProp{key: k, keyRng: kRng, value: val})
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.errorf("unterminated object")
		}
		if p.src[p.pos] == ',' {
			p.advance(1)
			continue
		}
		if p.src[p.pos] == '}' {
			p.advance(1)
			v.rng = p.rangeFrom(start)
			return v, nil
		}
		return nil, p.errorf("expected ',' or '}'")
	}
}

func (p *jsonParser) array(start hcl.Pos) (*jsonValue, error) {
	p.advance(1)
	v := &jsonValue{kind: jsonArray}
	p.skipSpace()
	if p.pos < len(p.src) && p.src[p.pos] == ']' {
		p.advance(1)
		v.rng = p.rangeFrom(start)
		return v, nil
	}
	for {
		p.skipSpace()
		item, err := p.value()
		if err != nil {
			return nil, err
		}
		v.items = append(v.items, item)
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.errorf("unterminated array")
		}
		if p.src[p.pos] == ',' {
			p.advance(1)
			continue
		}
		if p.src[p.pos] == ']' {
			p.advance(1)
			v.rng = p.rangeFrom(start)
			return v, nil
		}
		return nil, p.errorf("expected ',' or ']'")
	}
}

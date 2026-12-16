package view

import (
	"fmt"
	"strings"
)

type node interface {
	isNode()
}

type textNode struct {
	text string
}

func (textNode) isNode() {}

type exprNode struct {
	expr string
	raw  bool
}

func (exprNode) isNode() {}

type ifBranch struct {
	cond string
	body []node
}

type ifNode struct {
	branches []ifBranch
	elseBody []node
}

func (ifNode) isNode() {}

type forNode struct {
	keyVar    string
	valVar    string
	listExpr  string
	body      []node
	emptyBody []node
}

func (forNode) isNode() {}

type extendsNode struct {
	parentExpr string
}

func (extendsNode) isNode() {}

type sectionNode struct {
	nameExpr string
	body     []node
}

func (sectionNode) isNode() {}

type yieldNode struct {
	nameExpr    string
	defaultExpr string
}

func (yieldNode) isNode() {}

type includeNode struct {
	nameExpr string
}

func (includeNode) isNode() {}

type compiledTemplate struct {
	extends string // parent template expression if @extends is present
	nodes   []node
}

func parse(tokens []token) (*compiledTemplate, error) {
	pos := 0
	nodes, stopTok, err := parseBlock(tokens, &pos, nil)
	if err != nil {
		return nil, err
	}
	if stopTok != nil {
		return nil, fmt.Errorf("view: unexpected @%s at line %d", stopTok.val, stopTok.line)
	}

	ct := &compiledTemplate{}
	for _, n := range nodes {
		if ext, ok := n.(extendsNode); ok {
			if ct.extends == "" {
				ct.extends = ext.parentExpr
			}
			continue
		}
		ct.nodes = append(ct.nodes, n)
	}
	return ct, nil
}

func parseBlock(tokens []token, pos *int, stopDirectives map[string]bool) ([]node, *token, error) {
	var nodes []node
	for *pos < len(tokens) {
		tok := tokens[*pos]
		switch tok.kind {
		case tokComment:
			*pos++
		case tokText:
			nodes = append(nodes, textNode{text: tok.val})
			*pos++
		case tokEscaped:
			nodes = append(nodes, exprNode{expr: tok.val, raw: false})
			*pos++
		case tokRaw:
			nodes = append(nodes, exprNode{expr: tok.val, raw: true})
			*pos++
		case tokDirective:
			if stopDirectives != nil && stopDirectives[tok.val] {
				return nodes, &tok, nil
			}
			switch tok.val {
			case "if":
				n, err := parseIf(tokens, pos)
				if err != nil {
					return nil, nil, err
				}
				nodes = append(nodes, n)
			case "for":
				n, err := parseFor(tokens, pos)
				if err != nil {
					return nil, nil, err
				}
				nodes = append(nodes, n)
			case "section":
				n, err := parseSection(tokens, pos)
				if err != nil {
					return nil, nil, err
				}
				nodes = append(nodes, n)
			case "extends":
				*pos++
				nodes = append(nodes, extendsNode{parentExpr: tok.arg})
			case "yield":
				*pos++
				nameExpr, defExpr := splitTopLevelComma(tok.arg)
				nodes = append(nodes, yieldNode{nameExpr: nameExpr, defaultExpr: defExpr})
			case "include":
				*pos++
				nodes = append(nodes, includeNode{nameExpr: tok.arg})
			default:
				return nil, nil, fmt.Errorf("view: unexpected @%s at line %d", tok.val, tok.line)
			}
		}
	}
	return nodes, nil, nil
}

func parseIf(tokens []token, pos *int) (ifNode, error) {
	startTok := tokens[*pos]
	*pos++

	var node ifNode
	stops := map[string]bool{"elseif": true, "else": true, "endif": true}

	curCond := startTok.arg
	for {
		body, stop, err := parseBlock(tokens, pos, stops)
		if err != nil {
			return ifNode{}, err
		}
		if stop == nil {
			return ifNode{}, fmt.Errorf("view: unclosed @if from line %d (missing @endif)", startTok.line)
		}
		node.branches = append(node.branches, ifBranch{cond: curCond, body: body})
		*pos++ // consume stop token

		if stop.val == "endif" {
			return node, nil
		}
		if stop.val == "elseif" {
			curCond = stop.arg
			continue
		}
		if stop.val == "else" {
			elseBody, endStop, err := parseBlock(tokens, pos, map[string]bool{"endif": true})
			if err != nil {
				return ifNode{}, err
			}
			if endStop == nil {
				return ifNode{}, fmt.Errorf("view: unclosed @else from line %d (missing @endif)", stop.line)
			}
			*pos++ // consume @endif
			node.elseBody = elseBody
			return node, nil
		}
	}
}

func parseFor(tokens []token, pos *int) (forNode, error) {
	startTok := tokens[*pos]
	*pos++

	keyVar, valVar, listExpr, err := parseForHeader(startTok.arg, startTok.line)
	if err != nil {
		return forNode{}, err
	}

	stops := map[string]bool{"empty": true, "endfor": true}
	body, stop, err := parseBlock(tokens, pos, stops)
	if err != nil {
		return forNode{}, err
	}
	if stop == nil {
		return forNode{}, fmt.Errorf("view: unclosed @for from line %d (missing @endfor)", startTok.line)
	}
	*pos++ // consume stop token

	fn := forNode{
		keyVar:   keyVar,
		valVar:   valVar,
		listExpr: listExpr,
		body:     body,
	}

	if stop.val == "empty" {
		emptyBody, endStop, err := parseBlock(tokens, pos, map[string]bool{"endfor": true})
		if err != nil {
			return forNode{}, err
		}
		if endStop == nil {
			return forNode{}, fmt.Errorf("view: unclosed @empty from line %d (missing @endfor)", stop.line)
		}
		*pos++ // consume @endfor
		fn.emptyBody = emptyBody
	}

	return fn, nil
}

func parseForHeader(arg string, line int) (keyVar, valVar, listExpr string, err error) {
	// Support "item in items" or "idx, item in items"
	idx := strings.Index(arg, " in ")
	if idx < 0 {
		return "", "", "", fmt.Errorf("view: invalid @for(%s) at line %d; expected 'item in items'", arg, line)
	}
	lhs := strings.TrimSpace(arg[:idx])
	rhs := strings.TrimSpace(arg[idx+4:])
	if lhs == "" || rhs == "" {
		return "", "", "", fmt.Errorf("view: invalid @for(%s) at line %d", arg, line)
	}
	if comma := strings.IndexByte(lhs, ','); comma >= 0 {
		keyVar = strings.TrimSpace(lhs[:comma])
		valVar = strings.TrimSpace(lhs[comma+1:])
	} else {
		valVar = lhs
	}
	return keyVar, valVar, rhs, nil
}

func parseSection(tokens []token, pos *int) (sectionNode, error) {
	startTok := tokens[*pos]
	*pos++

	body, stop, err := parseBlock(tokens, pos, map[string]bool{"endsection": true})
	if err != nil {
		return sectionNode{}, err
	}
	if stop == nil {
		return sectionNode{}, fmt.Errorf("view: unclosed @section from line %d (missing @endsection)", startTok.line)
	}
	*pos++ // consume @endsection
	return sectionNode{nameExpr: startTok.arg, body: body}, nil
}

func splitTopLevelComma(arg string) (string, string) {
	var quote byte
	depth := 0
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(arg) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
		} else if c == ',' && depth == 0 {
			return strings.TrimSpace(arg[:i]), strings.TrimSpace(arg[i+1:])
		}
	}
	return strings.TrimSpace(arg), ""
}

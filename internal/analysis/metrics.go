package analysis

import (
	"context"
	"math"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

type pythonStats struct {
	functions                                               []FunctionMetrics
	profiles                                                [][6]float64
	loc, commentCount                                       int
	lineLengths                                             population
	comments                                                map[int]string
	tokens                                                  map[string]struct{}
	tokenCount, significantLines, logicalLines, sourceLines int
	decisions, operatorCount, operandCount                  int
	operators, operands                                     map[string]struct{}
	structure                                               structureStats
}

type scanFrame struct {
	kind                                    string
	function, nesting, astDepth             int
	scope                                   string
	skipTokens, skipAST, skipMetrics, store bool
}

func scanPython(ctx context.Context, source string, root *sitter.Node, collectFeatures bool) (pythonStats, error) {
	stats := pythonStats{
		functions: make([]FunctionMetrics, 0),
		comments:  make(map[int]string),
		operators: make(map[string]struct{}),
		operands:  make(map[string]struct{}),
	}
	if collectFeatures {
		stats.tokens = make(map[string]struct{})
		stats.structure.names = make(map[string]int)
		stats.structure.tokenNames = make(map[string]struct{})
	}
	stack := []scanFrame{{function: -1}}
	lastCodeRow, lastCoveredRow := -1, -1
	walk(ctx, root, false, func(node *sitter.Node, depth int) bool {
		frame := stack[depth]
		kind := node.Kind()
		switch {
		case kind == "comment":
			if !frame.skipTokens {
				text := nodeText(source, node)
				position := node.StartPosition()
				stats.commentCount++
				if len(text) > 1 && (collectFeatures || position.Column+uint(len(text)) > 79) {
					stats.comments[int(position.Row)] = text
				}
			}
		case !frame.skipTokens && (node.ChildCount() == 0 || kind == "string" && !isFormattedString(source, node)):
			if kind != "line_continuation" && node.StartByte() < node.EndByte() {
				row, end := int(node.StartPosition().Row), int(node.EndPosition().Row)
				if row != lastCodeRow {
					stats.significantLines++
					lastCodeRow = row
				}
				if end > lastCoveredRow {
					stats.sourceLines += end - max(lastCoveredRow, row-1)
					lastCoveredRow = end
				}
				if collectFeatures {
					token := nodeText(source, node)
					if kind == "is not" || kind == "not in" {
						for _, word := range strings.Fields(token) {
							stats.addToken(word)
						}
					} else {
						stats.addToken(token)
					}
					if (kind == "identifier" || kind == "match" || kind == "case" || kind == "type") && !isKeyword(token) {
						stats.structure.tokenNames[strings.ToLower(token)] = struct{}{}
					}
				}
			}
			frame.skipTokens = true
		}

		if node.IsNamed() && kind != "comment" {
			parent := node.Parent()
			if kind == "function_definition" {
				initial := node.StartPosition().Row
				if frame.kind == "decorated_definition" {
					initial = parent.StartPosition().Row
				}
				name := nodeText(source, node.ChildByFieldName("name"))
				frame.function = len(stats.functions)
				frame.nesting = 0
				frame.scope = name
				stats.functions = append(stats.functions, FunctionMetrics{
					Name:       name,
					Line:       int(node.StartPosition().Row) + 1,
					Length:     int(node.EndPosition().Row-initial) + 1,
					Complexity: 1,
				})
				if collectFeatures {
					stats.profiles = append(stats.profiles, [6]float64{})
				}
			} else if kind == "class_definition" {
				frame.function = -1
			}

			if frame.kind == "function_definition" && kind != "block" ||
				frame.kind == "decorator" || frame.kind == "assert_statement" {
				frame.skipMetrics = true
			} else if kind == "function_definition" {
				frame.skipMetrics = false
			}

			if !frame.skipMetrics {
				decisions := decisionPoints(node, kind, source)
				stats.decisions += decisions
				if frame.function >= 0 {
					function := &stats.functions[frame.function]
					function.Complexity += decisions
					if controlFlow(kind) {
						frame.nesting++
						function.Nesting = max(function.Nesting, frame.nesting)
					}
				}
				stats.addHalstead(source, node, kind, frame.scope)
			}
			if collectFeatures {
				stats.measureStructure(source, node, kind, &frame)
			}
			stats.logicalLines += logicalLines(node, kind)
		}
		frame.kind = kind
		stack = append(stack[:depth+1], frame)
		return len(stats.functions) <= maxFindings
	})
	if err := ctx.Err(); err != nil {
		return pythonStats{}, err
	}
	if len(stats.functions) > maxFindings {
		return pythonStats{}, ErrInvalidSource
	}
	return stats, nil
}

func (s *pythonStats) addToken(token string) {
	s.tokens[token] = struct{}{}
	s.tokenCount++
}

func controlFlow(kind string) bool {
	switch kind {
	case "if_statement", "for_statement", "while_statement", "try_statement", "with_statement", "match_statement":
		return true
	}
	return false
}

func decisionPoints(node *sitter.Node, kind, source string) int {
	switch kind {
	case "if_statement", "elif_clause", "conditional_expression", "boolean_operator", "assert_statement", "for_in_clause", "if_clause":
		return 1
	case "for_statement", "while_statement":
		if node.ChildByFieldName("alternative") != nil {
			return 2
		}
		return 1
	case "try_statement":
		total := 0
		for child := node.NamedChild(0); child != nil; child = child.NextNamedSibling() {
			if child.Kind() == "except_clause" {
				if nodeKind(child.Child(1)) == "*" {
					return 0
				}
				total++
			}
			if child.Kind() == "else_clause" {
				total++
			}
		}
		return total
	case "case_clause":
		pattern := nodeText(source, node.NamedChild(0))
		if pattern != "_" && !simpleCapture(pattern) {
			return 1
		}
	}
	return 0
}

func logicalLines(node *sitter.Node, kind string) int {
	if strings.HasSuffix(kind, "_statement") || strings.HasSuffix(kind, "_definition") ||
		slices.Contains([]string{"decorator", "elif_clause", "else_clause", "case_clause", "except_clause", "finally_clause"}, kind) {
		if kind == "decorated_definition" {
			return 0
		}
		count := 1
		if kind == "expression_statement" {
			expr := node.NamedChild(0)
			if nodeKind(expr) == "assignment" && expr.ChildByFieldName("type") != nil {
				count++
			}
		}
		return count
	}
	return 0
}

func (s *pythonStats) addHalstead(source string, node *sitter.Node, kind, scope string) {
	var operation *sitter.Node
	switch kind {
	case "binary_operator", "augmented_assignment", "unary_operator", "boolean_operator":
		operation = node.ChildByFieldName("operator")
	case "not_operator":
		operation = node.Child(0)
	case "comparison_operator":
		for i := uint(0); i < node.ChildCount(); i++ {
			if !node.Child(i).IsNamed() {
				s.addOperator(nodeText(source, node.Child(i)), kind)
			}
		}
	default:
		return
	}
	if kind != "comparison_operator" {
		if operation == nil {
			return
		}
		op := nodeText(source, operation)
		if kind == "augmented_assignment" {
			op = strings.TrimSuffix(op, "=")
		}
		s.addOperator(op, kind)
	}
	for operand := node.NamedChild(0); operand != nil; operand = operand.NextNamedSibling() {
		if operand.Kind() == "comment" {
			continue
		}
		if kind == "boolean_operator" && nodeKind(operand) == kind &&
			nodeText(source, operand.ChildByFieldName("operator")) == nodeText(source, operation) {
			continue
		}
		s.operandCount++
		key := nodeText(source, operand)
		switch operand.Kind() {
		case "attribute":
			key = nodeText(source, operand.ChildByFieldName("attribute"))
		case "identifier", "integer", "float", "true", "false", "none", "string":
		default:
			key = "@" + sourcePosition(operand)
		}
		s.operands[scope+"\x00"+key] = struct{}{}
	}
}

func (s *pythonStats) addOperator(op, kind string) {
	if kind == "unary_operator" {
		op = "unary " + op
	}
	s.operatorCount++
	s.operators[op] = struct{}{}
}

func (s *pythonStats) maintainability() float64 {
	vocabulary := len(s.operators) + len(s.operands)
	volume := float64(s.operatorCount+s.operandCount) * math.Log2(float64(max(1, vocabulary)))
	if volume <= 0 || s.logicalLines == 0 {
		return 100
	}
	comments := 100 * ratio(s.commentCount, s.sourceLines)
	score := 171 - 5.2*math.Log(volume) - 0.23*float64(1+s.decisions) - 16.2*math.Log(float64(s.logicalLines)) +
		50*math.Sin(math.Sqrt(2.46*comments*math.Pi/180))
	return math.RoundToEven(min(100, max(0, score*100/171))*10) / 10
}

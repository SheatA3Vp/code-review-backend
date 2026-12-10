package analysis

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
	python "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

type PythonAnalyzer struct {
	model *ONNXModel
}

var pythonLanguage = sitter.NewLanguage(python.Language())

func NewPythonAnalyzer(model *ONNXModel) *PythonAnalyzer {
	return &PythonAnalyzer{model: model}
}

func (a *PythonAnalyzer) Analyze(ctx context.Context, request Request) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	if !utf8.ValidString(request.Source) {
		return Report{}, ErrInvalidSource
	}
	source := strings.TrimPrefix(request.Source, "\ufeff")
	source = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	input := []byte(source)
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(pythonLanguage); err != nil {
		return Report{}, err
	}
	deadline, hasDeadline := ctx.Deadline()
	if hasDeadline {
		parser.SetTimeoutMicros(uint64(max(int64(1), time.Until(deadline).Microseconds())))
	}
	// The v0.25 binding retains the callback handle when given ParseOptions.
	tree := parser.ParseWith(func(offset int, _ sitter.Point) []byte {
		if offset >= len(input) || ctx.Err() != nil {
			return nil
		}
		return input[offset:min(offset+32*1024, len(input))]
	}, nil)
	if tree != nil {
		defer tree.Close()
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	if tree == nil {
		if hasDeadline {
			return Report{}, context.DeadlineExceeded
		}
		return Report{}, errors.New("Python parser returned no syntax tree.")
	}
	root := tree.RootNode()
	if finding := syntaxFinding(ctx, source, root); finding != nil {
		return Report{
			Filename: request.Filename,
			Syntax:   Syntax{Valid: false},
			Findings: []Finding{*finding},
			ManualReview: ManualReview{
				Required: true,
				Reasons:  []string{"syntax_error"},
			},
			AIAnalysis: AIAnalysis{Status: "syntax_error"},
		}, nil
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}

	stats, err := scanPython(ctx, source, root, a.model != nil)
	if err != nil {
		return Report{}, err
	}
	findings, err := styleFindings(ctx, source, root, &stats)
	if err != nil {
		return Report{}, err
	}
	if len(findings) > maxFindings {
		return Report{}, ErrInvalidSource
	}
	reasons := make([]string, 0, 1)
	if len(findings) > 0 {
		reasons = append(reasons, "style_violations")
	}
	mi := stats.maintainability()
	report := Report{
		Filename:     request.Filename,
		Syntax:       Syntax{Valid: true},
		Metrics:      Metrics{Functions: stats.functions, MaintainabilityIndex: &mi},
		Findings:     findings,
		ManualReview: ManualReview{Required: len(reasons) > 0, Reasons: reasons},
		AIAnalysis:   AIAnalysis{Status: "model_unavailable"},
	}
	switch {
	case stats.significantLines < minSignificantLines:
		report.AIAnalysis.Status = "insufficient_code"
	case a.model != nil:
		if prediction, err := a.model.predict(stats.features(mi, len(findings))); err == nil {
			report.AIAnalysis = prediction
		}
	}
	return report, ctx.Err()
}

func nodeText(source string, node *sitter.Node) string {
	if node == nil {
		return ""
	}
	return source[node.StartByte():node.EndByte()]
}

func nodeKind(node *sitter.Node) string {
	if node == nil {
		return ""
	}
	return node.Kind()
}

func column(source string, node *sitter.Node) int {
	start := node.StartByte()
	return 1 + utf8.RuneCountInString(source[start-node.StartPosition().Column:start])
}

func syntaxFinding(ctx context.Context, source string, root *sitter.Node) *Finding {
	if at := strings.IndexByte(source, 0); at >= 0 {
		prefix := source[:at]
		line := strings.Count(prefix, "\n") + 1
		col := utf8.RuneCountInString(prefix[strings.LastIndexByte(prefix, '\n')+1:]) + 1
		detail := "source code string cannot contain null bytes"
		return &Finding{Code: "SYNTAX", Description: "Синтаксическая ошибка", Line: &line, Column: &col, Detail: &detail}
	}

	var finding *Finding
	walk(ctx, root, true, func(node *sitter.Node, depth int) bool {
		detail := ""
		switch {
		case node.IsMissing():
			detail = "expected " + node.Kind()
		case node.IsError():
			detail = "invalid syntax"
		case node.Kind() == "print_statement" || node.Kind() == "exec_statement":
			detail = "legacy Python statement; use the Python 3 function call"
		case node.Kind() == "comparison_operator" && hasLegacyComparison(node):
			detail = "invalid comparison operator; use !="
		case node.Kind() == "block" && firstStatement(node) == nil:
			detail = "expected an indented block"
		case depth == 1 && node.StartPosition().Column != 0 && node.Kind() != "comment" &&
			strings.TrimSpace(source[node.StartByte()-node.StartPosition().Column:node.StartByte()]) == "":
			detail = "unexpected indent"
		case node.Kind() == "return_statement" && !insideScope(node, "function_definition"):
			detail = "'return' outside function"
		case node.Kind() == "yield" && !insideScope(node, "function_definition"):
			detail = "'yield' outside function"
		case (node.Kind() == "break_statement" || node.Kind() == "continue_statement") && !insideLoop(node):
			detail = "'" + strings.TrimSuffix(node.Kind(), "_statement") + "' outside loop"
		}
		if detail == "" {
			return true
		}
		line, col := int(node.StartPosition().Row)+1, column(source, node)
		finding = &Finding{Code: "SYNTAX", Description: "Синтаксическая ошибка", Line: &line, Column: &col, Detail: &detail}
		return false
	})
	return finding
}

func hasLegacyComparison(node *sitter.Node) bool {
	for index := uint(0); index < node.ChildCount(); index++ {
		if node.Child(index).Kind() == "<>" {
			return true
		}
	}
	return false
}

func insideScope(node *sitter.Node, kind string) bool {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		switch parent.Kind() {
		case kind:
			return true
		case "class_definition", "function_definition", "lambda":
			return false
		}
	}
	return false
}

func insideLoop(node *sitter.Node) bool {
	for parent := node.Parent(); parent != nil; node, parent = parent, parent.Parent() {
		switch parent.Kind() {
		case "for_statement", "while_statement":
			if node.Kind() != "else_clause" {
				return true
			}
		case "class_definition", "function_definition", "lambda":
			return false
		}
	}
	return false
}

func firstStatement(body *sitter.Node) *sitter.Node {
	for child := body.NamedChild(0); child != nil; child = child.NextNamedSibling() {
		if child.Kind() != "comment" {
			return child
		}
	}
	return nil
}

func walk(ctx context.Context, root *sitter.Node, namedOnly bool, visit func(*sitter.Node, int) bool) {
	cursor := root.Walk()
	defer cursor.Close()
	for depth, step := 0, 0; ; step++ {
		if step%1024 == 0 && ctx.Err() != nil {
			return
		}
		node := cursor.Node()
		if (!namedOnly || node.IsNamed() || node.IsMissing()) && !visit(node, depth) {
			return
		}
		if cursor.GotoFirstChild() {
			depth++
			continue
		}
		for !cursor.GotoNextSibling() {
			if !cursor.GotoParent() {
				return
			}
			depth--
		}
	}
}

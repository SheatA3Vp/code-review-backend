package analysis

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

const maxFindings = 100_000

var styleRules = map[string][2]string{
	"E401": {"Несколько импортов на одной строке", "Поместите каждый импорт на отдельную строку."},
	"E402": {"Импорт после других инструкций", "Перенесите импорт в начало файла."},
	"E501": {"Строка превышает 79 символов", "Разбейте выражение или комментарий на несколько строк."},
	"N801": {"Имя класса не соответствует CapWords", "Назовите класс в стиле CapWords, например LabResult."},
	"N802": {"Имя функции содержит прописные буквы", "Используйте строчные буквы и подчёркивания в имени функции."},
	"N803": {"Имя аргумента содержит прописные буквы", "Используйте строчные буквы и подчёркивания в имени аргумента."},
	"N806": {"Имя локальной переменной содержит прописные буквы", "Используйте строчные буквы и подчёркивания в имени переменной."},
	"W191": {"Для отступа использован символ табуляции", "Используйте пробелы для отступов."},
}

func styleFindings(ctx context.Context, source string, root *sitter.Node, stats *pythonStats) ([]Finding, error) {
	findings := make([]Finding, 0)
	add := func(code string, row, col int) {
		rule := styleRules[code]
		findings = append(findings, Finding{Code: code, Description: rule[0], Line: &row, Column: &col, Recommendation: &rule[1]})
	}
	at := func(code string, node *sitter.Node) {
		add(code, int(node.StartPosition().Row)+1, column(source, node))
	}

	startedModule := false
	first := firstStatement(root)
	var globals map[string]struct{}
	walk(ctx, root, true, func(node *sitter.Node, depth int) bool {
		kind := node.Kind()
		switch kind {
		case "import_statement":
			names := 0
			for child := node.NamedChild(0); child != nil; child = child.NextNamedSibling() {
				if child.Kind() != "comment" {
					names++
				}
			}
			if names > 1 {
				at("E401", node)
			}
		case "class_definition":
			name := node.ChildByFieldName("name")
			if !capWords(nodeText(source, name)) {
				at("N801", name)
			}
		case "function_definition":
			name := node.ChildByFieldName("name")
			fnName := nodeText(source, name)
			if hasUpper(fnName) && !isDunder(fnName) && !isOverride(source, node) {
				at("N802", name)
			}
			params := node.ChildByFieldName("parameters")
			for arg := params.NamedChild(0); arg != nil && len(findings) <= maxFindings; arg = arg.NextNamedSibling() {
				name := parameterName(arg)
				if hasUpper(nodeText(source, name)) {
					at("N803", name)
				}
			}
		case "assignment", "augmented_assignment", "named_expression", "for_statement", "for_in_clause":
			if scope := enclosingAssignmentScope(node); scope != nil && scope.Kind() == "function_definition" {
				field := "left"
				if kind == "named_expression" {
					field = "name"
				}
				localTargets(node.ChildByFieldName(field), func(name *sitter.Node) {
					value := nodeText(source, name)
					if !hasUpper(value) || isDunder(value) || len(findings) > maxFindings {
						return
					}
					if globals == nil {
						globals = explicitGlobals(ctx, source, root)
					}
					if _, global := globals[sourcePosition(scope)+"\x00"+value]; !global {
						at("N806", name)
					}
				})
			}
		}

		if depth == 1 && kind != "comment" {
			isImport := kind == "import_statement" || kind == "import_from_statement" || kind == "future_import_statement"
			if isImport && startedModule {
				at("E402", node)
			}
			if !isImport && !modulePrelude(source, node, first) {
				startedModule = true
			}
		}
		return len(findings) <= maxFindings
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	for row, remaining := 0, source; remaining != ""; row++ {
		var line string
		line, remaining, _ = strings.Cut(remaining, "\n")
		stats.loc++
		if row%1024 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(findings) > maxFindings {
			return nil, ErrInvalidSource
		}
		if stats.tokens != nil && strings.TrimSpace(line) != "" {
			stats.lineLengths.add(utf8.RuneCountInString(line))
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t\f"))]
		if strings.ContainsRune(indent, '\t') {
			add("W191", row+1, 1)
		}
		if col := longLineColumn(line, stats.comments[row]); col != 0 {
			add("E501", row+1, col)
		}
	}
	slices.SortStableFunc(findings, func(a, b Finding) int {
		if *a.Line != *b.Line {
			return *a.Line - *b.Line
		}
		if *a.Column != *b.Column {
			return *a.Column - *b.Column
		}
		return strings.Compare(a.Code, b.Code)
	})
	return findings, ctx.Err()
}

func capWords(name string) bool {
	trimmed := strings.TrimPrefix(name, "_")
	first, _ := utf8.DecodeRuneInString(trimmed)
	return unicode.IsUpper(first) && !strings.ContainsRune(trimmed, '_')
}

func isOverride(source string, node *sitter.Node) bool {
	parent := node.Parent()
	if nodeKind(parent) != "decorated_definition" {
		return false
	}
	for item := parent.NamedChild(0); item != nil && item.Kind() == "decorator"; item = item.NextNamedSibling() {
		decorator := strings.TrimSpace(strings.TrimPrefix(nodeText(source, item), "@"))
		if decorator == "override" || strings.HasSuffix(decorator, ".override") {
			return true
		}
	}
	return false
}

func enclosingAssignmentScope(node *sitter.Node) *sitter.Node {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		switch parent.Kind() {
		case "function_definition", "class_definition", "lambda":
			return parent
		}
	}
	return nil
}

func explicitGlobals(ctx context.Context, source string, root *sitter.Node) map[string]struct{} {
	names := make(map[string]struct{})
	walk(ctx, root, true, func(node *sitter.Node, _ int) bool {
		if node.Kind() != "global_statement" && node.Kind() != "nonlocal_statement" {
			return true
		}
		if scope := enclosingAssignmentScope(node); scope != nil {
			prefix := sourcePosition(scope) + "\x00"
			for child := node.NamedChild(0); child != nil; child = child.NextNamedSibling() {
				if child.Kind() == "identifier" {
					names[prefix+nodeText(source, child)] = struct{}{}
				}
			}
		}
		return true
	})
	return names
}

func localTargets(target *sitter.Node, visit func(*sitter.Node)) {
	switch nodeKind(target) {
	case "identifier":
		visit(target)
	case "pattern_list", "tuple_pattern", "list_pattern", "list_splat_pattern", "tuple", "list":
		for item := target.NamedChild(0); item != nil; item = item.NextNamedSibling() {
			localTargets(item, visit)
		}
	}
}

func modulePrelude(source string, node, first *sitter.Node) bool {
	if node.Kind() != "expression_statement" {
		return false
	}
	expr := node.NamedChild(0)
	if first != nil && node.Equals(*first) && (nodeKind(expr) == "string" || nodeKind(expr) == "concatenated_string") {
		return true
	}
	if nodeKind(expr) == "assignment" {
		return nodeText(source, expr.ChildByFieldName("left")) == "__all__"
	}
	if nodeKind(expr) == "call" {
		name := nodeText(source, expr.ChildByFieldName("function"))
		return name == "sys.path.append" || name == "sys.path.insert" || name == "os.environ.setdefault"
	}
	return nodeKind(expr) == "augmented_assignment" && strings.HasPrefix(nodeText(source, expr), "sys.path")
}

func longLineColumn(line, comment string) int {
	if len(line) <= 79 && !strings.ContainsRune(line, '\t') {
		return 0
	}
	if comment != "" {
		trimmed := strings.TrimSpace(comment)
		if strings.HasPrefix(trimmed, "# SPDX-License-Identifier:") ||
			strings.HasPrefix(trimmed, "# SPDX-FileCopyrightText:") {
			return 0
		}
		if strings.HasPrefix(trimmed, "# type: ignore") || strings.HasPrefix(trimmed, "# noqa") {
			line = strings.TrimRightFunc(strings.TrimSuffix(line, comment), unicode.IsSpace)
		}
	}
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "#"))
	if !strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return 0
	}
	last := trimmed[strings.LastIndexFunc(trimmed, unicode.IsSpace)+1:]
	if strings.HasPrefix(last, "https://") || strings.HasPrefix(last, "http://") {
		line = strings.TrimSuffix(line, last)
	}
	width := 0
	for _, r := range line {
		if r == '\t' {
			width += 4 - width%4
		} else {
			width++
		}
		if width > 79 {
			return 80
		}
	}
	return 0
}

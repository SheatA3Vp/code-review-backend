package analysis

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

const featureSchemaVersion = "hca-file-features-v2"
const minSignificantLines = 10

var featureNames = [...]string{
	"maintainability_index", "style_violations_ratio", "function_count",
	"mean_complexity", "max_complexity", "std_complexity",
	"mean_function_length", "max_function_length", "std_function_length",
	"mean_nesting", "max_nesting", "std_nesting", "loc", "blank_line_ratio",
	"mean_line_length", "std_line_length", "max_line_length", "token_count",
	"token_diversity", "comment_ratio", "mean_identifier_length",
	"std_identifier_length", "snake_case_ratio", "camel_case_ratio",
	"docstring_ratio", "type_hint_ratio", "class_count", "import_count",
	"functions_per_line", "class_methods_ratio", "max_ast_depth", "mean_ast_depth",
	"if_frequency", "loop_frequency", "comprehension_frequency", "try_frequency",
	"call_frequency", "verb_ratio_comments", "comments_code_like_ratio_to_total",
	"comments_text_like_ratio_to_total", "identifier_entropy_norm",
	"function_style_homogeneity", "comment_code_overlap_ratio",
}

type population struct {
	count                         int
	mean, squaredOffsets, maximum float64
}

func (p *population) add(value int) {
	p.count++
	x := float64(value)
	delta := x - p.mean
	p.mean += delta / float64(p.count)
	p.squaredOffsets += delta * (x - p.mean)
	p.maximum = max(p.maximum, x)
}

func (p population) std() float64 {
	if p.count == 0 {
		return 0
	}
	return math.Sqrt(max(0, p.squaredOffsets/float64(p.count)))
}

func ratio(count, total int) float64 {
	if total == 0 {
		return 0
	}
	return float64(count) / float64(total)
}

type structureStats struct {
	depths, identifiers                                                 population
	classes, methods, imports, ifs, loops, comprehensions, tries, calls int
	docstrings, annotations, parameters, snake, camel                   int
	names                                                               map[string]int
	tokenNames                                                          map[string]struct{}
}

func (s *pythonStats) features(mi float64, findingCount int) [len(featureNames)]float64 {
	var complexity, length, nesting population
	for _, fn := range s.functions {
		complexity.add(fn.Complexity)
		length.add(fn.Length)
		nesting.add(fn.Nesting)
	}
	loc, fn := s.loc, len(s.functions)
	lineLength := s.lineLengths
	st := s.structure
	verb, code, prose, overlap := s.commentFeatures(lineLength.count)
	return [len(featureNames)]float64{
		mi,
		100 * ratio(findingCount, max(1, loc)),
		float64(fn),
		complexity.mean, complexity.maximum, complexity.std(),
		length.mean, length.maximum, length.std(),
		nesting.mean, nesting.maximum, nesting.std(),
		float64(loc), ratio(loc-lineLength.count, loc),
		lineLength.mean, lineLength.std(), lineLength.maximum,
		float64(s.tokenCount), ratio(len(s.tokens), s.tokenCount), ratio(s.commentCount, loc),
		st.identifiers.mean, st.identifiers.std(),
		ratio(st.snake, st.identifiers.count), ratio(st.camel, st.identifiers.count),
		ratio(st.docstrings, fn+st.classes), ratio(st.annotations, st.parameters+fn),
		float64(st.classes), float64(st.imports), ratio(fn, max(1, loc)), ratio(st.methods, fn),
		st.depths.maximum, st.depths.mean,
		ratio(st.ifs, st.depths.count), ratio(st.loops, st.depths.count), ratio(st.comprehensions, st.depths.count),
		ratio(st.tries, st.depths.count), ratio(st.calls, st.depths.count),
		verb, code, prose, st.identifierEntropy(), s.homogeneity(), overlap,
	}
}

func (s *pythonStats) measureStructure(source string, node *sitter.Node, kind string, frame *scanFrame) {
	if frame.skipAST {
		return
	}
	st := &s.structure
	parent := node.Parent()
	switch kind {
	case "function_definition", "class_definition":
		st.addName(nodeText(source, node.ChildByFieldName("name")))
		if hasDocstring(source, node.ChildByFieldName("body")) {
			st.docstrings++
		}
		if kind == "class_definition" {
			st.classes++
			break
		}
		scope := parent
		if nodeKind(scope) == "decorated_definition" {
			scope = scope.Parent()
		}
		if nodeKind(scope) == "block" && nodeKind(scope.Parent()) == "class_definition" {
			st.methods++
		}
		if node.ChildByFieldName("return_type") != nil {
			st.annotations++
		}
		params := node.ChildByFieldName("parameters")
		for arg := params.NamedChild(0); arg != nil; arg = arg.NextNamedSibling() {
			name := parameterName(arg)
			if name == nil {
				continue
			}
			st.addName(nodeText(source, name))
			st.parameters++
			if arg.ChildByFieldName("type") != nil {
				st.annotations++
			}
		}
	case "import_statement", "import_from_statement", "future_import_statement":
		st.imports++
	case "if_statement", "elif_clause":
		st.ifs++
		s.addProfile(frame.function, 3)
	case "for_statement", "while_statement":
		st.loops++
		s.addProfile(frame.function, 4)
	case "list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression":
		st.comprehensions++
	case "try_statement":
		st.tries++
	case "call":
		st.calls++
		s.addProfile(frame.function, 2)
	case "return_statement":
		s.addProfile(frame.function, 5)
	case "identifier":
		if isDefinitionName(node, parent, frame.kind) {
			return
		}
		if frame.store {
			st.addName(nodeText(source, node))
		}
	}
	if frame.kind == "assignment" || frame.kind == "augmented_assignment" ||
		frame.kind == "for_statement" || frame.kind == "for_in_clause" || frame.kind == "named_expression" {
		field := "left"
		if frame.kind == "named_expression" {
			field = "name"
		}
		target := parent.ChildByFieldName(field)
		frame.store = target != nil && node.Equals(*target)
		if frame.store && kind == "identifier" {
			st.addName(nodeText(source, node))
		}
	}
	if kind == "attribute" || kind == "subscript" {
		frame.store = false
	}

	st.addDepth(source, node, kind, frame)
}

func (s *pythonStats) addProfile(index, dimension int) {
	if index >= 0 {
		s.profiles[index][dimension]++
	}
}

func isDefinitionName(node, parent *sitter.Node, parentKind string) bool {
	switch parentKind {
	case "function_definition", "class_definition", "keyword_argument", "typed_default_parameter", "default_parameter":
		n := parent.ChildByFieldName("name")
		return n != nil && node.Equals(*n)
	case "typed_parameter":
		n := parameterName(parent)
		return n != nil && node.Equals(*n)
	case "attribute":
		n := parent.ChildByFieldName("attribute")
		return n != nil && node.Equals(*n)
	}
	return false
}

func (st *structureStats) addDepth(source string, node *sitter.Node, kind string, frame *scanFrame) {
	depth := frame.astDepth
	switch kind {
	case "block", "decorated_definition", "decorator", "parenthesized_expression", "type", "argument_list",
		"with_clause", "pattern_list", "pair", "else_clause", "finally_clause", "as_pattern_target",
		"positional_separator", "keyword_separator", "if_clause", "string_start", "string_end", "format_specifier":
		return
	case "expression_statement":
		switch nodeKind(node.NamedChild(0)) {
		case "assignment", "augmented_assignment":
			return
		}
	case "identifier":
		switch frame.kind {
		case "parameters", "lambda_parameters":
			st.depths.add(depth)
			return
		case "typed_parameter", "list_splat_pattern", "dictionary_splat_pattern":
			n := node.Parent()
			if par := parameterName(n); par != nil && node.Equals(*par) {
				return
			}
		}
		st.depths.add(depth + 1)
	case "attribute", "subscript", "list", "tuple", "tuple_pattern", "list_pattern", "expression_list",
		"binary_operator", "unary_operator", "boolean_operator", "not_operator", "augmented_assignment":
		st.depths.add(depth + 1)
	case "comparison_operator":
		for i := uint(0); i < node.ChildCount(); i++ {
			if !node.Child(i).IsNamed() {
				st.depths.add(depth + 1)
			}
		}
	case "import_statement", "import_from_statement", "future_import_statement":
		parent := node.ChildByFieldName("module_name")
		for child := node.NamedChild(0); child != nil; child = child.NextNamedSibling() {
			if child.Kind() != "comment" && (parent == nil || !child.Equals(*parent)) {
				st.depths.add(depth + 1)
			}
		}
		frame.skipAST = true
	case "string", "concatenated_string":
		if kind == "string" && !isFormattedString(source, node) ||
			kind == "concatenated_string" && !hasFormattedString(source, node) {
			frame.skipAST = true
		}
	}
	st.depths.add(depth)
	frame.astDepth++
}

func (st *structureStats) addName(name string) {
	if name == "" || isDunder(name) {
		return
	}
	st.identifiers.add(utf8.RuneCountInString(name))
	st.names[name]++
	first, _ := utf8.DecodeRuneInString(name)
	switch {
	case snakeName.MatchString(name):
		st.snake++
	case unicode.IsLower(first) && !strings.ContainsRune(name, '_') && hasUpper(name):
		st.camel++
	}
}

func (st *structureStats) identifierEntropy() float64 {
	total := st.identifiers.count
	if total < 2 {
		return 0
	}
	counts := make([]int, 0, len(st.names))
	for _, count := range st.names {
		counts = append(counts, count)
	}
	slices.Sort(counts)
	result := 0.0
	for _, count := range counts {
		p := ratio(count, total)
		result -= p * math.Log2(p)
	}
	return result / math.Log2(float64(total))
}

func (s *pythonStats) homogeneity() float64 {
	if len(s.functions) <= 1 {
		return float64(len(s.functions))
	}
	var centroid [6]float64
	for i, fn := range s.functions {
		profile := &s.profiles[i]
		profile[0] = float64(fn.Length)
		profile[1] = float64(fn.Complexity)
		for j := range profile {
			profile[j] = math.Log1p(profile[j])
			centroid[j] += profile[j] / float64(len(s.profiles))
		}
	}
	sum := 0.0
	for _, profile := range s.profiles {
		dot, pNorm, cNorm := 0.0, 0.0, 0.0
		for i, x := range profile {
			y := centroid[i]
			dot += x * y
			pNorm += x * x
			cNorm += y * y
		}
		sum += dot / math.Sqrt(pNorm*cNorm)
	}
	return sum / float64(len(s.profiles))
}

func hasDocstring(source string, body *sitter.Node) bool {
	first := firstStatement(body)
	if nodeKind(first) != "expression_statement" {
		return false
	}
	expr := first.NamedChild(0)
	for nodeKind(expr) == "parenthesized_expression" {
		expr = expr.NamedChild(0)
	}
	return (nodeKind(expr) == "string" || nodeKind(expr) == "concatenated_string") && !hasFormattedString(source, expr)
}

func parameterName(arg *sitter.Node) *sitter.Node {
	switch nodeKind(arg) {
	case "identifier":
		return arg
	case "default_parameter", "typed_default_parameter":
		return arg.ChildByFieldName("name")
	case "typed_parameter", "list_splat_pattern", "dictionary_splat_pattern":
		return parameterName(arg.NamedChild(0))
	}
	return nil
}

func isFormattedString(source string, node *sitter.Node) bool {
	start := nodeText(source, node.NamedChild(0))
	prefix := start[:len(start)-len(strings.TrimLeft(start, "bBrRuUfF"))]
	return strings.ContainsAny(prefix, "fF")
}

func hasFormattedString(source string, node *sitter.Node) bool {
	if node.Kind() == "string" {
		start := nodeText(source, node.NamedChild(0))
		return isFormattedString(source, node) || strings.HasPrefix(strings.ToLower(start), "b")
	}
	for child := node.NamedChild(0); child != nil; child = child.NextNamedSibling() {
		if child.Kind() == "string" && hasFormattedString(source, child) {
			return true
		}
	}
	return false
}

func sourcePosition(node *sitter.Node) string {
	return strconv.FormatUint(uint64(node.StartByte()), 10) + ":" + strconv.FormatUint(uint64(node.EndByte()), 10)
}

func isDunder(s string) bool {
	return len(s) >= 4 && strings.HasPrefix(s, "__") && strings.HasSuffix(s, "__")
}

func hasUpper(s string) bool {
	return strings.ContainsFunc(s, unicode.IsUpper)
}

var snakeName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
var captureName = regexp.MustCompile(`^[\pL_][\pL\pN_]*$`)

func simpleCapture(s string) bool {
	return captureName.MatchString(s) && !isKeyword(s)
}

var pythonKeywords = wordsSet(`False None True and as assert async await break class continue def del elif else except finally for from
global if import in is lambda nonlocal not or pass raise return try while with yield`)

func isKeyword(word string) bool {
	_, ok := pythonKeywords[word]
	return ok
}

var codeComments = []*regexp.Regexp{
	regexp.MustCompile(`==|!=|:=|->|::|\+=|-=|\*=|/=|\*\*|//|\b(?:is|in|not)\b`),
	regexp.MustCompile(`^(?:def|class|return|yield|if|elif|else|for|while|with|try|except|finally|raise|assert|import|from|del|global|nonlocal|pass|break|continue|async|await|lambda|match|case)\b`),
	regexp.MustCompile(`^[A-Za-z_][\w.]*(?:\s*,\s*[A-Za-z_][\w.]*)*\s*(?:=|\+=|-=|\*=|/=|//=|%=|\*\*=|&=|\|=|\^=|:=|->)\s*\S`),
	regexp.MustCompile(`[A-Za-z_][\w.]*\([^()]*\)\s*:?\s*$`),
}

func codeLikeComment(comment string) bool {
	for _, pattern := range codeComments {
		if pattern.MatchString(comment) {
			return true
		}
	}
	punctuation := 0
	for _, char := range comment {
		if strings.ContainsRune("=(){}[]<>;", char) {
			punctuation++
			if punctuation >= 2 {
				return true
			}
		}
	}
	return false
}

func (s *pythonStats) commentFeatures(nonBlank int) (verb, code, prose, overlap float64) {
	total, verbs, overlapping, codeLike, textLike := 0, 0, 0, 0, 0
	for _, line := range s.comments {
		comment := strings.TrimSpace(strings.TrimPrefix(line, "#"))
		if comment == "" {
			continue
		}
		if codeLikeComment(comment) {
			codeLike++
		} else {
			textLike++
		}
		for _, word := range strings.FieldsFunc(comment, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
		}) {
			total++
			lower := strings.ToLower(word)
			_, known := verbWords[lower]
			if known || len(lower) > 3 && (strings.HasSuffix(lower, "ing") || strings.HasSuffix(lower, "ed")) {
				verbs++
			}
			if _, found := s.structure.tokenNames[word]; found {
				overlapping++
			}
		}
	}
	return ratio(verbs, total), ratio(codeLike, max(1, nonBlank)), ratio(textLike, max(1, nonBlank)), ratio(overlapping, total)
}

func wordsSet(words string) map[string]struct{} {
	set := make(map[string]struct{})
	for _, word := range strings.Fields(words) {
		set[word] = struct{}{}
	}
	return set
}

var verbWords = wordsSet(`is are was were be been being am has have had do does did will would could should may might must shall can cannot
can't don't doesn't isn't aren't wasn't weren't haven't hasn't hadn't won't wouldn't couldn't shouldn't mustn't
add adds added adding allow allows allowed allowing call calls called calling check checks checked checking compute computes computed computing
configure configures configured configuring convert converts converted converting create creates created creating define defines defined defining
delete deletes deleted deleting detect detects detected detecting enable enables enabled enabling ensure ensures ensured ensuring
evaluate evaluates evaluated evaluating execute executes executed executing extract extracts extracted extracting fetch fetches fetched fetching
filter filters filtered filtering find finds found finding generate generates generated generating get gets got getting give gives gave given giving
handle handles handled handling initialize initializes initialized initializing insert inserts inserted inserting iterate iterates iterated iterating
load loads loaded loading make makes made making map maps mapped mapping merge merges merged merging open opens opened opening
parse parses parsed parsing pass passes passed passing perform performs performed performing print prints printed printing process processes processed processing
provide provides provided providing read reads reading remove removes removed removing render renders rendered rendering replace replaces replaced replacing
require requires required requiring reset resets reset resetting resolve resolves resolved resolving return returns returned returning run runs ran running
save saves saved saving send sends sent sending set sets setting skip skips skipped skipping sort sorts sorted sorting split splits splitting
start starts started starting stop stops stopped stopping store stores stored storing strip strips stripped stripping sum sums summed summing
take takes took taken taking update updates updated updating use uses used using validate validates validated validating
verify verifies verified verifying wrap wraps wrapped wrapping write writes wrote written writing`)

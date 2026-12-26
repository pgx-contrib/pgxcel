// Package pgxcel converts checked CEL expressions into PostgreSQL WHERE
// fragments with positional bind placeholders.
package pgxcel

import (
	"fmt"
	"math"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	"cel.dev/cel-go/common/types"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
)

// comparisonSQL maps cel-go comparison operator names to their SQL
// rendering. The cel-go parser emits "_==_" / "_<_" / etc., which are
// not valid SQL on their own.
var comparisonSQL = map[string]string{
	operators.Equals:        "=",
	operators.NotEquals:     "!=",
	operators.Less:          "<",
	operators.LessEquals:    "<=",
	operators.Greater:       ">",
	operators.GreaterEquals: ">=",
}

// isInfixPredicate reports whether the canonical function fn renders
// as bare infix SQL (no enclosing parentheses). SQL precedence differs
// from CEL's (IN and LIKE bind tighter than =, and = is
// non-associative), so such predicates are parenthesized whenever they
// appear as an operand of another operator.
func isInfixPredicate(fn string) bool {
	if _, ok := comparisonSQL[fn]; ok {
		return true
	}
	switch fn {
	case operators.In, overloads.Contains, overloads.StartsWith, overloads.EndsWith, overloads.Matches:
		return true
	default:
		return false
	}
}

// likeEscaper escapes the LIKE metacharacters in a literal pattern
// using the default backslash escape character.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// Option configures a Where call.
type Option func(*config)

type config struct {
	columns     map[string]string
	functions   map[string]string
	paramOffset int
}

// WithColumns supplies the fail-closed AIP-path → DB-column allow-list.
// Any ident in the AST that is absent from columns causes an error.
// Dotted paths (e.g. "address.city") are looked up by their full path.
// When omitted, every ident in the AST errors.
func WithColumns(columns map[string]string) Option {
	return func(c *config) { c.columns = columns }
}

// WithFunctions registers aliases that are normalized to canonical CEL
// function names before dispatch. Use this to feed in ASTs produced by
// parsers other than cel-go — for example einride/aip-go emits "=" /
// "AND" / "NOT" instead of operators.Equals / LogicalAnd / LogicalNot.
//
// Each map entry is alias → canonical, where canonical is one of the
// names recognized by Where (typically a value from the cel-go
// operators package). Function names absent from the map are used
// unchanged; aliases are not chained.
func WithFunctions(functions map[string]string) Option {
	return func(c *config) { c.functions = functions }
}

// WithParamOffset sets the number of the first emitted placeholder.
// Placeholders are then numbered offset, offset+1, ... so callers can
// splice the fragment into a query that already has earlier bound
// values. Defaults to 1; values below 1 make Where return an error.
func WithParamOffset(n int) Option {
	return func(c *config) { c.paramOffset = n }
}

// Where turns ast into a Postgres boolean expression plus the bound
// positional args. The fragment does not include the WHERE keyword, so
// it can also be spliced into any other boolean context such as HAVING
// or JOIN ... ON. It is not guaranteed to be parenthesized; wrap it
// before combining it with other SQL operators.
//
// ast must be checked (ast.IsChecked() == true) and its output type
// must be bool; anything else returns an error. A nil ast returns
// ("", nil, nil) — the caller decides whether to omit the WHERE
// keyword.
//
// Configure resolution, aliasing and placeholder numbering via
// WithColumns, WithFunctions and WithParamOffset.
func Where(ast *cel.Ast, opts ...Option) (string, []any, error) {
	if ast == nil {
		return "", nil, nil
	}
	checked, err := cel.AstToCheckedExpr(ast)
	if err != nil {
		return "", nil, fmt.Errorf("pgxcel: %w", err)
	}
	if out := ast.OutputType(); !isBoolType(out) {
		return "", nil, fmt.Errorf("pgxcel: expression must evaluate to bool, got %s", out)
	}
	cfg := config{paramOffset: 1}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if cfg.paramOffset < 1 {
		return "", nil, fmt.Errorf("pgxcel: param offset must be at least 1, got %d", cfg.paramOffset)
	}
	t := &transpiler{config: cfg, types: checked.GetTypeMap()}
	sql, err := t.transpile(checked.GetExpr())
	if err != nil {
		return "", nil, fmt.Errorf("pgxcel: %w", err)
	}
	return sql, t.args, nil
}

type transpiler struct {
	config
	args []any
	// types is the checker's expression id → type map. It may be nil,
	// in which case operand type checks are skipped.
	types map[int64]*exprpb.Type
}

// isBoolType reports whether t is bool, nullable bool or dyn.
func isBoolType(t *types.Type) bool {
	if t == nil {
		return false
	}
	return t.IsExactType(types.BoolType) ||
		t.IsExactType(types.NewNullableType(types.BoolType)) ||
		t.Kind() == types.DynKind
}

// checkedType returns the checked type of e, with wrapper types
// unwrapped to their primitive, or nil when e has no checked type.
func (t *transpiler) checkedType(e *exprpb.Expr) *types.Type {
	typ, ok := t.types[e.GetId()]
	if !ok {
		return nil
	}
	if w, ok := typ.GetTypeKind().(*exprpb.Type_Wrapper); ok {
		typ = &exprpb.Type{TypeKind: &exprpb.Type_Primitive{Primitive: w.Wrapper}}
	}
	out, err := types.ExprTypeToType(typ)
	if err != nil {
		return nil
	}
	return out
}

// isDyn reports whether e is checked as dyn or google.protobuf.Any,
// i.e. its concrete type is only known at runtime.
func (t *transpiler) isDyn(e *exprpb.Expr) bool {
	typ := t.checkedType(e)
	return typ != nil && (typ.Kind() == types.DynKind || typ.Kind() == types.AnyKind)
}

// typeOf returns the checked type of e, or nil when it is unknown, dyn
// or google.protobuf.Any.
func (t *transpiler) typeOf(e *exprpb.Expr) *types.Type {
	if t.isDyn(e) {
		return nil
	}
	return t.checkedType(e)
}

// checkSameType rejects operands whose checked types differ. CEL
// permits mixing types through list(dyn) literals or
// cel.CrossTypeNumericComparisons, but Postgres infers a single type
// for both sides and pgx then coerces the bound value (truncating 8.6
// to 8, parsing "8" as 8), silently changing the result. Dyn operands
// pass here; literals compared with them are cast instead (see
// castLiteral).
func (t *transpiler) checkSameType(a, b *exprpb.Expr) error {
	ta, tb := t.typeOf(a), t.typeOf(b)
	if ta == nil || tb == nil || ta.IsExactType(tb) {
		return nil
	}
	return fmt.Errorf("cannot compare %s with %s", ta, tb)
}

// literalType returns the Postgres type of e when e renders as a single
// bound literal. Literals get an explicit cast when Postgres cannot
// infer their CEL type from the other operand: when it is another
// placeholder, or a dyn value whose column type may differ (binding
// 8.6 against a bigint column would truncate it).
func (t *transpiler) literalType(e *exprpb.Expr) (string, bool) {
	switch v := e.ExprKind.(type) {
	case *exprpb.Expr_ConstExpr:
		switch v.ConstExpr.ConstantKind.(type) {
		case *exprpb.Constant_StringValue:
			return "text", true
		case *exprpb.Constant_Int64Value:
			return "bigint", true
		case *exprpb.Constant_Uint64Value:
			return "numeric", true
		case *exprpb.Constant_DoubleValue:
			return "double precision", true
		case *exprpb.Constant_BoolValue:
			return "boolean", true
		}
	case *exprpb.Expr_CallExpr:
		call := t.resolve(v.CallExpr)
		switch call.Function {
		case overloads.TypeConvertTimestamp:
			return "timestamptz", true
		case overloads.TypeConvertDuration:
			return "interval", true
		case operators.Negate:
			if len(call.Args) == 1 {
				return t.literalType(call.Args[0])
			}
		}
	}
	return "", false
}

// castLiteral appends an explicit cast to sql, the rendering of e, when
// e is a bound literal and every one of others is a literal or dyn.
func (t *transpiler) castLiteral(sql string, e *exprpb.Expr, others ...*exprpb.Expr) string {
	typ, ok := t.literalType(e)
	if !ok {
		return sql
	}
	for _, o := range others {
		if _, ok := t.literalType(o); !ok && !t.isDyn(o) {
			return sql
		}
	}
	return sql + "::" + typ
}

func (t *transpiler) placeholder(v any) string {
	t.args = append(t.args, v)
	return fmt.Sprintf("$%d", t.paramOffset+len(t.args)-1)
}

func (t *transpiler) transpile(e *exprpb.Expr) (string, error) {
	switch v := e.ExprKind.(type) {
	case *exprpb.Expr_ConstExpr:
		return t.transpileConst(v.ConstExpr)
	case *exprpb.Expr_SelectExpr:
		if v.SelectExpr.TestOnly {
			return "", fmt.Errorf("has() is not supported")
		}
		return t.transpileIdent(e)
	case *exprpb.Expr_IdentExpr:
		return t.transpileIdent(e)
	case *exprpb.Expr_CallExpr:
		return t.transpileCall(v.CallExpr)
	default:
		return "", fmt.Errorf("unsupported expression kind %T", v)
	}
}

func (t *transpiler) transpileIdent(e *exprpb.Expr) (string, error) {
	path, ok := identPath(e)
	if !ok {
		return "", fmt.Errorf("unsupported identifier expression %T", e.ExprKind)
	}
	col, ok := t.columns[path]
	if !ok {
		return "", fmt.Errorf("unknown field %q", path)
	}
	return quoteIdent(col)
}

// identPath reconstructs a dotted path (e.g. "address.city") from a
// chain of Ident/Select expressions. Returns false if the expression is
// not a pure identifier chain.
func identPath(e *exprpb.Expr) (string, bool) {
	switch v := e.ExprKind.(type) {
	case *exprpb.Expr_IdentExpr:
		return v.IdentExpr.Name, true
	case *exprpb.Expr_SelectExpr:
		op, ok := identPath(v.SelectExpr.Operand)
		if !ok {
			return "", false
		}
		return op + "." + v.SelectExpr.Field, true
	default:
		return "", false
	}
}

func (t *transpiler) transpileConst(c *exprpb.Constant) (string, error) {
	switch v := c.ConstantKind.(type) {
	case *exprpb.Constant_StringValue:
		return t.placeholder(v.StringValue), nil
	case *exprpb.Constant_Int64Value:
		return t.placeholder(v.Int64Value), nil
	case *exprpb.Constant_Uint64Value:
		return t.placeholder(v.Uint64Value), nil
	case *exprpb.Constant_DoubleValue:
		return t.placeholder(v.DoubleValue), nil
	case *exprpb.Constant_BoolValue:
		return t.placeholder(v.BoolValue), nil
	default:
		return "", fmt.Errorf("unsupported constant kind %T", v)
	}
}

// operand transpiles e for use as an operand of an infix operator,
// parenthesizing it when it is itself a bare infix predicate.
func (t *transpiler) operand(e *exprpb.Expr) (string, error) {
	s, err := t.transpile(e)
	if err != nil {
		return "", err
	}
	if c, ok := e.ExprKind.(*exprpb.Expr_CallExpr); ok && isInfixPredicate(t.resolve(c.CallExpr).Function) {
		return "(" + s + ")", nil
	}
	return s, nil
}

// operands transpiles the two sides of an infix operator via operand.
func (t *transpiler) operands(lhsExpr, rhsExpr *exprpb.Expr) (lhs, rhs string, err error) {
	if lhs, err = t.operand(lhsExpr); err != nil {
		return "", "", err
	}
	if rhs, err = t.operand(rhsExpr); err != nil {
		return "", "", err
	}
	return lhs, rhs, nil
}

// resolve returns call with its function name normalized through the
// WithFunctions aliases.
func (t *transpiler) resolve(call *exprpb.Expr_Call) *exprpb.Expr_Call {
	alias, ok := t.functions[call.Function]
	if !ok {
		return call
	}
	return &exprpb.Expr_Call{
		Target:   call.Target,
		Function: alias,
		Args:     call.Args,
	}
}

func (t *transpiler) transpileCall(call *exprpb.Expr_Call) (string, error) {
	call = t.resolve(call)
	if op, ok := comparisonSQL[call.Function]; ok {
		return t.transpileComparison(call, op)
	}
	switch call.Function {
	case operators.LogicalAnd:
		return t.transpileBinary(call, "AND")

	case operators.LogicalOr:
		return t.transpileBinary(call, "OR")

	case operators.In:
		return t.transpileIn(call)

	case operators.LogicalNot:
		if len(call.Args) != 1 {
			return "", fmt.Errorf("NOT expects 1 argument, got %d", len(call.Args))
		}
		operand, err := t.transpile(call.Args[0])
		if err != nil {
			return "", err
		}
		return "(NOT " + operand + ")", nil

	case overloads.Contains:
		return t.transpileLike(call, true, true)
	case overloads.StartsWith:
		return t.transpileLike(call, false, true)
	case overloads.EndsWith:
		return t.transpileLike(call, true, false)
	case overloads.Matches:
		return t.transpileMatches(call)

	case overloads.TypeConvertTimestamp:
		return t.transpileTimeFunc(call, parseTimestamp)

	case overloads.TypeConvertDuration:
		return t.transpileTimeFunc(call, parseDuration)

	case operators.Negate:
		return t.transpileUnaryMinus(call)

	default:
		return "", fmt.Errorf("unsupported function %q", call.Function)
	}
}

// transpileComparison handles =, !=, <, <=, >, >=. Each side may be an
// identifier (resolved through the column map) or a literal (bound as a
// placeholder). Column-to-column comparisons are supported.
func (t *transpiler) transpileComparison(call *exprpb.Expr_Call, op string) (string, error) {
	if len(call.Args) != 2 {
		return "", fmt.Errorf("%s expects 2 arguments, got %d", op, len(call.Args))
	}
	if err := t.checkSameType(call.Args[0], call.Args[1]); err != nil {
		return "", err
	}
	lhs, rhs, err := t.operands(call.Args[0], call.Args[1])
	if err != nil {
		return "", err
	}
	lhs = t.castLiteral(lhs, call.Args[0], call.Args[1])
	if t.isDyn(call.Args[0]) {
		rhs = t.castLiteral(rhs, call.Args[1])
	}
	return lhs + " " + op + " " + rhs, nil
}

func (t *transpiler) transpileBinary(call *exprpb.Expr_Call, op string) (string, error) {
	if len(call.Args) != 2 {
		return "", fmt.Errorf("%s expects 2 arguments, got %d", op, len(call.Args))
	}
	lhs, err := t.transpile(call.Args[0])
	if err != nil {
		return "", err
	}
	rhs, err := t.transpile(call.Args[1])
	if err != nil {
		return "", err
	}
	return "(" + lhs + " " + op + " " + rhs + ")", nil
}

// transpileIn renders `x in [a, b, c]` as `x IN ($1, $2, $3)`. The
// right-hand side must be a list literal; an empty list yields `FALSE`
// since `x IN ()` is not valid SQL. Each element is recursively
// transpiled, so list members may be constants or column references.
func (t *transpiler) transpileIn(call *exprpb.Expr_Call) (string, error) {
	if len(call.Args) != 2 {
		return "", fmt.Errorf("in expects 2 arguments, got %d", len(call.Args))
	}
	mark := len(t.args)
	lhs, err := t.operand(call.Args[0])
	if err != nil {
		return "", err
	}
	list, ok := call.Args[1].ExprKind.(*exprpb.Expr_ListExpr)
	if !ok {
		return "", fmt.Errorf("in requires a list literal on the right-hand side")
	}
	elems := list.ListExpr.GetElements()
	if len(elems) == 0 {
		// lhs is still validated above (fail closed on unknown fields),
		// but any args it bound must be dropped: they are unreferenced.
		t.args = t.args[:mark]
		return "FALSE", nil
	}
	for _, e := range elems {
		if err := t.checkSameType(call.Args[0], e); err != nil {
			return "", err
		}
	}
	lhs = t.castLiteral(lhs, call.Args[0], elems...)
	dyn := t.isDyn(call.Args[0])
	parts := make([]string, len(elems))
	for i, e := range elems {
		s, err := t.transpile(e)
		if err != nil {
			return "", err
		}
		if dyn {
			s = t.castLiteral(s, e)
		}
		parts[i] = s
	}
	return lhs + " IN (" + strings.Join(parts, ", ") + ")", nil
}

// transpileLike renders the cel-go string membership functions
// (string.contains, string.startsWith, string.endsWith) as SQL LIKE
// patterns. leadingPct/trailingPct control the wildcard placement:
//
//	contains:   leading=true  trailing=true   →  LIKE '%' || rhs || '%'
//	startsWith: leading=false trailing=true   →  LIKE rhs || '%'
//	endsWith:   leading=true  trailing=false  →  LIKE '%' || rhs
//
// A string-literal argument has its LIKE metacharacters (%, _, \)
// escaped before binding so it matches literally, as in CEL. Any other
// argument is escaped in SQL via replace(), using E'...' escape strings so the
// backslashes parse the same regardless of standard_conforming_strings.
//
// Accepts both the method-style call (`s.contains(x)` → Target=s,
// Args=[x]) and the function-style call (`contains(s, x)` → Target=nil,
// Args=[s, x]) so callers that synthesize ASTs from non-cel-go parsers
// (via WithFunctions aliases) work without an extra rewrite step.
func (t *transpiler) transpileLike(call *exprpb.Expr_Call, leadingPct, trailingPct bool) (string, error) {
	lhsExpr, rhsExpr, err := stringMethodArgs(call)
	if err != nil {
		return "", err
	}
	lhs, err := t.operand(lhsExpr)
	if err != nil {
		return "", err
	}
	lhs = t.castLiteral(lhs, lhsExpr)
	var rhs string
	if s, ok := stringLiteral(rhsExpr); ok {
		rhs = t.placeholder(likeEscaper.Replace(s))
	} else {
		rhs, err = t.operand(rhsExpr)
		if err != nil {
			return "", err
		}
		rhs = `replace(replace(replace(` + rhs + `, E'\\', E'\\\\'), '%', E'\\%'), '_', E'\\_')`
	}
	var sb strings.Builder
	sb.WriteString(lhs)
	sb.WriteString(" LIKE ")
	if leadingPct {
		sb.WriteString("'%' || ")
	}
	sb.WriteString(rhs)
	if trailingPct {
		sb.WriteString(" || '%'")
	}
	return sb.String(), nil
}

// transpileMatches renders string.matches(re) as POSIX regex (`~`).
func (t *transpiler) transpileMatches(call *exprpb.Expr_Call) (string, error) {
	lhsExpr, rhsExpr, err := stringMethodArgs(call)
	if err != nil {
		return "", err
	}
	lhs, rhs, err := t.operands(lhsExpr, rhsExpr)
	if err != nil {
		return "", err
	}
	lhs = t.castLiteral(lhs, lhsExpr)
	return lhs + " ~ " + rhs, nil
}

// stringMethodArgs unpacks a CEL string method call into (receiver,
// argument) regardless of whether the AST uses the method form (Target
// set, one Arg) or the function form (no Target, two Args).
func stringMethodArgs(call *exprpb.Expr_Call) (lhs, rhs *exprpb.Expr, err error) {
	if call.Target != nil {
		if len(call.Args) != 1 {
			return nil, nil, fmt.Errorf("%s expects 1 argument, got %d", call.Function, len(call.Args))
		}
		return call.Target, call.Args[0], nil
	}
	if len(call.Args) != 2 {
		return nil, nil, fmt.Errorf("%s expects 2 arguments, got %d", call.Function, len(call.Args))
	}
	return call.Args[0], call.Args[1], nil
}

// transpileTimeFunc binds timestamp("...") / duration("...") literals
// as concrete time.Time / time.Duration values so drivers can marshal
// them natively. The CEL argument must be a string constant.
func (t *transpiler) transpileTimeFunc(
	call *exprpb.Expr_Call,
	parse func(string) (any, error),
) (string, error) {
	if len(call.Args) != 1 {
		return "", fmt.Errorf("%s expects 1 argument, got %d", call.Function, len(call.Args))
	}
	s, ok := stringLiteral(call.Args[0])
	if !ok {
		return "", fmt.Errorf("%s argument must be a string literal", call.Function)
	}
	v, err := parse(s)
	if err != nil {
		return "", fmt.Errorf("%s: %w", call.Function, err)
	}
	return t.placeholder(v), nil
}

// transpileUnaryMinus folds -<literal> into a single signed
// placeholder. Negating anything else (e.g. -column) is rejected.
func (t *transpiler) transpileUnaryMinus(call *exprpb.Expr_Call) (string, error) {
	if len(call.Args) != 1 {
		return "", fmt.Errorf("unary minus expects 1 argument, got %d", len(call.Args))
	}
	c, ok := call.Args[0].ExprKind.(*exprpb.Expr_ConstExpr)
	if !ok {
		return "", fmt.Errorf("unary minus requires a numeric literal")
	}
	switch v := c.ConstExpr.ConstantKind.(type) {
	case *exprpb.Constant_Int64Value:
		if v.Int64Value == math.MinInt64 {
			return "", fmt.Errorf("unary minus overflows int64")
		}
		return t.placeholder(-v.Int64Value), nil
	case *exprpb.Constant_DoubleValue:
		return t.placeholder(-v.DoubleValue), nil
	default:
		return "", fmt.Errorf("unary minus requires a numeric literal")
	}
}

func stringLiteral(e *exprpb.Expr) (string, bool) {
	c, ok := e.ExprKind.(*exprpb.Expr_ConstExpr)
	if !ok {
		return "", false
	}
	s, ok := c.ConstExpr.ConstantKind.(*exprpb.Constant_StringValue)
	if !ok {
		return "", false
	}
	return s.StringValue, true
}

// parseTimestamp parses an RFC 3339 timestamp and normalizes it to UTC.
// pgx drops the zone when binding to a timestamp (without time zone)
// column, so a non-UTC offset would otherwise select a different
// instant than CEL does. Sub-microsecond precision, which Postgres
// would silently truncate, is rejected.
func parseTimestamp(s string) (any, error) {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil, err
	}
	if ts.Nanosecond()%int(time.Microsecond) != 0 {
		return nil, fmt.Errorf("%q has sub-microsecond precision, which a Postgres timestamp cannot represent", s)
	}
	return ts.UTC(), nil
}

// parseDuration parses a duration, rejecting sub-microsecond precision
// that a Postgres interval would silently truncate.
func parseDuration(s string) (any, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return nil, err
	}
	if d%time.Microsecond != 0 {
		return nil, fmt.Errorf("%q has sub-microsecond precision, which a Postgres interval cannot represent", s)
	}
	return d, nil
}

// quoteIdent quotes each dot-separated segment of a column path as a
// Postgres identifier. Embedded double quotes are escaped by doubling,
// matching pg_quote_ident semantics. Empty column names or empty
// dot-separated segments are rejected.
func quoteIdent(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("empty column name")
	}
	parts := strings.Split(path, ".")
	out := make([]string, len(parts))
	for i, p := range parts {
		if p == "" {
			return "", fmt.Errorf("empty identifier segment in column %q", path)
		}
		out[i] = `"` + strings.ReplaceAll(p, `"`, `""`) + `"`
	}
	return strings.Join(out, "."), nil
}

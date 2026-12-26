package pgxcel

import (
	"math"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/overloads"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
)

var _ = Describe("Where", func() {
	It("emits an equality predicate with a bound arg", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"name" = $1`))
		Expect(args).To(Equal([]any{"Alice"}))
	})

	It("maps AIP paths to their backing DB columns", func() {
		ast := mustCompile(`title == "The Go Programming Language"`, cel.Variable("title", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"title": "book_title"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"book_title" = $1`))
		Expect(args).To(Equal([]any{"The Go Programming Language"}))
	})

	It("returns empty when ast is nil", func() {
		where, args, err := Where(nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(BeEmpty())
		Expect(args).To(BeEmpty())
	})

	It("rejects an unchecked AST", func() {
		env, err := cel.NewEnv()
		Expect(err).NotTo(HaveOccurred())
		ast, iss := env.Parse(`1 == 1`)
		Expect(iss.Err()).NotTo(HaveOccurred())
		_, _, err = Where(ast)
		Expect(err).To(MatchError(ContainSubstring("unchecked ast")))
	})

	It("returns rhs error from a comparison", func() {
		ast := mustCompile(`id == other`,
			cel.Variable("id", cel.IntType),
			cel.Variable("other", cel.IntType))
		_, _, err := Where(ast, WithColumns(map[string]string{"id": "id"}))
		Expect(err).To(MatchError(`pgxcel: unknown field "other"`))
	})

	It("combines AND with parentheses per branch", func() {
		ast := mustCompile(`name == "Alice" && age > 30`,
			cel.Variable("name", cel.StringType),
			cel.Variable("age", cel.IntType))
		where, args, err := Where(ast,
			WithColumns(map[string]string{"name": "name", "age": "age"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`("name" = $1 AND "age" > $2)`))
		Expect(args).To(Equal([]any{"Alice", int64(30)}))
	})

	It("combines OR with parentheses per branch", func() {
		ast := mustCompile(`name == "Alice" || name == "Bob"`, cel.Variable("name", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`("name" = $1 OR "name" = $2)`))
		Expect(args).To(Equal([]any{"Alice", "Bob"}))
	})

	It("wraps NOT in parentheses", func() {
		ast := mustCompile(`!(name == "Alice")`, cel.Variable("name", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`(NOT "name" = $1)`))
		Expect(args).To(Equal([]any{"Alice"}))
	})

	It("binds timestamp literals as time.Time", func() {
		ast := mustCompile(`create_time > timestamp("2025-01-02T03:04:05Z")`,
			cel.Variable("create_time", cel.TimestampType))
		where, args, err := Where(ast,
			WithColumns(map[string]string{"create_time": "created_at"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"created_at" > $1`))
		Expect(args).To(HaveLen(1))
		Expect(args[0]).To(BeAssignableToTypeOf(time.Time{}))
		Expect(args[0].(time.Time)).To(BeTemporally("==", time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)))
	})

	It("binds duration literals as time.Duration", func() {
		ast := mustCompile(`timeout > duration("1h30m")`,
			cel.Variable("timeout", cel.DurationType))
		where, args, err := Where(ast, WithColumns(map[string]string{"timeout": "timeout"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"timeout" > $1`))
		Expect(args).To(Equal([]any{90 * time.Minute}))
	})

	It("folds unary minus on numeric literals", func() {
		ast := mustCompile(`balance > -5`, cel.Variable("balance", cel.IntType))
		where, args, err := Where(ast, WithColumns(map[string]string{"balance": "balance"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"balance" > $1`))
		Expect(args).To(Equal([]any{int64(-5)}))
	})

	It("renders `in` over a list literal as SQL IN", func() {
		ast := mustCompile(`name in ["Alice", "Bob", "Carol"]`,
			cel.Variable("name", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"name" IN ($1, $2, $3)`))
		Expect(args).To(Equal([]any{"Alice", "Bob", "Carol"}))
	})

	It("supports comparisons between two columns", func() {
		ast := mustCompile(`updated > created`,
			cel.Variable("updated", cel.TimestampType),
			cel.Variable("created", cel.TimestampType))
		where, args, err := Where(ast,
			WithColumns(map[string]string{"updated": "updated_at", "created": "created_at"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"updated_at" > "created_at"`))
		Expect(args).To(BeEmpty())
	})

	It("starts placeholders at 1 by default", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		where, _, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"name" = $1`))
	})

	It("propagates a custom WithParamOffset through every placeholder", func() {
		ast := mustCompile(`name == "Alice" && age > 30`,
			cel.Variable("name", cel.StringType),
			cel.Variable("age", cel.IntType))
		where, args, err := Where(ast,
			WithColumns(map[string]string{"name": "name", "age": "age"}),
			WithParamOffset(5))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`("name" = $5 AND "age" > $6)`))
		Expect(args).To(Equal([]any{"Alice", int64(30)}))
	})

	It("fails closed when a filter field is not in columns", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		_, _, err := Where(ast, WithColumns(map[string]string{"other": "other"}))
		Expect(err).To(MatchError(ContainSubstring(`unknown field "name"`)))
	})

	It("fails closed when WithColumns is omitted", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		_, _, err := Where(ast)
		Expect(err).To(MatchError(ContainSubstring(`unknown field "name"`)))
	})

	It("rejects a param offset below 1", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		_, _, err := Where(ast, WithColumns(map[string]string{"name": "name"}), WithParamOffset(0))
		Expect(err).To(MatchError(ContainSubstring("param offset must be at least 1, got 0")))
	})

	It("parenthesizes a comparison used as a comparison operand", func() {
		ast := mustCompile(`(a == 1) == (b == 2)`,
			cel.Variable("a", cel.IntType),
			cel.Variable("b", cel.IntType))
		where, args, err := Where(ast, WithColumns(map[string]string{"a": "a", "b": "b"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`("a" = $1) = ("b" = $2)`))
		Expect(args).To(Equal([]any{int64(1), int64(2)}))
	})

	It("parenthesizes a comparison used as the lhs of `in`", func() {
		ast := mustCompile(`(a < b) in [true]`,
			cel.Variable("a", cel.IntType),
			cel.Variable("b", cel.IntType))
		where, args, err := Where(ast, WithColumns(map[string]string{"a": "a", "b": "b"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`("a" < "b") IN ($1)`))
		Expect(args).To(Equal([]any{true}))
	})

	It("escapes LIKE metacharacters in a string literal", func() {
		ast := mustCompile(`name.contains("50%_\\")`, cel.Variable("name", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"name" LIKE '%' || $1 || '%'`))
		Expect(args).To(Equal([]any{`50\%\_\\`}))
	})

	It("escapes LIKE metacharacters in SQL for a column argument", func() {
		ast := mustCompile(`name.startsWith(prefix)`,
			cel.Variable("name", cel.StringType),
			cel.Variable("prefix", cel.StringType))
		where, args, err := Where(ast, WithColumns(map[string]string{"name": "name", "prefix": "prefix"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"name" LIKE replace(replace(replace("prefix", E'\\', E'\\\\'), '%', E'\\%'), '_', E'\\_') || '%'`))
		Expect(args).To(BeEmpty())
	})

	It("rejects the has() macro", func() {
		ast := mustCompile(`has(m.k)`, cel.Variable("m", cel.MapType(cel.StringType, cel.StringType)))
		_, _, err := Where(ast, WithColumns(map[string]string{"m.k": "m_k"}))
		Expect(err).To(MatchError(ContainSubstring("has() is not supported")))
	})

	It("drops args bound by the lhs of an empty `in`", func() {
		ast := mustCompile(`timestamp("2025-01-02T03:04:05Z") in [] || a == 1`,
			cel.Variable("a", cel.IntType))
		where, args, err := Where(ast, WithColumns(map[string]string{"a": "a"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`(FALSE OR "a" = $1)`))
		Expect(args).To(Equal([]any{int64(1)}))
	})

	It("rejects a non-bool expression", func() {
		ast := mustCompile(`name`, cel.Variable("name", cel.StringType))
		_, _, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
		Expect(err).To(MatchError("pgxcel: expression must evaluate to bool, got string"))
	})

	It("rejects a mixed-type `in` list", func() {
		ast := mustCompile(`age in [8.6, 1]`, cel.Variable("age", cel.IntType))
		_, _, err := Where(ast, WithColumns(map[string]string{"age": "age"}))
		Expect(err).To(MatchError(ContainSubstring("cannot compare int with double")))
	})

	It("rejects a cross-type numeric comparison", func() {
		env, err := cel.NewEnv(cel.Variable("age", cel.IntType), cel.CrossTypeNumericComparisons(true))
		Expect(err).NotTo(HaveOccurred())
		ast, iss := env.Compile(`age < 8.6`)
		Expect(iss.Err()).NotTo(HaveOccurred())
		_, _, err = Where(ast, WithColumns(map[string]string{"age": "age"}))
		Expect(err).To(MatchError(ContainSubstring("cannot compare int with double")))
	})

	It("compares a nullable column with a literal of its primitive type", func() {
		ast := mustCompile(`age == 1`, cel.Variable("age", cel.NullableType(cel.IntType)))
		where, args, err := Where(ast, WithColumns(map[string]string{"age": "age"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"age" = $1`))
		Expect(args).To(Equal([]any{int64(1)}))
	})

	It("normalizes timestamp literals to UTC", func() {
		ast := mustCompile(`ts == timestamp("2025-01-02T03:04:05+02:00")`,
			cel.Variable("ts", cel.TimestampType))
		_, args, err := Where(ast, WithColumns(map[string]string{"ts": "ts"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(args).To(Equal([]any{time.Date(2025, 1, 2, 1, 4, 5, 0, time.UTC)}))
	})

	It("rejects timestamps with sub-microsecond precision", func() {
		ast := mustCompile(`ts >= timestamp("2025-01-02T01:04:05.0000005Z")`, cel.Variable("ts", cel.TimestampType))
		_, _, err := Where(ast, WithColumns(map[string]string{"ts": "ts"}))
		Expect(err).To(MatchError(ContainSubstring("sub-microsecond precision")))
	})

	DescribeTable("casts literals compared with a dyn operand",
		func(src string, typ *cel.Type, expected string) {
			ast := mustCompile(src, cel.Variable("x", typ))
			where, _, err := Where(ast, WithColumns(map[string]string{"x": "x"}))
			Expect(err).NotTo(HaveOccurred())
			Expect(where).To(Equal(expected))
		},
		Entry("comparison", `x == 8.6`, cel.DynType, `"x" = $1::double precision`),
		Entry("negated literal", `x < -1`, cel.DynType, `"x" < $1::bigint`),
		Entry("in list", `x in [1, "8"]`, cel.DynType, `"x" IN ($1::bigint, $2::text)`),
		Entry("literal lhs", `8.6 == x`, cel.DynType, `$1::double precision = "x"`),
		Entry("google.protobuf.Any", `x == 1`, cel.AnyType, `"x" = $1::bigint`),
	)

	It("rejects durations with sub-microsecond precision", func() {
		ast := mustCompile(`d == duration("1ns")`, cel.Variable("d", cel.DurationType))
		_, _, err := Where(ast, WithColumns(map[string]string{"d": "d"}))
		Expect(err).To(MatchError(ContainSubstring("sub-microsecond precision")))
	})

	It("casts the lhs of a comparison between two literals", func() {
		ast := mustCompile(`2 < 10`)
		where, args, err := Where(ast)
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`$1::bigint < $2`))
		Expect(args).To(Equal([]any{int64(2), int64(10)}))
	})

	It("casts the lhs of `in` when every operand is a literal", func() {
		ast := mustCompile(`-1 in [1, 2]`)
		where, args, err := Where(ast)
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`$1::bigint IN ($2, $3)`))
		Expect(args).To(Equal([]any{int64(-1), int64(1), int64(2)}))
	})

	It("does not cast a literal compared with a column", func() {
		ast := mustCompile(`timestamp("2025-01-02T03:04:05Z") < ts`, cel.Variable("ts", cel.TimestampType))
		where, _, err := Where(ast, WithColumns(map[string]string{"ts": "ts"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`$1 < "ts"`))
	})

	DescribeTable("renders string functions end to end",
		func(src, expected string, arg any) {
			ast := mustCompile(src, cel.Variable("name", cel.StringType))
			where, args, err := Where(ast, WithColumns(map[string]string{"name": "name"}))
			Expect(err).NotTo(HaveOccurred())
			Expect(where).To(Equal(expected))
			Expect(args).To(Equal([]any{arg}))
		},
		Entry("startsWith", `name.startsWith("a_")`, `"name" LIKE $1 || '%'`, `a\_`),
		Entry("endsWith", `name.endsWith("%z")`, `"name" LIKE '%' || $1`, `\%z`),
		Entry("matches", `name.matches("^a.*")`, `"name" ~ $1`, "^a.*"),
		Entry("literal receiver", `"abc".contains(name)`,
			`$1::text LIKE '%' || replace(replace(replace("name", E'\\', E'\\\\'), '%', E'\\%'), '_', E'\\_') || '%'`, "abc"),
	)

	DescribeTable("binds numeric literals end to end",
		func(src string, typ *cel.Type, arg any) {
			ast := mustCompile(src, cel.Variable("n", typ))
			where, args, err := Where(ast, WithColumns(map[string]string{"n": "n"}))
			Expect(err).NotTo(HaveOccurred())
			Expect(where).To(Equal(`"n" < $1`))
			Expect(args).To(Equal([]any{arg}))
		},
		Entry("uint", `n < 5u`, cel.UintType, uint64(5)),
		Entry("double", `n < 2.5`, cel.DoubleType, 2.5),
	)

	It("resolves a dotted map path end to end", func() {
		ast := mustCompile(`address.city == "Sofia"`,
			cel.Variable("address", cel.MapType(cel.StringType, cel.StringType)))
		where, args, err := Where(ast, WithColumns(map[string]string{"address.city": "addresses.city"}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"addresses"."city" = $1`))
		Expect(args).To(Equal([]any{"Sofia"}))
	})

	It("applies WithFunctions aliases, including operand parenthesization", func() {
		ident := func(id int64, name string) *exprpb.Expr {
			return &exprpb.Expr{Id: id, ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: name}}}
		}
		eq := func(id int64, lhs, rhs *exprpb.Expr) *exprpb.Expr {
			return &exprpb.Expr{Id: id, ExprKind: &exprpb.Expr_CallExpr{CallExpr: &exprpb.Expr_Call{
				Function: "=", Args: []*exprpb.Expr{lhs, rhs},
			}}}
		}
		boolType := &exprpb.Type{TypeKind: &exprpb.Type_Primitive{Primitive: exprpb.Type_BOOL}}
		ast := cel.CheckedExprToAst(&exprpb.CheckedExpr{
			Expr:    eq(1, eq(2, ident(3, "a"), ident(4, "b")), ident(5, "c")),
			TypeMap: map[int64]*exprpb.Type{1: boolType},
		})
		where, args, err := Where(ast,
			WithColumns(map[string]string{"a": "a", "b": "b", "c": "c"}),
			WithFunctions(map[string]string{"=": operators.Equals}))
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`("a" = "b") = "c"`))
		Expect(args).To(BeEmpty())
	})
})

var _ = Describe("transpiler internals", func() {
	Describe("transpile", func() {
		It("errors on an unsupported expression kind", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpile(&exprpb.Expr{
				ExprKind: &exprpb.Expr_ListExpr{ListExpr: &exprpb.Expr_CreateList{}},
			})
			Expect(err).To(MatchError(ContainSubstring("unsupported expression kind")))
		})

		It("errors when a Select operand is not an identifier chain", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpile(&exprpb.Expr{
				ExprKind: &exprpb.Expr_SelectExpr{
					SelectExpr: &exprpb.Expr_Select{
						Operand: &exprpb.Expr{
							ExprKind: &exprpb.Expr_ListExpr{ListExpr: &exprpb.Expr_CreateList{}},
						},
						Field: "x",
					},
				},
			})
			Expect(err).To(MatchError(ContainSubstring("unsupported identifier expression")))
		})

		It("resolves a dotted Select path through the column map", func() {
			t := &transpiler{config: config{
				columns:     map[string]string{"address.city": "addr.city"},
				paramOffset: 1,
			}}
			out, err := t.transpile(&exprpb.Expr{
				ExprKind: &exprpb.Expr_SelectExpr{
					SelectExpr: &exprpb.Expr_Select{
						Operand: &exprpb.Expr{
							ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "address"}},
						},
						Field: "city",
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal(`"addr"."city"`))
		})
	})

	Describe("transpileConst", func() {
		It("binds a uint64 value", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			out, err := t.transpileConst(&exprpb.Constant{
				ConstantKind: &exprpb.Constant_Uint64Value{Uint64Value: 42},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("$1"))
			Expect(t.args).To(Equal([]any{uint64(42)}))
		})

		It("binds a double value", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			out, err := t.transpileConst(&exprpb.Constant{
				ConstantKind: &exprpb.Constant_DoubleValue{DoubleValue: 3.14},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("$1"))
			Expect(t.args).To(Equal([]any{3.14}))
		})

		It("binds a bool value", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			out, err := t.transpileConst(&exprpb.Constant{
				ConstantKind: &exprpb.Constant_BoolValue{BoolValue: true},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("$1"))
			Expect(t.args).To(Equal([]any{true}))
		})

		It("respects paramOffset for the first placeholder", func() {
			t := &transpiler{config: config{paramOffset: 5}}
			out, err := t.transpileConst(&exprpb.Constant{
				ConstantKind: &exprpb.Constant_Int64Value{Int64Value: 1},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("$5"))
		})

		It("errors on an unsupported constant kind", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileConst(&exprpb.Constant{
				ConstantKind: &exprpb.Constant_NullValue{},
			})
			Expect(err).To(MatchError(ContainSubstring("unsupported constant kind")))
		})
	})

	Describe("transpileCall", func() {
		It("errors on an unsupported function", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: "unknown"})
			Expect(err).To(MatchError(ContainSubstring("unsupported function")))
		})

		It("rejects unary minus on a non-literal operand", func() {
			t := &transpiler{config: config{paramOffset: 1, columns: map[string]string{"age": "age"}}}
			ident := &exprpb.Expr{
				ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "age"}},
			}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: "-_", Args: []*exprpb.Expr{ident}})
			Expect(err).To(MatchError(ContainSubstring("unary minus requires a numeric literal")))
		})

		It("rejects unary minus with the wrong arity", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: "-_"})
			Expect(err).To(MatchError(ContainSubstring("unary minus expects 1 argument")))
		})

		It("rejects unary minus on a non-numeric literal", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "-_",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_StringValue{StringValue: "x"},
						},
					},
				}},
			})
			Expect(err).To(MatchError(ContainSubstring("unary minus requires a numeric literal")))
		})

		It("folds unary minus on an int64 literal", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			out, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "-_",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_Int64Value{Int64Value: 7},
						},
					},
				}},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("$1"))
			Expect(t.args).To(Equal([]any{int64(-7)}))
		})

		It("rejects unary minus that overflows int64", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "-_",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_Int64Value{Int64Value: math.MinInt64},
						},
					},
				}},
			})
			Expect(err).To(MatchError("unary minus overflows int64"))
		})

		It("folds unary minus on a double literal", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			out, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "-_",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_DoubleValue{DoubleValue: 2.5},
						},
					},
				}},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("$1"))
			Expect(t.args).To(Equal([]any{-2.5}))
		})

		It("rejects NOT with the wrong arity", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: "!_"})
			Expect(err).To(MatchError(ContainSubstring("NOT expects 1 argument")))
		})

		It("propagates errors from inside NOT", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			bad := &exprpb.Expr{
				ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}},
			}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: "!_", Args: []*exprpb.Expr{bad}})
			Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
		})

		It("rejects timestamp() with the wrong arity", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: "timestamp"})
			Expect(err).To(MatchError(ContainSubstring("timestamp expects 1 argument")))
		})

		It("rejects timestamp() argument that is not a constant expression", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "timestamp",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "x"}},
				}},
			})
			Expect(err).To(MatchError(ContainSubstring("argument must be a string literal")))
		})

		It("rejects timestamp() without a string literal argument", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "timestamp",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_Int64Value{Int64Value: 1},
						},
					},
				}},
			})
			Expect(err).To(MatchError(ContainSubstring("argument must be a string literal")))
		})

		It("rejects timestamp() with an unparseable string", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "timestamp",
				Args: []*exprpb.Expr{{
					ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_StringValue{StringValue: "not-a-date"},
						},
					},
				}},
			})
			Expect(err).To(MatchError(ContainSubstring("timestamp")))
		})

		DescribeTable("renders CEL string membership functions as LIKE",
			func(fn, expected string) {
				t := &transpiler{config: config{
					paramOffset: 1,
					columns:     map[string]string{"name": "name"},
				}}
				out, err := t.transpileCall(&exprpb.Expr_Call{
					Function: fn,
					Target:   &exprpb.Expr{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
					Args: []*exprpb.Expr{
						{ExprKind: &exprpb.Expr_ConstExpr{
							ConstExpr: &exprpb.Constant{
								ConstantKind: &exprpb.Constant_StringValue{StringValue: "ali"},
							},
						}},
					},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(out).To(Equal(expected))
				Expect(t.args).To(Equal([]any{"ali"}))
			},
			Entry("contains", overloads.Contains, `"name" LIKE '%' || $1 || '%'`),
			Entry("startsWith", overloads.StartsWith, `"name" LIKE $1 || '%'`),
			Entry("endsWith", overloads.EndsWith, `"name" LIKE '%' || $1`),
			Entry("matches", overloads.Matches, `"name" ~ $1`),
		)

		It("accepts the function-style call shape (no Target, two Args)", func() {
			t := &transpiler{config: config{
				paramOffset: 1,
				columns:     map[string]string{"name": "name"},
			}}
			out, err := t.transpileCall(&exprpb.Expr_Call{
				Function: overloads.Contains,
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
					{ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_StringValue{StringValue: "ali"},
						},
					}},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal(`"name" LIKE '%' || $1 || '%'`))
		})

		It("rejects a string method call with the wrong arity", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: overloads.Contains})
			Expect(err).To(MatchError(ContainSubstring("contains expects 2 arguments")))
		})

		It("propagates receiver errors from a string method call", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			bad := &exprpb.Expr{
				ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}},
			}
			rhs := &exprpb.Expr{
				ExprKind: &exprpb.Expr_ConstExpr{ConstExpr: &exprpb.Constant{
					ConstantKind: &exprpb.Constant_StringValue{StringValue: "x"},
				}},
			}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: overloads.Contains,
				Args:     []*exprpb.Expr{bad, rhs},
			})
			Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
		})

		It("propagates argument errors from a string method call", func() {
			t := &transpiler{config: config{paramOffset: 1, columns: map[string]string{"name": "name"}}}
			lhs := &exprpb.Expr{
				ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}},
			}
			bad := &exprpb.Expr{
				ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}},
			}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: overloads.Contains,
				Args:     []*exprpb.Expr{lhs, bad},
			})
			Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
		})

		It("rejects a string method call with the wrong arity in method form", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: overloads.Contains,
				Target:   &exprpb.Expr{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
			})
			Expect(err).To(MatchError(ContainSubstring("contains expects 1 argument")))
		})

		It("propagates receiver errors from matches", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			bad := &exprpb.Expr{
				ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}},
			}
			rhs := &exprpb.Expr{
				ExprKind: &exprpb.Expr_ConstExpr{ConstExpr: &exprpb.Constant{
					ConstantKind: &exprpb.Constant_StringValue{StringValue: "x"},
				}},
			}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: overloads.Matches,
				Args:     []*exprpb.Expr{bad, rhs},
			})
			Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
		})

		It("rejects matches with the wrong arity", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: overloads.Matches})
			Expect(err).To(MatchError(ContainSubstring("matches expects 2 arguments")))
		})

		It("renders `in` with an empty list literal as FALSE", func() {
			t := &transpiler{config: config{paramOffset: 1, columns: map[string]string{"name": "name"}}}
			out, err := t.transpileCall(&exprpb.Expr_Call{
				Function: operators.In,
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
					{ExprKind: &exprpb.Expr_ListExpr{ListExpr: &exprpb.Expr_CreateList{}}},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal("FALSE"))
		})

		It("rejects `in` with the wrong arity", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{Function: operators.In})
			Expect(err).To(MatchError(ContainSubstring("in expects 2 arguments")))
		})

		It("rejects `in` when rhs is not a list literal", func() {
			t := &transpiler{config: config{paramOffset: 1, columns: map[string]string{"name": "name"}}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: operators.In,
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
					{ExprKind: &exprpb.Expr_ConstExpr{ConstExpr: &exprpb.Constant{
						ConstantKind: &exprpb.Constant_StringValue{StringValue: "x"},
					}}},
				},
			})
			Expect(err).To(MatchError(ContainSubstring("in requires a list literal")))
		})

		It("propagates lhs errors from `in`", func() {
			t := &transpiler{config: config{paramOffset: 1}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: operators.In,
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}}},
					{ExprKind: &exprpb.Expr_ListExpr{ListExpr: &exprpb.Expr_CreateList{}}},
				},
			})
			Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
		})

		It("propagates element errors from `in`", func() {
			t := &transpiler{config: config{paramOffset: 1, columns: map[string]string{"name": "name"}}}
			_, err := t.transpileCall(&exprpb.Expr_Call{
				Function: operators.In,
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
					{ExprKind: &exprpb.Expr_ListExpr{ListExpr: &exprpb.Expr_CreateList{
						Elements: []*exprpb.Expr{
							{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}}},
						},
					}}},
				},
			})
			Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
		})

		It("aliases unknown function names via WithFunctions", func() {
			t := &transpiler{config: config{
				paramOffset: 1,
				columns:     map[string]string{"name": "name", "age": "age"},
				functions:   map[string]string{"FUZZY": operators.LogicalAnd},
			}}
			lhs := &exprpb.Expr{ExprKind: &exprpb.Expr_CallExpr{CallExpr: &exprpb.Expr_Call{
				Function: "_==_",
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "name"}}},
					{ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_StringValue{StringValue: "Alice"},
						},
					}},
				},
			}}}
			rhs := &exprpb.Expr{ExprKind: &exprpb.Expr_CallExpr{CallExpr: &exprpb.Expr_Call{
				Function: "_>_",
				Args: []*exprpb.Expr{
					{ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "age"}}},
					{ExprKind: &exprpb.Expr_ConstExpr{
						ConstExpr: &exprpb.Constant{
							ConstantKind: &exprpb.Constant_Int64Value{Int64Value: 30},
						},
					}},
				},
			}}}
			out, err := t.transpileCall(&exprpb.Expr_Call{
				Function: "FUZZY",
				Args:     []*exprpb.Expr{lhs, rhs},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal(`("name" = $1 AND "age" > $2)`))
			Expect(t.args).To(Equal([]any{"Alice", int64(30)}))
		})
	})
})

var _ = Describe("transpileComparison", func() {
	It("rejects the wrong number of arguments", func() {
		t := &transpiler{config: config{paramOffset: 1}}
		_, err := t.transpileCall(&exprpb.Expr_Call{Function: operators.Equals})
		Expect(err).To(MatchError(ContainSubstring("= expects 2 arguments")))
	})
})

var _ = Describe("transpileBinary", func() {
	It("rejects the wrong number of arguments", func() {
		t := &transpiler{config: config{paramOffset: 1}}
		_, err := t.transpileBinary(&exprpb.Expr_Call{Function: "_&&_"}, "AND")
		Expect(err).To(MatchError(ContainSubstring("AND expects 2 arguments")))
	})

	It("propagates lhs errors", func() {
		t := &transpiler{config: config{paramOffset: 1}}
		bad := &exprpb.Expr{
			ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}},
		}
		ok := &exprpb.Expr{
			ExprKind: &exprpb.Expr_ConstExpr{ConstExpr: &exprpb.Constant{
				ConstantKind: &exprpb.Constant_BoolValue{BoolValue: true},
			}},
		}
		_, err := t.transpileBinary(&exprpb.Expr_Call{Args: []*exprpb.Expr{bad, ok}}, "AND")
		Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
	})

	It("propagates rhs errors", func() {
		t := &transpiler{config: config{paramOffset: 1}}
		ok := &exprpb.Expr{
			ExprKind: &exprpb.Expr_ConstExpr{ConstExpr: &exprpb.Constant{
				ConstantKind: &exprpb.Constant_BoolValue{BoolValue: true},
			}},
		}
		bad := &exprpb.Expr{
			ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "missing"}},
		}
		_, err := t.transpileBinary(&exprpb.Expr_Call{Args: []*exprpb.Expr{ok, bad}}, "AND")
		Expect(err).To(MatchError(ContainSubstring(`unknown field "missing"`)))
	})
})

var _ = Describe("stringLiteral", func() {
	It("returns false for a non-constant expression", func() {
		_, ok := stringLiteral(&exprpb.Expr{
			ExprKind: &exprpb.Expr_IdentExpr{IdentExpr: &exprpb.Expr_Ident{Name: "x"}},
		})
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("parsing helpers", func() {
	It("parses a duration string", func() {
		v, err := parseDuration("1h30m")
		Expect(err).NotTo(HaveOccurred())
		Expect(v).To(Equal(90 * time.Minute))
	})

	It("ignores nil options in Where", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		where, args, err := Where(ast, nil, WithColumns(map[string]string{"name": "name"}), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(where).To(Equal(`"name" = $1`))
		Expect(args).To(Equal([]any{"Alice"}))
	})

	It("returns false from isBoolType when type is nil", func() {
		Expect(isBoolType(nil)).To(BeFalse())
	})

	DescribeTable("rejects empty column names or segments",
		func(col, errSubstr string) {
			ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
			_, _, err := Where(ast, WithColumns(map[string]string{"name": col}))
			Expect(err).To(MatchError(ContainSubstring(errSubstr)))
		},
		Entry("empty column", "", "empty column name"),
		Entry("leading dot", ".name", "empty identifier segment"),
		Entry("trailing dot", "users.", "empty identifier segment"),
		Entry("double dot", "users..name", "empty identifier segment"),
	)
})

var _ = Describe("NewQueryRewriter", func() {
	It("returns a pgxquery.QueryRewriter that substitutes query.where and shifts placeholders", func(ctx SpecContext) {
		ast := mustCompile(`name == "Alice" && age > 30`,
			cel.Variable("name", cel.StringType),
			cel.Variable("age", cel.IntType))

		rw, err := NewQueryRewriter(ast, WithColumns(map[string]string{
			"name": "users.name",
			"age":  "users.age",
		}))
		Expect(err).NotTo(HaveOccurred())

		sql, args, err := rw.RewriteQuery(ctx, nil,
			"SELECT id FROM users WHERE tenant_id = $1 /* AND query.where */",
			[]any{42},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(sql).To(Equal(`SELECT id FROM users WHERE tenant_id = $1 AND ("users"."name" = $2 AND "users"."age" > $3)`))
		Expect(args).To(Equal([]any{42, "Alice", int64(30)}))
	})

	It("drops the query.where sentinel when ast is nil", func(ctx SpecContext) {
		rw, err := NewQueryRewriter(nil)
		Expect(err).NotTo(HaveOccurred())

		sql, args, err := rw.RewriteQuery(ctx, nil,
			"SELECT id FROM users WHERE tenant_id = $1 /* AND query.where */",
			[]any{42},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(sql).To(Equal("SELECT id FROM users WHERE tenant_id = $1 "))
		Expect(args).To(Equal([]any{42}))
	})

	It("propagates Where errors", func() {
		ast := mustCompile(`name == "Alice"`, cel.Variable("name", cel.StringType))
		_, err := NewQueryRewriter(ast)
		Expect(err).To(MatchError(ContainSubstring(`unknown field "name"`)))
	})
})

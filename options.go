package pgxcel

import "maps"

// Option configures [Where] and [NewQueryRewriter].
type Option func(*config)

type config struct {
	columns     map[string]string
	functions   map[string]string
	paramOffset int
}

func newConfig(opts ...Option) config {
	cfg := config{paramOffset: 1}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// WithColumns supplies the fail-closed AIP-path → DB-column allow-list.
// Any ident in the AST that is absent from columns causes an error.
// Dotted paths (e.g. "address.city") are looked up by their full path.
// When omitted, every ident in the AST errors.
func WithColumns(columns map[string]string) Option {
	cloned := maps.Clone(columns)
	return func(c *config) { c.columns = maps.Clone(cloned) }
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
	cloned := maps.Clone(functions)
	return func(c *config) { c.functions = maps.Clone(cloned) }
}

// WithParamOffset sets the number of the first emitted placeholder.
// Placeholders are then numbered offset, offset+1, ... so callers can
// splice the fragment into a query that already has earlier bound
// values. Defaults to 1; values below 1 make Where return an error.
func WithParamOffset(n int) Option {
	return func(c *config) { c.paramOffset = n }
}

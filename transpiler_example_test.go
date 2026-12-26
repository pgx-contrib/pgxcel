package pgxcel_test

import (
	"context"
	"fmt"
	"os"

	"cel.dev/cel-go/cel"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgx-contrib/pgxcel"
)

func ExampleWhere() {
	env, err := cel.NewEnv(
		cel.Variable("name", cel.StringType),
		cel.Variable("age", cel.IntType),
	)
	if err != nil {
		panic(err)
	}

	ast, iss := env.Compile(`name == "Alice" && age > 30`)
	if iss.Err() != nil {
		panic(iss.Err())
	}

	where, args, err := pgxcel.Where(
		ast,
		pgxcel.WithColumns(map[string]string{
			"name": "users.name",
			"age":  "users.age",
		}),
	)
	if err != nil {
		panic(err)
	}

	fmt.Println(where)
	fmt.Println(args)
	// Output:
	// ("users"."name" = $1 AND "users"."age" > $2)
	// [Alice 30]
}

func ExampleNewQueryRewriter() {
	env, err := cel.NewEnv(
		cel.Variable("name", cel.StringType),
		cel.Variable("age", cel.IntType),
	)
	if err != nil {
		panic(err)
	}

	ast, iss := env.Compile(`name == "Alice" && age > 30`)
	if iss.Err() != nil {
		panic(iss.Err())
	}

	rw, err := pgxcel.NewQueryRewriter(
		ast,
		pgxcel.WithColumns(map[string]string{
			"name": "users.name",
			"age":  "users.age",
		}),
	)
	if err != nil {
		panic(err)
	}

	config, err := pgxpool.ParseConfig(os.Getenv("PGX_DATABASE_URL"))
	if err != nil {
		panic(err)
	}

	ctx := context.TODO()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		panic(err)
	}
	defer pool.Close()

	rows, err := pool.Query(ctx,
		`SELECT id, name
		   FROM users
		  WHERE tenant_id = $1
		    /* AND query.where */`,
		rw,
		42,
	)
	if err != nil {
		panic(err)
	}
	defer rows.Close()
}

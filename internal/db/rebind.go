package db

import (
	"strconv"
	"strings"
	"sync"
)

// Every query in this codebase is written with SQLite's `?` placeholders.
// Postgres wants `$1, $2, ...`, so the DB layer rewrites on the way through.
//
// The alternative — writing each query twice, or adopting a query builder —
// would either double the SQL to maintain or hide what is actually being run.
// One rewrite in one place keeps the queries readable and the dialect gap small.

// rebindCache memoizes rewrites. Queries are string constants, so the cache is
// small, bounded by the number of distinct statements in the program, and turns
// a per-call scan into a map lookup. sync.Map is used for its lock-free read
// path, which is the case that matters here.
var rebindCache sync.Map // string -> string

// rebind converts `?` placeholders to `$N`, leaving anything inside a string
// literal or a quoted identifier alone.
//
// No query here currently contains a literal `?`, but a future one might —
// a filename pattern, say — and a naive strings.Replace would silently corrupt
// it into a placeholder and shift every subsequent argument.
func rebind(query string) string {
	if cached, ok := rebindCache.Load(query); ok {
		return cached.(string)
	}

	var (
		b       strings.Builder
		n       int
		inQuote byte // 0, '\'' or '"'
	)
	b.Grow(len(query) + 16)

	for i := 0; i < len(query); i++ {
		c := query[i]

		if inQuote != 0 {
			b.WriteByte(c)
			if c == inQuote {
				// SQL escapes a quote by doubling it, so '' inside a literal
				// continues the literal rather than ending it.
				if i+1 < len(query) && query[i+1] == inQuote {
					b.WriteByte(query[i+1])
					i++
					continue
				}
				inQuote = 0
			}
			continue
		}

		switch c {
		case '\'', '"':
			inQuote = c
			b.WriteByte(c)
		case '?':
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
		default:
			b.WriteByte(c)
		}
	}

	out := b.String()
	rebindCache.Store(query, out)
	return out
}

package db

import "strings"

// Application selectors stay literal; only SQL adapters encode LIKE metacharacters.
func escapeLikePrefix(prefix string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
}

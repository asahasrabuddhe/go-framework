// Package errorpage lets a middleware that renders its own error pages, such
// as Inertia's, tell the kernel that its built-in page will likely be
// replaced.
package errorpage

import "context"

type key struct{}

// Replace returns a copy of ctx whose error pages a middleware replaces.
func Replace(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, true)
}

// Replaced reports whether a middleware replaces the error pages of ctx.
func Replaced(ctx context.Context) bool {
	replaced, _ := ctx.Value(key{}).(bool)

	return replaced
}

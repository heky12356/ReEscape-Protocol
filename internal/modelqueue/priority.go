// Package modelqueue carries scheduling priority across LLM orchestration layers.
package modelqueue

import "context"

type priorityKey struct{}

func Foreground(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey{}, false)
}
func Background(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey{}, true)
}
func IsBackground(ctx context.Context) bool {
	value, _ := ctx.Value(priorityKey{}).(bool)
	return value
}
func HasPriority(ctx context.Context) bool { return ctx.Value(priorityKey{}) != nil }

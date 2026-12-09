// Package caller carries the validated JWT claims from the gin middleware
// chain into the request context.
//
// ginpingo.JWT stores the claims in the gin context (ginpingo.ClaimsContextKey),
// which a huma handler cannot see: it receives a plain context.Context. The
// middleware in cmd/server (callerContext) copies what handlers need into
// the request context with [With], and a handler reads it back with
// [Claims] or [UserName]. That is what lets every /api route be a huma
// route (typed input and output, in the OpenAPI document) and still know
// who called, for example for an audit line.
//
// None of this is authentication. The claims were validated by the JWT
// middleware before they got here; a context without them (a probe, a test,
// a background call) yields the zero values.
package caller

import "context"

type claimsKey struct{}

// With returns ctx carrying the validated claims. nil claims leave ctx unchanged.
func With(ctx context.Context, claims map[string]any) context.Context {
	if claims == nil {
		return ctx
	}
	return context.WithValue(ctx, claimsKey{}, claims)
}

// Claims returns the claims stored by [With], or nil. The map is shared:
// do not modify it.
func Claims(ctx context.Context) map[string]any {
	c, _ := ctx.Value(claimsKey{}).(map[string]any)
	return c
}

// UserName returns the `user_name` claim (the XSUAA user for an
// authorisation-code token), or "" for a client-credentials token or a
// context without claims.
func UserName(ctx context.Context) string {
	s, _ := Claims(ctx)["user_name"].(string)
	return s
}

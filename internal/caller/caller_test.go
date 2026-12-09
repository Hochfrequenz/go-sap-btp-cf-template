package caller_test

import (
	"context"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"

	"github.com/hochfrequenz/go-sap-btp-cf-template/internal/caller"
)

func Test_WithAndRead(t *testing.T) {
	ctx := caller.With(context.Background(), map[string]any{"user_name": "u@example", "scope": []any{"a"}})
	then.AssertThat(t, caller.UserName(ctx), is.EqualTo("u@example"))
	then.AssertThat(t, caller.Claims(ctx)["scope"] != nil, is.True())
}

func Test_ZeroValuesWithoutClaims(t *testing.T) {
	ctx := context.Background()
	then.AssertThat(t, caller.UserName(ctx), is.EqualTo(""))
	then.AssertThat(t, caller.Claims(ctx) == nil, is.True())
	// nil claims leave the context unchanged.
	then.AssertThat(t, caller.Claims(caller.With(ctx, nil)) == nil, is.True())
}

func Test_UserNameIgnoresANonStringClaim(t *testing.T) {
	ctx := caller.With(context.Background(), map[string]any{"user_name": 42})
	then.AssertThat(t, caller.UserName(ctx), is.EqualTo(""))
}

package reqctx

import "testing"

func TestWithPrincipalPreservesOperatorAuthority(t *testing.T) {
	t.Parallel()
	ctx := WithPrincipal(t.Context(), Principal{})
	MarkOperatorAuthority(ctx)
	refreshed := WithPrincipal(ctx, Principal{})
	if !OperatorAuthority(refreshed) {
		t.Fatal("refreshing the principal cleared the request's installation authority")
	}
}

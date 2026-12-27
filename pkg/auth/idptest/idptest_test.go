package idptest

import (
	"io"
	"net/http"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIdP_IssuerWithPath(t *testing.T) {
	key := NewSigningKey(t, "first")
	idp := New("https://idp.example.com/realms/example", key)

	ctx := oidc.ClientContext(t.Context(), &http.Client{Transport: idp})
	provider, err := oidc.NewProvider(ctx, idp.Issuer())
	require.NoError(t, err)
	_, err = provider.Verifier(&oidc.Config{ClientID: ClientID}).Verify(ctx, idp.Token(t, key, nil))
	assert.NoError(t, err)
}

func TestIdP_RoundTripRejectsOtherHosts(t *testing.T) {
	client := &http.Client{Transport: New("https://idp.example.com")}
	for _, url := range []string{"https://other.example.com/keys", "http://idp.example.com/keys", "https://idp.example/keys"} {
		_, err := client.Get(url)
		assert.ErrorContains(t, err, "doesn't match the issuer", url)
	}
}

func TestIdP_FaultCanChangeIdP(t *testing.T) {
	idp := New("https://idp.example.com")
	client := &http.Client{Transport: idp}
	idp.SetFault(Keys, func(next http.Handler) http.Handler {
		idp.SetFault(Keys, nil)
		return Unavailable()(next)
	})

	for _, want := range []int{http.StatusServiceUnavailable, http.StatusOK} {
		resp, err := client.Get("https://idp.example.com/keys")
		require.NoError(t, err)
		assert.Equal(t, want, resp.StatusCode)
	}
}

func TestIdP_AbortBehavesLikeServer(t *testing.T) {
	server, inMemory := NewServer(t), New("https://idp.example.com")
	for name, tt := range map[string]struct {
		idp    *IdP
		client *http.Client
	}{
		"server":    {idp: server, client: http.DefaultClient},
		"in memory": {idp: inMemory, client: &http.Client{Transport: inMemory}},
	} {
		t.Run(name, func(t *testing.T) {
			tt.idp.SetFault(Keys, Abort())
			resp, err := tt.client.Get(tt.idp.Issuer() + "/keys")
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			_, err = io.ReadAll(resp.Body)
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		})
	}
}

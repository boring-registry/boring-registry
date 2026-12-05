package core

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestProviderError_Error(t *testing.T) {
	type fields struct {
		Reason     string
		Provider   *Provider
		StatusCode int
		Err        error
	}
	tests := []struct {
		name   string
		fields fields
		want   string
	}{
		{
			name: "with hostname, namespace, name",
			fields: fields{
				Reason: "this is the prefix",
				Provider: &Provider{
					Hostname:  "example.com",
					Namespace: "example",
					Name:      "test",
				},
			},
			want: "this is the prefix: hostname=example.com, namespace=example, name=test",
		},
		{
			name: "with hostname, namespace, name, os, and arch",
			fields: fields{
				Reason: "this is the prefix",
				Provider: &Provider{
					Hostname:  "example.com",
					Namespace: "example",
					Name:      "test",
					Version:   "0.1.2",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			want: "this is the prefix: hostname=example.com, namespace=example, name=test, version=0.1.2, os=linux, arch=amd64",
		},
		{
			name: "with cause",
			fields: fields{
				Reason: "this is the prefix",
				Provider: &Provider{
					Hostname:  "example.com",
					Namespace: "example",
					Name:      "test",
				},
				Err: errors.New("this is the cause"),
			},
			want: "this is the prefix: hostname=example.com, namespace=example, name=test: this is the cause",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := ProviderError{
				Reason:     tt.fields.Reason,
				Provider:   tt.fields.Provider,
				StatusCode: tt.fields.StatusCode,
				Err:        tt.fields.Err,
			}
			assert.Equalf(t, tt.want, p.Error(), "Error()")
		})
	}
}

func TestIncompleteProvider(t *testing.T) {
	provider := &Provider{
		Hostname:  "example.com",
		Namespace: "example",
		Name:      "test",
		Version:   "0.1.2",
	}
	cause := NewObjectNotFoundError("example/test/SHA256SUMS")

	err := IncompleteProvider(provider, cause)

	// The pull-through mirror falls back to upstream on a *ProviderError
	var providerErr *ProviderError
	if assert.ErrorAs(t, err, &providerErr) {
		assert.Equal(t, http.StatusInternalServerError, providerErr.StatusCode)
		assert.Equal(t, provider, providerErr.Provider)
	}

	var objectNotFoundErr *ObjectNotFoundError
	assert.ErrorAs(t, err, &objectNotFoundErr)
	assert.Equal(t, "provider is incomplete in storage: hostname=example.com, namespace=example, name=test, version=0.1.2: failed to locate object: example/test/SHA256SUMS", err.Error())
}

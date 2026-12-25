package mirror

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/boring-registry/boring-registry/pkg/core"
	"github.com/boring-registry/boring-registry/pkg/discovery"
)

type mockedRemoteServiceDiscovery struct {
	resolve func(ctx context.Context, host string) (*discovery.DiscoveredRemoteService, error)
}

func (m *mockedRemoteServiceDiscovery) Resolve(ctx context.Context, host string) (*discovery.DiscoveredRemoteService, error) {
	return m.resolve(ctx, host)
}

func newMockedServiceDiscovery(server *httptest.Server) *mockedRemoteServiceDiscovery {
	return &mockedRemoteServiceDiscovery{
		resolve: func(ctx context.Context, host string) (*discovery.DiscoveredRemoteService, error) {
			return &discovery.DiscoveredRemoteService{
				URL: url.URL{
					Scheme: "https",
					Host:   strings.TrimPrefix(server.URL, "https://"),
				},
				WellKnownEndpointResponse: discovery.WellKnownEndpointResponse{
					ProvidersV1: "/v1/providers",
				},
			}, nil
		},
	}
}

func Test_upstreamProviderRegistry_listProviderVersions(t *testing.T) {
	tests := []struct {
		name                   string
		remoteServiceDiscovery discovery.ServiceDiscoveryResolver
		statusCode             int
		provider               *core.Provider
		want                   *core.ProviderVersions
		wantErr                bool
	}{
		{
			name: "successfully retrieve upstream responsei",
			remoteServiceDiscovery: &mockedRemoteServiceDiscovery{
				resolve: func(ctx context.Context, host string) (*discovery.DiscoveredRemoteService, error) {
					return &discovery.DiscoveredRemoteService{}, nil
				},
			},
			statusCode: http.StatusOK,
			provider: &core.Provider{
				Hostname:  "terraform.example.com",
				Namespace: "example",
				Name:      "random",
			},
			want: &core.ProviderVersions{
				Versions: []core.ProviderVersion{
					{
						Version:   "2.0.0",
						Protocols: []string{"4.0", "5.1"},
						Platforms: []core.Platform{
							{
								OS:   "linux",
								Arch: "amd64",
							},
							{
								OS:   "linux",
								Arch: "arm",
							},
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(tt.statusCode)
				body := []byte(`{
  "versions": [
    {
      "version": "2.0.0",
      "protocols": ["4.0", "5.1"],
      "platforms": [
        {"os": "linux", "arch": "amd64"},
        {"os": "linux", "arch": "arm"}
      ]
    }
  ]
}`)
				if _, err := writer.Write(body); err != nil {
					panic(err)
				}
			}))
			u := &upstreamProviderRegistry{
				client:                 server.Client(),
				remoteServiceDiscovery: newMockedServiceDiscovery(server),
			}

			got, err := u.listProviderVersions(context.Background(), tt.provider)
			if (err != nil) != tt.wantErr {
				t.Errorf("upstreamProviderRegistry.listProviderVersions() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("upstreamProviderRegistry.listProviderVersions() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_upstreamProviderRegistry_getProvider(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		provider   *core.Provider
		want       *core.Provider
		wantErr    bool
	}{
		{
			name:       "successfully retrieve provider",
			statusCode: http.StatusOK,
			provider: &core.Provider{
				Hostname:  "terraform.example.com",
				Namespace: "acme",
				Name:      "random",
				Version:   "2.0.0",
				OS:        "linux",
				Arch:      "amd64",
			},
			want: &core.Provider{
				Hostname:            "terraform.example.com",
				Namespace:           "acme",
				Name:                "random",
				Version:             "2.0.0",
				OS:                  "linux",
				Arch:                "amd64",
				Filename:            "terraform-provider-random_2.0.0_linux_amd64.zip",
				DownloadURL:         "https://releases.example.com/terraform-provider-random/2.0.0/terraform-provider-random_2.0.0_linux_amd64.zip",
				SHASumsURL:          "https://releases.example.com/terraform-provider-random/2.0.0/terraform-provider-random_2.0.0_SHA256SUMS",
				SHASumsSignatureURL: "https://releases.example.com/terraform-provider-random/2.0.0/terraform-provider-random_2.0.0_SHA256SUMS.sig",
				Shasum:              "5f9c7aa76b7c34d722fc9123208e26b22d60440cb47150dd04733b9b94f4541a",
				SigningKeys: core.SigningKeys{
					GPGPublicKeys: []core.GPGPublicKey{
						{
							KeyID:      "0123456789ABCDEF",
							ASCIIArmor: "-----BEGIN PGP PUBLIC KEY BLOCK-----\n-----END PGP PUBLIC KEY BLOCK-----",
							Source:     "Acme",
							SourceURL:  "https://www.example.com/security.html",
						},
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(tt.statusCode)
				body := []byte(`{
					"protocols": ["4.0", "5.1"],
					"os": "linux",
					"arch": "amd64",
					"filename": "terraform-provider-random_2.0.0_linux_amd64.zip",
					"download_url": "https://releases.example.com/terraform-provider-random/2.0.0/terraform-provider-random_2.0.0_linux_amd64.zip",
					"shasums_url": "https://releases.example.com/terraform-provider-random/2.0.0/terraform-provider-random_2.0.0_SHA256SUMS",
					"shasums_signature_url": "https://releases.example.com/terraform-provider-random/2.0.0/terraform-provider-random_2.0.0_SHA256SUMS.sig",
					"shasum": "5f9c7aa76b7c34d722fc9123208e26b22d60440cb47150dd04733b9b94f4541a",
					"signing_keys": {
					  "gpg_public_keys": [
						{
						  "key_id": "0123456789ABCDEF",
						  "ascii_armor": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n-----END PGP PUBLIC KEY BLOCK-----",
						  "trust_signature": "",
						  "source": "Acme",
						  "source_url": "https://www.example.com/security.html"
						}
					  ]
					}
				  }
				  `)
				if _, err := writer.Write(body); err != nil {
					panic(err)
				}
			}))
			u := &upstreamProviderRegistry{
				client:                 server.Client(),
				remoteServiceDiscovery: newMockedServiceDiscovery(server),
			}

			got, err := u.getProvider(context.Background(), tt.provider)
			if (err != nil) != tt.wantErr {
				t.Errorf("upstreamProviderRegistry.getProvider() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("upstreamProviderRegistry.getProvider() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_upstreamProviderRegistry_shaSums(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		provider   *core.Provider
		want       *core.Sha256Sums
		wantErr    bool
	}{
		{
			name:       "successfully retrieve SHASUMS file",
			statusCode: http.StatusOK,
			provider: &core.Provider{
				Hostname:  "terraform.example.com",
				Namespace: "acme",
				Name:      "random",
				Version:   "2.0.0",
				OS:        "linux",
				Arch:      "amd64",
			},
			want: &core.Sha256Sums{
				Filename: "terraform-provider-random_2.0.0_SHA256SUMS",
				Entries: func() map[string][]byte {
					amd64Sum, err := hex.DecodeString("5f9c7aa76b7c34d722fc9123208e26b22d60440cb47150dd04733b9b94f4541a")
					if err != nil {
						panic(err)
					}
					armSum, err := hex.DecodeString("29df160b8b618227197cc9984c47412461ad66a300a8fc1db4052398bf5656ac")
					if err != nil {
						panic(err)
					}
					return map[string][]byte{
						"terraform-provider-random_2.0.0_linux_amd64.zip": amd64Sum,
						"terraform-provider-random_2.0.0_linux_arm.zip":   armSum,
					}
				}(),
			},
		},
		{
			name:       "non-200 status code returns error",
			statusCode: http.StatusNotFound,
			provider: &core.Provider{
				Hostname:  "terraform.example.com",
				Namespace: "acme",
				Name:      "random",
				Version:   "2.0.0",
				OS:        "linux",
				Arch:      "amd64",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(tt.statusCode)
				body := []byte(`5f9c7aa76b7c34d722fc9123208e26b22d60440cb47150dd04733b9b94f4541a  terraform-provider-random_2.0.0_linux_amd64.zip
29df160b8b618227197cc9984c47412461ad66a300a8fc1db4052398bf5656ac  terraform-provider-random_2.0.0_linux_arm.zip`)
				if _, err := writer.Write(body); err != nil {
					panic(err)
				}
			}))
			u := &upstreamProviderRegistry{
				client:                 server.Client(),
				remoteServiceDiscovery: newMockedServiceDiscovery(server),
			}
			tt.provider.SHASumsURL = server.URL

			got, err := u.shaSums(context.Background(), tt.provider)
			if (err != nil) != tt.wantErr {
				t.Errorf("upstreamProviderRegistry.shaSums() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("upstreamProviderRegistry.shaSums() = %v, want %v", got, tt.want)
			}
		})
	}
}

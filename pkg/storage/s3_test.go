package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/boring-registry/boring-registry/pkg/core"

	"github.com/aws/aws-sdk-go-v2/aws"
	signer "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	s3manager "github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	assertion "github.com/stretchr/testify/assert"
)

type mockS3Client struct {
	headObject func(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error)

	// objectKeys are the keys in the bucket.
	// ListObjectsV2 returns those that start with the requested prefix, like a bucket would.
	objectKeys []string
}

func (m *mockS3Client) HeadObject(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return m.headObject(ctx, params, optFns...)
}

func (m *mockS3Client) ListObjectsV2(ctx context.Context, input *s3.ListObjectsV2Input, f ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	out := &s3.ListObjectsV2Output{}
	for _, key := range m.objectKeys {
		if strings.HasPrefix(key, aws.ToString(input.Prefix)) {
			out.Contents = append(out.Contents, s3types.Object{Key: aws.String(key)})
		}
	}
	return out, nil
}

func (m *mockS3Client) CopyObject(ctx context.Context, params *s3.CopyObjectInput, optFns ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	panic("not yet implemented, as we don't have tests using it")
}

type mockS3Uploader struct {
	b   *bytes.Buffer
	err error
}

func (m *mockS3Uploader) Upload(ctx context.Context, input *s3.PutObjectInput, opts ...func(*s3manager.Uploader)) (*s3manager.UploadOutput, error) {
	m.b = new(bytes.Buffer)
	if _, err := io.Copy(m.b, input.Body); err != nil {
		return nil, err
	}

	return nil, m.err
}

type mockS3Downloader struct {
	// data is a map that contains data which should be served under a given key
	data  map[string][]byte
	error bool
}

// Not 100% sure if that works correctly for large byte arrays
// Implements the s3DownloaderAPI interface
func (m *mockS3Downloader) Download(ctx context.Context, w io.WriterAt, input *s3.GetObjectInput, options ...func(api *s3manager.Downloader)) (n int64, err error) {
	if m.error {
		return 0, errors.New("mocked error")
	}

	data, exists := m.data[*input.Key]
	if !exists {
		return 0, notFoundResponseError()
	}

	var off int64 = 0
	for {
		written, err := w.WriteAt(data, off)
		if err != nil {
			return 0, err
		}
		off += int64(written)
		if off == int64(len(m.data[*input.Key])) {
			break
		}
	}
	return 0, nil
}

type mockS3PresignClient struct{}

func (m *mockS3PresignClient) PresignGetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.PresignOptions)) (*signer.PresignedHTTPRequest, error) {
	return &signer.PresignedHTTPRequest{
		URL: fmt.Sprintf("%s?presigned=true", *params.Key),
	}, nil
}

func headExistingObject(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return &s3.HeadObjectOutput{}, nil
}

func headNonExistingObject(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return nil, notFoundResponseError()
}

// notFoundResponseError returns the error of the AWS SDK for a missing object.
func notFoundResponseError() error {
	return &awshttp.ResponseError{
		ResponseError: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{
				Response: &http.Response{
					StatusCode: http.StatusNotFound,
				},
			},
		},
	}
}

// headObjectWithoutSigningKeys simulates a bucket in which only the signing keys are missing, e.g. after a lifecycle rule expired them.
func headObjectWithoutSigningKeys(ctx context.Context, params *s3.HeadObjectInput, optFns ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	if strings.HasSuffix(*params.Key, SigningKeyFileName) {
		return headNonExistingObject(ctx, params, optFns...)
	}
	return headExistingObject(ctx, params, optFns...)
}

func TestS3Storage_UploadProviderReleaseFiles(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		description string
		namespace   string
		name        string
		filename    string
		content     string
		client      s3ClientAPI
		wantErr     assertion.ErrorAssertionFunc
	}{
		{
			description: "provider file exists already",
			namespace:   "acme",
			name:        "random",
			filename:    "terraform-provider-random_2.0.0_linux_amd64.zip",
			client: &mockS3Client{
				headObject: headExistingObject,
			},
			wantErr: func(t assertion.TestingT, err error, i ...interface{}) bool {
				return assertion.Error(t, err)
			},
		},
		{
			description: "upload file successfully",
			namespace:   "acme",
			name:        "random",
			filename:    "terraform-provider-random_2.0.0_linux_amd64.zip",
			content:     "test",
			client: &mockS3Client{
				headObject: headNonExistingObject,
			},
			wantErr: func(t assertion.TestingT, err error, i ...interface{}) bool {
				return !assertion.NoError(t, err)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			u := &mockS3Uploader{}
			s := S3Storage{
				client:   tc.client,
				uploader: u,
			}
			s.uploader = u
			err := s.UploadProviderReleaseFiles(context.Background(), tc.namespace, tc.name, tc.filename, strings.NewReader(tc.content))
			if tc.wantErr(t, err) {
				return
			}

			assertion.Equal(t, tc.content, u.b.String())
		})
	}
}

func TestSigningKeys(t *testing.T) {
	var (
		validGPGPublicKey = core.GPGPublicKey{
			KeyID:      "0123456789ABCDEF",
			ASCIIArmor: "-----BEGIN PGP PUBLIC KEY BLOCK-----\\n-----END PGP PUBLIC KEY BLOCK-----",
			Source:     "Acme",
			SourceURL:  "https://www.example.com/security.html",
		}
		validSigningKeys = core.SigningKeys{
			GPGPublicKeys: []core.GPGPublicKey{
				validGPGPublicKey,
			},
		}
	)

	validSigningKeysBytes, err := json.Marshal(validSigningKeys)
	if err != nil {
		t.Fatal(err)
	}

	validGPGPublicKeyBytes, err := json.Marshal(validGPGPublicKey)
	if err != nil {
		t.Fatal(err)
	}

	testCases := []struct {
		annotation    string
		data          map[string][]byte
		namespace     string
		returnError   bool
		expectedError bool
		expect        core.SigningKeys
	}{
		{
			annotation: "empty namespace",
			data: map[string][]byte{
				"providers/acme/signing-keys.json": validSigningKeysBytes,
			},
			namespace:     "",
			expectedError: true,
			expect:        validSigningKeys,
		},
		{
			annotation: "download fails",
			data: map[string][]byte{
				"providers/acme/signing-keys.json": validSigningKeysBytes,
			},
			namespace:     "acme",
			returnError:   true,
			expectedError: true,
			expect:        validSigningKeys,
		},
		{
			annotation: "empty object",
			data: map[string][]byte{
				"providers/acme/signing-keys.json": []byte(""),
			},
			namespace:     "acme",
			expectedError: true,
			expect:        validSigningKeys,
		},
		{
			annotation: "only single gpg_public_key for the provider namespace",
			data: map[string][]byte{
				"providers/acme/signing-keys.json": validGPGPublicKeyBytes,
			},
			namespace:     "acme",
			expectedError: false,
			expect:        validSigningKeys,
		},
		{
			annotation: "signing_keys with a single gpg_public_key",
			data: map[string][]byte{
				"providers/acme/signing-keys.json": validSigningKeysBytes,
			},
			namespace:     "acme",
			expectedError: false,
			expect:        validSigningKeys,
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.annotation, func(t *testing.T) {
			s := S3Storage{
				downloader: &mockS3Downloader{data: tc.data, error: tc.returnError},
				client: &mockS3Client{
					headObject: headExistingObject,
				},
			}

			result, err := s.SigningKeys(context.Background(), tc.namespace)

			if !tc.expectedError {
				assertion.NoError(t, err)
			} else {
				assertion.Error(t, err)
				return
			}

			assertion.Equal(t, &tc.expect, result)
		})
	}
}

func TestS3Storage_getProvider(t *testing.T) {
	type fields struct {
		client     s3ClientAPI
		downloader s3DownloaderAPI
	}
	type args struct {
		pt       providerType
		provider *core.Provider
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		want    *core.Provider
		wantErr bool
		// wantProviderErrStatus is the status code of the expected *core.ProviderError, or 0 if the error must not be one.
		wantProviderErrStatus int
		// wantMissingKey is the storage key of the expected *core.ObjectNotFoundError, to tell apart which file was missing.
		wantMissingKey string
	}{
		{
			name: "provider does not exist",
			fields: fields{
				client: &mockS3Client{
					headObject: headNonExistingObject,
				},
				downloader: &mockS3Downloader{},
			},
			args: args{
				pt: internalProviderType,
				provider: &core.Provider{
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			wantErr:               true,
			wantProviderErrStatus: http.StatusNotFound,
		},
		{
			name: "internal provider exists",
			fields: fields{
				client: &mockS3Client{
					headObject: headExistingObject,
				},
				downloader: &mockS3Downloader{
					data: map[string][]byte{
						"providers/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS": []byte("10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89  terraform-provider-dummy_1.0.0_linux_amd64.zip"),
						"providers/example/signing-keys.json":                               []byte(`{"gpg_public_keys":[{"key_id":"47422B4AA9FA381B","ascii_armor":"test"}]}`),
					},
				},
			},
			args: args{
				pt: internalProviderType,
				provider: &core.Provider{
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			want: &core.Provider{
				Namespace:           "example",
				Name:                "dummy",
				Version:             "1.0.0",
				OS:                  "linux",
				Arch:                "amd64",
				Filename:            "terraform-provider-dummy_1.0.0_linux_amd64.zip",
				DownloadURL:         "providers/example/dummy/terraform-provider-dummy_1.0.0_linux_amd64.zip?presigned=true",
				Shasum:              "10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89",
				SHASumsURL:          "providers/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS?presigned=true",
				SHASumsSignatureURL: "providers/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS.sig?presigned=true",
				SigningKeys: core.SigningKeys{
					GPGPublicKeys: []core.GPGPublicKey{
						{
							KeyID:      "47422B4AA9FA381B",
							ASCIIArmor: "test",
						},
					},
				},
			},
		},
		{
			name: "mirrored provider exists",
			fields: fields{
				client: &mockS3Client{
					headObject: headExistingObject,
				},
				downloader: &mockS3Downloader{
					data: map[string][]byte{
						"mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS": []byte("10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89  terraform-provider-dummy_1.0.0_linux_amd64.zip"),
					},
				},
			},
			args: args{
				pt: mirrorProviderType,
				provider: &core.Provider{
					Hostname:  "terraform.example.com",
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			want: &core.Provider{
				Hostname:            "terraform.example.com",
				Namespace:           "example",
				Name:                "dummy",
				Version:             "1.0.0",
				OS:                  "linux",
				Arch:                "amd64",
				Filename:            "terraform-provider-dummy_1.0.0_linux_amd64.zip",
				DownloadURL:         "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_linux_amd64.zip?presigned=true",
				Shasum:              "10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89",
				SHASumsURL:          "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS?presigned=true",
				SHASumsSignatureURL: "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS.sig?presigned=true",
			},
		},
		{
			name: "mirrored provider exists without signing keys",
			fields: fields{
				client: &mockS3Client{
					headObject: headObjectWithoutSigningKeys,
				},
				downloader: &mockS3Downloader{
					data: map[string][]byte{
						"mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS": []byte("10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89  terraform-provider-dummy_1.0.0_linux_amd64.zip"),
					},
				},
			},
			args: args{
				pt: mirrorProviderType,
				provider: &core.Provider{
					Hostname:  "terraform.example.com",
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			want: &core.Provider{
				Hostname:            "terraform.example.com",
				Namespace:           "example",
				Name:                "dummy",
				Version:             "1.0.0",
				OS:                  "linux",
				Arch:                "amd64",
				Filename:            "terraform-provider-dummy_1.0.0_linux_amd64.zip",
				DownloadURL:         "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_linux_amd64.zip?presigned=true",
				Shasum:              "10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89",
				SHASumsURL:          "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS?presigned=true",
				SHASumsSignatureURL: "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS.sig?presigned=true",
			},
		},
		{
			name: "internal provider exists without signing keys",
			fields: fields{
				client: &mockS3Client{
					headObject: headObjectWithoutSigningKeys,
				},
				downloader: &mockS3Downloader{
					data: map[string][]byte{
						"providers/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS": []byte("10488a12525ed674359585f83e3ee5e74818b5c98e033798351678b21b2f7d89  terraform-provider-dummy_1.0.0_linux_amd64.zip"),
					},
				},
			},
			args: args{
				pt: internalProviderType,
				provider: &core.Provider{
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			wantErr:        true,
			wantMissingKey: "providers/example/signing-keys.json",
		},
		{
			// The pull-through mirror falls back to upstream on a ProviderError, which copies the provider again
			name: "mirrored provider exists without SHA256SUMS",
			fields: fields{
				client: &mockS3Client{
					headObject: headExistingObject,
				},
				downloader: &mockS3Downloader{},
			},
			args: args{
				pt: mirrorProviderType,
				provider: &core.Provider{
					Hostname:  "terraform.example.com",
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			wantErr:               true,
			wantProviderErrStatus: http.StatusInternalServerError,
			wantMissingKey:        "mirror/providers/terraform.example.com/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS",
		},
		{
			name: "internal provider exists without SHA256SUMS",
			fields: fields{
				client: &mockS3Client{
					headObject: headExistingObject,
				},
				downloader: &mockS3Downloader{},
			},
			args: args{
				pt: internalProviderType,
				provider: &core.Provider{
					Namespace: "example",
					Name:      "dummy",
					Version:   "1.0.0",
					OS:        "linux",
					Arch:      "amd64",
				},
			},
			wantErr:               true,
			wantProviderErrStatus: http.StatusInternalServerError,
			wantMissingKey:        "providers/example/dummy/terraform-provider-dummy_1.0.0_SHA256SUMS",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &S3Storage{
				client:        tt.fields.client,
				presignClient: &mockS3PresignClient{},
				downloader:    tt.fields.downloader,
			}
			got, err := s.getProvider(context.Background(), tt.args.pt, tt.args.provider)
			if (err != nil) != tt.wantErr {
				t.Errorf("S3Storage.getProvider() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr {
				var providerErr *core.ProviderError
				if tt.wantProviderErrStatus != 0 {
					if assertion.ErrorAs(t, err, &providerErr) {
						assertion.Equal(t, tt.wantProviderErrStatus, providerErr.StatusCode)
					}
				} else {
					assertion.NotErrorAs(t, err, &providerErr)
				}
			}
			if tt.wantMissingKey != "" {
				var objectNotFoundErr *core.ObjectNotFoundError
				if assertion.ErrorAs(t, err, &objectNotFoundErr) {
					assertion.Equal(t, core.NewObjectNotFoundError(tt.wantMissingKey), objectNotFoundErr)
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("S3Storage.getProvider() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestS3Storage_ListModuleVersions(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		description string
		prefix      string
		objectKeys  []string
		want        []string
	}{
		{
			description: "without prefix",
			prefix:      "",
			objectKeys:  []string{modulePath("", "acme", "vpc", "cloud", "1.0.0", "tar.gz")},
			want:        []string{"1.0.0"},
		},
		{
			description: "with prefix",
			prefix:      "registry",
			objectKeys:  []string{modulePath("registry", "acme", "vpc", "cloud", "1.0.0", "tar.gz")},
			want:        []string{"1.0.0"},
		},
		{
			description: "with prefix that is a modules segment",
			prefix:      "modules",
			objectKeys:  []string{modulePath("modules", "acme", "vpc", "cloud", "1.0.0", "tar.gz")},
			want:        []string{"1.0.0"},
		},
		{
			description: "with prefix of only modules segments",
			prefix:      "modules/modules",
			objectKeys:  []string{modulePath("modules/modules", "acme", "vpc", "cloud", "1.0.0", "tar.gz")},
			want:        []string{"1.0.0"},
		},
		{
			description: "with prefix containing a modules segment",
			prefix:      "foo/modules/bar",
			objectKeys:  []string{modulePath("foo/modules/bar", "acme", "vpc", "cloud", "1.0.0", "tar.gz")},
			want:        []string{"1.0.0"},
		},
		{
			description: "with another provider sharing the name prefix",
			prefix:      "registry",
			objectKeys: []string{
				modulePath("registry", "acme", "vpc", "cloud", "1.0.0", "tar.gz"),
				modulePath("registry", "acme", "vpc", "cloud-beta", "2.0.0", "tar.gz"),
			},
			want: []string{"1.0.0"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			s := &S3Storage{
				client:              &mockS3Client{objectKeys: tc.objectKeys},
				presignClient:       &mockS3PresignClient{},
				bucket:              "bucket",
				bucketPrefix:        tc.prefix,
				moduleArchiveFormat: "tar.gz",
			}

			modules, err := s.ListModuleVersions(context.Background(), "acme", "vpc", "cloud")
			assertion.NoError(t, err)

			var versions []string
			for _, m := range modules {
				versions = append(versions, m.Version)
			}
			assertion.Equal(t, tc.want, versions)
		})
	}
}

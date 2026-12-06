package storage

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listingS3Client serves ListObjectsV2 from a fixed set of keys, like a bucket would.
type listingS3Client struct {
	*mockS3Client
	keys []string
}

func (c *listingS3Client) ListObjectsV2(_ context.Context, input *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	out := &s3.ListObjectsV2Output{}
	for _, key := range c.keys {
		if strings.HasPrefix(key, aws.ToString(input.Prefix)) {
			out.Contents = append(out.Contents, s3types.Object{Key: aws.String(key)})
		}
	}
	return out, nil
}

func TestS3Storage_ListModuleVersions_PrefixContainingModulesSegment(t *testing.T) {
	for _, prefix := range []string{"", "registry", "modules", "modules/modules", "foo/modules/bar"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			// The key is the one the server writes for an uploaded module
			key := modulePath(prefix, "acme", "vpc", "google", "1.0.0", "tar.gz")
			s := &S3Storage{
				client:              &listingS3Client{mockS3Client: &mockS3Client{}, keys: []string{key}},
				presignClient:       &mockS3PresignClient{},
				bucket:              "bucket",
				bucketPrefix:        prefix,
				moduleArchiveFormat: "tar.gz",
			}

			modules, err := s.ListModuleVersions(context.Background(), "acme", "vpc", "google")
			require.NoError(t, err)
			require.Len(t, modules, 1, "the module stored at %q is not listed", key)
			assert.Equal(t, "1.0.0", modules[0].Version)
		})
	}
}

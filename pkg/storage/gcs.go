package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"time"

	"github.com/boring-registry/boring-registry/pkg/core"
	"github.com/boring-registry/boring-registry/pkg/module"

	credentials "cloud.google.com/go/iam/credentials/apiv1"
	"cloud.google.com/go/iam/credentials/apiv1/credentialspb"
	"cloud.google.com/go/storage"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/iterator"
)

// GCSStorage is a Storage implementation backed by GCS.
// GCSStorage implements module.Storage, provider.Storage, and mirror.Storage
type GCSStorage struct {
	sc                   *storage.Client
	iamCredentialsClient *credentials.IamCredentialsClient
	bucket               string
	bucketPrefix         string
	signedURLExpiry      time.Duration
	serviceAccount       string
	moduleArchiveFormat  string
}

func (s *GCSStorage) GetModule(ctx context.Context, namespace, name, provider, version string) (core.Module, error) {
	o := s.sc.Bucket(s.bucket).Object(modulePath(s.bucketPrefix, namespace, name, provider, version, s.moduleArchiveFormat))
	attrs, err := o.Attrs(ctx)
	if err != nil {
		return core.Module{}, errors.Join(module.ErrModuleNotFound, err)
	}
	url, err := s.presignedURL(ctx, attrs.Name)
	if err != nil {
		// TODO: we might want to return a different error here to distinguish between "not found" and a failure to create a presigned url in other parts of the code base
		return core.Module{}, fmt.Errorf("%v: %w", module.ErrModuleNotFound, err)
	}
	return core.Module{
		Namespace: namespace,
		Name:      attrs.Name,
		Provider:  provider,
		Version:   version,
		/* https://www.terraform.io/docs/internals/module-registry-protocol.html#sample-response-1
		e.g. "gcs::https://www.googleapis.com/storage/v1/modules/foomodule.zip
		*/
		DownloadURL: url,
	}, nil
}

func (s *GCSStorage) ListModuleVersions(ctx context.Context, namespace, name, provider string) ([]core.Module, error) {
	prefix := modulePathPrefix(s.bucketPrefix, namespace, name, provider)

	query := &storage.Query{
		Prefix: prefix,
	}

	var modules []core.Module
	it := s.sc.Bucket(s.bucket).Objects(ctx, query)
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return modules, err
		}
		m, err := moduleFromObject(attrs.Name, s.moduleArchiveFormat)
		if err != nil {
			// TODO: we're skipping possible failures silently
			continue
		}
		modules = append(modules, *m)
	}
	return modules, nil
}

func (s *GCSStorage) UploadModule(ctx context.Context, namespace, name, provider, version string, body io.Reader) (core.Module, error) {
	if namespace == "" {
		return core.Module{}, errors.New("namespace not defined")
	}

	if name == "" {
		return core.Module{}, errors.New("name not defined")
	}

	if provider == "" {
		return core.Module{}, errors.New("provider not defined")
	}

	if version == "" {
		return core.Module{}, errors.New("version not defined")
	}

	key := modulePath(s.bucketPrefix, namespace, name, provider, version, s.moduleArchiveFormat)
	if _, err := s.GetModule(ctx, namespace, name, provider, version); err == nil {
		return core.Module{}, fmt.Errorf("%w: %s", module.ErrModuleAlreadyExists, key)
	}

	wc := s.sc.Bucket(s.bucket).Object(key).NewWriter(ctx)
	if _, err := io.Copy(wc, body); err != nil {
		return core.Module{}, fmt.Errorf("%v: %w", module.ErrModuleUploadFailed, err)
	}
	if err := wc.Close(); err != nil {
		return core.Module{}, fmt.Errorf("%v: %w", module.ErrModuleUploadFailed, err)
	}

	return s.GetModule(ctx, namespace, name, provider, version)
}

// GetProvider implements provider.Storage
func (s *GCSStorage) getProvider(ctx context.Context, pt providerType, provider *core.Provider) (*core.Provider, error) {
	var archivePath, shasumPath, shasumSigPath string
	switch pt {
	case internalProviderType:
		archivePath, shasumPath, shasumSigPath = internalProviderPath(s.bucketPrefix, provider.Namespace, provider.Name, provider.Version, provider.OS, provider.Arch)
	case mirrorProviderType:
		archivePath, shasumPath, shasumSigPath = mirrorProviderPath(s.bucketPrefix, provider.Hostname, provider.Namespace, provider.Name, provider.Version, provider.OS, provider.Arch)
	}

	if exists, err := s.objectExists(ctx, archivePath); err != nil {
		return nil, err
	} else if !exists {
		return nil, core.NoMatchingProviderFound(provider)
	}

	var err error
	provider.DownloadURL, err = s.presignedURL(ctx, archivePath)
	if err != nil {
		return nil, fmt.Errorf("failed to create pre-signed url for %s: %w", archivePath, err)
	}
	provider.SHASumsURL, err = s.presignedURL(ctx, shasumPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create pre-signed url for %s: %w", archivePath, err)
	}
	provider.SHASumsSignatureURL, err = s.presignedURL(ctx, shasumSigPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create pre-signed url for %s: %w", archivePath, err)
	}

	shasumBytes, err := s.download(ctx, shasumPath)
	if err != nil {
		return nil, err
	}

	provider.Shasum, err = readSHASums(bytes.NewReader(shasumBytes), path.Base(archivePath))
	if err != nil {
		return nil, err
	}

	// Signing keys are only needed for internal providers, as the provider registry protocol serves them.
	// Mirrored providers are served via the provider network mirror protocol, which has no signing keys.
	// Not reading them avoids failing on a missing signing-keys.json in the mirror, e.g. after expiry through a lifecycle rule.
	if pt == internalProviderType {
		signingKeys, err := s.SigningKeys(ctx, provider.Namespace)
		if err != nil {
			return nil, err
		}
		provider.SigningKeys = *signingKeys
	}

	provider.Filename = path.Base(archivePath)
	return provider, nil
}

func (s *GCSStorage) GetProvider(ctx context.Context, namespace, name, version, os, arch string) (*core.Provider, error) {
	p, err := s.getProvider(ctx, internalProviderType, &core.Provider{
		Namespace: namespace,
		Name:      name,
		Version:   version,
		OS:        os,
		Arch:      arch,
	})
	return p, err
}

func (s *GCSStorage) GetMirroredProvider(ctx context.Context, provider *core.Provider) (*core.Provider, error) {
	return s.getProvider(ctx, mirrorProviderType, provider)
}

func (s *GCSStorage) listProviderVersions(ctx context.Context, pt providerType, provider *core.Provider) ([]*core.Provider, error) {
	prefix := providerStoragePrefix(s.bucketPrefix, pt, provider.Hostname, provider.Namespace, provider.Name)
	query := &storage.Query{
		Prefix: fmt.Sprintf("%s/", prefix),
	}

	it := s.sc.Bucket(s.bucket).Objects(ctx, query)

	var providers []*core.Provider
	for {
		select { // Check if the context has been canceled in every loop iteration
		case <-ctx.Done():
			return nil, ctx.Err()
		default: // break out of the select statement by not doing anything
		}

		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}

		p, err := core.NewProviderFromArchive(attrs.Name)
		if err != nil {
			continue
		}

		p.Hostname = provider.Hostname
		p.Namespace = provider.Namespace
		archiveUrl, err := s.presignedURL(ctx, attrs.Name)
		if err != nil {
			return nil, err
		}
		p.DownloadURL = archiveUrl

		if provider.Version != "" && provider.Version != p.Version {
			// The provider version doesn't match the requested version
			continue
		}

		providers = append(providers, &p)
	}

	if len(providers) == 0 {
		return nil, core.NoMatchingProviderFound(provider)
	}

	return providers, nil
}

func (s *GCSStorage) ListProviderVersions(ctx context.Context, namespace, name string) (*core.ProviderVersions, error) {
	providers, err := s.listProviderVersions(ctx, internalProviderType, &core.Provider{Namespace: namespace, Name: name})
	if err != nil {
		return nil, err
	}

	collection := NewCollection()
	for _, p := range providers {
		collection.Add(p)
	}
	return collection.List(), nil
}

func (s *GCSStorage) ListMirroredProviders(ctx context.Context, provider *core.Provider) ([]*core.Provider, error) {
	return s.listProviderVersions(ctx, mirrorProviderType, provider)
}

func (s *GCSStorage) UploadProviderReleaseFiles(ctx context.Context, namespace, name, filename string, file io.Reader) error {
	if namespace == "" {
		return fmt.Errorf("namespace argument is empty")
	}

	if name == "" {
		return fmt.Errorf("name argument is empty")
	}

	if filename == "" {
		return fmt.Errorf("filename argument is empty")
	}

	prefix := providerStoragePrefix(s.bucketPrefix, internalProviderType, "", namespace, name)
	key := filepath.Join(prefix, filename)
	return s.upload(ctx, key, file, false)
}

func (s *GCSStorage) UploadMirroredFile(ctx context.Context, provider *core.Provider, fileName string, reader io.Reader) error {
	prefix := providerStoragePrefix(s.bucketPrefix, mirrorProviderType, provider.Hostname, provider.Namespace, provider.Name)

	key := filepath.Join(prefix, fileName)
	return s.upload(ctx, key, reader, true)
}

func (s *GCSStorage) signingKeys(ctx context.Context, pt providerType, hostname, namespace string) (*core.SigningKeys, error) {
	if namespace == "" {
		return nil, fmt.Errorf("namespace argument is empty")
	}
	key := signingKeysPath(s.bucketPrefix, pt, hostname, namespace)
	exists, err := s.objectExists(ctx, key)
	if err != nil {
		return nil, err
	} else if !exists {
		return nil, core.NewObjectNotFoundError(key)
	}
	signingKeysRaw, err := s.download(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("failed to download signing_keys for namespace %s: %w", namespace, err)
	}

	return unmarshalSigningKeys(signingKeysRaw)
}

// SigningKeys downloads the JSON placed in the namespace in GCS and unmarshals it into a core.SigningKeys
func (s *GCSStorage) SigningKeys(ctx context.Context, namespace string) (*core.SigningKeys, error) {
	return s.signingKeys(ctx, internalProviderType, "", namespace)
}

func (s *GCSStorage) MirroredSigningKeys(ctx context.Context, hostname, namespace string) (*core.SigningKeys, error) {
	return s.signingKeys(ctx, mirrorProviderType, hostname, namespace)
}

func (s *GCSStorage) uploadSigningKeys(ctx context.Context, pt providerType, hostname, namespace string, signingKeys *core.SigningKeys) error {
	b, err := json.Marshal(signingKeys)
	if err != nil {
		return err
	}
	key := signingKeysPath(s.bucketPrefix, pt, hostname, namespace)
	return s.upload(ctx, key, bytes.NewReader(b), true)
}

func (s *GCSStorage) UploadMirroredSigningKeys(ctx context.Context, hostname, namespace string, signingKeys *core.SigningKeys) error {
	return s.uploadSigningKeys(ctx, mirrorProviderType, hostname, namespace, signingKeys)
}

func (s *GCSStorage) MirroredSha256Sum(ctx context.Context, provider *core.Provider) (*core.Sha256Sums, error) {
	prefix := providerStoragePrefix(s.bucketPrefix, mirrorProviderType, provider.Hostname, provider.Namespace, provider.Name)
	key := filepath.Join(prefix, provider.ShasumFileName())
	shaSumBytes, err := s.download(ctx, key)
	if err != nil {
		return nil, errors.New("failed to download SHA256SUMS")
	}
	return core.NewSha256Sums(provider.ShasumFileName(), bytes.NewReader(shaSumBytes))
}

func (s *GCSStorage) upload(ctx context.Context, key string, reader io.Reader, overwrite bool) error {
	if !overwrite {
		exists, err := s.objectExists(ctx, key)
		if err != nil {
			return err
		} else if exists {
			return fmt.Errorf("failed to upload key %s: %w", key, core.ErrObjectAlreadyExists)
		}
	}

	wc := s.sc.Bucket(s.bucket).Object(key).NewWriter(ctx)
	if _, err := io.Copy(wc, reader); err != nil {
		return fmt.Errorf("failed to upload object: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("failed to upload object: %w", err)
	}

	return nil
}

func (s *GCSStorage) download(ctx context.Context, key string) ([]byte, error) {
	r, err := s.sc.Bucket(s.bucket).Object(key).NewReader(ctx)
	if err != nil {
		return nil, err
	}
	defer func(r *storage.Reader) {
		_ = r.Close()
	}(r)

	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}

	return data, nil
}

// https://github.com/GoogleCloudPlatform/golang-samples/blob/73d60a5de091dcdda5e4f753b594ef18eee67906/storage/objects/generate_v4_get_object_signed_url.go#L28
// presignedURL generates object signed URL with GET method.
func (s *GCSStorage) presignedURL(ctx context.Context, object string) (string, error) {
	//https://godoc.org/golang.org/x/oauth2/google#DefaultClient
	cred, err := google.FindDefaultCredentials(ctx, "cloud-platform")
	if err != nil {
		return "", fmt.Errorf("google.FindDefaultCredentials: %v", err)
	}

	var url string
	if s.serviceAccount != "" {
		// needs Service Account Token Creator role
		url, err = storage.SignedURL(s.bucket, object, &storage.SignedURLOptions{
			Scheme:         storage.SigningSchemeV4,
			Method:         "GET",
			GoogleAccessID: s.serviceAccount,
			Expires:        time.Now().Add(s.signedURLExpiry),
			SignBytes: func(b []byte) ([]byte, error) {
				req := &credentialspb.SignBlobRequest{
					Payload: b,
					Name:    s.serviceAccount,
				}
				resp, err := s.iamCredentialsClient.SignBlob(ctx, req)
				if err != nil {
					return nil, fmt.Errorf("storage.signedURL.SignBytes: %v", err)
				}
				return resp.SignedBlob, nil
			},
		})
		if err != nil {
			return "", fmt.Errorf("storage.signedURL: %v", err)
		}
	} else {
		conf, err := google.JWTConfigFromJSON(cred.JSON)
		if err != nil {
			return "", fmt.Errorf("could not get jwt config: %w", err)
		}
		opts := &storage.SignedURLOptions{
			Scheme:         storage.SigningSchemeV4,
			Method:         "GET",
			GoogleAccessID: conf.Email,
			PrivateKey:     conf.PrivateKey,
			Expires:        time.Now().Add(s.signedURLExpiry),
		}
		url, err = storage.SignedURL(s.bucket, object, opts)
		if err != nil {
			return "", fmt.Errorf("storage.signedURL: %v", err)
		}
	}

	return url, nil
}

func (s *GCSStorage) objectExists(ctx context.Context, key string) (bool, error) {
	o := s.sc.Bucket(s.bucket).Object(key)
	_, err := o.Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

func (s *GCSStorage) GetDownloadUrl(ctx context.Context, url string) (string, error) {
	return fmt.Sprintf("https://storage.googleapis.com/%s", url), nil
}

// Close releases any resources held by the GCSStorage.
// Note: This is not currently called anywhere in the codebase, but it should
// be invoked during process termination to ensure all clients are closed gracefully.
func (s *GCSStorage) Close() error {
	var errs []error
	if s.iamCredentialsClient != nil {
		if err := s.iamCredentialsClient.Close(); err != nil {
			errs = append(errs, fmt.Errorf("failed to close IAM credentials client: %w", err))
		}
	}
	if s.sc != nil {
		if err := s.sc.Close(); err != nil {
			errs = append(errs, fmt.Errorf("failed to close storage client: %w", err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// GCSStorageOption provides additional options for the GCSStorage.
type GCSStorageOption func(*GCSStorage)

// WithGCSStorageBucketPrefix configures the s3 storage to work under a given prefix.
func WithGCSStorageBucketPrefix(prefix string) GCSStorageOption {
	return func(s *GCSStorage) {
		s.bucketPrefix = prefix
	}
}

// WithGCSServiceAccount configures Application Default Credentials (ADC) service account email.
func WithGCSServiceAccount(sa string) GCSStorageOption {
	return func(s *GCSStorage) {
		s.serviceAccount = sa
	}
}

// WithGCSSignedUrlExpiry configures the duration until the signed url expires
func WithGCSSignedUrlExpiry(t time.Duration) GCSStorageOption {
	return func(s *GCSStorage) {
		s.signedURLExpiry = t
	}
}

// WithGCSArchiveFormat configures the module archive format (zip, tar, tgz, etc.)
func WithGCSArchiveFormat(archiveFormat string) GCSStorageOption {
	return func(s *GCSStorage) {
		s.moduleArchiveFormat = archiveFormat
	}
}

func NewGCSStorage(bucket string, options ...GCSStorageOption) (*GCSStorage, error) {
	ctx := context.Background()
	client, err := storage.NewClient(ctx)
	if err != nil {
		return nil, err
	}
	s := &GCSStorage{
		sc:     client,
		bucket: bucket,
	}

	for _, option := range options {
		option(s)
	}

	// Initialize IAM credentials client if service account is configured
	if s.serviceAccount != "" {
		iamClient, err := credentials.NewIamCredentialsClient(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to create IAM credentials client: %w", err)
		}
		s.iamCredentialsClient = iamClient
	}

	return s, nil
}

// listKeys returns every object key under the prefix
func (s *GCSStorage) listKeys(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	it := s.sc.Bucket(s.bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			break
		}
		if err != nil {
			return nil, err
		}
		keys = append(keys, attrs.Name)
	}
	return keys, nil
}

// ListAllModules returns every module version in the storage
func (s *GCSStorage) ListAllModules(ctx context.Context) ([]core.Module, error) {
	keys, err := s.listKeys(ctx, listPrefix(s.bucketPrefix, string(internalModuleType)))
	if err != nil {
		return nil, fmt.Errorf("%v: %w", module.ErrModuleListFailed, err)
	}
	return modulesFromKeys(keys, s.moduleArchiveFormat), nil
}

// ListAllProviders returns every internal provider archive in the storage
func (s *GCSStorage) ListAllProviders(ctx context.Context) ([]*core.Provider, error) {
	keys, err := s.listKeys(ctx, listPrefix(s.bucketPrefix, string(internalProviderType)))
	if err != nil {
		return nil, fmt.Errorf("failed to list providers: %w", err)
	}
	return providersFromKeys(keys, s.bucketPrefix, internalProviderType), nil
}

// ListAllMirroredProviders returns every mirrored provider archive in the storage
func (s *GCSStorage) ListAllMirroredProviders(ctx context.Context) ([]*core.Provider, error) {
	keys, err := s.listKeys(ctx, listPrefix(s.bucketPrefix, string(mirrorProviderType)))
	if err != nil {
		return nil, fmt.Errorf("failed to list providers: %w", err)
	}
	return providersFromKeys(keys, s.bucketPrefix, mirrorProviderType), nil
}

// ModuleArchive returns the raw module archive
func (s *GCSStorage) ModuleArchive(ctx context.Context, namespace, name, provider, version string) ([]byte, error) {
	key := modulePath(s.bucketPrefix, namespace, name, provider, version, s.moduleArchiveFormat)
	exists, err := s.objectExists(ctx, key)
	if err != nil {
		return nil, err
	} else if !exists {
		return nil, module.ErrModuleNotFound
	}
	return s.download(ctx, key)
}

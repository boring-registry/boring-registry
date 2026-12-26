# Introduction

## Configuration

The boring-registry does not rely on a configuration file.
Instead, everything can be configured using command line flags or environment variables.

Important Note:

- Flags have higher priority than environment variables
- All environment variables are prefixed with `BORING_REGISTRY_`

Example: To enable debug logging you can either pass the `--debug` flag or set the environment `BORING_REGISTRY_DEBUG=true` variable.

## Authentication

- [API token](./authentication/api-token.md)
- [OIDC](./authentication/oidc.md)
- [Okta](./authentication/okta.md)

API tokens and OIDC can be enabled at the same time, in which case a request is authorized if either method accepts its token.
This is useful when for example CI runners authenticate with API tokens, while engineers use `terraform login` or `tofu login`.

## Storage Backends

The boring-registry persists modules and providers in an object storage.
More information about the supported object storage solutions can be found here:

- [AWS S3](./storage-backends/aws-s3.md)
- [Azure Blob Storage](./storage-backends/azure-blob-storage.md)
- [Google Cloud Storage](./storage-backends/google-cloud-storage.md)
- [S3 Compatible Storage](./storage-backends/s3-compatible.md)

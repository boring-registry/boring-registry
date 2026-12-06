# boring-registry

[boring-registry](https://github.com/boring-registry/boring-registry) is a simple module and provider registry for Terraform and OpenTofu.

## Install

As a pre-requisite, you will have to set up a supported object storage such as [AWS S3](https://boring-registry.github.io/boring-registry/latest/configuration/storage-backends/aws-s3/), [Google Cloud Storage](https://boring-registry.github.io/boring-registry/latest/configuration/storage-backends/google-cloud-storage/), [Azure blob storage](https://boring-registry.github.io/boring-registry/latest/configuration/storage-backends/azure-blob-storage/), or a [S3 API-compatible storage](https://boring-registry.github.io/boring-registry/latest/configuration/storage-backends/s3-compatible/).

```console
helm upgrade \
  --install \
  --wait \
  --namespace boring-registry \
  --create-namespace \
  --values values.yaml \
  boring-registry \
  oci://ghcr.io/boring-registry/charts/boring-registry
```

The registry needs the storage backend configured in the `values.yaml` file.

Show all values with their defaults with `helm show values oci://ghcr.io/boring-registry/charts/boring-registry`.

## Documentation

See the [documentation](https://boring-registry.github.io/boring-registry/latest/) for the configuration of storage backends, authentication and more.

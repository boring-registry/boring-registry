# Agent Guidelines

## Code Style

- Comment lines should aim for a maximum 140 character length limit, however they can also be longer if that improves readability
- Prefer a single sentence per line in comments to improve readability

## Testing

- Don't use company names in test cases, for example as namespaces, module names or providers.
  Use made-up names such as `example` or `acme` instead.
- Prefer [table-driven tests](https://go.dev/wiki/TableDrivenTests) when possible
- Unit tests shouldn't depend on the wall clock, use [`testing/synctest`](https://pkg.go.dev/testing/synctest) instead (with `httptest.NewTestServer` for HTTP servers)

## Contributing

- Commit and PR titles should use [conventional commits](https://www.conventionalcommits.org/en/v1.0.0/)
- Before opening a PR, ensure the changes pass the CI checks/tests (see [contributing](./README.md#contributing) notes

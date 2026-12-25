# qubership-nifi-git-service

Standalone Go service that creates namespace branches and imports NiFi flows into GitHub or GitLab.

See the [API reference](docs/api-reference.md) for request examples, responses, and errors.

## Project layout

- `cmd/qubership-nifi-git-service` starts the server and wires its dependencies.
- `internal/controller` handles HTTP requests and maps errors to responses.
- `internal/entity` defines branch and flow models, validation, and shared errors.
- `internal/service` implements branch creation, flow import, dependency resolution, and retry behavior.
- `internal/gitprovider` implements the GitHub and GitLab API clients.
- `internal/config` reads and validates the environment configuration.

## Configuration

Set these environment variables before starting the service locally, in Docker, or in Kubernetes.

| Variable | Required | Value |
| --- | --- | --- |
| `GIT_PROVIDER` | Yes | `github` or `gitlab`. |
| `GIT_API_URL` | Yes | HTTPS API base, such as `https://api.github.com`, `https://github.example.com/api/v3`, or `https://gitlab.example.com/api/v4`. |
| `GIT_REPOSITORY` | Yes | Target repository for this deployment, such as `owner/repo` for GitHub or `group/subgroup/project` for GitLab. |
| `GIT_TOKEN` | Yes | Git provider token with permission to read the repository, create branches, and commit files. |
| `SERVICE_TOKEN` | Yes | Bearer token that clients send to this service. |
| `LISTEN_ADDR` | No | Listen address. Defaults to `:8080`. |
| `BATCH_ARCHIVE_ROOT` | No | Directory containing bucket directories inside a ZIP archive. Defaults to `nifi/versioned-flows`. |
| `BATCH_ARCHIVE_SIZE` | No | Maximum uploaded ZIP size in bytes. Defaults to `26214400` (25 MiB). |

Use `/` or a relative directory such as `nifi/versioned-flows` for `BATCH_ARCHIVE_ROOT`. Separate directory names
with `/` and omit trailing slashes, empty components, and the reserved path segments `.`, `..`, and `.git`.
Set `BATCH_ARCHIVE_SIZE` to a positive integer at most the platform's maximum signed integer minus 65536 bytes
(64 KiB reserved for multipart overhead). Both batch archive settings are validated at startup.

## Run

Run commands from this directory.

Run locally with Go 1.26.5 or later.

```sh
go run ./cmd/qubership-nifi-git-service
```

Build and run the Docker image with the configuration in an environment file.

```sh
docker build -t qubership-nifi-git-service:local .
docker run --rm --env-file /path/to/git-service.env -p 127.0.0.1:8080:8080 qubership-nifi-git-service:local
```

## Test

Run the tests and static analysis from this directory.

```sh
go test ./...
go vet ./...
```

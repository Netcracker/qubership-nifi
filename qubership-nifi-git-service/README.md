# qubership-nifi-git-service

Standalone Go service that ensures a namespace branch exists in GitHub or GitLab.

## Project layout

- `cmd/qubership-nifi-git-service` starts the server and wires its dependencies.
- `internal/controller` handles HTTP requests and maps errors to responses.
- `internal/entity` defines branch models, validation, and shared errors.
- `internal/service` implements branch creation and retry behavior.
- `internal/gitprovider` implements the GitHub and GitLab API clients.
- `internal/config` reads and validates the environment configuration.

## Run locally

Run `go run ./cmd/qubership-nifi-git-service` from this directory with Go 1.26.5 or later and the following environment variables.

| Variable | Value |
| --- | --- |
| `GIT_PROVIDER` | `github` or `gitlab`. |
| `GIT_API_URL` | HTTPS API base, such as `https://api.github.com`, `https://github.example.com/api/v3`, or `https://gitlab.example.com/api/v4`. |
| `GIT_DEFAULT_REPOSITORY` | Target repository for this deployment, such as `owner/repo` for GitHub or `group/subgroup/project` for GitLab. |
| `GIT_TOKEN` | Git provider token with permission to read the repository and create branches. |
| `SERVICE_TOKEN` | Bearer token that clients send to this service. |
| `LISTEN_ADDR` | Optional listen address. Defaults to `:8080`. |

Clients send `POST /api/v1/branches` with `Content-Type: application/json`
and `Authorization: Bearer <service-token>`. Example body:

```json
{"namespace":"orders-dev"}
```

The service creates `nifi-orders-dev` and returns HTTP 201. If the branch
already exists, it returns HTTP 200 with the observed tip SHA. The optional
`sourceBranch` defaults to `main` for GitHub and `master` for GitLab when
creating a branch. Every request uses the repository set by
`GIT_DEFAULT_REPOSITORY`. Sending a `repository` field returns HTTP 400
with `INVALID_REQUEST`.

Use the following branch naming rules.

- `namespace` must contain 1 to 63 characters. Use lowercase ASCII letters,
  digits, and hyphens. The first and last characters must be letters or digits.
  For example, `orders-dev` is valid.
- `sourceBranch` must be a short Git branch name of 1 to 1024 bytes, such as
  `release/2026.12`. Omit the `refs/heads/` prefix.

Run `go test ./...` to test the service.

## Run in Docker

Build from this directory. Put the required environment variables listed above
in an env file and pass it at runtime.

```sh
docker build -t qubership-nifi-git-service:local .
docker run --rm --env-file /path/to/git-service.env -p 127.0.0.1:8080:8080 qubership-nifi-git-service:local
```

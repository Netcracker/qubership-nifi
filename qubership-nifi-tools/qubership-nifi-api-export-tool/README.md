# qubership-nifi-api-export-tool

Command-line tool for extracting NiFi component API descriptors (processors, controller services, and
reporting tasks) from a running NiFi instance managed by Testcontainers.

It starts a temporary NiFi Docker container, authenticates to its REST API, collects property
descriptor definitions for all available components, and writes them as JSON files. Both NiFi 1.x
and NiFi 2.x are supported.

## Prerequisites

- JDK 21+
- Maven 3.x
- Docker (accessible to the current user)
- [Docker Buildx](https://github.com/docker/buildx#installing) for looking up image digests

## Usage

Build the exporter and install its Maven dependencies from the repository root.

```shell
mvn install -pl :qubership-nifi-api-export-tool -am -Dgpg.skip=true
```

Pass the expected NiFi release and the Docker image manifest digest when you run the tool.

```shell
mvn exec:java \
  -pl qubership-nifi-tools/qubership-nifi-api-export-tool \
  -Dexec.args="--version 2.12.0 --image-digest sha256:6f7f2840dbf178c6dd3fa13435b9b358f3be3c6fb7417de467a35a267f4d28ad"
```

To look up a release digest, run `docker buildx imagetools inspect apache/nifi:<version>`. Copy the top-level `Digest`
to pin the release image or its multi-platform index.

To pin a specific platform image, find the matching `Platform` under `Manifests` and copy the digest after `@` in that
entry's `Name`. Pass the chosen digest as `--image-digest` and record it alongside the release version.

## Parameters

| Parameter        | Required | Default             | Description                                                                                    |
|------------------|----------|---------------------|------------------------------------------------------------------------------------------------|
| `--version`      | Yes      |                     | NiFi release the running instance must report.                                                 |
| `--image-digest` | Yes      |                     | SHA-256 digest of an Apache NiFi image index or platform manifest.                              |
| `--output-dir`   | No       | `./nifi-api-output` | Directory where JSON output files are written                                                  |
| `--timeout`      | No       | `180`               | Timeout in seconds for NiFi startup and for its first token                                    |
| `--port`         | No       | `18443`             | Host port bound to NiFi's internal HTTPS port 8443                                             |

The tool starts the image by digest and checks the reported version before writing files. If the versions differ, the
error shows both values. Use the digest for the release you specified with `--version`.

## Output structure

```shell
<output-dir>/
  processors/
    <ProcessorSimpleName>.json
    ...
  controllerService/
    <ServiceSimpleName>.json
    ...
  reportingTask/
    <TaskSimpleName>.json
    ...
```

Each JSON file contains:

```json
{
  "type": "org.example.MyProcessor",
  "propertyDescriptors": { ... }
}
```

## Running tests

Unit tests (no Docker required):

```shell
mvn test -pl qubership-nifi-tools/qubership-nifi-api-export-tool
```

Integration tests (Docker required):

```shell
mvn verify -pl :qubership-nifi-api-export-tool-it -am -P tools-integration-tests -DskipUnitTests=true -Dgpg.skip=true
```

## NiFi 1.x temporary resources

On NiFi 1.x, metadata collection creates stopped processors and disabled controller services for
exact bundle coordinates in a temporary child process group. It creates stopped reporting tasks at
controller scope. The exporter logs the run marker, resource IDs, and cleanup endpoints. It deletes
each resource after collection and fails if cleanup is incomplete. Other component failures retain
the skip-and-warn behavior.

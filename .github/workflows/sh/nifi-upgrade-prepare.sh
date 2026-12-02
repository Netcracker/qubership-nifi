#!/bin/bash
# Prepares the inputs of nifi-upgrade-skill that need Docker, so that the agent runs without Docker.
# The workflow runs it before the agent, on the code of the checked-out commit.
# Both apache/nifi images are pinned by digest: the current one by NIFI_VERSION_SHA256 in the Dockerfile, and the
# target one by NIFI_DIGEST.
#
# Environment:
#   NIFI_VERSION  target Apache NiFi version, for example 2.13.0
#   NIFI_DIGEST   digest of the apache/nifi:<NIFI_VERSION> image, sha256:<hex>
#   GITHUB_ACTOR, GITHUB_TOKEN  credentials for GitHub Packages, read by the Maven settings of setup-java
set -euo pipefail

: "${NIFI_VERSION:?NIFI_VERSION is not set}"
: "${NIFI_DIGEST:?NIFI_DIGEST is not set}"
CURRENT=$(sed -n "s/.*NIFI_VERSION='\([0-9.]*\)'.*/\1/p" ./Dockerfile | head -1)
if [ -z "$CURRENT" ]; then
    echo "::error::Cannot read the current Apache NiFi version from the Dockerfile." >&2
    exit 1
fi
CURRENT_DIGEST=$(sed -n "s/.*NIFI_VERSION_SHA256='\(sha256:[0-9a-f]*\)'.*/\1/p" ./Dockerfile | head -1)
if [ -z "$CURRENT_DIGEST" ]; then
    echo "::error::Cannot read the digest of the current Apache NiFi image from the Dockerfile." >&2
    exit 1
fi
MVN=(mvn --batch-mode --no-transfer-progress -Dgpg.skip=true)

bash .claude/skills/nifi-upgrade-skill/scripts/getFilesFromDocker.sh \
    "$CURRENT" "$CURRENT_DIGEST" "$NIFI_VERSION" "$NIFI_DIGEST"

"${MVN[@]}" install -DskipUnitTests=true -am -pl qubership-nifi-tools/qubership-nifi-api-export-tool
# The export tool starts apache/nifi:<--version>, so --version takes the digest too: <version>@<digest>.
for pinned_version in "$CURRENT@$CURRENT_DIGEST" "$NIFI_VERSION@$NIFI_DIGEST"; do
    output_dir="./upgrade-temp-data/nifi-property-exports/${pinned_version%%@*}"
    "${MVN[@]}" -q exec:java -pl qubership-nifi-tools/qubership-nifi-api-export-tool -DROOT_LOG_LEVEL=ERROR \
        -Dexec.args="--version $pinned_version --output-dir $output_dir"
done
